package process

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/url"
	"os"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-kratos/kratos/v3"
	"github.com/go-kratos/kratos/v3/registry"
	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"
	"google.golang.org/grpc"

	"github.com/AsterLabsHQ/aster-server/internal/conf"
	"github.com/AsterLabsHQ/aster-server/internal/server/lifecycle"
)

type probeTransport struct {
	start func() error
	stop  func(context.Context) error
}

func (probeTransport) Endpoint() (*url.URL, error)      { return url.Parse("http://127.0.0.1:8080") }
func (s probeTransport) Start(context.Context) error    { return s.start() }
func (s probeTransport) Stop(ctx context.Context) error { return s.stop(ctx) }

func TestTransportStopBeforeServe(t *testing.T) {
	for _, tc := range []struct {
		name   string
		closed error
	}{
		{"gRPC", grpc.ErrServerStopped},
		{"HTTP", http.ErrServerClosed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			state := lifecycle.New(0)
			defer state.Cancel()
			ctx, terminate := context.WithCancel(t.Context())
			defer terminate()
			stopped := make(chan struct{})
			srv := probeTransport{
				start: func() error { <-stopped; return tc.closed },
				stop:  func(context.Context) error { close(stopped); return nil },
			}
			opts := state.Options(time.Second, nil, nil)
			opts = append(opts, state.TrackServers(srv)...)
			app := kratos.New(append(opts, kratos.AfterStart(func(context.Context) error {
				terminate()
				return nil
			}))...)
			if _, err := runApp(ctx, app, state); err != nil || state.DrainFailed() {
				t.Fatalf("normal stop: drain failed=%v err=%v", state.DrainFailed(), err)
			}
		})
	}
}

func TestDrainAloneDoesNotHideTransportFailure(t *testing.T) {
	state := lifecycle.New(0)
	defer state.Cancel()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	srv := probeTransport{
		start: func() error {
			state.Drain()
			return grpc.ErrServerStopped
		},
		stop: func(context.Context) error { return nil },
	}
	opts := state.Options(time.Second, nil, nil)
	app := kratos.New(append(opts, state.TrackServers(srv)...)...)
	if _, err := runApp(ctx, app, state); !errors.Is(err, grpc.ErrServerStopped) {
		t.Fatalf("unexpected gRPC failure lost: %v", err)
	}
}

