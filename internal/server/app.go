package server

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"

	"github.com/go-kratos/kratos/v3"
	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"

	identitybiz "github.com/AsterLabsHQ/aster-server/internal/biz/identity"
	"github.com/AsterLabsHQ/aster-server/internal/conf"
	"github.com/AsterLabsHQ/aster-server/internal/server/worker"
)

var ErrTenantAddressMode = errors.New("tenant address mode check failed")

// NewApp starts workers only after all providers and the tenant check succeed.
func NewApp(cfg conf.Config, httpServer *kratoshttp.Server, tenants identitybiz.TenantLookup, start worker.WorkflowRunner, logger *slog.Logger) (*kratos.App, func(), error) {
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
	return kratos.New(opts...), cleanup, nil
}

// NewBackendApp has no worker provider in its graph, even with legacy inline settings.
func NewBackendApp(cfg conf.Config, httpServer *kratoshttp.Server, tenants identitybiz.TenantLookup, logger *slog.Logger) (*kratos.App, func(), error) {
	return NewApp(cfg, httpServer, tenants, nil, logger)
}
