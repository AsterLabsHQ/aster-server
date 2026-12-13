// Package gateway serves the two projected HTTP contracts without application dependencies.
package gateway

import (
	"context"
	"errors"
	"io"
	"log"
	"log/slog"
	"net/http"
	"net/http/httputil"
	"net/url"
	"path"
	"slices"
	"strings"
	"sync"

	"github.com/go-kratos/kratos/v3"
	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"
	"github.com/google/wire"

	"github.com/AsterLabsHQ/aster-server/internal/conf"
	"github.com/AsterLabsHQ/aster-server/internal/infra/discovery"
	"github.com/AsterLabsHQ/aster-server/internal/server/httpbase"
	"github.com/AsterLabsHQ/aster-server/internal/service/httperr"
	"github.com/AsterLabsHQ/aster-server/pkg/telemetry"
)

var ProviderSet = wire.NewSet(discovery.New, NewHTTPServer, NewApp)

type policy uint8

const (
	deny policy = iota
	business
	public
	installation
)

type route struct {
	method, path string
	owner        conf.Role
	policy       policy
}

// Routes is supplied by the specific binary's generated catalog provider.
type Routes struct {
	role    conf.Role
	entries []route
}

func NewApp(cfg conf.Config, srv *kratoshttp.Server, logger *slog.Logger) *kratos.App {
	return kratos.New(kratos.Name("ones-"+string(cfg.Role)), kratos.Logger(logger),
		kratos.Server(srv), kratos.StopTimeout(httpbase.GracefulStopTimeout(cfg.HTTP.Timeout)))
}

func NewHTTPServer(cfg conf.Config, logger *slog.Logger, routes Routes, d discovery.Discovery) (*kratoshttp.Server, func(), error) {
	if !cfg.Role.Gateway() || cfg.Role != routes.role || len(routes.entries) == 0 {
		return nil, nil, errors.New("invalid gateway role")
	}
	srv := kratoshttp.NewServer(
		kratoshttp.Address(cfg.HTTP.Addr), kratoshttp.Timeout(cfg.HTTP.Timeout),
		kratoshttp.StrictSlash(false),
		kratoshttp.NotFoundHandler(http.NotFoundHandler()),
		kratoshttp.MethodNotAllowedHandler(http.NotFoundHandler()),
		kratoshttp.Filter(httpbase.Filter(logger.With("component", cfg.Role), nil), gatewayRequestFilter),
	)
	httpbase.ConfigureTimeouts(srv, cfg.HTTP.Timeout)
	backends := make(map[conf.Role]acquire)
	var stops []func()
	// Registry shutdown may coincide with a gateway shutdown. Independent
	// subscriptions must not stack their network timeouts serially.
	cleanup := sync.OnceFunc(func() {
		var wg sync.WaitGroup
		for _, stop := range stops {
			wg.Go(stop)
		}
		wg.Wait()
	})
	root := srv.Route("/", httpbase.CaptureRoute)
	for _, entry := range routes.entries {
		if entry.policy == deny {
			root.Handle(entry.method, entry.path, gatewayNotFound)
			continue
		}
		if backends[entry.owner] == nil {
			pick, stop, err := upstream(cfg, d, entry.owner)
			if err != nil {
				cleanup()
				return nil, nil, err
			}
			backends[entry.owner] = pick
			stops = append(stops, stop)
		}
		root.Handle(entry.method, entry.path, gatewayHandler(cfg, backends[entry.owner], entry.policy))
	}
	return srv, cleanup, nil
}

type backend struct {
	origin        *url.URL
	reads, writes *http.Transport
}

type acquire func() (*backend, func(), bool)

func newBackend(origin *url.URL) (*backend, func(), error) {
	t := &backend{origin: origin, reads: httpbase.NewUpstreamTransport(), writes: httpbase.NewUpstreamTransport()}
	// net/http can replay even a POST carrying Idempotency-Key on a reused
	// connection. Start mutations on fresh connections and disable HTTP/2 retries.
	t.writes.DisableKeepAlives = true
	t.writes.Protocols = new(http.Protocols)
	t.writes.Protocols.SetHTTP1(true)
	return t, func() { t.reads.CloseIdleConnections(); t.writes.CloseIdleConnections() }, nil
}

func upstream(cfg conf.Config, d discovery.Discovery, role conf.Role) (acquire, func(), error) {
	if cfg.Discovery.Dynamic {
		pool, stop, err := discovery.Watch(d.HTTP, role.ServiceName(), "http", newBackend)
		if err != nil {
			return nil, nil, err
		}
		return pool.Acquire, stop, nil
	}
	origin := cfg.Upstreams[role]
	if origin == nil {
		return nil, nil, errors.New("missing gateway upstream for " + string(role))
	}
	t, stop, _ := newBackend(origin)
	return func() (*backend, func(), bool) { return t, func() {}, true }, stop, nil
}

func writeError(ctx kratoshttp.Context, status int, code, message string) error {
	if state := httpbase.Current(ctx); state != nil {
		state.ErrorCode = code
	}
	return ctx.JSON(status, httperr.ResponseBody{Code: code, Message: message, RequestID: ctx.Response().Header().Get("X-Request-ID")})
}

