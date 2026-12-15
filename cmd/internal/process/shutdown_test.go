package process

import (
	"context"
	"errors"
	"log/slog"
	"net/url"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/go-kratos/kratos/v3"
	"github.com/go-kratos/kratos/v3/registry"

	"github.com/AsterLabsHQ/aster-server/internal/conf"
	"github.com/AsterLabsHQ/aster-server/internal/server/lifecycle"
)

func TestShutdownPlan(t *testing.T) {
	start := time.Unix(0, 0)
	for _, tc := range []struct {
		name                         string
		drain, registry, stop, grace time.Duration
	}{
		{"dynamic API", 10 * time.Second, lifecycle.RegistrarTimeout, 15 * time.Second, 50 * time.Second},
		{"static API", 10 * time.Second, 0, 15 * time.Second, 40 * time.Second},
		{"worker", 0, 0, 24 * time.Second, 39 * time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := shutdownAfter(start.Add(tc.drain), tc.registry, tc.stop)
			if p.deregisterBy.Sub(start) != tc.drain+tc.registry || p.transportBy.Sub(p.deregisterBy) != tc.stop || p.terminateBy.Sub(start) != tc.grace {
				t.Fatalf("unexpected shutdown deadlines: %+v", p)
			}
		})
	}
}

func TestCleanupReservesFlushAndSafety(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		p := shutdownAfter(start, 0, 0)
		time.Sleep(time.Second) // Caller arrived late.
		release := make(chan struct{})
		defer close(release)
		block := func() { <-release }
		err := p.cleanup(func(context.Context) error { time.Sleep(time.Second); return nil }, block, block)
		if !errors.Is(err, context.DeadlineExceeded) || p.terminateBy.Sub(time.Now()) != safetyMargin+time.Second {
			t.Fatalf("cleanup took %s, err = %v", time.Since(start), err)
		}
	})
}

func TestAdminTimeoutProtectsWireResources(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := shutdownAfter(time.Now(), 0, 0)
		release := make(chan struct{})
		defer close(release)
		var cleaned, flushed atomic.Bool
		err := p.cleanup(func(context.Context) error { <-release; return nil }, func() { cleaned.Store(true) }, func() { flushed.Store(true) })
		if !errors.Is(err, context.DeadlineExceeded) || cleaned.Load() || !flushed.Load() {
			t.Fatalf("management timeout: cleaned=%v flushed=%v err=%v", cleaned.Load(), flushed.Load(), err)
		}
	})
}

func TestAdminForcedCloseProtectsWireAfterCallbackReturns(t *testing.T) {
	address := serviceEnv(t)
	t.Setenv("ONES_DRAIN_WAIT", "1m")
	state := lifecycle.New(time.Minute)
	defer state.Cancel()
	draining := make(chan struct{})
	state.Options(time.Second, nil, func() { close(draining) })
	stop, err := startAdmin(address, state)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	request := make(chan error, 1)
	go func() { request <- adminCommand(ctx, address, []string{"drain"}) }()
	select {
	case <-draining:
	case err := <-request:
		_ = stop(ctx)
		t.Fatalf("drain returned before shutdown: %v", err)
	case <-ctx.Done():
		_ = stop(ctx)
		t.Fatal("drain never started")
	}

	// Expire only HTTP shutdown so the callback returns before the outer
	// budget expires. A successful Close must preserve the Shutdown error.
	force := func(ctx context.Context) error {
		expired, cancel := context.WithCancel(ctx)
		cancel()
		return stop(expired)
	}
	var cleaned, flushed atomic.Bool
	p := shutdownAfter(time.Now(), 0, 0)
	err = p.cleanup(force, func() { cleaned.Store(true) }, func() { flushed.Store(true) })
	if !errors.Is(err, context.Canceled) || cleaned.Load() || !flushed.Load() {
		t.Fatalf("forced shutdown: cleaned=%v flushed=%v err=%v", cleaned.Load(), flushed.Load(), err)
	}
	if err := <-request; err == nil {
		t.Fatal("drain succeeded despite forced close")
	}
}

type brokenRegistry struct {
	started <-chan struct{}
	err     error
}

func (r brokenRegistry) Register(ctx context.Context, instance *registry.ServiceInstance) error {
	if len(instance.Endpoints) != 1 {
		return errors.New("missing transport endpoint")
	}
	select {
	case <-r.started:
		return r.err
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (brokenRegistry) Deregister(context.Context, *registry.ServiceInstance) error {
	return errors.New("unexpected deregistration")
}

type blockingTransport struct {
	started, stopping, release, stopped chan struct{}
}

func (s blockingTransport) Endpoint() (*url.URL, error) { return url.Parse("http://127.0.0.1:8080") }
func (s blockingTransport) Start(ctx context.Context) error {
	close(s.started)
	<-ctx.Done()
	return nil
}
func (s blockingTransport) Stop(context.Context) error {
	close(s.stopping)
	<-s.release // Emulate a transport that ignores its deadline.
	close(s.stopped)
	return nil
}

func TestRegisterFailureWaitsForTransport(t *testing.T) {
	for _, tc := range []struct {
		name    string
		timeout time.Duration
		release bool
	}{
		{"eventual exit", 10 * time.Second, true},
		{"blocked stop", 100 * time.Millisecond, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			addr := serviceEnv(t)
			srv := blockingTransport{make(chan struct{}), make(chan struct{}), make(chan struct{}), make(chan struct{})}
			var cleaned atomic.Bool
			failed := errors.New("registration failed")
			build := func(rt *Runtime) (*kratos.App, func(), error) {
				opts := rt.Lifecycle.Options(tc.timeout, nil, nil)
				opts = append(opts, rt.Lifecycle.TrackServers(srv)...)
				app := kratos.New(append(opts, rt.Lifecycle.Registrar(brokenRegistry{srv.started, failed}))...)
				return app, func() { cleaned.Store(true) }, nil
			}
			ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
			defer cancel()
			done := make(chan error, 1)
			go func() { done <- runService(ctx, slog.Default(), conf.RoleIdentity, ServiceSpec{Serve: build}, nil) }()
			select {
			case <-srv.stopping:
			case <-ctx.Done():
				t.Fatal("transport was never stopped")
			}
			if tc.release {
				if err := adminCommand(ctx, addr, []string{"probe", "live"}); err != nil || cleaned.Load() {
					t.Errorf("premature cleanup: live=%v cleaned=%v", err, cleaned.Load())
				}
				close(srv.release)
			}
			select {
			case err := <-done:
				if !errors.Is(err, failed) || cleaned.Load() != tc.release || errors.Is(err, context.DeadlineExceeded) == tc.release {
					t.Errorf("registration: %v, cleaned=%v", err, cleaned.Load())
				}
			case <-ctx.Done():
				t.Error("termination stalled")
			}
			if !tc.release {
				close(srv.release)
			}
			<-srv.stopped
		})
	}
}
