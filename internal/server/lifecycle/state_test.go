package lifecycle

import (
	"context"
	"testing"
	"testing/synctest"
	"time"

	"github.com/go-kratos/kratos/v3"
)

func TestDrainSharesOneWindowBeforeAndAfterInjection(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		state := New(10 * time.Second)
		defer state.Cancel()
		start := time.Now()
		first := state.Drain()
		time.Sleep(3 * time.Second)
		pauses := 0
		app := kratos.New(state.Options(time.Minute, nil, func() { pauses++ })...)
		if first != state.Drain() {
			t.Fatal("drain restarted")
		}
		if err := app.Stop(); err != nil {
			t.Fatal(err)
		}
		if elapsed := time.Since(start); elapsed != 10*time.Second || pauses != 1 {
			t.Fatalf("drain took %v with %d pauses", elapsed, pauses)
		}
	})
}

type deadlineServer struct{ remaining time.Duration }

func (*deadlineServer) Start(context.Context) error { return nil }
func (s *deadlineServer) Stop(ctx context.Context) error {
	deadline, _ := ctx.Deadline()
	s.remaining = time.Until(deadline)
	return nil
}

func TestStopTimeoutIncludesCleanupAfterDrain(t *testing.T) {
	state := New(time.Millisecond)
	defer state.Cancel()
	srv := new(deadlineServer)
	opts := state.Options(time.Minute, nil, nil)
	app := kratos.New(append(opts, kratos.Server(srv))...)
	done := make(chan error, 1)
	go func() { done <- app.Run() }()
	<-state.Started()
	if err := app.Stop(); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if srv.remaining < 74*time.Second || srv.remaining > 75*time.Second {
		t.Fatalf("stop timeout = %v", srv.remaining)
	}
}
