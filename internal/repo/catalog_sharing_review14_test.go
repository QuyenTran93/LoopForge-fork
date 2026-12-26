package repo

import (
	"testing"

	mysqldriver "github.com/go-sql-driver/mysql"
	"gorm.io/gorm"
)

// Review 893f45a1 F11 (re-review): a schedule publish shares LOOPs through
// PutWorkflow inside its own transaction. A deadlock there rolls back the
// whole outer transaction, so the inner save must not rerun on its own (it
// would write outside the rolled-back transaction); it returns the deadlock
// once and the outer publish retries the whole transaction.
func TestDeadlockRetryOnlyOutsideTransaction(t *testing.T) {
	s := importTestStore(t)
	deadlock := &mysqldriver.MySQLError{Number: 1213, Message: "Deadlock found"}

	if inTransaction(s.DB) {
		t.Fatal("store DB reported as a transaction")
	}
	outer := 0
	err := retryDeadlockOutsideTx(s.DB, func() error {
		outer++
		inner := 0
		txErr := s.DB.Transaction(func(tx *gorm.DB) error {
			if !inTransaction(tx) {
				t.Fatal("transaction DB not detected")
			}
			return retryDeadlockOutsideTx(tx, func() error {
				inner++
				if outer < 3 {
					return deadlock
				}
				return nil
			})
		})
		if inner != 1 {
			t.Fatalf("inner write ran %d times in one outer attempt, want 1", inner)
		}
		return txErr
	})
	if err != nil {
		t.Fatalf("retry: %v", err)
	}
	if outer != 3 {
		t.Fatalf("outer attempts = %d, want 3 (two deadlocks then success)", outer)
	}
}