func TestReadyWithdrawnWhilePeerStops(t *testing.T) {
	listener := serviceEnv(t)
	state := lifecycle.New(0)
	defer state.Cancel()
	closeAdmin := startAdmin(listener, state)
	defer closeAdmin(t.Context())
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	fail := make(chan struct{})
	failure := errors.New("listener failed")
	broken := probeTransport{
		start: func() error {
			select {
			case <-fail:
				return failure
			case <-ctx.Done():
				return ctx.Err()
			}
		},
		stop: func(context.Context) error { return nil },
	}
	peer := slowTransport{make(chan struct{}), make(chan struct{})}
	blocked := probeTransport{
		start: func() error { <-peer.stopping; return nil },
		stop:  peer.Stop,
	}
	opts := state.Options(10*time.Second, nil, nil)
	app := kratos.New(append(opts, state.TrackServers(broken, blocked)...)...)
	done := make(chan error, 1)
	go func() {
		_, err := runApp(ctx, app, state)
		done <- err
	}()
	check := func(wait <-chan struct{}, want int) {
		t.Helper()
		select {
		case <-wait:
		case err := <-done:
			t.Fatalf("early exit: %v", err)
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
		resp, err := http.Get("http://" + listener.Addr().String() + "/healthz/ready")
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != want {
			t.Errorf("ready=%d, want %d", resp.StatusCode, want)
		}
	}
	check(state.Started(), http.StatusOK)
	close(fail)
	check(peer.stopping, http.StatusServiceUnavailable)
	close(peer.release)
	if err := <-done; !errors.Is(err, failure) {
		t.Fatalf("listener failure lost: %v", err)
	}
}

func TestStaticHTTPForcedCloseSkipsWire(t *testing.T) {
	admin := serviceEnv(t)
	args := os.Args
	defer func() { os.Args = args }()
	os.Args = []string{"project", "serve"}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	entered, release, returned := make(chan struct{}), make(chan struct{}), make(chan struct{})
	srv := kratoshttp.NewServer(kratoshttp.Listener(listener))
	srv.HandleFunc("/", func(http.ResponseWriter, *http.Request) {
		close(entered)
		<-release // The handler still owns Wire resources after connection close.
		close(returned)
	})
	apps := make(chan *kratos.App, 1)
	var cleaned, stopped atomic.Bool
	build := func(rt *Runtime) (*kratos.App, func(), error) {
		opts := rt.Lifecycle.Options(50*time.Millisecond, nil, nil)
		opts = append(opts, rt.Lifecycle.TrackServers(srv)...)
		if rt.Lifecycle.DeregisterTimeout() != 0 {
			return nil, nil, errors.New("static HTTP reserved a registration budget")
		}
		app := kratos.New(append(opts, kratos.AfterStop(func(context.Context) error {
			stopped.Store(true)
			return nil
		}))...)
		apps <- app
		return app, func() { cleaned.Store(true) }, nil
	}
	exit := make(chan int, 1)
	go func() { exit <- RunService(conf.RoleProject, ServiceSpec{Serve: build, adminListener: admin}) }()
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	var app *kratos.App
	select {
	case app = <-apps:
	case code := <-exit:
		t.Fatalf("service exited before startup: %d", code)
	case <-ctx.Done():
		t.Fatal("startup stalled")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+listener.Addr().String()+"/", nil)
	if err != nil {
		t.Fatal(err)
	}
	request := make(chan error, 1)
	go func() {
		resp, err := http.DefaultClient.Do(req)
		if err == nil {
			resp.Body.Close()
		}
		request <- err
	}()
	select {
	case <-entered:
		defer func() {
			close(release)
			<-returned
		}()
	case err := <-request:
		close(release)
		t.Fatalf("request never entered handler: %v", err)
	case <-ctx.Done():
		close(release)
		t.Fatal("request stalled")
	}
	// Stop Kratos directly, without canceling the outer context.
	if err := app.Stop(); err != nil {
		t.Fatal(err)
	}
	select {
	case code := <-exit:
		if code == 0 || cleaned.Load() || !stopped.Load() {
			t.Fatalf("exit=%d cleaned=%v Kratos stopped=%v", code, cleaned.Load(), stopped.Load())
		}
	case <-ctx.Done():
		t.Fatal("forced stop stalled")
	}
	if err := <-request; err == nil || ctx.Err() != nil {
		t.Fatalf("expected forced connection close, got %v", err)
	}
}

type lateRegistrar struct {
	registering chan struct{}
	instance    *registry.ServiceInstance
	calls       atomic.Int32
}

func (r *lateRegistrar) Register(ctx context.Context, instance *registry.ServiceInstance) error {
	r.instance = instance
	close(r.registering)
	<-ctx.Done()
	return nil
}

func (r *lateRegistrar) Deregister(ctx context.Context, instance *registry.ServiceInstance) error {
	r.calls.Add(1)
	deadline, ok := ctx.Deadline()
	if instance != r.instance || ctx.Err() != nil || !ok || time.Until(deadline) > lifecycle.RegistrarTimeout {
		return errors.New("expected original instance and a fresh bounded context")
	}
	return nil
}

func TestTerminationCompensatesLateRegistrationOnce(t *testing.T) {
	state := lifecycle.New(time.Hour)
	defer state.Cancel()
	r := &lateRegistrar{registering: make(chan struct{})}
	app := kratos.New(append(state.Options(time.Second, nil, nil), state.Registrar(r))...)
	ctx, terminate := context.WithCancel(t.Context())
	defer terminate()
	done := make(chan error, 1)
	go func() {
		_, err := runApp(ctx, app, state)
		done <- err
	}()
	select {
	case <-r.registering:
		terminate()
	case <-time.After(5 * time.Second):
		t.Fatal("registration did not start")
	}
	select {
	case err := <-done:
		if err != nil || r.calls.Load() != 1 || state.DrainFailed() {
			t.Fatalf("deregister calls=%d failed=%v err=%v", r.calls.Load(), state.DrainFailed(), err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("registration cancellation stalled")
	}
}
