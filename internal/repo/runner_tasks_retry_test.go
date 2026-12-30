package repo

import (
	"bytes"
	"errors"
	"log"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"agentflow/internal/domain"
	mysqldriver "github.com/go-sql-driver/mysql"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

var errDeadlock1213 = &mysqldriver.MySQLError{Number: 1213, Message: "Deadlock found when trying to get lock; try restarting transaction"}

func noRetrySleep(t *testing.T) {
	t.Helper()
	prev := retryTxSleep
	retryTxSleep = func(time.Duration) {}
	t.Cleanup(func() { retryTxSleep = prev })
}

func captureLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	prevOut, prevFlags := log.Writer(), log.Flags()
	log.SetOutput(&buf)
	log.SetFlags(0)
	t.Cleanup(func() { log.SetOutput(prevOut); log.SetFlags(prevFlags) })
	return &buf
}

// injectRunnerTaskDeadlocks makes the next `times` runner_tasks statements of
// the given kind ("update" or "locking-query") fail with MySQL error 1213
// before they reach the database, as InnoDB does for a deadlock victim.
func injectRunnerTaskDeadlocks(t *testing.T, s *Store, kind string, times int32) *atomic.Int32 {
	t.Helper()
	var left atomic.Int32
	left.Store(times)
	inject := func(db *gorm.DB) {
		if db.Statement.Table != "runner_tasks" {
			return
		}
		// sqlite has no FOR UPDATE clause; the lease check is the query
		// with lease_owner in its WHERE.
		if kind == "locking-query" && !whereMentions(db, "lease_owner") {
			return
		}
		if left.Add(-1) >= 0 {
			_ = db.AddError(errDeadlock1213)
		}
	}
	name := "test:inject_runner_task_deadlock_" + kind
	var err error
	if kind == "update" {
		err = s.DB.Callback().Update().Before("gorm:update").Register(name, inject)
		t.Cleanup(func() { _ = s.DB.Callback().Update().Remove(name) })
	} else {
		err = s.DB.Callback().Query().Before("gorm:query").Register(name, inject)
		t.Cleanup(func() { _ = s.DB.Callback().Query().Remove(name) })
	}
	if err != nil {
		t.Fatal(err)
	}
	return &left
}

func whereMentions(db *gorm.DB, column string) bool {
	c, ok := db.Statement.Clauses["WHERE"]
	if !ok {
		return false
	}
	where, ok := c.Expression.(clause.Where)
	if !ok {
		return false
	}
	for _, e := range where.Exprs {
		if x, ok := e.(clause.Expr); ok && strings.Contains(x.SQL, column) {
			return true
		}
	}
	return false
}

func TestRetryTxRetriesOnlyDeadlocksAndReportsExhaustionAsTransient(t *testing.T) {
	noRetrySleep(t)
	logs := captureLog(t)

	calls := 0
	if err := RetryTx("runner_tasks.test", func() error {
		calls++
		if calls < 3 {
			return errDeadlock1213
		}
		return nil
	}); err != nil || calls != 3 {
		t.Fatalf("deadlock victim must be rerun until it commits: err=%v calls=%d", err, calls)
	}
	for _, want := range []string{"tx=runner_tasks.test attempt=1/6 result=deadlock", "tx=runner_tasks.test attempt=2/6 result=deadlock", "tx=runner_tasks.test attempt=3/6 result=committed"} {
		if !strings.Contains(logs.String(), want) {
			t.Fatalf("retry log misses %q:\n%s", want, logs.String())
		}
	}

	calls = 0
	err := RetryTx("runner_tasks.test", func() error { calls++; return errDeadlock1213 })
	if calls != retryTxAttempts || !errors.Is(err, ErrTransientDB) || !errors.Is(err, errDeadlock1213) || !IsTransientDBError(err) {
		t.Fatalf("exhausted retries must surface a transient error: calls=%d err=%v", calls, err)
	}
	if !strings.Contains(err.Error(), "runner_tasks.test") || !strings.Contains(logs.String(), "result=exhausted") {
		t.Fatalf("exhausted error/log must name the transaction: %v\n%s", err, logs.String())
	}

	for _, failure := range []error{
		&mysqldriver.MySQLError{Number: 1205, Message: "Lock wait timeout exceeded"},
		&mysqldriver.MySQLError{Number: 1062, Message: "Duplicate entry"},
		errors.New("connection reset"),
	} {
		calls = 0
		err := RetryTx("runner_tasks.test", func() error { calls++; return failure })
		if calls != 1 || !errors.Is(err, failure) || IsTransientDBError(err) {
			t.Fatalf("%v must not be retried or reported as transient: calls=%d err=%v", failure, calls, err)
		}
	}
}

