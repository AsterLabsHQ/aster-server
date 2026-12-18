package process

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"os/signal"
	"runtime"
	"sync/atomic"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/go-kratos/kratos/v3"
	"github.com/go-kratos/kratos/v3/registry"
	"google.golang.org/grpc"

	"github.com/AsterLabsHQ/aster-server/internal/conf"
	"github.com/AsterLabsHQ/aster-server/internal/server/lifecycle"
)

type testRegistrar struct {
	register, deregister func(context.Context) error
}

func (r testRegistrar) Register(ctx context.Context, _ *registry.ServiceInstance) error {
	return r.register(ctx)
}

func (r testRegistrar) Deregister(ctx context.Context, _ *registry.ServiceInstance) error {
	return r.deregister(ctx)
}

func TestServiceTerminationSignals(t *testing.T) {
	const child = "ASTER_TEST_TERMINATION_CHILD"
	const late = "SIGTERM after registration timeout"
	const mixed = "SIGQUIT then SIGTERM during deregistration"
	mode := os.Getenv(child)
	if mode == "" {
		for _, name := range []string{"SIGTERM during registration", late, mixed} {
			t.Run(name, func(t *testing.T) {
				ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
				defer cancel()
				cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestServiceTerminationSignals$")
				cmd.Env = append(os.Environ(), child+"="+name)
				if out, err := cmd.CombinedOutput(); err != nil {
					t.Fatalf("termination check failed: %v\n%s", err, out)
				}
			})
		}
		return
	}

	listener := serviceEnv(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	send := func(sig os.Signal) error {
		if runtime.GOOS == "windows" {
			// Windows cannot send Unix signals. Exercise the same cancellation path.
			cancel()
			return nil
		}
		self, err := os.FindProcess(os.Getpid())
		if err != nil {
			return err
		}
		defer self.Release()
		return self.Signal(sig)
	}
	var calls atomic.Int32
	var interrupted <-chan struct{}
	r := testRegistrar{
		register: func(ctx context.Context) error {
			switch mode {
			case mixed:
				return nil
			case late:
				<-ctx.Done()
				if ctx.Err() != context.DeadlineExceeded {
					return fmt.Errorf("expected registration timeout: %w", ctx.Err())
				}
				if err := send(syscall.SIGTERM); err != nil {
					return err
				}
				// The registrar deadline has already fired. Wait for the
				// process to interrupt Kratos before reporting late success.
				<-interrupted
				return nil
			}
			if err := send(syscall.SIGTERM); err != nil {
				return err
			}
			<-ctx.Done()
			return ctx.Err()
		},
		deregister: func(stop context.Context) error {
			calls.Add(1)
			if mode != mixed {
				return nil
			}
			// Keep the first deregistration in progress until SIGTERM is
			// delivered, even when signal dispatch lags behind self.Signal.
			delivered, unsubscribe := signal.NotifyContext(ctx, syscall.SIGTERM)
			defer unsubscribe()
			if err := send(syscall.SIGTERM); err != nil {
				return err
			}
			select {
			case <-delivered.Done():
				return nil
			case <-stop.Done():
				return stop.Err()
			}
		},
	}
	build := func(rt *Runtime) (*kratos.App, func(), error) {
		opts := append(rt.Lifecycle.Options(time.Second, nil, nil), rt.Lifecycle.Registrar(r))
		switch mode {
		case late:
			opts = append(opts, kratos.RegistrarTimeout(10*time.Millisecond), kratos.BeforeStart(func(ctx context.Context) error {
				interrupted = ctx.Done()
				return nil
			}))
		case mixed:
			go func() {
				<-rt.Lifecycle.Started()
				// Kratos installs its signal listener after AfterStart returns.
				// Let Run reach eg.Wait before exercising both signals.
				runtime.Gosched()
				time.Sleep(10 * time.Millisecond)
				if err := send(syscall.SIGQUIT); err != nil {
					t.Errorf("send SIGQUIT: %v", err)
					rt.Lifecycle.Cancel()
				}
			}()
		}
		return kratos.New(opts...), nil, nil
	}
	spec := ServiceSpec{Serve: build, adminListener: listener}
	var code int
	if runtime.GOOS == "windows" {
		code = serviceExitCode(ctx, slog.Default(), conf.RoleIdentity, spec, nil)
	} else {
		os.Args = []string{"identity", "serve"}
		code = RunService(conf.RoleIdentity, spec)
	}
	want := 0
	if mode == late {
		want = 1
	}
	if code != want {
		t.Fatalf("exit %d, want %d", code, want)
	}
	var wantCalls int32
	if mode == late || mode == mixed {
		wantCalls = 1
	}
	if calls.Load() != wantCalls {
		t.Fatalf("deregister calls=%d, want %d", calls.Load(), wantCalls)
	}
}

func TestTerminationRetainsUnrelatedRegistrationCancellation(t *testing.T) {
	state := lifecycle.New(0)
	defer state.Cancel()
	ctx, terminate := context.WithCancel(t.Context())
	defer terminate()
	draining := make(chan struct{})
	r := testRegistrar{
		register: func(ctx context.Context) error {
			// A separate cancellation wins before the process interrupts startup.
			state.Cancel()
			<-ctx.Done()
			terminate()
			<-draining
			return ctx.Err()
		},
	}
	opts := state.Options(time.Second, nil, func() { close(draining) })
	app := kratos.New(append(opts, state.Registrar(r))...)
	if _, err := runApp(ctx, app, state); !errors.Is(err, context.Canceled) {
		t.Fatalf("unrelated registration cancellation lost: %v", err)
	}
}

func TestInterruptedStartupRetainsErrors(t *testing.T) {
	failure := errors.New("registration failed")
	startFailure := errors.New("listener failed")
	stopFailure := errors.New("transport stop failed")
	wrapped := fmt.Errorf("register: %w", context.Canceled)
	for _, tc := range []struct {
		name                              string
		register, undo, start, stop, want error
	}{
		{"registration", failure, nil, nil, nil, failure},
		{"wrapped cancellation", wrapped, nil, nil, nil, wrapped},
		{"joined cancellation", errors.Join(context.Canceled, failure), nil, nil, nil, failure},
		{"compensation canceled", nil, context.Canceled, nil, nil, context.Canceled},
		{"listener failed", context.Canceled, nil, startFailure, nil, startFailure},
		{"listener canceled", context.Canceled, nil, context.Canceled, nil, nil},
		{"gRPC stopped before Serve", context.Canceled, nil, grpc.ErrServerStopped, nil, nil},
		{"drain failed", context.Canceled, nil, nil, stopFailure, stopFailure},
	} {
		t.Run(tc.name, func(t *testing.T) {
			state := lifecycle.New(0)
			defer state.Cancel()
			ctx, terminate := context.WithCancel(t.Context())
			defer terminate()
			r := testRegistrar{
				register: func(ctx context.Context) error {
					terminate()
					<-ctx.Done()
					return tc.register
				},
				deregister: func(context.Context) error { return tc.undo },
			}
			stopping := make(chan struct{})
			srv := probeTransport{
				start: func() error { <-stopping; return tc.start },
				stop:  func(context.Context) error { close(stopping); return tc.stop },
			}
			opts := append(state.Options(time.Second, nil, nil), state.Registrar(r))
			app := kratos.New(append(opts, state.TrackServers(srv)...)...)
			if _, err := runApp(ctx, app, state); !errors.Is(err, tc.want) {
				t.Fatalf("got %v, want %v", err, tc.want)
			}
		})
	}
}

func TestBlockedDeregistrationHonorsBudget(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		state := lifecycle.New(0)
		defer state.Cancel()
		release := make(chan struct{})
		defer close(release)
		r := testRegistrar{
			register:   func(context.Context) error { return nil },
			deregister: func(context.Context) error { <-release; return nil },
		}
		// Populate the Kratos instance without starting its OS signal listener.
		opts := append(state.Options(time.Second, nil, nil), state.Registrar(r))
		app := kratos.New(append(opts, kratos.AfterStart(func(context.Context) error { return context.Canceled }))...)
		if err := app.Run(); err != context.Canceled {
			t.Fatal(err)
		}
		start := time.Now()
		plan := shutdownAfter(start, state.DeregisterTimeout(), state.ShutdownTimeout())
		err := stopApp(app, state, plan)
		if err == nil || !state.DrainFailed() || time.Since(start) != lifecycle.RegistrarTimeout {
			t.Fatalf("elapsed=%s failed=%v err=%v", time.Since(start), state.DrainFailed(), err)
		}
	})
}
