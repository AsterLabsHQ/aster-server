package worker

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"testing"
	"time"

	"github.com/AsterLabsHQ/aster-server/internal/conf"
	"github.com/AsterLabsHQ/aster-server/internal/server/lifecycle"
	"github.com/AsterLabsHQ/aster-server/pkg/jobrunner"
	"github.com/AsterLabsHQ/aster-server/test/testworld/logtest"
)

func TestSelectedQueueShutdownBudget(t *testing.T) {
	state := lifecycle.New(0)
	defer state.Cancel()
	cfg := conf.Config{Role: "asset", Worker: conf.WorkerConfig{Queues: []string{"media_cleanup"}, ShutdownTimeout: 10 * time.Second}}
	work := Workload{Queues: []jobrunner.Queue{{Name: "media_cleanup", AttemptTimeout: 11 * time.Minute}, {Name: "media_process", AttemptTimeout: 30 * time.Minute}}}
	server, err := NewServer(cfg, state, nil, work)
	if err != nil || server.config.ShutdownTimeout != 11*time.Minute+4*time.Second {
		t.Fatalf("selected budget: %v %v", server, err)
	}
	if _, err := NewServer(cfg, state, nil, Workload{}); err == nil {
		t.Fatal("unregistered queue accepted")
	}
}

func TestWorkerUnexpectedCancellationFailsApp(t *testing.T) {
	logtest.PreserveDefault(t)
	state := lifecycle.New(0)
	defer state.Cancel()
	cfg := conf.Config{Role: conf.RoleProject}
	work := Workload{Relay: func(context.Context, context.Context) error { return context.Canceled }}
	server, err := NewServer(cfg, state, nil, work)
	if err != nil {
		t.Fatal(err)
	}
	app := NewApp(cfg, slog.New(slog.DiscardHandler), server, func(context.Context) error { return nil })
	if err := app.Run(); err == nil || errors.Is(err, context.Canceled) || state.DrainFailed() {
		t.Fatalf("unexpected relay exit: %v", err)
	}
}

func TestWorkerAppReportsSettlementFailureJoinedWithCancellation(t *testing.T) {
	logtest.PreserveDefault(t)
	state := lifecycle.New(0)
	defer state.Cancel()
	cfg := conf.Config{Role: conf.RoleProject}
	failure := errors.New("checkpoint failed")
	claimed := make(chan struct{})
	work := Workload{Relay: func(admission, _ context.Context) error {
		close(claimed)
		<-admission.Done()
		return errors.Join(admission.Err(), failure)
	}}
	server, err := NewServer(cfg, state, nil, work)
	if err != nil {
		t.Fatal(err)
	}
	app := NewApp(cfg, slog.New(slog.DiscardHandler), server, func(context.Context) error { return nil })
	done := make(chan error, 1)
	go func() { done <- app.Run() }()
	<-claimed
	if err := app.Stop(); err != nil {
		t.Fatal(err)
	}
	if err := <-done; !errors.Is(err, failure) || state.DrainFailed() {
		t.Fatalf("expected checkpoint failure after drain, got %v", err)
	}
}

func TestWorkerAppReportsEveryLoopFailure(t *testing.T) {
	logtest.PreserveDefault(t)
	state := lifecycle.New(0)
	defer state.Cancel()
	cfg := conf.Config{Role: conf.RoleProject}
	poll, checkpoint := errors.New("poll failed"), errors.New("checkpoint failed")
	work := Workload{
		Relay: func(context.Context, context.Context) error { return poll },
		Consumers: []Loop{func(admission, _ context.Context) error {
			<-admission.Done()
			return errors.Join(admission.Err(), checkpoint)
		}},
	}
	server, err := NewServer(cfg, state, nil, work)
	if err != nil {
		t.Fatal(err)
	}
	app := NewApp(cfg, slog.New(slog.DiscardHandler), server, func(context.Context) error { return nil })
	if err := app.Run(); !errors.Is(err, poll) || !errors.Is(err, checkpoint) || state.DrainFailed() {
		t.Fatalf("expected poll and checkpoint failures, got %v", err)
	}
}

