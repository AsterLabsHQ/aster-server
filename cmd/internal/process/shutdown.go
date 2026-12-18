package process

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/go-kratos/kratos/v3"
	"github.com/go-kratos/kratos/v3/log"

	"github.com/AsterLabsHQ/aster-server/internal/server/lifecycle"
	"github.com/AsterLabsHQ/aster-server/pkg/telemetry"
)

const (
	adminBudget  = 3 * time.Second
	wireBudget   = 4 * time.Second
	flushBudget  = 5 * time.Second
	safetyMargin = 3 * time.Second
)

// The shared drain window (including preStop) precedes these deadlines.
// Never extend the termination deadline when a phase runs late.
type shutdownPlan struct {
	deregisterBy, transportBy, terminateBy time.Time
}

func shutdownAfter(now time.Time, deregister, shutdown time.Duration) shutdownPlan {
	registry := now.Add(deregister)
	stop := registry.Add(shutdown)
	return shutdownPlan{registry, stop, stop.Add(adminBudget + wireBudget + flushBudget + safetyMargin)}
}

func (p shutdownPlan) cleanup(admin func(context.Context) error, release, flush func()) error {
	flushBy := p.terminateBy.Add(-safetyMargin)
	wireBy := flushBy.Add(-flushBudget)
	adminBy := wireBy.Add(-wireBudget)
	// An active readiness check may still be using the database if management
	// didn't exit. In that case skip Wire but retain the flush window.
	err := finishBy("management shutdown", admin, adminBudget, adminBy)
	if err == nil && release != nil {
		err = finishBy("Wire cleanup", func(context.Context) error { release(); return nil }, wireBudget, wireBy)
	}
	if flush == nil {
		return err
	}
	return errors.Join(err, finishBy("telemetry flush", func(context.Context) error { flush(); return nil }, flushBudget, flushBy))
}

func finishBy(name string, run func(context.Context) error, limit time.Duration, deadline time.Time) error {
	ctx, cancel := context.WithTimeout(context.Background(), min(limit, time.Until(deadline)))
	defer cancel()
	// Hand errors to the caller or log them if the deadline won the race.
	// In particular, management Close can fail after Shutdown times out.
	done := make(chan error)
	timedOut := make(chan struct{})
	go func() {
		err := run(ctx)
		select {
		case done <- err:
		case <-timedOut:
			if err != nil {
				log.LogAttrs(context.Background(), slog.LevelError, name+" failed after deadline", telemetry.ErrorLogAttrs(err)...)
			}
		}
	}()
	var err error
	select {
	case err = <-done:
	case <-ctx.Done():
		select {
		case err = <-done:
		default:
			close(timedOut)
			err = ctx.Err()
		}
	}
	if err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}
	return nil
}

func runApp(ctx context.Context, app *kratos.App, state *lifecycle.State) (shutdownPlan, error) {
	if ctx.Err() != nil {
		state.Drain()
		return shutdownPlan{}, nil
	}
	done := make(chan error, 1)
	go func() { done <- app.Run() }()
	select {
	case err := <-done:
		// Register can fail after the transports have started. Cancel triggers
		// their Stop hooks even though Kratos skipped its own errgroup wait.
		state.Cancel()
		plan := shutdownAfter(time.Now(), 0, state.ShutdownTimeout())
		join, cancel := context.WithDeadline(context.Background(), plan.transportBy)
		defer cancel()
		return plan, errors.Join(err, state.Join(join))
	case <-ctx.Done():
	}

	drained := state.Drain()
	var plan shutdownPlan
	var stopErr error
	interrupted := state.InterruptStartup()
	if interrupted {
		// A registration that still succeeds is undone by the startup hook.
		plan = shutdownAfter(time.Now(), state.DeregisterTimeout(), state.ShutdownTimeout())
	} else {
		<-drained
		plan = shutdownAfter(time.Now(), state.DeregisterTimeout(), state.ShutdownTimeout())
		stopErr = stopApp(app, state, plan)
	}
	join, cancel := context.WithDeadline(context.Background(), plan.transportBy)
	defer cancel()
	var runErr error
	select {
	case runErr = <-done:
	case <-join.Done():
		select {
		case runErr = <-done:
		default:
			state.Cancel()
			state.FailDrain()
			return plan, errors.Join(stopErr, join.Err(), state.LoopErrors())
		}
	}
	state.Cancel()
	if interrupted && runErr == lifecycle.ErrRegistrationInterrupted {
		runErr = nil
	}
	return plan, errors.Join(stopErr, runErr, state.Join(join))
}

func stopApp(app *kratos.App, state *lifecycle.State, plan shutdownPlan) error {
	if state.DeregisterTimeout() == 0 {
		return app.Stop()
	}
	// A discovery SDK may ignore the registrar context. Release the
	// transports on time, and never close the SDK under an outstanding call.
	stopped := make(chan error, 1)
	go func() { stopped <- app.Stop() }()
	select {
	case err := <-stopped:
		if err != nil {
			state.Cancel()
		}
		return err
	case <-time.After(time.Until(plan.deregisterBy)):
		state.FailDrain()
		state.Cancel()
		return errors.New("deregistration timed out")
	}
}
