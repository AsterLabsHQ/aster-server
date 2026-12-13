package server

import (
	"net/http"
	"net/netip"
	"slices"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	agentapi "github.com/AsterLabsHQ/aster-server/internal/service/agent"
)

func (s service) agentRoutes() []authorizationHTTPBinding {
	h := agentapi.NewHandler(s.agents, agentapi.Hooks{
		ReadJSON:                 readJSONInto,
		JSONBodyLimit:            maxJSONBody,
		ConfigBodyLimit:          maxConfigJSONBody,
		RequestHasBody:           requestHasBody,
		RecordBodyLimit:          maxRecordValueJSONBody,
		ReadIdempotencyKey:       readIdempotencyKey,
		ValidIdentifier:          validIdentifier,
		ValidateObjectProperties: validateObjectProperties,
		NonnegativeRevision:      nonnegativeJSONRevision,
		SecureTransport:          s.secureRuntimeTransport,
		WriteError:               writeError,
		HandleError:              s.storeError,
	})
	routes := h.Routes()
	bindings := make([]authorizationHTTPBinding, 0, len(routes))
	for _, route := range routes {
		handle := s.authorizeAuthenticated(route.Entry, func(ctx kratoshttp.Context, req authenticatedHTTPRequest, subject authz.Subject) error {
			return route.Handler(ctx, agentapi.Caller{Subject: subject, RequestID: req.requestID, Origin: req.origin, RuntimeEpoch: req.runtimeEpoch})
		})
		bindings = append(bindings, authorizationHTTPBinding{entry: route.Entry, handler: handle})
	}
	return bindings
}

// Accept a TLS terminator only at the configured auth proxy boundary. Never
// infer transport security from the public Host or a client-supplied Origin.
func (s service) secureRuntimeTransport(request *http.Request) bool {
	if !s.secureCookies {
		return false
	}
	peer, err := netip.ParseAddrPort(request.RemoteAddr)
	if err == nil && slices.ContainsFunc(s.trustedAuthProxyCIDRs, func(prefix netip.Prefix) bool {
		return prefix.Contains(peer.Addr().Unmap())
	}) {
		return slices.Equal(request.Header.Values("X-Forwarded-Proto"), []string{"https"})
	}
	return request.TLS != nil
}
