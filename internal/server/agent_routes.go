package server

import (
	"net/http"
	"slices"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"

	toolspb "github.com/AsterLabsHQ/aster-proto/business/support/agent/workitem/v1"
	workitempb "github.com/AsterLabsHQ/aster-proto/business/workitem/v1"
	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	"github.com/AsterLabsHQ/aster-server/internal/conf"
	"github.com/AsterLabsHQ/aster-server/internal/server/httpbase"
	agentapi "github.com/AsterLabsHQ/aster-server/internal/service/agent"
	"github.com/AsterLabsHQ/aster-server/internal/service/agenttools"
	routeauth "github.com/AsterLabsHQ/aster-server/internal/service/route"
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
		bindings = append(bindings, authorizationHTTPBinding{owner: conf.RoleIdentity, entry: route.Entry, handler: handle})
	}
	return bindings
}

// One endpoint serves the assistants of people through the business gateway, the
// other one serves running agents. No gateway forwards a run credential.
func (s service) agentToolRoutes() []authorizationHTTPBinding {
	h := agenttools.NewHandler(s.agentWorkItems, s.workItemQuery, s.workItemProjects, s.delegatedQuery, s.agentTools, logRequestFailure)
	run := routeauth.HTTPEntry{Binding: routeauth.HTTP(toolspb.OperationControlAgentToolsAPICallAgentRunTools), Credentials: authz.CredentialAgentRun}
	return []authorizationHTTPBinding{
		s.bindWorkItem(routeauth.HTTP(workitempb.OperationAgentToolsAPICallMemberTools), authz.CredentialMemberToken, h.Member),
		{owner: conf.RoleWorkItem, entry: run, handler: s.authorizeAuthenticated(run, func(ctx kratoshttp.Context, req authenticatedHTTPRequest, _ authz.Subject) error {
			if err := h.Run(ctx, req.run, req.runToken, req.requestID); err != nil {
				return s.storeError(ctx, req.requestID, err)
			}
			return nil
		})},
	}
}

// Accept a TLS terminator only at the configured auth proxy boundary. Never
// infer transport security from the public Host or a client-supplied Origin.
func (s service) secureRuntimeTransport(request *http.Request) bool {
	if !s.secureCookies {
		return false
	}
	if httpbase.TrustedPeer(request, s.trustedAuthProxyCIDRs) {
		return slices.Equal(request.Header.Values("X-Forwarded-Proto"), []string{"https"})
	}
	return request.TLS != nil
}
