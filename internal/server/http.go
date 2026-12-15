package server

import (
	"context"
	"errors"
	"log/slog"
	"time"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"

	"github.com/AsterLabsHQ/aster-server/internal/conf"
	"github.com/AsterLabsHQ/aster-server/internal/infra/discovery"
	"github.com/AsterLabsHQ/aster-server/internal/server/httpbase"
	"github.com/AsterLabsHQ/aster-server/pkg/telemetry/pglog"
)

// NewHTTPServer configures the listener and registers the HTTP contract.
func NewHTTPServer(cfg conf.HTTPConfig, deps Config, logger *slog.Logger) (*kratoshttp.Server, error) {
	return newHTTPServer(cfg, deps, logger, conf.RoleServe, nil)
}

// BackendHTTPServer keeps the management readiness check with the same
// identity subscription that authenticates business requests.
type BackendHTTPServer struct {
	*kratoshttp.Server
	ready func(context.Context) error
}

// NewBackendHTTPServer mounts just the handlers owned by one service.
func NewBackendHTTPServer(cfg conf.Config, deps Config, logger *slog.Logger, d discovery.Discovery) (*BackendHTTPServer, func(), error) {
	if !cfg.Role.Backend() {
		return nil, nil, errors.New("invalid backend role")
	}
	cleanup := func() {}
	ready := deps.HealthCheck
	var remote *identityClient
	if cfg.Role != conf.RoleIdentity && cfg.Discovery.UsesRPC() {
		client, stop, err := newRPCClient(cfg.Discovery, d.GRPC)
		if err != nil {
			return nil, nil, err
		}
		remote, cleanup = client, stop
		ready = func(ctx context.Context) error {
			// B3-3b will also check certificate validity with the mTLS watcher.
			if !client.rpc.Available() {
				return errIdentityUnavailable
			}
			if deps.HealthCheck != nil {
				return deps.HealthCheck(ctx)
			}
			return nil
		}
	} else if cfg.Role != conf.RoleIdentity {
		origin := cfg.Upstreams[conf.RoleIdentity]
		if origin == nil {
			return nil, nil, errors.New("missing identity service origin")
		}
		transport := httpbase.NewUpstreamTransport()
		cleanup = transport.CloseIdleConnections
		remote = &identityClient{origin: origin, transport: transport}
	}
	srv, err := newHTTPServer(cfg.HTTP, deps, logger, cfg.Role, remote)
	if err != nil {
		cleanup()
		return nil, nil, err
	}
	return &BackendHTTPServer{Server: srv, ready: ready}, cleanup, nil
}

func newHTTPServer(cfg conf.HTTPConfig, deps Config, logger *slog.Logger, role conf.Role, remote *identityClient) (*kratoshttp.Server, error) {
	access := AccessLogFilter(logger.With("component", "api"))
	if role.Backend() {
		access = httpbase.Filter(logger.With("component", role), cfg.TrustedAuthProxyCIDRs, pglog.Details)
	}
	server := kratoshttp.NewServer(
		kratoshttp.Address(cfg.Addr),
		kratoshttp.Timeout(cfg.Timeout),
		kratoshttp.Filter(access),
	)
	httpbase.ConfigureTimeouts(server, cfg.Timeout)
	deps.PlainHTTP = cfg.PlainHTTP
	deps.TenantAddresses = cfg.TenantAddresses
	deps.TrustedAuthProxyCIDRs = cfg.TrustedAuthProxyCIDRs
	if err := registerHTTP(server, deps, role, remote); err != nil {
		return nil, err
	}
	return server, nil
}

// GracefulStopTimeout bounds the time available to finish in-flight requests.
func GracefulStopTimeout(requestTimeout time.Duration) time.Duration {
	return httpbase.GracefulStopTimeout(requestTimeout)
}
