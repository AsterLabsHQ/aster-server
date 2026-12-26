package server

import (
	"context"
	"net/http"
	"strings"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	agentapi "github.com/AsterLabsHQ/aster-server/internal/service/agent"
	identityapi "github.com/AsterLabsHQ/aster-server/internal/service/identity"
)

// Keep runtime and run authentication separate from the member and installation
// resolver. A daemon must never inherit a browser session or choose a tenant.
func (s service) authenticateAgent(ctx context.Context, r *http.Request, tenantID string, credential authz.CredentialSet) (authenticatedHTTPRequest, error) {
	if !s.secureRuntimeTransport(r) {
		return authenticatedHTTPRequest{}, errs.Forbidden("https_required", "runtime control requires HTTPS")
	}
	values := r.Header.Values("Authorization")
	if len(values) != 1 || len(r.Header.Values("Cookie")) != 0 {
		return authenticatedHTTPRequest{}, identityapi.ErrUnauthenticated
	}
	scheme, token, ok := strings.Cut(values[0], " ")
	if !ok || !strings.EqualFold(scheme, "Bearer") {
		return authenticatedHTTPRequest{}, identityapi.ErrUnauthenticated
	}
	var auth authenticatedHTTPRequest
	auth.credential = credential
	var err error
	if credential == authz.CredentialAgentRun {
		if s.agentTools == nil {
			return authenticatedHTTPRequest{}, identityapi.ErrUnauthenticated
		}
		auth.run, err = s.agentTools.ResolveRunToken(ctx, tenantID, token)
		auth.subject, auth.runToken = auth.run.Subject, token
	} else {
		if s.agents == nil {
			return authenticatedHTTPRequest{}, identityapi.ErrUnauthenticated
		}
		auth.subject, auth.runtimeEpoch, err = s.agents.ResolveRuntimeToken(ctx, tenantID, token)
	}
	if public, ok := errs.As(err); ok && public.Status == http.StatusUnauthorized {
		return authenticatedHTTPRequest{}, identityapi.ErrUnauthenticated
	}
	return auth, err
}

// Guard all bindings, including public, session and credential-exchange routes
// that don't normally inspect Authorization. A cookie cannot rescue a request
// carrying an out-of-scope run token.
func restrictRunBearer(binding authorizationHTTPBinding) kratoshttp.HandlerFunc {
	if agentapi.AllowsRunBearer(binding.entry) {
		return binding.handler
	}
	return func(ctx kratoshttp.Context) error {
		for _, value := range ctx.Header().Values("Authorization") {
			for part := range strings.SplitSeq(value, ",") {
				fields := strings.Fields(part)
				if len(fields) > 1 && strings.EqualFold(fields[0], "Bearer") && strings.HasPrefix(fields[1], "aru1_") {
					ctx.Response().Header().Set("Cache-Control", "no-store")
					ctx.Response().Header().Set("WWW-Authenticate", "Bearer")
					if _, err := ensureRequestID(ctx); err != nil {
						return err
					}
					return writeError(ctx, http.StatusUnauthorized, "unauthenticated", "run credential is not accepted on this route")
				}
			}
		}
		return binding.handler(ctx)
	}
}
