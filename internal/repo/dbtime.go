package repo

import (
	"errors"
	"fmt"
	"log"
	"math/rand/v2"
	"strconv"
	"time"

	mysqldriver "github.com/go-sql-driver/mysql"
	"sync/atomic"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// Bot leases, send windows, retry times and route expiry are stored as epoch
// microseconds (BIGINT, *_us columns) and are both written and compared with
// the database clock inside SQL. Go wall clocks never decide ownership, so
// replicas with skewed clocks cannot steal or keep a lease they should not.
//
// MySQL: UNIX_TIMESTAMP(NOW(6)) is independent of the session time zone (NOW
// and UNIX_TIMESTAMP use the same zone) and honours SET timestamp in tests.
// SQLite: julianday('now') in microseconds; precision is about one
// millisecond, far below any lease or window used here.
const (
	mysqlNowUS  = "CAST(UNIX_TIMESTAMP(NOW(6)) * 1000000 AS SIGNED)"
	sqliteNowUS = "CAST(ROUND((julianday('now') - 2440587.5) * 86400000000.0) AS INTEGER)"
)

// dbClockOverrideUS pins the database clock for tests; 0 means the real
// clock. Only tests in this package set it.
var dbClockOverrideUS atomic.Int64

// dbNowUSSQL returns the SQL expression for "now" in epoch microseconds.
func (d *deps) dbNowUSSQL() string {
	if v := dbClockOverrideUS.Load(); v != 0 {
		return strconv.FormatInt(v, 10)
	}
	if d.isMySQL() {
		return mysqlNowUS
	}
	return sqliteNowUS
}

// nowUSExpr is dbNowUSSQL as a gorm expression, optionally offset.
func (d *deps) nowUSExpr(offsetUS int64) clause.Expr {
	if offsetUS == 0 {
		return gorm.Expr(d.dbNowUSSQL())
	}
	return gorm.Expr("("+d.dbNowUSSQL()+" + ?)", offsetUS)
}

// dbNowUS reads the database clock.
func (d *deps) dbNowUS(tx *gorm.DB) (int64, error) {
	var now int64
	err := tx.Raw("SELECT " + d.dbNowUSSQL()).Scan(&now).Error
	return now, err
}

// retryBotDeadlock reruns a transaction that MySQL rolled back as a deadlock
// victim (error 1213), for example two creates locking the same missing index
// gap. Only that explicit error is retried: the whole transaction was undone.
func retryBotDeadlock(transaction func() error) error {
	return RetryDeadlock(transaction)
}

// retryDeadlockOutsideTx is RetryDeadlock for a write that may run inside a
// caller's transaction (a shared schedule publish shares LOOPs through
// PutWorkflow, an import shares roles). A deadlock rolls back that whole outer
// transaction, so rerunning only the inner part on the same connection would
// write outside it; the error is returned once instead, and the outermost
// retry reruns the whole transaction.
func retryDeadlockOutsideTx(db *gorm.DB, transaction func() error) error {
	if inTransaction(db) {
		return transaction()
	}
	return RetryDeadlock(transaction)
}

// inTransaction reports whether db runs inside a transaction.
func inTransaction(db *gorm.DB) bool {
	if db == nil || db.Statement == nil {
		return false
	}
	_, ok := db.Statement.ConnPool.(gorm.TxCommitter)
	return ok
}

// RetryDeadlock reruns a write that MySQL rolled back as a deadlock victim
// (error 1213); see RetryTx. Other errors return immediately.
func RetryDeadlock(transaction func() error) error {
	return RetryTx("", transaction)
}

// ErrTransientDB marks a write that kept losing MySQL deadlocks until the
// retry budget ran out. The whole transaction was rolled back every time, so
// the caller may safely try again later (HTTP maps it to 503).
var ErrTransientDB = errors.New("transient database error: deadlock retries exhausted")

// retryTxAttempts and retryTxBaseDelay bound RetryTx: six attempts with full
// jitter backoff below 5, 10, 20, 40, 80 ms (about 155 ms in the worst case).
const (
	retryTxAttempts  = 6
	retryTxBaseDelay = 5 * time.Millisecond
)

// retryTxSleep is replaced in tests to keep them fast and deterministic.
var retryTxSleep = time.Sleep

// isMySQLDeadlock reports whether err is MySQL error 1213. Only a deadlock
// victim is retried: InnoDB rolled the whole transaction back, so running it
// again cannot double-apply anything. Lock wait timeouts (1205) only roll
// back the statement and are not retried.
func isMySQLDeadlock(err error) bool {
	var sqlErr *mysqldriver.MySQLError
	return errors.As(err, &sqlErr) && sqlErr.Number == 1213
}

// IsTransientDBError reports whether err is a deadlock (or exhausted deadlock
// retries) that the caller may retry later without side effects.
func IsTransientDBError(err error) bool {
	return errors.Is(err, ErrTransientDB) || isMySQLDeadlock(err)
}

// RetryTx reruns the whole transaction when MySQL picks it as a deadlock
// victim (error 1213), up to retryTxAttempts times with randomized
// exponential backoff. transaction must open and commit its own transaction
// (never run it inside a caller's transaction, see retryDeadlockOutsideTx)
// and must not hold in-memory locks across the call: the backoff sleeps here.
// Every retry is logged with the transaction name, attempt and outcome so
// remaining deadlock hot spots stay visible. When the budget is exhausted the
// error wraps both ErrTransientDB and the driver error.
func RetryTx(name string, transaction func() error) error {
	if name == "" {
		name = "unnamed"
	}
	var err error
	for attempt := 1; attempt <= retryTxAttempts; attempt++ {
		err = transaction()
		if !isMySQLDeadlock(err) {
			if attempt > 1 {
				if err == nil {
					log.Printf("db tx retry: tx=%s attempt=%d/%d result=committed", name, attempt, retryTxAttempts)
				} else {
					log.Printf("db tx retry: tx=%s attempt=%d/%d result=failed err=%v", name, attempt, retryTxAttempts, err)
				}
			}
			return err
		}
		if attempt == retryTxAttempts {
			break
		}
		ceiling := retryTxBaseDelay << (attempt - 1)
		delay := ceiling/2 + time.Duration(rand.Int64N(int64(ceiling/2)+1))
		log.Printf("db tx retry: tx=%s attempt=%d/%d result=deadlock retry_in=%s", name, attempt, retryTxAttempts, delay)
		retryTxSleep(delay)
	}
	log.Printf("db tx retry: tx=%s attempt=%d/%d result=exhausted err=%v", name, retryTxAttempts, retryTxAttempts, err)
	return fmt.Errorf("%s: %w: %w", name, ErrTransientDB, err)
}
