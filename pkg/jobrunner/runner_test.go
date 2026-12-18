package jobrunner

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/AsterLabsHQ/aster-server/test/testworld/logtest"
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
	defer group.Stop(t.Context())
	for _, signal := range []chan struct{}{started, fast} {
		select {
		case <-signal:
		case <-time.After(time.Second):
			t.Fatal("a queue did not start")
		}
	}
	stop()
	close(release)
	if !group.Wait() {
		t.Fatal("workers failed to drain after parent cancellation")
	}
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
	if !group.Stop(t.Context()) {
		t.Fatal("canceled attempt did not finish settlement")
	}
	select {
	case <-settled:
	default:
		t.Fatal("shutdown did not reserve room to settle")
	}
}

func TestRunnerReportsInFlightAfterTimeout(t *testing.T) {
	for _, tc := range []struct {
		name         string
		budget       time.Duration
		cancelCaller bool
	}{
		{"runner budget", 20 * time.Millisecond, false},
		{"caller cancellation", time.Hour, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			started, release := make(chan struct{}), make(chan struct{})
			group := Start(t.Context(), RunnerConfig{ShutdownTimeout: tc.budget},
				Queue{Name: "blocked", Run: func(context.Context) (bool, error) {
					close(started)
					<-release
					return false, nil
				}})
			t.Cleanup(func() {
				close(release)
				<-group.complete
			})
			select {
			case <-started:
			case <-time.After(time.Second):
				t.Fatal("attempt never started")
			}
			wait, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()
			if tc.cancelCaller {
				cancel()
			}
			if group.Stop(wait) {
				t.Fatal("reported a drain while a queue was still running")
			}
			if !tc.cancelCaller && (wait.Err() != nil || group.Wait()) {
				t.Fatal("runner did not report its own drain timeout")
			}
		})
	}
}

func TestShutdownTimeoutUsesEffectiveAttempts(t *testing.T) {
	cfg := RunnerConfig{AttemptTimeout: time.Minute}
	short := Queue{AttemptTimeout: time.Second}
	long := Queue{AttemptTimeout: 30 * time.Minute}
	if got := ShutdownTimeout(cfg, short); got != 5*time.Second {
		t.Fatalf("unused default counted: %s", got)
	}
	if got := ShutdownTimeout(cfg, short, Queue{}); got != 64*time.Second {
		t.Fatalf("default attempt omitted: %s", got)
	}
	cfg.ShutdownTimeout = time.Second
	if got := ShutdownTimeout(cfg, long, short); got != 30*time.Minute+4*time.Second {
		t.Fatalf("longest attempt plus one settlement window: %s", got)
	}
	cfg.ShutdownTimeout = time.Hour
	if got := ShutdownTimeout(cfg, long); got != time.Hour {
		t.Fatalf("explicit larger budget ignored: %s", got)
	}
}

func TestRunAttemptRedactsFailure(t *testing.T) {
	logtest.PreserveDefault(t)
	var output bytes.Buffer
	slog.SetDefault(slog.New(slog.NewJSONHandler(&output, nil)))
	_, err := runAttempt(t.Context(), time.Second, Queue{Name: "retry", Run: func(context.Context) (bool, error) {
		pg := &pgconn.PgError{Code: "57014", Message: "hidden-driver-message"}
		return false, fmt.Errorf("hidden-job-message: %w: %w", context.Canceled, pg)
	}})
	if !errors.Is(err, context.Canceled) || !strings.Contains(output.String(), `"error_class":"cancelled"`) ||
		!strings.Contains(output.String(), `"sqlstate":"57014"`) || strings.Contains(output.String(), "hidden-") {
		t.Fatalf("unexpected attempt failure: %v, log: %s", err, &output)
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

func TestQueueTimeoutIsIndependentAndStillDrains(t *testing.T) {
	type observation struct {
		queue string
		left  time.Duration
	}
	deadlines := make(chan observation, 2)
	canceled := make(chan struct{}, 2)
	queue := func(name string, timeout time.Duration) Queue {
		return Queue{Name: name, AttemptTimeout: timeout, Run: func(ctx context.Context) (bool, error) {
			until, _ := ctx.Deadline()
			deadlines <- observation{name, time.Until(until)}
			<-ctx.Done()
			canceled <- struct{}{}
			return false, nil
		}}
	}
	group := Start(t.Context(), RunnerConfig{AttemptTimeout: time.Minute, ShutdownTimeout: time.Second},
		queue("global", 0), queue("override", time.Hour))
	defer group.Stop(t.Context())
	for range 2 {
		select {
		case d := <-deadlines:
			want := map[string]time.Duration{"global": time.Minute, "override": time.Hour}[d.queue]
			if d.left > want || d.left < want-5*time.Second {
				t.Fatalf("deadline for %s: %v", d.queue, d.left)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("queue never started")
		}
	}
	if !group.Stop(t.Context()) {
		t.Fatal("workers failed to stop")
	}
	if len(canceled) != 2 {
		t.Fatal("queue ceiling overrode shutdown")
	}
}
