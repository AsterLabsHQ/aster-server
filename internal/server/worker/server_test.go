package worker

import (
	"context"
	"errors"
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
	cfg := conf.Config{Worker: conf.WorkerConfig{Queues: []string{"file"}, ShutdownTimeout: 10 * time.Second}}
	work := Workload{Queues: []jobrunner.Queue{{Name: "file", AttemptTimeout: 11 * time.Minute}, {Name: "media", AttemptTimeout: 30 * time.Minute}}}
	server, err := NewServer(cfg, state, work)
	if err != nil || server.config.ShutdownTimeout != 11*time.Minute+4*time.Second {
		t.Fatalf("selected budget: %v %v", server, err)
	}
	if _, err := NewServer(cfg, state, Workload{}); err == nil {
		t.Fatal("unregistered queue accepted")
	}
}

func TestWorkerUnexpectedCancellationFailsApp(t *testing.T) {
	logtest.PreserveDefault(t)
	state := lifecycle.New(0)
	defer state.Cancel()
	cfg := conf.Config{Role: conf.RoleProject}
	work := Workload{Relay: func(context.Context) error { return context.Canceled }}
	server, err := NewServer(cfg, state, work)
	if err != nil {
		t.Fatal(err)
	}
	app := NewApp(cfg, slog.New(slog.DiscardHandler), server, func(context.Context) error { return nil })
	if err := app.Run(); err == nil || errors.Is(err, context.Canceled) || state.DrainFailed() {
		t.Fatalf("unexpected relay exit: %v", err)
	}
}

func TestBlockedConsumerDoesNotHoldKratosOpen(t *testing.T) {
	state := lifecycle.New(0)
	defer state.Cancel()
	entered, release := make(chan struct{}), make(chan struct{})
	work := Workload{Consumers: []Loop{func(context.Context) error { close(entered); <-release; return nil }}}
	server, err := NewServer(conf.Config{}, state, work)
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