func gatewayNotFound(ctx kratoshttp.Context) error {
	http.NotFound(ctx.Response(), ctx.Request())
	return nil
}

// Reject ambiguous targets before mux can redirect a credential-bearing request.
func gatewayRequestFilter(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != path.Clean(r.URL.Path) || strings.Contains(r.URL.Path, "\\") ||
			strings.Contains(strings.ToLower(r.URL.EscapedPath()), "%2f") {
			http.NotFound(w, r)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func gatewayHandler(cfg conf.Config, pick acquire, mode policy) kratoshttp.HandlerFunc {
	open := mode != business
	trusted := cfg.HTTP.TrustedAuthProxyCIDRs
	rewrite := func(p *httputil.ProxyRequest, origin *url.URL) {
		p.SetURL(origin)
		p.Out.Host = p.In.Host
		// Pass through malformed or repeated parameters for the existing
		// operation-specific validators. The gateway makes no query decisions.
		p.Out.URL.RawQuery = p.In.URL.RawQuery
		fromProxy := httpbase.TrustedPeer(p.In, trusted)
		if fromProxy {
			p.Out.Header["X-Forwarded-For"] = p.In.Header.Values("X-Forwarded-For")
		}
		p.SetXForwarded()
		if fromProxy {
			if slices.Equal(p.In.Header.Values("X-Forwarded-Proto"), []string{"https"}) {
				p.Out.Header.Set("X-Forwarded-Proto", "https")
			} else {
				p.Out.Header.Set("X-Forwarded-Proto", "http")
			}
		}
		p.Out.Header.Del("X-Real-IP")
		if open {
			p.Out.Header.Del("Cookie")
		}
		httpbase.SetUpstreamContext(p.In.Context(), p.Out.Header)
	}
	return func(ctx kratoshttp.Context) error {
		req := ctx.Request()
		if httpbase.TrustedPeer(req, trusted) && !conf.MatchesForwardedHost(req.Host, req.Header.Values("X-Forwarded-Host")) {
			return gatewayNotFound(ctx)
		}
		// A hop-by-hop nomination must not erase a credential and cause
		// a different session or Origin policy to be selected downstream.
		for _, line := range req.Header.Values("Connection") {
			for field := range strings.SplitSeq(line, ",") {
				switch http.CanonicalHeaderKey(strings.TrimSpace(field)) {
				case "Authorization", "Cookie", "Origin", "X-Csrf-Token", "Idempotency-Key":
					ctx.Response().Header().Set("Cache-Control", "no-store")
					return writeError(ctx, http.StatusBadRequest, "invalid_request", "invalid connection header")
				}
			}
		}
		values := req.Header.Values("Authorization")
		app := false
		if len(values) == 1 {
			scheme, token, _ := strings.Cut(values[0], " ")
			app = strings.EqualFold(scheme, "Bearer") && strings.HasPrefix(token, applicationTokenPrefix)
		}
		// The backend verifies the token, current grant, scope and resource.
		// Never let a browser cookie rescue an application request.
		if mode == installation && !app ||
			!open && (app || len(values) > 1) {
			ctx.Response().Header().Set("Cache-Control", "no-store")
			ctx.Response().Header().Set("WWW-Authenticate", "Bearer")
			return writeError(ctx, http.StatusUnauthorized, "unauthenticated", "a valid credential for this gateway is required")
		}
		t, release, ok := pick()
		if !ok {
			ctx.Response().Header().Set("Cache-Control", "no-store")
			return writeError(ctx, http.StatusBadGateway, "upstream_unavailable", "the upstream service is unavailable")
		}
		defer release()
		transport := t.reads
		if req.Method != http.MethodGet && req.Method != http.MethodHead && req.Method != http.MethodOptions {
			transport = t.writes
		}
		proxy := httputil.ReverseProxy{
			Rewrite: func(p *httputil.ProxyRequest) { rewrite(p, t.origin) }, Transport: transport, FlushInterval: -1,
			ErrorLog: log.New(io.Discard, "", 0),
			ModifyResponse: func(resp *http.Response) error {
				for _, name := range []string{"X-Request-ID", "X-Trace-ID"} {
					if resp.Header.Get(name) != "" {
						ctx.Response().Header().Del(name)
					}
				}
				return nil
			},
			ErrorHandler: func(_ http.ResponseWriter, _ *http.Request, err error) {
				if state := httpbase.Current(ctx); state != nil {
					state.ErrorAttrs = telemetry.ErrorLogAttrs(err)
				}
				ctx.Response().Header().Set("Cache-Control", "no-store")
				if errors.Is(err, context.DeadlineExceeded) || errors.Is(ctx.Err(), context.DeadlineExceeded) {
					_ = writeError(ctx, http.StatusGatewayTimeout, "timeout", "the request timed out")
				} else if errors.Is(ctx.Err(), context.Canceled) {
					_ = writeError(ctx, http.StatusServiceUnavailable, "cancelled", "the request was cancelled")
				} else {
					_ = writeError(ctx, http.StatusBadGateway, "upstream_unavailable", "the upstream service is unavailable")
				}
			},
		}
		proxy.ServeHTTP(ctx.Response(), req)
		return nil
	}
}
