package api

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"mime"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"
	"ones.local/backend/internal/memberoidc"
	"ones.local/backend/internal/store"
)

// MemberOIDC supplies verified identity and provider session claims.
type MemberOIDC interface {
	Issuer() string
	AuthorizationURL(state, nonce, pkceVerifier string) string
	Exchange(ctx context.Context, code, nonce, pkceVerifier string) (memberoidc.Identity, error)
	VerifyLogout(ctx context.Context, logoutToken string) (memberoidc.Logout, error)
}

const MemberOIDCCallbackPath = "/open/v1/auth/oidc/callback"

func (s service) sessionCookieName() string {
	if s.secureCookies {
		return "__Host-ones_session"
	}
	return "ones_session"
}

func (s service) loginCookieName() string {
	if s.secureCookies {
		return "__Host-ones_oidc_browser"
	}
	return "ones_oidc_browser"
}

func (s service) setMemberCookie(ctx kratoshttp.Context, name, value string, expires time.Time) {
	cookie := &http.Cookie{Name: name, Value: value, Path: "/", HttpOnly: true, Secure: s.secureCookies,
		SameSite: http.SameSiteLaxMode, Expires: expires}
	if value == "" {
		cookie.MaxAge = -1
	}
	http.SetCookie(ctx.Response(), cookie)
}

