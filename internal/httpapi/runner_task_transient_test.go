package httpapi

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"agentflow/internal/repo"
	"github.com/gin-gonic/gin"
	mysqldriver "github.com/go-sql-driver/mysql"
)

// The runner decides whether to stop a task from the HTTP status: 409 "task
// lease lost" is final, 503 means "retry". A database deadlock must never be
// reported as a lost lease (that cancelled live work) nor as a plain 500.
func TestRunnerTaskWriteErrorSeparatesLostLeaseFromTransientDeadlock(t *testing.T) {
	gin.SetMode(gin.TestMode)
	deadlock := &mysqldriver.MySQLError{Number: 1213, Message: "Deadlock found when trying to get lock; try restarting transaction"}
	cases := []struct {
		name      string
		err       error
		status    int
		transient bool
	}{
		{"lost lease", repo.ErrRunnerTaskLeaseLost, http.StatusConflict, false},
		{"wrapped lost lease", fmt.Errorf("start: %w", repo.ErrRunnerTaskLeaseLost), http.StatusConflict, false},
		{"raw deadlock", deadlock, http.StatusServiceUnavailable, true},
		{"exhausted retries", fmt.Errorf("runner_tasks.start: %w: %w", repo.ErrTransientDB, deadlock), http.StatusServiceUnavailable, true},
		{"lock wait timeout", &mysqldriver.MySQLError{Number: 1205, Message: "Lock wait timeout exceeded"}, http.StatusInternalServerError, false},
		{"other", errors.New("boom"), http.StatusInternalServerError, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			c.Request = httptest.NewRequest(http.MethodPost, "/runners/tasks/rt-1/start", nil)
			runnerTaskWriteError(c, tc.err)
			if rec.Code != tc.status {
				t.Fatalf("status = %d, want %d (%s)", rec.Code, tc.status, rec.Body.String())
			}
			var body struct {
				Error     string `json:"error"`
				Transient bool   `json:"transient"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
				t.Fatal(err)
			}
			if body.Transient != tc.transient || (tc.transient && rec.Header().Get("Retry-After") == "") {
				t.Fatalf("transient=%v retry-after=%q body=%s", body.Transient, rec.Header().Get("Retry-After"), rec.Body.String())
			}
			if tc.status == http.StatusConflict && body.Error != "task lease lost" {
				t.Fatalf("runner recognises a lost lease only by this message: %q", body.Error)
			}
		})
	}
}

// The claim handler maps errors from both the first claim and the re-check
// after registering a waiter through runnerTaskClaimError.
func TestRunnerTaskClaimErrorReportsDeadlockAsTransient(t *testing.T) {
	gin.SetMode(gin.TestMode)
	deadlock := &mysqldriver.MySQLError{Number: 1213, Message: "Deadlock found when trying to get lock; try restarting transaction"}
	for _, tc := range []struct {
		err    error
		status int
	}{
		{deadlock, http.StatusServiceUnavailable},
		{fmt.Errorf("runner_tasks.claim: %w: %w", repo.ErrTransientDB, deadlock), http.StatusServiceUnavailable},
		{errors.New("boom"), http.StatusInternalServerError},
	} {
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/runners/tasks/claim", nil)
		runnerTaskClaimError(c, tc.err)
		if rec.Code != tc.status {
			t.Fatalf("%v: status = %d, want %d", tc.err, rec.Code, tc.status)
		}
	}
}
