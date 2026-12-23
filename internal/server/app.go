package server

import (
	"context"
	"errors"
	"log/slog"
	"sync"

	"github.com/go-kratos/kratos/v3"
	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"

	identitybiz "github.com/AsterLabsHQ/aster-server/internal/biz/identity"
	"github.com/AsterLabsHQ/aster-server/internal/conf"
	"github.com/AsterLabsHQ/aster-server/internal/infra/discovery"
	"github.com/AsterLabsHQ/aster-server/internal/server/lifecycle"
	"github.com/AsterLabsHQ/aster-server/internal/server/worker"
)

var ErrTenantAddressMode = errors.New("tenant address mode check failed")

// Keep the tenant check identifiable without adding a second failure leaf
// when startup is canceled during the lookup.
type tenantAddressError struct{ cause error }

func (e *tenantAddressError) Error() string {
	return ErrTenantAddressMode.Error() + ": " + e.cause.Error()
}
func (e *tenantAddressError) Is(target error) bool { return target == ErrTenantAddressMode }
func (e *tenantAddressError) Unwrap() error        { return e.cause }

// NewApp starts workers only after all providers and the tenant check succeed.
func NewApp(cfg conf.Config, httpServer *kratoshttp.Server, tenants identitybiz.TenantLookup, start worker.WorkflowRunner, logger *slog.Logger) (*kratos.App, func(), error) {
	return newApp(context.Background(), cfg, httpServer, tenants, start, logger, nil)
}

func newApp(startup context.Context, cfg conf.Config, httpServer *kratoshttp.Server, tenants identitybiz.TenantLookup, start worker.WorkflowRunner, logger *slog.Logger, options []kratos.Option) (*kratos.App, func(), error) {
	if cfg.HTTP.TenantAddresses.Single() {
		if _, err := tenants.SingleTenant(startup); err != nil {
			return nil, nil, &tenantAddressError{cause: err}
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
func NewBackendApp(startup context.Context, cfg conf.Config, backend *BackendHTTPServer, deps Config, logger *slog.Logger, d discovery.Discovery, state *lifecycle.State) (*kratos.App, func(), error) {
	httpServer := backend.Server
	options := state.Options(GracefulStopTimeout(cfg.HTTP.Timeout), backend.ready, nil)
	servers := []lifecycle.RegisteredServer{httpServer}
	if cfg.Discovery.Mode == conf.DiscoveryDynamic {
		if d.Registrar == nil {
			return nil, nil, errors.New("missing registrar")
		}
		options = append(options, kratos.Name(cfg.Role.ServiceName()), state.Registrar(d.Registrar))
	}
	if cfg.Role == conf.RoleIdentity && cfg.Discovery.UsesRPC() {
		rpc, err := newIdentityRPC(cfg, deps, backend.identity, logger)
		if err != nil {
			return nil, nil, err
		}
		servers = append(servers, rpc)
	}
	options = append(options, state.TrackServers(servers...)...)
	return newApp(startup, cfg, httpServer, deps.TenantLookup, nil, logger, options)
}
