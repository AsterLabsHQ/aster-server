package process

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"github.com/go-kratos/kratos/v3"
	"github.com/go-kratos/kratos/v3/log"

	"github.com/AsterLabsHQ/aster-server/internal/conf"
	"github.com/AsterLabsHQ/aster-server/internal/server/lifecycle"
)

type ServiceSpec struct {
	Serve, Worker AppBuilder
	Migrate       func(context.Context) error
}

func RunService(role conf.Role, spec ServiceSpec) int {
	logger := NewLogger(os.Stderr)
	log.SetDefault(logger)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := runService(ctx, logger, role, spec, os.Args[1:]); err != nil {
		logHTTPFailure(logger, role, "service command failed", err)
		return 1
	}
	return 0
}

func runService(ctx context.Context, logger *slog.Logger, role conf.Role, spec ServiceSpec, args []string) error {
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
		return adminCommand(address, args)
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
	closeAdmin, err := startAdmin(address, state)
	if err != nil {
		return err
	}
	var release, flush func()
	defer func() {
		closeAdmin()
		if release != nil && !state.DrainFailed() {
			release()
		}
		if flush != nil {
			flush()
		}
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
	tel, stop, err := StartTelemetry(context.Background(), cfg)
	if err != nil {
		return err
	}
	flush = stop
	app, cleanup, err := build(&Runtime{Config: cfg, Logger: logger, Telemetry: tel, Lifecycle: state})
	if err != nil {
		return err
	}
	release = cleanup
	logger.Info("service configured", "role", role, "command", args[0], "admin_addr", address, "drain_wait", wait)
	err = runApp(ctx, app, state)
	if state.DrainFailed() {
		logger.Error("worker drain timed out with work still in flight, skipping Wire cleanup", "role", role)
		return errors.New("worker drain failed")
	}
	return err
}

func runApp(ctx context.Context, app *kratos.App, state *lifecycle.State) error {
	defer state.Cancel()
	// SIGTERM may have arrived while Wire was connecting to the database.
	if ctx.Err() != nil {
		<-state.Drain()
		return nil
	}
	done := make(chan error, 1)
	go func() { done <- app.Run() }()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		state.Drain()
	}
	// Do not deregister a partially initialized instance.
	select {
	case err := <-done:
		return err
	case <-state.Started():
		stopErr := app.Stop()
		if stopErr != nil {
			state.Cancel()
		}
		return errors.Join(stopErr, <-done)
	}
}
