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
	"github.com/AsterLabsHQ/aster-server/pkg/tlsidentity"
)

// NewHTTPServer configures the listener and registers the HTTP contract.
func NewHTTPServer(cfg conf.HTTPConfig, deps Config, logger *slog.Logger) (*kratoshttp.Server, error) {
	return newHTTPServer(cfg, deps, logger, conf.RoleServe, nil, nil, nil)
}

// BackendHTTPServer keeps the management readiness check with the same
// identity subscription that authenticates business requests.
type BackendHTTPServer struct {
	*kratoshttp.Server
	ready    func(context.Context) error
	identity *tlsidentity.Loader
}

// NewBackendHTTPServer mounts just the handlers owned by one service.
func NewBackendHTTPServer(cfg conf.Config, deps Config, logger *slog.Logger, d discovery.Discovery, id *tlsidentity.Loader) (*BackendHTTPServer, func(), error) {
	if !cfg.Role.Backend() {
		return nil, nil, errors.New("invalid backend role")
	}
	if cfg.Discovery.UsesRPC() && id == nil {
		return nil, nil, errors.New("missing backend TLS identity")
	}
	cleanup := func() {}
	ready := deps.HealthCheck
	var remote *identityClient
	if cfg.Discovery.UsesRPC() {
		if cfg.Role != conf.RoleIdentity {
			client, stop, err := newRPCClient(id, d.GRPC)
			if err != nil {
				return nil, nil, err
			}
			remote, cleanup = client, stop
		}
		ready = func(ctx context.Context) error {
			if err := id.Check(); err != nil {
				return err
			}
			if remote != nil && !remote.rpc.Available() {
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
	var https *tlsidentity.Loader
	if cfg.Discovery.Mode == conf.DiscoveryK8s {
		https = id
	}
	srv, err := newHTTPServer(cfg.HTTP, deps, logger, cfg.Role, remote, https, newCallerPolicy(cfg.Discovery, id, logger))
	if err != nil {
		cleanup()
		return nil, nil, err
	}
	return &BackendHTTPServer{Server: srv, ready: ready, identity: id}, cleanup, nil
}

func newHTTPServer(cfg conf.HTTPConfig, deps Config, logger *slog.Logger, role conf.Role, remote *identityClient, https *tlsidentity.Loader, callers *callerPolicy) (*kratoshttp.Server, error) {
	access := AccessLogFilter(logger.With("component", "api"))
	if role.Backend() {
		access = httpbase.Filter(logger.With("component", role), cfg.TrustedAuthProxyCIDRs, pglog.Details)
	}
	options := []kratoshttp.ServerOption{
		kratoshttp.Address(cfg.Addr),
		kratoshttp.Timeout(cfg.Timeout),
		kratoshttp.Filter(access),
	}
	var tracker httpsTracker
	if https != nil {
		tracker.identity = https
		options = append(options, kratoshttp.TLSConfig(https.ServerConfig(tracker.selected, "h2", "http/1.1")))
	}
	server := kratoshttp.NewServer(options...)
	if https != nil {
		server.ConnState = tracker.connState
	}
	httpbase.ConfigureTimeouts(server, cfg.Timeout)
	deps.PlainHTTP = cfg.PlainHTTP
	deps.TenantAddresses = cfg.TenantAddresses
	deps.TrustedAuthProxyCIDRs = cfg.TrustedAuthProxyCIDRs
	if err := registerHTTP(server, deps, role, remote, callers); err != nil {
		return nil, err
	}
	return server, nil
}

// GracefulStopTimeout bounds the time available to finish in-flight requests.
func GracefulStopTimeout(requestTimeout time.Duration) time.Duration {
	return httpbase.GracefulStopTimeout(requestTimeout)
}
