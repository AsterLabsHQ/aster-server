package lifecycle

import (
	"context"

	"github.com/go-kratos/kratos/v3"
	"github.com/go-kratos/kratos/v3/transport"
)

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
func (s *State) RegisteredServers(servers ...RegisteredServer) []kratos.Option {
	s.deregister = RegistrarTimeout
	tracked := make([]transport.Server, len(servers))
	for i, srv := range servers {
		tracked[i] = trackedServer{srv, s}
	}
	return []kratos.Option{kratos.Server(tracked...), kratos.BeforeStart(func(context.Context) error {
		s.exits = make(chan struct{}, 2*len(servers))
		return nil
	})}
}

func (s trackedServer) Start(ctx context.Context) error {
	defer func() { s.state.exits <- struct{}{} }()
	return s.RegisteredServer.Start(ctx)
}

func (s trackedServer) Stop(ctx context.Context) error {
	defer func() { s.state.exits <- struct{}{} }()
	err := s.RegisteredServer.Stop(ctx)
	// HTTP may report nil after falling back to a forced close.
	if err != nil || ctx.Err() != nil {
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
	return nil
}
