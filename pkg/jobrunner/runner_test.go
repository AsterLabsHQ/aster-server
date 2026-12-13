package jobrunner

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"
)

func TestRunnerIsolatesQueuesAndDrainsWithoutCancelingInFlight(t *testing.T) {
	parent, stop := context.WithCancel(t.Context())
	defer stop()
	started, release, fast := make(chan struct{}), make(chan struct{}), make(chan struct{})
	finished := make(chan error, 1)
	var calls atomic.Int32
	group := Start(parent, RunnerConfig{AttemptTimeout: time.Second, ShutdownTimeout: 5 * time.Second},
		Queue{Name: "blocked", Run: func(ctx context.Context) (bool, error) {
			calls.Add(1)
			close(started)
			select {
			case <-release:
			case <-ctx.Done():
			}
			finished <- ctx.Err()
			return true, nil
		}},
		Queue{Name: "fast", Run: func(context.Context) (bool, error) {
			close(fast)
			return false, errors.New("retry independently")
		}},
	)
	defer group.Stop()
	for _, signal := range []chan struct{}{started, fast} {
		select {
		case <-signal:
		case <-time.After(time.Second):
			t.Fatal("a queue did not start")
		}
	}
	stop()
	close(release)
	group.Wait()
	if err := <-finished; err != nil || calls.Load() != 1 {
		t.Fatalf("want one gracefully drained attempt: calls=%d, err=%v", calls.Load(), err)
	}
}

func TestRunnerCancelsInFlightWithinShutdownBudget(t *testing.T) {
	started, settled := make(chan struct{}), make(chan struct{})
	group := Start(t.Context(), RunnerConfig{AttemptTimeout: time.Hour, ShutdownTimeout: time.Second},
		Queue{Name: "stopped", Run: func(ctx context.Context) (bool, error) {
			close(started)
			<-ctx.Done()
			outcome, cancel := SettlementContext(ctx)
			defer cancel()
			if outcome.Err() == nil {
				close(settled)
			}
			return false, ctx.Err()
		}})
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("attempt never started")
	}
	group.Stop()
	select {
	case <-settled:
	default:
		t.Fatal("shutdown did not reserve room to settle")
	}
}

func TestRetryDelayCapsBeforeOverflow(t *testing.T) {
	for _, tc := range []struct {
		base, limit time.Duration
		failures    int
		want        time.Duration
	}{
		{time.Second, 5 * time.Second, 0, time.Second},
		{time.Second, 5 * time.Second, 2, 4 * time.Second},
		{time.Second, 5 * time.Second, 3, 5 * time.Second},
		{1 << 62, 1<<63 - 1, 5, 1<<63 - 1},
	} {
		if got := RetryDelay(tc.base, tc.limit, tc.failures); got != tc.want {
			t.Fatalf("RetryDelay(%s, %s, %d) = %s, want %s", tc.base, tc.limit, tc.failures, got, tc.want)
		}
	}
}
