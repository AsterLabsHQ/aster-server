package process

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/go-kratos/kratos/v3"
	"github.com/go-kratos/kratos/v3/log"

	"github.com/AsterLabsHQ/aster-server/internal/conf"
	"github.com/AsterLabsHQ/aster-server/internal/server/lifecycle"
)

type ServiceSpec struct {
	Serve, Worker AppBuilder
	Migrate       func(context.Context) error
	adminListener net.Listener
}

func RunService(role conf.Role, spec ServiceSpec) int {
	logger := NewLogger(os.Stderr)
	log.SetDefault(logger)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM, syscall.SIGQUIT)
	defer stop()
	return serviceExitCode(ctx, logger, role, spec, os.Args[1:])
}

func serviceExitCode(ctx context.Context, logger *slog.Logger, role conf.Role, spec ServiceSpec, args []string) int {
	if err := runService(ctx, logger, role, spec, args); err != nil {
		logHTTPFailure(logger, role, "service command failed", err)
		return 1
	}
	return 0
}

func runService(ctx context.Context, logger *slog.Logger, role conf.Role, spec ServiceSpec, args []string) (result error) {
	if role.Backend() && spec.Migrate != nil {
		return errors.New("shared database services cannot register migrate")
	}
	if len(args) == 0 {
		args = []string{"serve"}
	}
	if args[0] == "migrate" {
		if len(args) != 1 || spec.Migrate == nil {
			return errors.New("migrate unavailable")
		}
		return spec.Migrate(ctx)
	}
	address, err := adminAddress()
	if err != nil {
		return err
	}
	if args[0] == "probe" || args[0] == "drain" {
		return adminCommand(ctx, address, args)
	}
	worker := args[0] == "worker"
	build := spec.Serve
	var only []string
	if worker {
		build = spec.Worker
		raw := os.Getenv("ONES_WORKER_QUEUES")
		if len(args) > 1 {
			var ok bool
			raw, ok = strings.CutPrefix(args[1], "--only=")
			if len(args) != 2 || !ok || strings.TrimSpace(raw) == "" {
				return errors.New("expected worker [--only=q1,q2]")
			}
		}
		only, err = conf.ParseWorkerQueues(raw)
		if err != nil {
			return err
		}
	} else if args[0] != "serve" || len(args) != 1 {
		return errors.New("expected serve, worker, migrate, probe or drain")
	}
	if build == nil {
		return errors.New("command unavailable")
	}
	wait, err := drainWait(worker)
	if err != nil {
		return err
	}
	state := lifecycle.New(wait)
	defer state.Cancel()
	stopDrain := context.AfterFunc(ctx, func() { state.Drain() })
	defer stopDrain()
	listener := spec.adminListener
	if listener == nil {
		listener, err = net.Listen("tcp", address)
		if err != nil {
			return err
		}
	}
	closeAdmin := startAdmin(listener, state)
	var release, flush func()
	var plan shutdownPlan
	defer func() {
		if plan.transportBy.IsZero() {
			plan = shutdownAfter(time.Now(), 0, 0)
		}
		if state.DrainFailed() {
			release = nil
		}
		result = errors.Join(result, plan.cleanup(closeAdmin, release, flush))
	}()
	load := conf.Load
	if worker {
		load = conf.LoadServiceWorker
	}
	cfg, err := load(role, os.Getenv)
	if err != nil {
		logger.Error("invalid service configuration", "role", role, "detail", err.Error())
		return err
	}
	cfg.Worker.Queues = only
	startup, cancel := context.WithTimeout(ctx, cfg.Database.ConnectTimeout)
	defer cancel()
	roleName := string(role)
	if worker {
		roleName += ".worker"
	}
	tel, stop, err := startTelemetry(startup, roleName, cfg.Telemetry)
	if err != nil {
		return err
	}
	flush = stop
	rt := &Runtime{Startup: startup, Config: cfg, Logger: logger, Telemetry: tel, Lifecycle: state}
	app, cleanup, err := buildService(rt, build)
	release = cleanup
	if ctx.Err() != nil {
		// No listener was advertised. Pause admission without waiting for propagation.
		state.Drain()
	}
	if err == nil {
		err = startup.Err()
	}
	if err != nil {
		// A signal can arrive after the startup deadline, or while Wire is
		// unwinding another failure. Only the signal's own cancellation is clean.
		if ctx.Err() == context.Canceled && startup.Err() == context.Canceled &&
			context.Cause(startup) == context.Cause(ctx) && lifecycle.OnlyCanceled(err) {
			return nil
		}
		return err
	}
	cancel()
	logger.Info("service configured", "role", role, "command", args[0], "admin_addr", address, "drain_wait", wait)
	plan, err = runApp(ctx, app, state)
	if state.DrainFailed() {
		message := "business transport drain timed out, skipping Wire cleanup"
		if worker {
			message = "worker drain timed out with work still in flight, skipping Wire cleanup"
		}
		logger.Error(message, "role", role)
		return errors.Join(err, errors.New(message))
	}
	return err
}

// Some SDK constructors and Wire rollback callbacks don't take a context.
// Allow canceled checks to unwind, but never block process termination on them.
func buildService(rt *Runtime, build AppBuilder) (*kratos.App, func(), error) {
	var app *kratos.App
	var cleanup func()
	var err error
	done := make(chan struct{})
	go func() {
		app, cleanup, err = build(rt)
		close(done)
	}()
	select {
	case <-done:
	case <-rt.Startup.Done():
		rt.Lifecycle.Drain()
		select {
		case <-done:
		case <-time.After(time.Second):
			return nil, nil, errors.New("service initialization did not stop")
		}
	}
	return app, cleanup, err
}