func claimTestTask(t *testing.T, s *Store, id string) domain.RunnerTask {
	t.Helper()
	if err := s.PutRunnerTask(domain.RunnerTask{ID: id, Provider: "codex", MaxAttempts: 3}); err != nil {
		t.Fatal(err)
	}
	task, ok, err := s.ClaimRunnerTask("runner-a", []string{"codex"}, time.Now().UTC(), time.Minute)
	if err != nil || !ok || task.ID != id || task.Attempt != 1 {
		t.Fatalf("claim: ok=%v task=%+v err=%v", ok, task, err)
	}
	return task
}

// AC: start hits 1213 on the first attempt → the task still starts, does not
// fail, and attempt is unchanged.
func TestStartRunnerTaskSurvivesDeadlockWithoutNewAttempt(t *testing.T) {
	noRetrySleep(t)
	s, err := OpenTest()
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	claimTestTask(t, s, "start-deadlock")
	left := injectRunnerTaskDeadlocks(t, s, "update", 1)
	if err := s.StartRunnerTask("start-deadlock", "runner-a", time.Now().UTC()); err != nil {
		t.Fatalf("start must be retried after a deadlock: %v", err)
	}
	if left.Load() >= 0 {
		t.Fatal("deadlock was not injected")
	}
	task, _ := s.RunnerTask("start-deadlock")
	if task.Status != domain.RunnerTaskRunning || task.Attempt != 1 || task.StartedAt == nil || task.LeaseOwner != "runner-a" {
		t.Fatalf("task after retried start: status=%s attempt=%d started=%v owner=%s", task.Status, task.Attempt, task.StartedAt, task.LeaseOwner)
	}
	// A repeated start (runner retry after a lost response) is a no-op.
	started := *task.StartedAt
	if err := s.StartRunnerTask("start-deadlock", "runner-a", time.Now().UTC().Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	again, _ := s.RunnerTask("start-deadlock")
	if again.Status != domain.RunnerTaskRunning || again.Attempt != 1 || !again.StartedAt.Equal(started) {
		t.Fatalf("repeated start changed the task: %+v", again)
	}
}

// AC: lease renewal hits 1213 several times in a row while the lease is
// valid → the lease is renewed, never reported as lost.
func TestRenewRunnerTaskLeaseSurvivesRepeatedDeadlocks(t *testing.T) {
	noRetrySleep(t)
	s, err := OpenTest()
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	claimTestTask(t, s, "renew-deadlock")
	if err := s.StartRunnerTask("renew-deadlock", "runner-a", time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	injectRunnerTaskDeadlocks(t, s, "update", 4)
	now := time.Now().UTC()
	desired, err := s.RenewRunnerTaskLease("renew-deadlock", "runner-a", 10*time.Minute, now)
	if err != nil || desired != "" {
		t.Fatalf("renew after 4 deadlocks: desired=%q err=%v", desired, err)
	}
	task, _ := s.RunnerTask("renew-deadlock")
	if task.LeaseUntil == nil || task.LeaseUntil.Before(now.Add(9*time.Minute)) || task.Status != domain.RunnerTaskRunning {
		t.Fatalf("lease was not extended: %+v", task)
	}
}

// A deadlock in the lease check itself (SELECT ... FOR UPDATE) used to be
// swallowed and reported as a lost lease (HTTP 409), which made the runner
// cancel live work. It must now surface as transient once retries run out.
func TestRunnerTaskLeaseCheckDeadlockIsNotALostLease(t *testing.T) {
	noRetrySleep(t)
	s, err := OpenTest()
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	claimTestTask(t, s, "lease-check")
	injectRunnerTaskDeadlocks(t, s, "locking-query", retryTxAttempts)
	err = s.StartRunnerTask("lease-check", "runner-a", time.Now().UTC())
	if errors.Is(err, ErrRunnerTaskLeaseLost) || !IsTransientDBError(err) {
		t.Fatalf("exhausted deadlock retries must be transient, not a lost lease: %v", err)
	}
	injectRunnerTaskDeadlocks(t, s, "locking-query", 2)
	if err := s.CompleteRunnerTask("lease-check", "runner-a", domain.RunnerTaskFailed, nil, "", "x", nil, nil, time.Now().UTC()); err != nil {
		t.Fatalf("complete must be retried after lease-check deadlocks: %v", err)
	}
	done, _ := s.RunnerTask("lease-check")
	if done.Status != domain.RunnerTaskFailed || done.Attempt != 1 {
		t.Fatalf("complete after retries: %+v", done)
	}
}

func TestRunnerTaskFailedStartLeavesLease(t *testing.T) {
	noRetrySleep(t)
	s, err := OpenTest()
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	claimTestTask(t, s, "lease-check")
	injectRunnerTaskDeadlocks(t, s, "update", retryTxAttempts)
	if err := s.StartRunnerTask("lease-check", "runner-a", time.Now().UTC()); !IsTransientDBError(err) {
		t.Fatalf("start: %v", err)
	}
	task, _ := s.RunnerTask("lease-check")
	if task.Status != domain.RunnerTaskLeased || task.Attempt != 1 {
		t.Fatalf("failed start must leave the lease untouched: %+v", task)
	}
}

// AC: a confirmed loss of ownership still stops the runner, and two runners
// can never both hold one task.
func TestRunnerTaskLeaseLossIsFinalAndClaimHasOneWinner(t *testing.T) {
	noRetrySleep(t)
	s, err := OpenTest()
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	claimTestTask(t, s, "owned")
	if _, ok, err := s.ClaimRunnerTask("runner-b", []string{"codex"}, time.Now().UTC(), time.Minute); ok || err != nil {
		t.Fatalf("a leased task must not be claimed twice: ok=%v err=%v", ok, err)
	}
	if err := s.StartRunnerTask("owned", "runner-b", time.Now().UTC()); !errors.Is(err, ErrRunnerTaskLeaseLost) {
		t.Fatalf("foreign start: %v", err)
	}
	if _, err := s.RenewRunnerTaskLease("owned", "runner-b", time.Minute, time.Now().UTC()); !errors.Is(err, ErrRunnerTaskLeaseLost) {
		t.Fatalf("foreign renew: %v", err)
	}
	if err := s.CompleteRunnerTask("owned", "runner-b", domain.RunnerTaskSuccess, nil, "", "", nil, nil, time.Now().UTC()); !errors.Is(err, ErrRunnerTaskLeaseLost) {
		t.Fatalf("foreign complete: %v", err)
	}
	// Lease expiry hands the task to another runner; the old owner's renew is
	// then a confirmed loss, not a transient error.
	if _, err := s.ExpireRunnerTasks(time.Now().UTC().Add(2 * time.Minute)); err != nil {
		t.Fatal(err)
	}
	task, ok, err := s.ClaimRunnerTask("runner-b", []string{"codex"}, time.Now().UTC(), time.Minute)
	if err != nil || !ok || task.ID != "owned" || task.Attempt != 2 {
		t.Fatalf("re-claim after expiry: ok=%v task=%+v err=%v", ok, task, err)
	}
	if _, err := s.RenewRunnerTaskLease("owned", "runner-a", time.Minute, time.Now().UTC()); !errors.Is(err, ErrRunnerTaskLeaseLost) {
		t.Fatalf("stale owner renew must be a lost lease: %v", err)
	}
	if _, err := s.RenewRunnerTaskLease("missing", "runner-a", time.Minute, time.Now().UTC()); !errors.Is(err, ErrRunnerTaskLeaseLost) {
		t.Fatalf("renew of a missing task: %v", err)
	}
}

// A runner reads its claim candidates without locks, so another runner can win
// a candidate before the conditional UPDATE runs. The loser must get nothing:
// it must not overwrite the winner's lease or count a second attempt. This
// fails if the claim UPDATE ever stops re-checking status = queued.
func TestClaimRunnerTaskLosesAStaleCandidateToTheWinner(t *testing.T) {
	noRetrySleep(t)
	s, err := OpenTest()
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.PutRunnerTask(domain.RunnerTask{ID: "contested", Provider: "codex", MaxAttempts: 3}); err != nil {
		t.Fatal(err)
	}
	// Runner B claims the task after runner A picked it as a candidate and
	// right before A's claim UPDATE reaches the row.
	var raced atomic.Bool
	const name = "test:claim_race_winner"
	if err := s.DB.Callback().Update().Before("gorm:update").Register(name, func(db *gorm.DB) {
		if db.Statement.Table != "runner_tasks" || !raced.CompareAndSwap(false, true) {
			return
		}
		if _, err := db.Statement.ConnPool.ExecContext(db.Statement.Context,
			"UPDATE runner_tasks SET status = ?, lease_owner = ?, attempt = attempt + 1 WHERE id = ? AND status = ?",
			domain.RunnerTaskLeased, "runner-b", "contested", domain.RunnerTaskQueued); err != nil {
			_ = db.AddError(err)
		}
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.DB.Callback().Update().Remove(name) })

	task, ok, err := s.ClaimRunnerTask("runner-a", []string{"codex"}, time.Now().UTC(), time.Minute)
	if err != nil || ok {
		t.Fatalf("runner-a must lose the task runner-b already claimed: ok=%v task=%+v err=%v", ok, task, err)
	}
	if !raced.Load() {
		t.Fatal("the competing claim never ran")
	}
	got, exists := s.RunnerTask("contested")
	if !exists || got.LeaseOwner != "runner-b" || got.Attempt != 1 || got.Status != domain.RunnerTaskLeased {
		t.Fatalf("task claimed twice: owner=%q attempt=%d status=%s, want runner-b, attempt 1, leased", got.LeaseOwner, got.Attempt, got.Status)
	}
	// The winner still owns it and the loser cannot act on it.
	if err := s.StartRunnerTask("contested", "runner-a", time.Now().UTC()); !errors.Is(err, ErrRunnerTaskLeaseLost) {
		t.Fatalf("loser start: %v", err)
	}
}
