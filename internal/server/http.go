package server

import (
	"log/slog"
	"time"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"

	"github.com/AsterLabsHQ/aster-server/internal/conf"
)

// NewHTTPServer configures the listener and registers the HTTP contract.
func NewHTTPServer(cfg conf.HTTPConfig, deps Config, logger *slog.Logger) (*kratoshttp.Server, error) {
	server := kratoshttp.NewServer(
		kratoshttp.Address(cfg.Addr),
		kratoshttp.Timeout(cfg.Timeout),
		kratoshttp.Filter(AccessLogFilter(logger.With("component", "api"))),
	)
	configureHTTPServerTimeouts(server, cfg.Timeout)
	deps.PlainHTTP = cfg.PlainHTTP
	deps.TenantAddresses = cfg.TenantAddresses
	deps.TrustedAuthProxyCIDRs = cfg.TrustedAuthProxyCIDRs
	if err := Register(server, deps); err != nil {
		return nil, err
	}
	return server, nil
}

const (
	defaultHTTPReadHeaderTimeout = 10 * time.Second
	defaultHTTPIdleTimeout       = 60 * time.Second
	minHTTPReadTimeout           = 15 * time.Second
	minGracefulStopTimeout       = 15 * time.Second
	maxGracefulStopTimeout       = 20 * time.Second
)

func configureHTTPServerTimeouts(server *kratoshttp.Server, requestTimeout time.Duration) {
	if server == nil || server.Server == nil {
		return
	}
	readTimeout := requestTimeout + 5*time.Second
	if readTimeout < minHTTPReadTimeout {
		readTimeout = minHTTPReadTimeout
	}
	server.ReadHeaderTimeout = defaultHTTPReadHeaderTimeout
	server.ReadTimeout = readTimeout
	server.IdleTimeout = defaultHTTPIdleTimeout
}

// GracefulStopTimeout bounds the time available to finish in-flight requests.
func GracefulStopTimeout(requestTimeout time.Duration) time.Duration {
	timeout := requestTimeout + 5*time.Second
	if timeout < minGracefulStopTimeout {
		timeout = minGracefulStopTimeout
	}
	if timeout > maxGracefulStopTimeout {
		timeout = maxGracefulStopTimeout
	}
	return timeout
}
