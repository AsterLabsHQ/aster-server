// Package lifecycle connects the outer process to Kratos without exposing its
// management listener or importing any application resources.
package lifecycle

import (
	"context"
	"errors"
	"os"
	"sync"
	"sync/atomic"
	"time"

	"github.com/go-kratos/kratos/v3"
)

const RegistrarTimeout = 10 * time.Second

var errInterruptStartup = errors.New("process interrupted startup")

type State struct {
	ctx              context.Context
	cancel           context.CancelCauseFunc
	wait             time.Duration
	shutdown         time.Duration
	deregister       time.Duration
	undoRegistration func() error
	exits            chan error
	handlers         int
	closed           bool
	started          chan struct{}
	drained          chan struct{}
	mu               sync.Mutex
	draining         bool
	pause            func()
	check            func(context.Context) error
	loopErrors       []error
	failed           atomic.Bool
}

func New(wait time.Duration) *State {
	ctx, cancel := context.WithCancelCause(context.Background())
	return &State{ctx: ctx, cancel: cancel, wait: wait, started: make(chan struct{}), drained: make(chan struct{})}
}

// Cancel also stops transports if registry registration or deregistration fails.
func (s *State) Cancel() { s.cancel(nil) }

// Options is called once during injection. A preStop can arrive even before
// Wire has finished constructing the servers.
func (s *State) Options(shutdown time.Duration, check func(context.Context) error, pause func()) []kratos.Option {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.check, s.pause, s.shutdown = check, pause, shutdown
	if s.draining && pause != nil {
		pause()
	}
	return []kratos.Option{
		kratos.Context(s.ctx),
		// The outer process owns all shutdown signals. Kratos v3 passes an
		// empty list to signal.Notify as "all", so use an uncatchable signal.
		kratos.Signal(os.Kill),
		kratos.RegistrarTimeout(RegistrarTimeout),
		kratos.StopTimeout(shutdown),
		kratos.AfterStart(s.afterStart),
		kratos.BeforeStop(func(context.Context) error { <-s.Drain(); return nil }),
	}
}

// InterruptStartup and afterStart decide together who owns deregistration.
// Once Started is published, the process must use the normal App.Stop path.
func (s *State) InterruptStartup() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	select {
	case <-s.started:
		return false
	default:
		s.cancel(errInterruptStartup)
		return true
	}
}

func (s *State) afterStart(context.Context) error {
	s.mu.Lock()
	if s.ctx.Err() == nil {
		close(s.started)
		s.mu.Unlock()
		return nil
	}
	s.mu.Unlock()
	if s.undoRegistration != nil {
		return s.undoRegistration()
	}
	return nil
}

func (s *State) Started() <-chan struct{} { return s.started }

// ShutdownTimeout is fixed during injection, before App.Run.
func (s *State) ShutdownTimeout() time.Duration { return s.shutdown }

func (s *State) DeregisterTimeout() time.Duration { return s.deregister }

func (s *State) Ready(ctx context.Context) bool {
	select {
	case <-s.started:
	default:
		return false
	}
	s.mu.Lock()
	draining, check := s.draining, s.check
	s.mu.Unlock()
	if draining || check != nil && check(ctx) != nil {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return !s.draining
}

// Drain closes admission synchronously. All callers share one propagation
// window, including SIGTERM following a successful preStop.
func (s *State) Drain() <-chan struct{} {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.draining {
		s.draining = true
		if s.pause != nil {
			s.pause()
		}
		if s.wait == 0 {
			close(s.drained)
		} else {
			time.AfterFunc(s.wait, func() { close(s.drained) })
		}
	}
	return s.drained
}

// FailDrain prevents the owner from closing resources underneath live jobs,
// even when another server error wins Kratos's errgroup race.
func (s *State) FailDrain()        { s.failed.Store(true) }
func (s *State) DrainFailed() bool { return s.failed.Load() }

// RecordLoopFailure publishes a failure before worker Stop can finish and
// reports whether the worker should signal the first failure to Start.
func (s *State) RecordLoopFailure(err error) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.loopErrors = append(s.loopErrors, err)
	return len(s.loopErrors) == 1
}

// LoopErrors also serves the outer deadline when Stop is still waiting.
func (s *State) LoopErrors() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return errors.Join(s.loopErrors...)
}

// OnlyCanceled requires every leaf to be a cancellation. errors.Is would
// also match a cancellation joined with a real failure.
func OnlyCanceled(err error) bool {
	switch wrapped := err.(type) {
	case interface{ Unwrap() error }:
		return OnlyCanceled(wrapped.Unwrap())
	case interface{ Unwrap() []error }:
		children := wrapped.Unwrap()
		for _, child := range children {
			if !OnlyCanceled(child) {
				return false
			}
		}
		return len(children) != 0
	default:
		return err == context.Canceled
	}
}
