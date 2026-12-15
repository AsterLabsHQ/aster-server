package worker

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync"

	"github.com/go-kratos/kratos/v3"
	"github.com/go-kratos/kratos/v3/transport"
	"github.com/google/wire"

	"github.com/AsterLabsHQ/aster-server/internal/conf"
	"github.com/AsterLabsHQ/aster-server/internal/server/lifecycle"
	"github.com/AsterLabsHQ/aster-server/pkg/jobrunner"
)

// A Loop stops taking leases on cancellation and returns after settling any
// acquired work. It can wrap eventbus.RunRelay or a local consumer.
type Loop func(context.Context) error

type Workload struct {
	Queues    []jobrunner.Queue
	Relay     Loop
	Consumers []Loop
}

// No queue or relay has been handed off from ones to a shared DB role yet.
var SharedSet = wire.NewSet(wire.Value(Workload{}), NewServer, NewApp)

type Server struct {
	state       *lifecycle.State
	config      jobrunner.RunnerConfig
	startQueues func(context.Context) *jobrunner.Group
	loops       []Loop

	mu      sync.Mutex
	paused  bool
	group   *jobrunner.Group
	cancel  context.CancelFunc
	done    chan struct{}
	started chan struct{}
}

var _ transport.Server = (*Server)(nil)

func NewServer(cfg conf.Config, state *lifecycle.State, work Workload) (*Server, error) {
	queues := work.Queues
	if only := cfg.Worker.Queues; len(only) > 0 {
		queues = nil
		for _, name := range only {
			i := slices.IndexFunc(work.Queues, func(q jobrunner.Queue) bool { return q.Name == name })
			if i < 0 {
				return nil, fmt.Errorf("queue %q is not registered for %s", name, cfg.Role)
			}
			queues = append(queues, work.Queues[i])
		}
	}
	loops := slices.Clone(work.Consumers)
	if work.Relay != nil {
		loops = append(loops, work.Relay)
	}
	config := workerRunnerConfig(cfg.Worker)
	config.ShutdownTimeout = jobrunner.ShutdownTimeout(config, queues...)
	// Keep the selected queue definitions private and immutable after wiring.
	queues = slices.Clone(queues)
	return &Server{
		state: state, config: config, loops: loops,
		startQueues: func(ctx context.Context) *jobrunner.Group {
			return jobrunner.Start(ctx, config, queues...)
		},
		done: make(chan struct{}), started: make(chan struct{}),
	}, nil
}

func NewApp(cfg conf.Config, logger *slog.Logger, srv *Server, check func(context.Context) error) *kratos.App {
	ready := func(ctx context.Context) error {
		select {
		case <-srv.started:
			return check(ctx)
		default:
			return errors.New("worker not started")
		}
	}
	opts := srv.state.Options(srv.config.ShutdownTimeout, ready, srv.PauseAdmission)
	return kratos.New(append(opts, kratos.Name(cfg.Role.ServiceName()+".worker"), kratos.Logger(logger), kratos.Server(srv))...)
}

func (s *Server) Start(ctx context.Context) error {
	s.mu.Lock()
	if s.paused {
		s.mu.Unlock()
		return nil
	}
	admission, cancel := context.WithCancel(ctx)
	s.cancel = cancel
	s.group = s.startQueues(admission)
	// Start must be able to return on Stop even if a loop ignores cancellation.
	// Stop owns the bounded join, independent of Kratos's Start goroutine.
	failures := make(chan error, len(s.loops))
	var running sync.WaitGroup
	for _, run := range s.loops {
		running.Go(func() {
			err := run(admission)
			if admission.Err() == nil {
				// Kratos treats an error wrapping context.Canceled as a
				// successful shutdown. Admission is still open here.
				if err == nil || errors.Is(err, context.Canceled) {
					err = errors.New("worker loop returned unexpectedly")
				}
				failures <- err
			}
		})
	}
	go func() { running.Wait(); close(s.done) }()
	close(s.started)
	s.mu.Unlock()
	select {
	case err := <-failures:
		s.state.Drain()
		return fmt.Errorf("worker loop stopped: %w", err)
	case <-admission.Done():
		return nil
	}
}

func (s *Server) PauseAdmission() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.paused = true
	if s.group != nil {
		s.group.PauseAdmission()
		s.cancel()
	}
}

func (s *Server) Stop(ctx context.Context) error {
	s.PauseAdmission()
	// Once paused, even a late Start cannot install a group.
	if s.group == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, s.config.ShutdownTimeout)
	defer cancel()
	if s.group.Stop(ctx) {
		select {
		case <-s.done:
			return nil
		case <-ctx.Done():
		}
	}
	s.state.FailDrain()
	return ErrDrainTimeout
}
