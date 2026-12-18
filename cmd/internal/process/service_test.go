package process

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-kratos/kratos/v3"
	"go.opentelemetry.io/otel"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"

	"github.com/AsterLabsHQ/aster-server/internal/conf"
	"github.com/AsterLabsHQ/aster-server/test/testworld/logtest"
)

func serviceEnv(t *testing.T) net.Listener {
	t.Helper()
	logtest.PreserveDefault(t)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	t.Setenv("ONES_ADMIN_ADDR", listener.Addr().String())
	t.Setenv("ONES_DRAIN_WAIT", "0s")
	t.Setenv("ONES_DATABASE_URL", "postgres://localhost/test")
	return listener
}

func TestServiceCommands(t *testing.T) {
	serviceEnv(t)
	logger := slog.New(slog.DiscardHandler)
	called := 0
	migrate := ServiceSpec{Migrate: func(context.Context) error { called++; return nil }}
	unexpectedBuild := errors.New("allowed shared service to start with a migrate callback")
	migrate.Serve = func(*Runtime) (*kratos.App, func(), error) {
		return nil, nil, unexpectedBuild
	}
	for _, role := range []conf.Role{conf.RoleProject, conf.RolePlanning, conf.RoleInsights, conf.RoleIdentity, conf.RoleWorkItem} {
		for _, args := range [][]string{{"migrate"}, nil} {
			err := runService(t.Context(), logger, role, migrate, args)
			if err == nil || errors.Is(err, unexpectedBuild) || called != 0 {
				t.Fatalf("%s registered migration: %v", role, err)
			}
		}
	}
	if err := runService(t.Context(), logger, "independent", migrate, []string{"migrate"}); err != nil || called != 1 {
		t.Fatalf("migrate: %d calls, %v", called, err)
	}
	t.Setenv("ONES_WORKER_QUEUES", "a,b")
	for _, tc := range []struct {
		name         string
		args, queues []string
	}{
		{"default", nil, nil}, {"explicit", []string{"serve"}, nil},
		{"environment", []string{"worker"}, []string{"a", "b"}},
		{"only", []string{"worker", "--only=c,d"}, []string{"c", "d"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			built := errors.New("built")
			build := func(rt *Runtime) (*kratos.App, func(), error) {
				if !slices.Equal(tc.queues, rt.Config.Worker.Queues) {
					return nil, nil, fmt.Errorf("queues %v, want %v", rt.Config.Worker.Queues, tc.queues)
				}
				return nil, nil, built
			}
			spec := ServiceSpec{Serve: build, adminListener: serviceEnv(t)}
			if tc.queues != nil {
				spec.Serve, spec.Worker = nil, build
			}
			if err := runService(t.Context(), logger, conf.RoleIdentity, spec, tc.args); !errors.Is(err, built) {
				t.Fatal(err)
			}
		})
	}
	for _, args := range [][]string{{"unknown"}, {"serve", "extra"}, {"worker", "--only="}, {"worker", "--only=x,x"}, {"migrate"}, {"probe", "other"}, {"drain", "extra"}} {
		if runService(t.Context(), logger, conf.RoleProject, ServiceSpec{}, args) == nil {
			t.Errorf("accepted %v", args)
		}
	}
}

