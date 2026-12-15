// Package jobrunner supervises queues and drains in-flight work on shutdown.
package jobrunner

import (
	"context"
	"log/slog"
	"math"
	"sync"
	"time"

	"github.com/AsterLabsHQ/aster-server/pkg/telemetry"
	"github.com/AsterLabsHQ/aster-server/pkg/telemetry/pglog"
)

const settlementTimeout = 4 * time.Second

// SettlementContext allows a short outcome write after the business transaction
// and any canceled transport attempt have returned.
func SettlementContext(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), settlementTimeout)
}

// RetryDelay doubles the base delay after each failure up to the limit.
func RetryDelay(base, limit time.Duration, priorFailures int) time.Duration {
	delay := base
	for i := 0; i < priorFailures && delay < limit; i++ {
		if delay > limit/2 {
			return limit
		}
		delay *= 2
	}
	return delay
}

// Queue owns an independent poll loop and backoff budget.
type Queue struct {
	Name           string
	Parallelism    int
	PollInterval   time.Duration
	AttemptTimeout time.Duration // optional per-queue ceiling, independent of shutdown
	Run            func(context.Context) (bool, error)
}

// Periodic runs bounded maintenance at its own cadence.
func Periodic(name string, interval time.Duration, run func(context.Context) (int64, error)) Queue {
	return Queue{Name: name, PollInterval: interval, Run: func(ctx context.Context) (bool, error) {
		_, err := run(ctx)
		return false, err
	}}
}

type RunnerConfig struct {
	AttemptTimeout  time.Duration
	PollInterval    time.Duration
	ShutdownTimeout time.Duration
}

func (c RunnerConfig) attemptTimeout(queue Queue) time.Duration {
	if queue.AttemptTimeout > 0 {
		return queue.AttemptTimeout
	}
	if c.AttemptTimeout > 0 {
		return c.AttemptTimeout
	}
	return 20 * time.Second
}

// ShutdownTimeout reserves one settlement window after the longest enabled
// attempt and honors a larger configured shutdown budget.
func ShutdownTimeout(config RunnerConfig, queues ...Queue) time.Duration {
	var longest time.Duration
	for _, queue := range queues {
		longest = max(longest, config.attemptTimeout(queue))
	}
	if len(queues) == 0 {
		longest = config.attemptTimeout(Queue{})
	}
	return max(config.ShutdownTimeout, min(longest, math.MaxInt64-settlementTimeout)+settlementTimeout)
}

type Group struct {
	stopAdmission context.CancelFunc
	stopAttempts  context.CancelFunc
	complete      <-chan struct{}
	done          <-chan struct{}
}

// Start allows in-flight attempts to finish when intake is paused, reserving a
// bounded interval for rollback and outcome writes if cancellation is needed.
func Start(parent context.Context, config RunnerConfig, queues ...Queue) *Group {
	if config.PollInterval <= 0 {
		config.PollInterval = time.Second
	}
	if config.ShutdownTimeout <= 0 {
		config.ShutdownTimeout = ShutdownTimeout(config, queues...)
	}
	admission, stopAdmission := context.WithCancel(parent)
	attempts, stopAttempts := context.WithCancel(context.WithoutCancel(parent))
	var workers sync.WaitGroup
	for _, queue := range queues {
		for range max(1, queue.Parallelism) {
			workers.Go(func() { runQueue(admission, attempts, config, queue) })
		}
	}
	complete := make(chan struct{})
	go func() { workers.Wait(); close(complete) }()

	done := make(chan struct{})
	go func() {
		defer close(done)
		defer stopAttempts()
		defer stopAdmission()
		select {
		case <-complete:
			return
		case <-admission.Done():
		}
		settleBudget := min(config.ShutdownTimeout, settlementTimeout)
		grace := time.NewTimer(config.ShutdownTimeout - settleBudget)
		defer grace.Stop()
		select {
		case <-complete:
			return
		case <-grace.C:
			stopAttempts()
		}
		settle := time.NewTimer(settleBudget)
		defer settle.Stop()
		select {
		case <-complete:
		case <-settle.C:
		}
	}()
	return &Group{stopAdmission: stopAdmission, stopAttempts: stopAttempts, complete: complete, done: done}
}

// PauseAdmission prevents new claims and starts the shutdown timer without
// waiting for in-flight attempts. Repeated calls do not reset the timer.
func (g *Group) PauseAdmission() { g.stopAdmission() }

// Stop pauses admission and waits at most until ctx expires. A false result
// means workers may still be using resources owned by the caller.
func (g *Group) Stop(ctx context.Context) bool {
	g.PauseAdmission()
	select {
	case <-g.done:
	case <-ctx.Done():
		g.stopAttempts()
	}
	return g.drained()
}

// Wait waits for completion or expiry of the group's shutdown budget.
func (g *Group) Wait() bool {
	<-g.done
	return g.drained()
}

func (g *Group) drained() bool {
	select {
	case <-g.complete:
		return true
	default:
		return false
	}
}

type admissionKey struct{}

// AdmissionContext bounds claim I/O by both the attempt and the shutdown signal.
// Once a claim commits, the worker resumes with its independently drained context.
func AdmissionContext(ctx context.Context) (context.Context, context.CancelFunc) {
	claim, cancel := context.WithCancel(ctx)
	admission, _ := ctx.Value(admissionKey{}).(context.Context)
	if admission == nil {
		return claim, cancel
	}
	if admission.Err() != nil {
		cancel()
		return claim, cancel
	}
	stop := context.AfterFunc(admission, cancel)
	return claim, func() { stop(); cancel() }
}

func runQueue(admission, attempts context.Context, config RunnerConfig, queue Queue) {
	attempts = context.WithValue(attempts, admissionKey{}, admission)
	attemptTimeout := config.attemptTimeout(queue)
	pollInterval := queue.PollInterval
	if pollInterval <= 0 {
		pollInterval = config.PollInterval
	}
	var failures int
	for admission.Err() == nil {
		progress, err := runAttempt(attempts, attemptTimeout, queue)
		if err == nil {
			failures = 0
			if progress {
				continue
			}
		} else {
			failures++
		}
		delay := pollInterval
		if failures > 0 {
			delay = RetryDelay(delay, max(delay, 30*time.Second), failures-1)
		}
		timer := time.NewTimer(delay)
		select {
		case <-admission.Done():
		case <-timer.C:
		}
		timer.Stop()
	}
}

func runAttempt(ctx context.Context, timeout time.Duration, queue Queue) (bool, error) {
	attempt, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	attempt, span := telemetry.StartWorkerSpan(attempt, queue.Name)
	started := time.Now()
	progress, err := queue.Run(attempt)
	outcome := telemetry.NormalizeWorkerOutcome(progress, err)
	telemetry.FinishWorkerSpan(span, outcome, err)
	telemetry.RecordWorkerRun(attempt, queue.Name, time.Since(started), outcome)
	if err != nil {
		telemetry.RecordWorkerRetry(attempt, queue.Name, outcome)
		attrs := append(telemetry.TraceLogAttrs(attempt), slog.String("queue", queue.Name))
		attrs = append(attrs, telemetry.ErrorLogAttrs(err, pglog.Details)...)
		slog.LogAttrs(attempt, slog.LevelWarn, "background worker attempt failed", attrs...)
	}
	return progress, err
}
