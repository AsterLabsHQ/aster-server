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
	"github.com/AsterLabsHQ/aster-server/pkg/telemetry"
)

// A Loop checks admission before every claim. After acquiring a lease it uses
// work for publishing and settlement, even if admission has closed.
// Before handoff, eventbus.RunRelay must split its single context accordingly,
// and media_cleanup must recheck admission before each claim within a batch.
type Loop func(admission, work context.Context) error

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

	mu         sync.Mutex
	paused     bool
	group      *jobrunner.Group
	cancel     context.CancelFunc
	cancelWork context.CancelFunc
	loopErrors []error
	failed     chan struct{}
	done       chan struct{}
	started    chan struct{}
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
	// Before migrating file_verify, separate its 168h outer task limit from
	// the attempt duration used to budget shutdown and settlement.
	config.ShutdownTimeout = jobrunner.ShutdownTimeout(config, queues...)
	// Keep the selected queue definitions private and immutable after wiring.
	queues = slices.Clone(queues)
	return &Server{
		state: state, config: config, loops: loops,
		startQueues: func(ctx context.Context) *jobrunner.Group {
			return jobrunner.Start(ctx, config, queues...)
		},
		failed: make(chan struct{}), done: make(chan struct{}), started: make(chan struct{}),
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
	// Kratos suppresses any transport error matching context.Canceled, even
	// when joined with a settlement failure. Restore the original cause.
	opts = append(opts, kratos.AfterStop(func(context.Context) error {
		return srv.drainError()
	}))
	return kratos.New(append(opts, kratos.Name(cfg.Role.ServiceName()+".worker"), kratos.Logger(logger), kratos.Server(appServer{srv}))...)
}

type appServer struct{ *Server }

func (s appServer) Start(ctx context.Context) error {
	if err := s.Server.Start(ctx); err != nil {
		// Trigger Stop and let it report all failures. Otherwise Kratos's
		// errgroup would return only the first Start error.
		s.state.Cancel()
	}
	return nil
}

func (s *Server) Start(ctx context.Context) error {
	s.mu.Lock()
	if s.paused {
		s.mu.Unlock()
		return nil
	}
	admission, cancel := context.WithCancel(ctx)
	s.cancel = cancel
	work, cancelWork := context.WithCancel(context.WithoutCancel(ctx))
	s.cancelWork = cancelWork
	s.group = s.startQueues(admission)
	// Start must be able to return on Stop even if a loop ignores cancellation.
	// Stop owns the bounded join, independent of Kratos's Start goroutine.
	var running sync.WaitGroup
	for i, run := range s.loops {
		running.Go(func() {
			err := run(admission, work)
			if err == nil || onlyCanceled(err) {
				if admission.Err() != nil {
					return
				}
				// Kratos treats context.Canceled as a successful shutdown.
				err = errors.New("worker loop returned unexpectedly")
			}
			s.recordFailure(work, i, err)
		})
	}
	go func() { running.Wait(); close(s.done) }()
	close(s.started)
	s.mu.Unlock()
	select {
	case <-s.failed:
		s.state.Drain()
		return s.drainError()
	case <-admission.Done():
		return nil
	}
}

// errors.Is would also match a cancellation joined with a settlement failure.
func onlyCanceled(err error) bool {
	switch wrapped := err.(type) {
	case interface{ Unwrap() error }:
		return onlyCanceled(wrapped.Unwrap())
	case interface{ Unwrap() []error }:
		children := wrapped.Unwrap()
		for _, child := range children {
			if !onlyCanceled(child) {
				return false
			}
		}
		return len(children) != 0
	default:
		return err == context.Canceled
	}
}

func (s *Server) recordFailure(ctx context.Context, index int, err error) {
	failure := fmt.Errorf("worker loop %d stopped: %w", index, err)
	s.mu.Lock()
	s.loopErrors = append(s.loopErrors, failure)
	if len(s.loopErrors) == 1 {
		close(s.failed)
	}
	s.mu.Unlock()

	attrs := append(telemetry.ErrorLogAttrs(err), slog.Int("loop_index", index))
	slog.LogAttrs(ctx, slog.LevelError, "worker loop stopped", attrs...)
}

func (s *Server) drainError() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	err := errors.Join(s.loopErrors...)
	if s.state.DrainFailed() {
		return errors.Join(err, ErrDrainTimeout)
	}
	return err
}

func (s *Server) PauseAdmission() {
	s.pauseAdmission()
}

func (s *Server) pauseAdmission() *jobrunner.Group {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.paused = true
	if s.group != nil {
		s.group.PauseAdmission()
		s.cancel()
	}
	return s.group
}

func (s *Server) Stop(ctx context.Context) error {
	group := s.pauseAdmission()
	if group == nil {
		return nil
	}
	defer s.cancelWork()
	ctx, cancel := context.WithTimeout(ctx, s.config.ShutdownTimeout)
	defer cancel()
	if group.Stop(ctx) {
		select {
		case <-s.done:
			return s.drainError()
		case <-ctx.Done():
			// Completion wins if the deadline and the last loop raced.
			select {
			case <-s.done:
				return s.drainError()
			default:
			}
		}
	}
	s.state.FailDrain()
	return s.drainError()
}