func memberSessionCSRF(token string) string {
	mac := hmac.New(sha256.New, []byte(token))
	mac.Write([]byte("ones-session-csrf-v1"))
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

func validSessionCSRF(request *http.Request, sessionToken string) bool {
	values := request.Header.Values("X-CSRF-Token")
	return len(values) == 1 && hmac.Equal([]byte(values[0]), []byte(memberSessionCSRF(sessionToken)))
}

func isReadMethod(method string) bool {
	return method == http.MethodGet || method == http.MethodHead || method == http.MethodOptions
}

func anonymousDemoMutationAllowed(request *http.Request) bool {
	origins := request.Header.Values("Origin")
	if len(origins) == 0 {
		return request.Header.Get("Sec-Fetch-Site") != "cross-site"
	}
	if len(origins) != 1 {
		return false
	}
	origin, err := url.Parse(origins[0])
	if err != nil || (origin.Scheme != "http" && origin.Scheme != "https") || origin.User != nil ||
		origin.Path != "" || origin.RawQuery != "" || origin.Fragment != "" {
		return false
	}
	host := origin.Hostname()
	return strings.EqualFold(host, "localhost") || net.ParseIP(host).IsLoopback()
}

func authResponseHeaders(ctx kratoshttp.Context) (string, error) {
	headers := ctx.Response().Header()
	headers.Set("Cache-Control", "no-store")
	headers.Set("Referrer-Policy", "no-referrer")
	headers.Set("Pragma", "no-cache")
	return ensureRequestID(ctx)
}

func memberLoginBrowserNavigation(request *http.Request) bool {
	for _, value := range request.Header.Values("Accept") {
		for _, part := range strings.Split(value, ",") {
			mediaType, params, err := mime.ParseMediaType(strings.TrimSpace(part))
			if err != nil || mediaType != "text/html" {
				continue
			}
			if quality, exists := params["q"]; exists {
				weight, err := strconv.ParseFloat(quality, 64)
				if err != nil || !(weight > 0 && weight <= 1) {
					continue
				}
			}
			return true
		}
	}
	return false
}

func memberLoginRedirect(ctx kratoshttp.Context, location string) error {
	ctx.Response().Header().Set("Location", location)
	ctx.Response().WriteHeader(http.StatusSeeOther)
	return nil
}

func memberLoginFailure(ctx kratoshttp.Context, status int, code, message string) error {
	if memberLoginBrowserNavigation(ctx.Request()) {
		captureAccessLogErrorCode(ctx, code)
		switch code {
		case "member_login_unavailable":
			return memberLoginRedirect(ctx, "/?login=unavailable")
		case "member_identity_not_bound":
			return memberLoginRedirect(ctx, "/?login=unbound")
		default:
			return memberLoginRedirect(ctx, "/?login=failed")
		}
	}
	return writeError(ctx, status, code, message)
}

func (s service) memberLoginStoreError(ctx kratoshttp.Context, requestID string, err error) error {
	var domain *store.Error
	if memberLoginBrowserNavigation(ctx.Request()) && errors.As(err, &domain) && domain.Status < 500 {
		return memberLoginFailure(ctx, domain.Status, domain.Code, domain.Message)
	}
	return s.storeError(ctx, requestID, err)
}

func (s service) startMemberLogin(ctx kratoshttp.Context) error {
	requestID, err := authResponseHeaders(ctx)
	if err != nil {
		return s.storeError(ctx, requestID, err)
	}
	if s.memberOIDC == nil {
		return memberLoginFailure(ctx, http.StatusServiceUnavailable, "member_login_unavailable", "member login is not configured")
	}
	tenants := ctx.Request().URL.Query()["tenantId"]
	if len(tenants) != 1 || !validIdentifier(tenants[0]) {
		return memberLoginFailure(ctx, http.StatusBadRequest, "invalid_identifier", "supply one tenantId")
	}
	attempt, err := s.storage.StartMemberLogin(ctx, tenants[0], s.memberOIDC.Issuer())
	if err != nil {
		return s.memberLoginStoreError(ctx, requestID, err)
	}
	s.setMemberCookie(ctx, s.loginCookieName(), attempt.BrowserToken, attempt.ExpiresAt)
	ctx.Response().Header().Set("Location", s.memberOIDC.AuthorizationURL(attempt.State, attempt.Nonce, attempt.PKCEVerifier))
	ctx.Response().WriteHeader(http.StatusFound)
	return nil
}

func (s service) completeMemberLogin(ctx kratoshttp.Context) error {
	requestID, err := authResponseHeaders(ctx)
	if err != nil {
		return s.storeError(ctx, requestID, err)
	}
	if s.memberOIDC == nil {
		return memberLoginFailure(ctx, http.StatusServiceUnavailable, "member_login_unavailable", "member login is not configured")
	}
	query := ctx.Request().URL.Query()
	states, codes := query["state"], query["code"]
	cookies := ctx.Request().CookiesNamed(s.loginCookieName())
	if len(states) != 1 || states[0] == "" || len(states[0]) > 128 || len(codes) != 1 || codes[0] == "" || len(codes[0]) > 8192 || len(cookies) != 1 ||
		query.Has("error") {
		return memberLoginFailure(ctx, http.StatusBadRequest, "invalid_member_login", "restart member login to get a new authorization response")
	}
	challenge, err := s.storage.ConsumeMemberLogin(ctx, states[0], cookies[0].Value)
	if err != nil {
		return s.memberLoginStoreError(ctx, requestID, err)
	}
	s.setMemberCookie(ctx, s.loginCookieName(), "", time.Unix(1, 0))
	if challenge.Issuer != s.memberOIDC.Issuer() {
		return memberLoginFailure(ctx, http.StatusUnauthorized, "invalid_member_login", "restart member login to use the current identity provider")
	}
	if issuers := query["iss"]; len(issuers) != 0 && (len(issuers) != 1 || issuers[0] != challenge.Issuer) {
		return memberLoginFailure(ctx, http.StatusUnauthorized, "invalid_member_login", "the authorization issuer does not match the login request")
	}
	identity, err := s.memberOIDC.Exchange(ctx, codes[0], challenge.Nonce, challenge.PKCEVerifier)
	if err != nil {
		return memberLoginFailure(ctx, http.StatusUnauthorized, "invalid_member_login", "the identity provider response could not be verified")
	}
	provider := store.MemberSessionProvider{ClientID: identity.ClientID, SessionID: identity.SessionID}
	credential, err := s.storage.CreateMemberSession(ctx, challenge.TenantID, challenge.Issuer, identity.Subject, provider)
	if err != nil {
		return s.memberLoginStoreError(ctx, requestID, err)
	}
	captureAccessLogActor(ctx, store.Principal{TenantID: credential.TenantID, MemberID: credential.MemberID})
	s.setMemberCookie(ctx, s.sessionCookieName(), credential.Token, credential.ExpiresAt)
	if memberLoginBrowserNavigation(ctx.Request()) {
		return memberLoginRedirect(ctx, "/")
	}
	ctx.Response().WriteHeader(http.StatusNoContent)
	return nil
}

func (s service) readMemberSession(ctx context.Context, raw string) (store.MemberSession, error) {
	if len(raw) > 128 || !strings.HasPrefix(raw, store.MemberSessionTokenPrefix) {
		return store.MemberSession{}, errUnauthenticated
	}
	session, err := s.storage.ResolveMemberSession(ctx, raw)
	var domain *store.Error
	if errors.As(err, &domain) && domain.Status == http.StatusUnauthorized {
		return store.MemberSession{}, errUnauthenticated
	}
	return session, err
}

func (s service) memberSession(ctx kratoshttp.Context) error {
	requestID, err := authResponseHeaders(ctx)
	if err != nil {
		return s.storeError(ctx, requestID, err)
	}
	cookies := ctx.Request().CookiesNamed(s.sessionCookieName())
	if len(cookies) != 1 || len(ctx.Header().Values("Authorization")) != 0 {
		return writeError(ctx, http.StatusUnauthorized, "unauthenticated", "a valid member session cookie is required")
	}
	session, err := s.readMemberSession(ctx, cookies[0].Value)
	if errors.Is(err, errUnauthenticated) {
		return writeError(ctx, http.StatusUnauthorized, "unauthenticated", "a valid member session cookie is required")
	}
	if err != nil {
		return s.storeError(ctx, requestID, err)
	}
	captureAccessLogActor(ctx, store.Principal{TenantID: session.TenantID, MemberID: session.MemberID})
	return ctx.JSON(http.StatusOK, struct {
		store.MemberSession
		CSRFToken string `json:"csrfToken"`
	}{MemberSession: session, CSRFToken: memberSessionCSRF(cookies[0].Value)})
}

func (s service) logoutMemberSession(ctx kratoshttp.Context) error {
	requestID, err := authResponseHeaders(ctx)
	if err != nil {
		return s.storeError(ctx, requestID, err)
	}
	cookies := ctx.Request().CookiesNamed(s.sessionCookieName())
	if len(cookies) > 1 || len(ctx.Header().Values("Authorization")) != 0 {
		return writeError(ctx, http.StatusUnauthorized, "unauthenticated", "use the current member session cookie")
	}
	if len(cookies) == 1 {
		token := cookies[0].Value
		session, err := s.readMemberSession(ctx, token)
		if err == nil {
			captureAccessLogActor(ctx, store.Principal{TenantID: session.TenantID, MemberID: session.MemberID})
			if !validSessionCSRF(ctx.Request(), token) {
				return writeError(ctx, http.StatusForbidden, "csrf_token_required", "supply the current session CSRF token")
			}
			if err := s.storage.RevokeMemberSession(ctx, token); err != nil {
				return s.storeError(ctx, requestID, err)
			}
		} else if !errors.Is(err, errUnauthenticated) {
			return s.storeError(ctx, requestID, err)
		}
	}
	s.setMemberCookie(ctx, s.sessionCookieName(), "", time.Unix(1, 0))
	ctx.Response().WriteHeader(http.StatusNoContent)
	return nil
}
