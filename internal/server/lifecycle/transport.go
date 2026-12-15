package lifecycle

import (
	"context"
	"errors"
	"net/http"

	"github.com/go-kratos/kratos/v3"
	"github.com/go-kratos/kratos/v3/registry"
	"github.com/go-kratos/kratos/v3/transport"
	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"
)

type registrar struct {
	registry.Registrar
	state *State
}

func (s *State) Registrar(r registry.Registrar) kratos.Option {
	s.deregister = RegistrarTimeout
	return kratos.Registrar(registrar{r, s})
}

func (r registrar) Register(ctx context.Context, instance *registry.ServiceInstance) error {
	if err := r.Registrar.Register(ctx, instance); err != nil {
		return err
	}
	// Kratos runs Register and AfterStart sequentially. Only a successful
	// registration needs compensation, using the exact advertised instance.
	r.state.undoRegistration = func() error {
		undo, cancel := context.WithTimeout(context.WithoutCancel(ctx), RegistrarTimeout)
		defer cancel()
		done := make(chan error, 1)
		go func() { done <- r.Deregister(undo, instance) }()
		select {
		case err := <-done:
			return err
		case <-undo.Done():
			r.state.FailDrain() // The SDK may still be using the client.
			return undo.Err()
		}
	}
	if err := ctx.Err(); err != nil && r.state.ctx.Err() == nil {
		return errors.Join(err, r.state.undoRegistration())
	}
	return nil
}

type RegisteredServer interface {
	transport.Server
	transport.Endpointer
}

type trackedServer struct {
	RegisteredServer
	state *State
}

// Kratos v3 returns immediately on registration failure, before joining Start
// and Stop. Arm the barrier after endpoint resolution but before either call can
// be scheduled. Embedding RegisteredServer preserves discovery endpoints.
func (s *State) TrackServers(servers ...RegisteredServer) []kratos.Option {
	tracked := make([]transport.Server, len(servers))
	for i, srv := range servers {
		if h, ok := srv.(*kratoshttp.Server); ok {
			h.Handler = s.trackHandler(h.Handler)
		}
		tracked[i] = trackedServer{srv, s}
	}
	return []kratos.Option{kratos.Server(tracked...), kratos.BeforeStart(func(context.Context) error {
		s.exits = make(chan struct{}, 2*len(servers))
		return nil
	})}
}

func (s *State) trackHandler(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		if s.closed {
			s.mu.Unlock()
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		s.handlers++
		s.mu.Unlock()
		defer func() {
			s.mu.Lock()
			s.handlers--
			s.mu.Unlock()
		}()
		next.ServeHTTP(w, r)
	})
}

func (s trackedServer) Start(ctx context.Context) error {
	defer func() { s.state.exits <- struct{}{} }()
	return s.RegisteredServer.Start(ctx)
}

func (s trackedServer) Stop(ctx context.Context) error {
	defer func() { s.state.exits <- struct{}{} }()
	err := s.RegisteredServer.Stop(ctx)
	// HTTP completion is checked against the actual handlers in Join.
	_, isHTTP := s.RegisteredServer.(*kratoshttp.Server)
	if err != nil || !isHTTP && ctx.Err() != nil {
		s.state.FailDrain()
	}
	return err
}

// Join is called once after Run returns and the outer owner cancels the app.
func (s *State) Join(ctx context.Context) error {
	for range cap(s.exits) {
		select {
		case <-s.exits:
		case <-ctx.Done():
			select {
			case <-s.exits:
			default:
				s.FailDrain()
				return ctx.Err()
			}
		}
	}
	// Close can return nil with handlers still running. Seal admission and
	// inspect the count atomically, including when ctx and exits are both ready.
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closed = true
	if s.handlers != 0 {
		s.FailDrain()
		return errors.New("HTTP handlers still running after transport stop")
	}
	return nil
}