func TestServiceTelemetryResources(t *testing.T) {
	defer otel.SetTracerProvider(otel.GetTracerProvider())
	defer otel.SetMeterProvider(otel.GetMeterProvider())
	defer otel.SetTextMapPropagator(otel.GetTextMapPropagator())
	collector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/x-protobuf")
	}))
	defer collector.Close()
	t.Setenv("ONES_OTEL_ENABLED", "true")
	t.Setenv("ONES_OTEL_SERVICE_NAME", "")
	t.Setenv("ONES_OTEL_SAMPLE_RATIO", "1")
	t.Setenv("ONES_OTEL_EXPORTER_OTLP_ENDPOINT", "")
	t.Setenv("ONES_OTEL_EXPORTER_OTLP_METRICS_ENDPOINT", "")
	t.Setenv("ONES_OTEL_EXPORTER_OTLP_TRACES_ENDPOINT", collector.URL)
	for _, tc := range []struct {
		role                        conf.Role
		command, name, resourceRole string
	}{
		{conf.RoleIdentity, "serve", "ones-identity", "identity"},
		{conf.RoleIdentity, "worker", "ones-identity", "identity.worker"},
		{"sample", "worker", "ones-sample", "sample.worker"},
	} {
		t.Run(string(tc.role)+"/"+tc.command, func(t *testing.T) {
			built := errors.New("built")
			build := func(rt *Runtime) (*kratos.App, func(), error) {
				_, span := rt.Telemetry.TracerProvider().Tracer("test").Start(rt.Startup, "build")
				defer span.End()
				recorded, ok := span.(sdktrace.ReadOnlySpan)
				if !ok {
					return nil, nil, errors.New("no SDK span recorded")
				}
				res := recorded.Resource().Set()
				name, _ := res.Value("service.name")
				role, _ := res.Value("ones.role")
				if name.AsString() != tc.name || role.AsString() != tc.resourceRole {
					return nil, nil, fmt.Errorf("service.name=%q ones.role=%q, want %q and %q", name.AsString(), role.AsString(), tc.name, tc.resourceRole)
				}
				return nil, nil, built
			}
			spec := ServiceSpec{Serve: build, Worker: build, adminListener: serviceEnv(t)}
			if err := runService(t.Context(), slog.New(slog.DiscardHandler), tc.role, spec, []string{tc.command}); !errors.Is(err, built) {
				t.Fatalf("service build: %v", err)
			}
		})
	}
}

func TestTerminationDuringBuildExitCode(t *testing.T) {
	failure := errors.New("connection failed")
	for _, tc := range []struct {
		name         string
		buildErr     error
		timeoutFirst bool
		want         int
	}{
		{"pure cancellation", fmt.Errorf("connect: %w", context.Canceled), false, 0},
		{"mixed failure", errors.Join(failure, context.Canceled), false, 1},
		{"deadline before termination", context.Canceled, true, 1},
		{"late success after deadline", nil, true, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, terminate := context.WithCancelCause(t.Context())
			defer terminate(nil)
			if tc.timeoutFirst {
				t.Setenv("ONES_DB_CONNECT_TIMEOUT", "50ms")
			}
			var built atomic.Bool
			build := func(rt *Runtime) (*kratos.App, func(), error) {
				if tc.timeoutFirst {
					<-rt.Startup.Done()
					if rt.Startup.Err() != context.DeadlineExceeded {
						t.Errorf("expected startup timeout, got %v", rt.Startup.Err())
					}
				}
				terminate(errors.New("SIGTERM"))
				built.Store(true)
				return nil, nil, tc.buildErr
			}
			spec := ServiceSpec{Serve: build, adminListener: serviceEnv(t)}
			code := serviceExitCode(ctx, slog.New(slog.DiscardHandler), conf.RoleIdentity, spec, nil)
			if !built.Load() || code != tc.want {
				t.Fatalf("built=%v exit=%d, want %d", built.Load(), code, tc.want)
			}
		})
	}
}

func TestTerminationDuringWorkerBuild(t *testing.T) {
	listener := serviceEnv(t)
	ctx, terminate := context.WithCancel(t.Context())
	defer terminate()
	var paused, released atomic.Bool
	build := func(rt *Runtime) (*kratos.App, func(), error) {
		terminate()
		opts := rt.Lifecycle.Options(time.Second, nil, func() { paused.Store(true) })
		app := kratos.New(append(opts, kratos.BeforeStart(func(context.Context) error {
			return errors.New("worker started after termination")
		}))...)
		return app, func() { released.Store(true) }, nil
	}
	err := runService(ctx, slog.Default(), conf.RoleProject, ServiceSpec{Worker: build, adminListener: listener}, []string{"worker"})
	if err != nil || !paused.Load() || !released.Load() {
		t.Fatalf("termination during injection: paused=%t released=%t, %v", paused.Load(), released.Load(), err)
	}
}

func TestAdminConfiguration(t *testing.T) {
	t.Setenv("ONES_ADMIN_ADDR", "")
	t.Setenv("ONES_DRAIN_WAIT", "")
	addr, err := adminAddress()
	if err != nil || addr != "127.0.0.1:18080" {
		t.Fatal(addr, err)
	}
	if api, _ := drainWait(false); api != 10*time.Second {
		t.Fatal(api)
	}
	if worker, _ := drainWait(true); worker != 0 {
		t.Fatal(worker)
	}
	for _, addr := range []string{"0.0.0.0:1234", "[::]:9999", "192.0.2.1:8080", "example.test:80", "127.0.0.1:0"} {
		t.Setenv("ONES_ADMIN_ADDR", addr)
		if _, err := adminAddress(); err == nil {
			t.Errorf("accepted %q", addr)
		}
	}
	t.Setenv("ONES_DRAIN_WAIT", "-1s")
	if _, err := drainWait(true); err == nil {
		t.Error("accepted negative drain wait")
	}
}