func TestWorkerTimeoutRetainsKnownLoopFailure(t *testing.T) {
	state := lifecycle.New(0)
	defer state.Cancel()
	release := make(chan struct{})
	failure := errors.New("checkpoint failed")
	work := Workload{
		Relay:     func(context.Context, context.Context) error { return failure },
		Consumers: []Loop{func(context.Context, context.Context) error { <-release; return nil }},
	}
	server, err := NewServer(conf.Config{}, state, nil, work)
	if err != nil {
		t.Fatal(err)
	}
	if err := server.Start(t.Context()); !errors.Is(err, failure) {
		t.Fatalf("expected checkpoint failure from Start, got %v", err)
	}
	if err := state.LoopErrors(); !errors.Is(err, failure) {
		t.Fatalf("checkpoint failure unavailable before Stop: %v", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	err = server.Stop(ctx)
	close(release)
	<-server.done
	if !errors.Is(err, ErrDrainTimeout) || !errors.Is(err, failure) || !state.DrainFailed() {
		t.Fatalf("expected drain timeout and checkpoint failure, got %v", err)
	}
}

func TestWorkerAppRestoresTimeoutJoinedWithCancellation(t *testing.T) {
	logtest.PreserveDefault(t)
	state := lifecycle.New(0)
	defer state.Cancel()
	cfg := conf.Config{Role: conf.RoleProject}
	release := make(chan struct{})
	failure := errors.New("checkpoint failed")
	work := Workload{
		Relay:     func(context.Context, context.Context) error { return errors.Join(context.Canceled, failure) },
		Consumers: []Loop{func(context.Context, context.Context) error { <-release; return nil }},
	}
	server, err := NewServer(cfg, state, nil, work)
	if err != nil {
		t.Fatal(err)
	}
	server.config.ShutdownTimeout = time.Nanosecond
	app := NewApp(cfg, slog.New(slog.DiscardHandler), server, func(context.Context) error { return nil })
	err = app.Run()
	close(release)
	<-server.done
	if !errors.Is(err, ErrDrainTimeout) || !errors.Is(err, failure) || !state.DrainFailed() {
		t.Fatalf("expected drain timeout and checkpoint failure from app, got %v", err)
	}
}

func TestBlockedConsumerDoesNotHoldKratosOpen(t *testing.T) {
	state := lifecycle.New(0)
	defer state.Cancel()
	entered, release := make(chan struct{}), make(chan struct{})
	work := Workload{Consumers: []Loop{func(context.Context, context.Context) error { close(entered); <-release; return nil }}}
	server, err := NewServer(conf.Config{}, state, nil, work)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- server.Start(t.Context()) }()
	<-entered
	defer close(release)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if !errors.Is(server.Stop(ctx), ErrDrainTimeout) || !state.DrainFailed() {
		t.Fatal("live consumer allowed early cleanup")
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestCompletedWorkerWinsCanceledStop(t *testing.T) {
	state := lifecycle.New(0)
	defer state.Cancel()
	server, err := NewServer(conf.Config{}, state, nil, Workload{})
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- server.Start(t.Context()) }()
	<-server.started
	group := server.pauseAdmission()
	<-server.done
	if !group.Wait() {
		t.Fatal("empty group did not finish")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	for range 32 {
		if err := server.Stop(ctx); err != nil || state.DrainFailed() {
			t.Fatalf("completed worker reported a timeout: %v", err)
		}
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestLoopSettlesAfterAdmissionCloses(t *testing.T) {
	failure := errors.New("checkpoint failed")
	wrapped := fmt.Errorf("poll: %w", context.Canceled)
	for _, tc := range []struct {
		name         string
		result, want error
	}{
		{"success", nil, nil},
		{"canceled", context.Canceled, nil},
		{"wrapped cancellation", wrapped, nil},
		{"joined cancellations", fmt.Errorf("drain: %w", errors.Join(wrapped, context.Canceled)), nil},
		{"failed", failure, failure},
		{"canceled with failure", errors.Join(context.Canceled, failure), failure},
		{"nested failure", fmt.Errorf("drain: %w", errors.Join(wrapped, errors.Join(context.Canceled, failure))), failure},
	} {
		t.Run(tc.name, func(t *testing.T) {
			state := lifecycle.New(0)
			defer state.Cancel()
			claimed := make(chan struct{})
			settle := make(chan struct{})
			relay := func(admission, work context.Context) error {
				close(claimed)
				<-admission.Done()
				<-settle
				if work.Err() != nil {
					return errors.New("drain canceled in-flight work")
				}
				return tc.result
			}
			server, err := NewServer(conf.Config{}, state, nil, Workload{Relay: relay})
			if err != nil {
				t.Fatal(err)
			}
			done := make(chan error, 1)
			go func() { done <- server.Start(t.Context()) }()
			<-claimed
			server.PauseAdmission()
			// Force the loop to finish after Start can no longer relay its error.
			err = <-done
			close(settle)
			if err != nil {
				t.Fatal(err)
			}
			if err := server.Stop(t.Context()); !errors.Is(err, tc.want) || state.DrainFailed() {
				t.Fatalf("settlement: got %v, want %v", err, tc.want)
			}
		})
	}
}
