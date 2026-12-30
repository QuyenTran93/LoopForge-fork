package runner

import (
	"context"
	"errors"
	"log"
	"strings"
	"time"

	"agentflow/internal/domain"
)

type taskLeaseContextKey struct{}

func taskLeaseManaged(ctx context.Context) bool {
	managed, _ := ctx.Value(taskLeaseContextKey{}).(bool)
	return managed
}

// leaseRetryBase is the first quick retry after a transient renewal error;
// later retries double, capped at the normal renewal interval.
var leaseRetryBase = time.Second

func leaseRetryDelay(failures int, interval time.Duration) time.Duration {
	delay := leaseRetryBase
	for i := 1; i < failures && delay < interval; i++ {
		delay *= 2
	}
	if delay > interval {
		delay = interval
	}
	return delay
}

// keepTaskLease covers the whole claimed task, including preparation before
// StartTask and artifact collection after the process exits. Its independent
// goroutine is not delayed by output uploads or sandbox setup.
func (d *Daemon) keepTaskLease(parent context.Context, task domain.RunnerTask, interval time.Duration) (context.Context, func()) {
	ctx, cancel := context.WithCancel(context.WithValue(parent, taskLeaseContextKey{}, true))
	done := make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		until := task.LeaseUntil
		failures := 0
		for {
			deadline := time.Now().Add(20 * time.Second)
			if until != nil && until.Before(deadline) {
				deadline = *until
			}
			renewCtx, stop := context.WithDeadline(ctx, deadline)
			response, err := d.client.RenewLease(renewCtx, task.ID)
			stop()
			var retry <-chan time.Time
			var retryTimer *time.Timer
			if err == nil && response != nil {
				if failures > 0 {
					log.Printf("task %s renew lease: recovered after %d transient failure(s)", task.ID, failures)
				}
				failures = 0
				if strings.EqualFold(response.DesiredState, domain.RunnerTaskDesiredCancel) {
					cancel()
					return
				}
				if !response.LeaseUntil.IsZero() {
					next := response.LeaseUntil
					until = &next
				}
			} else if err != nil && ctx.Err() == nil {
				// Only a confirmed loss (401, 409 "task lease lost") or an
				// expired lease stops the task. A transient server error, such
				// as a database deadlock answered with 503, is retried sooner
				// than the next tick while the acknowledged lease still holds.
				if errors.Is(err, ErrUnauthorized) || errors.Is(err, ErrTaskLeaseLost) || (until != nil && !time.Now().Before(*until)) {
					log.Printf("task %s renew lease: stopping task: %v", task.ID, err)
					cancel()
					return
				}
				failures++
				if isTransientServerError(err) {
					delay := jitterDelay(leaseRetryDelay(failures, interval))
					log.Printf("task %s renew lease: attempt %d result=transient retry_in=%s: %v", task.ID, failures, delay, err)
					retryTimer = time.NewTimer(delay)
					retry = retryTimer.C
				} else {
					log.Printf("task %s renew lease: %v", task.ID, err)
				}
			}
			var expiry <-chan time.Time
			var timer *time.Timer
			if until != nil {
				timer = time.NewTimer(time.Until(*until))
				expiry = timer.C
			}
			stopTimers := func() {
				if timer != nil {
					timer.Stop()
				}
				if retryTimer != nil {
					retryTimer.Stop()
				}
			}
			select {
			case <-ctx.Done():
				stopTimers()
				return
			case <-expiry:
				stopTimers()
				log.Printf("task %s renew lease: acknowledged lease expired; stopping task", task.ID)
				cancel()
				return
			case <-retry:
				stopTimers()
			case <-ticker.C:
				stopTimers()
			}
		}
	}()
	return ctx, func() {
		cancel()
		<-done
	}
}
