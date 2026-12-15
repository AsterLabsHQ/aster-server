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
	"github.com/AsterLabsHQ/aster-server/internal/server/lifecycle"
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
		stop := sync.OnceValue(start(context.Background()))
		cleanup = func() { _ = stop() }
		opts = append(opts, kratos.BeforeStop(func(context.Context) error {
			return stop()
		}))
	}
	return kratos.New(append(opts, options...)...), cleanup, nil
}

// NewBackendApp has no worker provider in its graph, even with legacy inline settings.
func NewBackendApp(cfg conf.Config, httpServer *kratoshttp.Server, deps Config, logger *slog.Logger, d discovery.Discovery, state *lifecycle.State) (*kratos.App, func(), error) {
	options := state.Options(GracefulStopTimeout(cfg.HTTP.Timeout), deps.HealthCheck, nil)
	if !cfg.Discovery.Dynamic {
		return newApp(cfg, httpServer, deps.TenantLookup, nil, logger, options)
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
	options = append(options, kratos.Name(cfg.Role.ServiceName()), kratos.Server(servers...), kratos.Registrar(d.Registrar))
	return newApp(cfg, httpServer, deps.TenantLookup, nil, logger, options)
}
