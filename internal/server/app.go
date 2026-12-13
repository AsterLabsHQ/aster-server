package server

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"

	"github.com/go-kratos/kratos/v3"
	"github.com/go-kratos/kratos/v3/transport"
	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"

	identitybiz "github.com/AsterLabsHQ/aster-server/internal/biz/identity"
	"github.com/AsterLabsHQ/aster-server/internal/conf"
	"github.com/AsterLabsHQ/aster-server/internal/infra/discovery"
	"github.com/AsterLabsHQ/aster-server/internal/server/worker"
)

var ErrTenantAddressMode = errors.New("tenant address mode check failed")

// NewApp starts workers only after all providers and the tenant check succeed.
func NewApp(cfg conf.Config, httpServer *kratoshttp.Server, tenants identitybiz.TenantLookup, start worker.WorkflowRunner, logger *slog.Logger) (*kratos.App, func(), error) {
	return newApp(cfg, httpServer, tenants, start, logger, nil)
}

func newApp(cfg conf.Config, httpServer *kratoshttp.Server, tenants identitybiz.TenantLookup, start worker.WorkflowRunner, logger *slog.Logger, options []kratos.Option) (*kratos.App, func(), error) {
	if cfg.HTTP.TenantAddresses.Single() {
		if _, err := tenants.SingleTenant(context.Background()); err != nil {
			return nil, nil, fmt.Errorf("%w: %w", ErrTenantAddressMode, err)
		}
	}
	name := "ones-api"
	if cfg.Role.Backend() {
		name = "ones-" + string(cfg.Role)
	}
	opts := []kratos.Option{
		kratos.Name(name),
		kratos.Logger(logger),
		kratos.Server(httpServer),
		kratos.StopTimeout(GracefulStopTimeout(cfg.HTTP.Timeout)),
	}
	cleanup := func() {}
	if !cfg.Role.Backend() && cfg.Serve.InlineWorkflowJobs {
		cleanup = sync.OnceFunc(start(context.Background()))
		opts = append(opts, kratos.BeforeStop(func(context.Context) error {
			cleanup()
			return nil
		}))
	}
	return kratos.New(append(opts, options...)...), cleanup, nil
}

// NewBackendApp has no worker provider in its graph, even with legacy inline settings.
func NewBackendApp(cfg conf.Config, httpServer *kratoshttp.Server, deps Config, logger *slog.Logger, d discovery.Discovery) (*kratos.App, func(), error) {
	if !cfg.Discovery.Dynamic {
		return NewApp(cfg, httpServer, deps.TenantLookup, nil, logger)
	}
	if d.Registrar == nil {
		return nil, nil, errors.New("missing registrar")
	}
	servers := []transport.Server{httpServer}
	if cfg.Role == conf.RoleIdentity {
		rpc, err := newIdentityRPC(cfg, deps)
		if err != nil {
			return nil, nil, err
		}
		servers = append(servers, rpc)
	}
	// Kratos binds the listener endpoints before registration. Cancel the
	// servers even if Run returns early on a registration error.
	ctx, cancel := context.WithCancel(context.Background())
	app, cleanup, err := newApp(cfg, httpServer, deps.TenantLookup, nil, logger, []kratos.Option{
		kratos.Name(cfg.Role.ServiceName()), kratos.Context(ctx), kratos.Server(servers...), kratos.Registrar(d.Registrar),
	})
	if err != nil {
		cancel()
		return nil, nil, err
	}
	return app, func() { cancel(); cleanup() }, nil
}
