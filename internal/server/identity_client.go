package server

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"

	pb "github.com/AsterLabsHQ/aster-proto/business/support/identity/v1"
	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	identitybiz "github.com/AsterLabsHQ/aster-server/internal/biz/identity"
	openplatformbiz "github.com/AsterLabsHQ/aster-server/internal/biz/openplatform"
	"github.com/AsterLabsHQ/aster-server/internal/infra/discovery"
	"github.com/AsterLabsHQ/aster-server/internal/server/httpbase"
	identityapi "github.com/AsterLabsHQ/aster-server/internal/service/identity"
)

var errIdentityUnavailable = errors.New("identity service unavailable")

// Other services resolve credentials over internal RPC or the static
// /me contract. Only send the selected credential. Never follow redirects,
// trust actor headers or cache a previously authenticated subject.
type identityClient struct {
	rpc       *discovery.Pool[pb.IdentityClient]
	origin    *url.URL
	transport http.RoundTripper
}

func (c *identityClient) authenticate(ctx context.Context, request *http.Request, tenantID string, secure bool) (authenticatedHTTPRequest, error) {
	var auth authenticatedHTTPRequest
	var token string
	switch values := request.Header.Values("Authorization"); len(values) {
	case 0:
		cookies := request.CookiesNamed(identityapi.SessionCookieName(secure))
		if len(cookies) != 1 || len(cookies[0].Value) > 128 || !strings.HasPrefix(cookies[0].Value, identitybiz.MemberSessionTokenPrefix) {
			return auth, identityapi.ErrUnauthenticated
		}
		auth.credential = authz.CredentialMemberSession
		auth.sessionToken = cookies[0].Value
	case 1:
		var scheme string
		scheme, token, _ = strings.Cut(values[0], " ")
		if !strings.EqualFold(scheme, "Bearer") {
			return auth, identityapi.ErrUnauthenticated
		}
		switch {
		case strings.HasPrefix(token, identitybiz.MemberAccessTokenPrefix):
			auth.credential = authz.CredentialMemberToken
		case strings.HasPrefix(token, openplatformbiz.ApplicationTokenPrefix):
			auth.credential = authz.CredentialInstallationToken
		default:
			return auth, identityapi.ErrUnauthenticated
		}
	default:
		return auth, identityapi.ErrUnauthenticated
	}
	if c.rpc != nil {
		sub, err := c.resolveRPC(ctx, request.Host, auth.sessionToken, token)
		if err != nil {
			return auth, err
		}
		if sub.GetTenantId() != tenantID {
			return auth, identityapi.ErrUnauthenticated
		}
		if auth.credential == authz.CredentialInstallationToken {
			app := sub.GetInstallation()
			return installationAuth(auth, tenantID, app.GetApplicationId(), app.GetInstallationId(), token)
		}
		return memberAuth(auth, tenantID, sub.GetMemberId())
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.origin.JoinPath("/open/v1/me").String(), nil)
	if err != nil {
		return auth, errIdentityUnavailable
	}
	req.Host = request.Host
	httpbase.SetUpstreamContext(ctx, req.Header)
	if auth.sessionToken != "" {
		req.AddCookie(&http.Cookie{Name: identityapi.SessionCookieName(secure), Value: auth.sessionToken})
	} else {
		req.Header.Set("Authorization", request.Header.Get("Authorization"))
	}
	resp, err := c.transport.RoundTrip(req)
	if err != nil {
		if ctx.Err() != nil {
			return auth, ctx.Err()
		}
		return auth, errIdentityUnavailable
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusUnauthorized, http.StatusForbidden:
		return auth, identityapi.ErrUnauthenticated
	case http.StatusGatewayTimeout:
		return auth, context.DeadlineExceeded
	case http.StatusOK:
	default:
		return auth, errIdentityUnavailable
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxJSONBody+1))
	if ctx.Err() != nil {
		return auth, ctx.Err()
	}
	if err != nil || len(body) > maxJSONBody {
		return auth, errIdentityUnavailable
	}
	if auth.credential == authz.CredentialInstallationToken {
		var app openplatformbiz.ApplicationIdentity
		if json.Unmarshal(body, &app) != nil || app.Kind != "application" {
			return auth, errIdentityUnavailable
		}
		if app.TenantID != tenantID {
			return auth, identityapi.ErrUnauthenticated
		}
		return installationAuth(auth, tenantID, app.ApplicationID, app.InstallationID, token)
	}
	var member identitybiz.Member
	if json.Unmarshal(body, &member) != nil {
		return auth, errIdentityUnavailable
	}
	return memberAuth(auth, tenantID, member.ID)
}

func memberAuth(auth authenticatedHTTPRequest, tenantID, id string) (authenticatedHTTPRequest, error) {
	subject, err := authz.NewMemberSubject(tenantID, id)
	if err != nil {
		return auth, errIdentityUnavailable
	}
	auth.subject = subject
	return auth, nil
}

func installationAuth(auth authenticatedHTTPRequest, tenantID, appID, installationID, token string) (authenticatedHTTPRequest, error) {
	var err error
	auth.subject, err = authz.NewInstallationSubject(tenantID, appID, installationID)
	if err == nil {
		auth.bearer, err = authz.NewInstallationBearer(auth.subject, sha256.Sum256([]byte(token)))
	}
	if err != nil {
		return auth, errIdentityUnavailable
	}
	return auth, nil
}
