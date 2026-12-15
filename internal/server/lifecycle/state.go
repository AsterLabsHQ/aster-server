// Package lifecycle connects the outer process to Kratos without exposing its
// management listener or importing any application resources.
package lifecycle

import (
	"context"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/go-kratos/kratos/v3"
)

const RegistrarTimeout = 10 * time.Second

type State struct {
	ctx        context.Context
	cancel     context.CancelFunc
	wait       time.Duration
	shutdown   time.Duration
	deregister time.Duration
	exits      chan struct{}
	started    chan struct{}
	drained    chan struct{}
	mu         sync.Mutex
	draining   bool
	pause      func()
	check      func(context.Context) error
	failed     atomic.Bool
}

func New(wait time.Duration) *State {
	ctx, cancel := context.WithCancel(context.Background())
	return &State{ctx: ctx, cancel: cancel, wait: wait, started: make(chan struct{}), drained: make(chan struct{})}
}

// Cancel also stops transports if registry registration or deregistration fails.
func (s *State) Cancel() { s.cancel() }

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
		// The outer process owns SIGTERM and interrupt, including during startup.
		kratos.Signal(syscall.SIGQUIT),
		kratos.RegistrarTimeout(RegistrarTimeout),
		kratos.StopTimeout(shutdown),
		kratos.AfterStart(func(context.Context) error { close(s.started); return nil }),
		kratos.BeforeStop(func(context.Context) error { <-s.Drain(); return nil }),
	}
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
