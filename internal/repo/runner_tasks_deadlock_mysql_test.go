package repo

import (
	"errors"
	"fmt"
	"os"
	"strings"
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
	taskIndex := func(id string) int {
		var i int
		if _, err := fmt.Sscanf(strings.TrimPrefix(id, prefix), "t%d", &i); err != nil {
			t.Errorf("task id %q: %v", id, err)
		}
		return i
	}
	var deadlockErrs, otherErrs atomic.Int32
	var liveCancels, queuedCancels atomic.Int32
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
	// Cancel a quarter of the tasks from the control plane while the runners
	// claim them: each cancel races a claim (queued -> canceled) or a live
	// lease (desired_state = cancel) on the same row.
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 1; i < tasks; i += 4 {
			record("cancel", s.CancelRunnerTask(fmt.Sprintf("%st%03d", prefix, i), time.Now().UTC()))
			queuedCancels.Add(1)
			time.Sleep(time.Millisecond)
		}
	}()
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
				if taskIndex(task.ID)%4 == 0 {
					// Cancel a task this runner holds, between its renewals
					// and its completion.
					record("cancel", s.CancelRunnerTask(task.ID, time.Now().UTC()))
					liveCancels.Add(1)
				}
				record("complete", s.CompleteRunnerTask(task.ID, runnerID, domain.RunnerTaskSuccess, nil, "ok", "", nil, nil, time.Now().UTC()))
			}
		}(fmt.Sprintf("%sr%d", prefix, r))
	}
	wg.Wait()
	close(stop)
	sweeper.Wait()
	t.Logf("deadlock errors surfaced: %d, other errors: %d, cancels: live=%d concurrent=%d", deadlockErrs.Load(), otherErrs.Load(), liveCancels.Load(), queuedCancels.Load())
	if liveCancels.Load() == 0 || queuedCancels.Load() == 0 {
		t.Fatalf("cancel was not exercised under contention: live=%d concurrent=%d", liveCancels.Load(), queuedCancels.Load())
	}
	if err, _ := firstErr.Load().(error); err != nil {
		t.Errorf("runner task write failed under contention: %v (deadlocks=%d other=%d)", err, deadlockErrs.Load(), otherErrs.Load())
	}
	if doubleClaims.Load() != 0 {
		t.Fatalf("%d task attempts were claimed by two runners", doubleClaims.Load())
	}
}

// Many runners claim the same queued task at the same instant: the claim is a
// candidate read followed by a conditional UPDATE, so exactly one runner may
// win and the attempt may be counted once. Without the status = queued
// re-check every runner would "win" and the task would run several times.
func TestMySQLRunnerTaskConcurrentClaimHasExactlyOneWinner(t *testing.T) {
	s := openRunnerTasksMySQL(t)
	prefix := fmt.Sprintf("oneclaim-%d-", time.Now().UnixNano())
	provider := prefix + "p"
	t.Cleanup(func() { s.DB.Where("id LIKE ?", prefix+"%").Delete(&runnerTaskRow{}) })
	const rounds = 20
	const runners = 12
	for round := 0; round < rounds; round++ {
		id := fmt.Sprintf("%st%02d", prefix, round)
		if err := s.PutRunnerTask(domain.RunnerTask{ID: id, Provider: provider, MaxAttempts: 3}); err != nil {
			t.Fatal(err)
		}
		var ready, start sync.WaitGroup
		ready.Add(runners)
		start.Add(1)
		type result struct {
			runner string
			task   domain.RunnerTask
			ok     bool
			err    error
		}
		results := make(chan result, runners)
		for r := 0; r < runners; r++ {
			go func(runnerID string) {
				ready.Done()
				start.Wait()
				task, ok, err := s.ClaimRunnerTask(runnerID, []string{provider}, time.Now().UTC(), time.Minute)
				results <- result{runnerID, task, ok, err}
			}(fmt.Sprintf("%sr%d", prefix, r))
		}
		ready.Wait()
		start.Done()
		var winners []string
		for r := 0; r < runners; r++ {
			res := <-results
			if res.err != nil {
				t.Fatalf("round %d: claim by %s failed: %v", round, res.runner, res.err)
			}
			if res.ok {
				if res.task.ID != id || res.task.LeaseOwner != res.runner || res.task.Attempt != 1 {
					t.Fatalf("round %d: %s got %+v", round, res.runner, res.task)
				}
				winners = append(winners, res.runner)
			}
		}
		if len(winners) != 1 {
			t.Fatalf("round %d: task claimed by %d runners %v, want exactly one", round, len(winners), winners)
		}
		var row runnerTaskRow
		if err := s.DB.Where("id = ?", id).Take(&row).Error; err != nil {
			t.Fatal(err)
		}
		if row.Attempt != 1 || row.LeaseOwner != winners[0] || row.Status != domain.RunnerTaskLeased {
			t.Fatalf("round %d: row attempt=%d owner=%q status=%s, want attempt 1 leased by %s", round, row.Attempt, row.LeaseOwner, row.Status, winners[0])
		}
	}
}