type slowTransport struct{ stopping, release chan struct{} }

func (s slowTransport) Start(context.Context) error { return nil }
func (s slowTransport) Stop(ctx context.Context) error {
	close(s.stopping)
	select {
	case <-s.release:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func TestAdminOutlivesKratos(t *testing.T) {
	listener := serviceEnv(t)
	address := listener.Addr().String()
	t.Setenv("ONES_DB_CONNECT_TIMEOUT", "1m")
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	transport := slowTransport{make(chan struct{}), make(chan struct{})}
	var pauses atomic.Int32
	var unavailable atomic.Bool
	var closedBeforeCleanup atomic.Bool
	started := make(chan struct{})
	initializing := make(chan struct{})
	proceed := make(chan struct{})
	build := func(rt *Runtime) (*kratos.App, func(), error) {
		close(initializing)
		select {
		case <-proceed:
		case <-rt.Startup.Done():
			return nil, nil, rt.Startup.Err()
		}
		check := func(context.Context) error {
			if unavailable.Load() {
				return errors.New("dependency down")
			}
			return nil
		}
		opts := rt.Lifecycle.Options(30*time.Second, check, func() { pauses.Add(1) })
		app := kratos.New(append(opts, kratos.Server(transport), kratos.AfterStart(func(context.Context) error { close(started); return nil }))...)
		return app, func() {
			closedBeforeCleanup.Store(adminCommand(t.Context(), address, []string{"probe", "live"}) != nil)
		}, nil
	}
	done := make(chan error, 1)
	go func() {
		done <- runService(ctx, slog.New(slog.DiscardHandler), conf.RoleIdentity, ServiceSpec{Serve: build, adminListener: listener}, nil)
	}()
	wait := func(ch chan struct{}) {
		t.Helper()
		select {
		case <-ch:
		case err := <-done:
			t.Fatalf("early return: %v", err)
		case <-time.After(30 * time.Second):
			t.Fatal("lifecycle stalled")
		}
	}
	assertHealth := func(startup, ready int) {
		t.Helper()
		for name, want := range map[string]int{"live": 200, "startup": startup, "ready": ready} {
			resp, err := http.Get("http://" + address + "/healthz/" + name)
			if err != nil {
				t.Fatal(err)
			}
			resp.Body.Close()
			if resp.StatusCode != want {
				t.Errorf("%s = %d, want %d", name, resp.StatusCode, want)
			}
			err = runService(t.Context(), slog.Default(), conf.RoleIdentity, ServiceSpec{}, []string{"probe", name})
			if (err == nil) != (want == 200) {
				t.Errorf("probe %s: %v", name, err)
			}
		}
	}
	wait(initializing)
	assertHealth(503, 503)
	close(proceed)
	wait(started)
	assertHealth(200, 200)
	unavailable.Store(true)
	assertHealth(200, 503)
	unavailable.Store(false)
	assertHealth(200, 200)
	for range 2 {
		if err := runService(t.Context(), slog.Default(), conf.RoleIdentity, ServiceSpec{}, []string{"drain"}); err != nil {
			t.Fatal(err)
		}
	}
	assertHealth(200, 503)
	cancel()
	wait(transport.stopping)
	func() {
		defer close(transport.release)
		assertHealth(200, 503)
	}()
	if err := <-done; err != nil || !closedBeforeCleanup.Load() || pauses.Load() != 1 {
		t.Fatalf("stop: %v, closed at cleanup=%v, pauses=%d", err, closedBeforeCleanup.Load(), pauses.Load())
	}
}

func TestProbesNeedNoDatabase(t *testing.T) {
	listener := serviceEnv(t)
	t.Setenv("ONES_DATABASE_URL", "")
	t.Setenv("ONES_HTTP_TIMEOUT", "bad")
	args := os.Args
	defer func() { os.Args = args }()
	os.Args = []string{"service", "probe", "live"}
	closeAdmin := startAdmin(listener, nil)
	defer closeAdmin(t.Context())
	if code := RunService(conf.RoleProject, ServiceSpec{}); code != 0 {
		t.Fatalf("probe exited %d", code)
	}
}
