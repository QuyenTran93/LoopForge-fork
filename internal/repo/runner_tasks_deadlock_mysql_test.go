package repo

import (
	"errors"
	"fmt"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"agentflow/internal/domain"
	"gorm.io/gorm"
)

// These tests need a disposable MySQL (or MariaDB) database:
//
//	AGENTFLOW_TEST_MYSQL_DSN='user:pass@tcp(127.0.0.1:3306)/db?parseTime=true&loc=UTC'
//
// SQLite serializes writers and cannot produce an InnoDB deadlock.

func openRunnerTasksMySQL(t *testing.T) *Store {
	t.Helper()
	dsn := os.Getenv("AGENTFLOW_TEST_MYSQL_DSN")
	if dsn == "" {
		t.Skip("AGENTFLOW_TEST_MYSQL_DSN is not set")
	}
	s, err := Open(dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	return s
}

// A real InnoDB deadlock between two transactions writing runner_tasks: each
// locks one task row by primary key and then the other, in opposite order.
// InnoDB rolls one back with error 1213; RetryTx must rerun that whole
// transaction, both must commit, and every row must be written exactly once
// per transaction (no double write from a partial first attempt).
func TestMySQLRunnerTasksDeadlockVictimIsRetriedWithoutDoubleWrite(t *testing.T) {
	s := openRunnerTasksMySQL(t)
	prefix := fmt.Sprintf("deadlock-%d-", time.Now().UnixNano())
	ids := []string{prefix + "a", prefix + "b"}
	t.Cleanup(func() { s.DB.Where("id IN ?", ids).Delete(&runnerTaskRow{}) })
	for _, id := range ids {
		if err := s.PutRunnerTask(domain.RunnerTask{ID: id, Provider: "codex", Status: domain.RunnerTaskRunning, LeaseOwner: "r", MaxAttempts: 9}); err != nil {
			t.Fatal(err)
		}
	}

	var firstLocked sync.WaitGroup
	firstLocked.Add(2)
	var attempts [2]atomic.Int32
	var deadlocks atomic.Int32
	write := func(worker int, first, second string) error {
		return RetryTx(fmt.Sprintf("test.runner_tasks.deadlock.%d", worker), func() error {
			n := attempts[worker].Add(1)
			err := s.DB.Transaction(func(tx *gorm.DB) error {
				if err := tx.Model(&runnerTaskRow{}).Where("id = ?", first).Update("attempt", gorm.Expr("attempt + 1")).Error; err != nil {
					return err
				}
				if n == 1 {
					// Both transactions hold their first row before either asks
					// for the second one: a guaranteed lock cycle.
					firstLocked.Done()
					firstLocked.Wait()
				}
				return tx.Model(&runnerTaskRow{}).Where("id = ?", second).Update("attempt", gorm.Expr("attempt + 1")).Error
			})
			if isMySQLDeadlock(err) {
				deadlocks.Add(1)
			}
			return err
		})
	}
	errs := make(chan error, 2)
	go func() { errs <- write(0, ids[0], ids[1]) }()
	go func() { errs <- write(1, ids[1], ids[0]) }()
	for i := 0; i < 2; i++ {
		select {
		case err := <-errs:
			if err != nil {
				t.Fatalf("deadlock victim was not recovered: %v", err)
			}
		case <-time.After(30 * time.Second):
			t.Fatal("transactions did not finish")
		}
	}
	if deadlocks.Load() < 1 {
		t.Fatal("test did not produce an InnoDB deadlock")
	}
	if total := attempts[0].Load() + attempts[1].Load(); total < 3 {
		t.Fatalf("the deadlock victim was not rerun: attempts=%d", total)
	}
	for _, id := range ids {
		var row runnerTaskRow
		if err := s.DB.Where("id = ?", id).Take(&row).Error; err != nil {
			t.Fatal(err)
		}
		if row.Attempt != 2 {
			t.Fatalf("task %s written %d times, want exactly 2 (one per committed transaction)", id, row.Attempt)
		}
	}
}

// TestMySQLRunnerTaskWritesUnderContention drives the real runner task write
// paths concurrently (claim, start, renew, events, complete, cancel and the
// lease sweeper). No write may fail with a deadlock, and no task may be
// claimed by two runners.
func TestMySQLRunnerTaskWritesUnderContention(t *testing.T) {
	s := openRunnerTasksMySQL(t)
	prefix := fmt.Sprintf("contend-%d-", time.Now().UnixNano())
	provider := prefix + "p"
	t.Cleanup(func() {
		s.DB.Where("task_id LIKE ?", prefix+"%").Delete(&runnerTaskEventRow{})
		s.DB.Where("id LIKE ?", prefix+"%").Delete(&runnerTaskRow{})
	})
	const tasks = 160
	const runners = 8
	for i := 0; i < tasks; i++ {
		if err := s.PutRunnerTask(domain.RunnerTask{ID: fmt.Sprintf("%st%03d", prefix, i), RunID: fmt.Sprintf("%srun%d", prefix, i%5), Provider: provider, MaxAttempts: 3}); err != nil {
			t.Fatal(err)
		}
	}
	var deadlockErrs, otherErrs atomic.Int32
	var firstErr atomic.Value
	record := func(op string, err error) {
		if err == nil || errors.Is(err, ErrRunnerTaskLeaseLost) {
			return
		}
		if IsTransientDBError(err) {
			deadlockErrs.Add(1)
		} else {
			otherErrs.Add(1)
		}
		firstErr.CompareAndSwap(nil, fmt.Errorf("%s: %w", op, err))
	}
	owners := sync.Map{}
	var doubleClaims atomic.Int32
	stop := make(chan struct{})
	var sweeper sync.WaitGroup
	sweeper.Add(1)
	go func() {
		defer sweeper.Done()
		for {
			select {
			case <-stop:
				return
			default:
			}
			_, err := s.ExpireRunnerTasks(time.Now().UTC().Add(time.Second))
			record("expire", err)
			time.Sleep(2 * time.Millisecond)
		}
	}()
	var wg sync.WaitGroup
	for r := 0; r < runners; r++ {
		wg.Add(1)
		go func(runnerID string) {
			defer wg.Done()
			for idle := 0; idle < 20; {
				task, ok, err := s.ClaimRunnerTask(runnerID, []string{provider}, time.Now().UTC(), 500*time.Millisecond)
				record("claim", err)
				if !ok {
					idle++
					time.Sleep(5 * time.Millisecond)
					continue
				}
				idle = 0
				key := fmt.Sprintf("%s#%d", task.ID, task.Attempt)
				if prev, loaded := owners.LoadOrStore(key, runnerID); loaded && prev != runnerID {
					doubleClaims.Add(1)
				}
				now := time.Now().UTC()
				record("start", s.StartRunnerTask(task.ID, runnerID, now))
				for i := 0; i < 3; i++ {
					_, err := s.RenewRunnerTaskLease(task.ID, runnerID, 500*time.Millisecond, time.Now().UTC())
					record("renew", err)
					_, err = s.AppendRunnerTaskEvents(task.ID, []domain.RunnerTaskEvent{{Seq: int64(task.Attempt*10 + i), Type: "stdout", Data: "x", Ts: time.Now().UTC()}})
					record("events", err)
				}
				if task.Attempt%4 == 0 {
					record("cancel", s.CancelRunnerTask(task.ID, time.Now().UTC()))
				}
				record("complete", s.CompleteRunnerTask(task.ID, runnerID, domain.RunnerTaskSuccess, nil, "ok", "", nil, nil, time.Now().UTC()))
			}
		}(fmt.Sprintf("%sr%d", prefix, r))
	}
	wg.Wait()
	close(stop)
	sweeper.Wait()
	t.Logf("deadlock errors surfaced: %d, other errors: %d", deadlockErrs.Load(), otherErrs.Load())
	if err, _ := firstErr.Load().(error); err != nil {
		t.Errorf("runner task write failed under contention: %v (deadlocks=%d other=%d)", err, deadlockErrs.Load(), otherErrs.Load())
	}
	if doubleClaims.Load() != 0 {
		t.Fatalf("%d task attempts were claimed by two runners", doubleClaims.Load())
	}
}
