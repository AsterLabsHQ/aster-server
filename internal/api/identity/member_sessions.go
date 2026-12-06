package identity

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"mime"
	"net/http"
	"strconv"
	"strings"
	"time"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"

	domain "ones.local/backend/internal/domain/identity"
	"ones.local/backend/internal/memberoidc"
	"ones.local/backend/internal/platform/errs"
)

// MemberOIDC supplies verified identity and provider session claims.
type MemberOIDC interface {
	Issuer() string
	AuthorizationURL(state, nonce, pkceVerifier string) string
	Exchange(ctx context.Context, code, nonce, pkceVerifier string) (memberoidc.Identity, error)
	VerifyLogout(ctx context.Context, logoutToken string) (memberoidc.Logout, error)
}

const MemberOIDCCallbackPath = "/open/v1/auth/oidc/callback"

// SessionCookieName selects the secure cookie name outside plain HTTP.
func SessionCookieName(secureCookies bool) string {
	if secureCookies {
		return "__Host-ones_session"
	}
	return "ones_session"
}

func (h *Handler) loginCookieName() string {
	if h.secureCookies {
		return "__Host-ones_oidc_browser"
	}
	return "ones_oidc_browser"
}

func (h *Handler) setMemberCookie(ctx kratoshttp.Context, name, value string, expires time.Time) {
	cookie := &http.Cookie{Name: name, Value: value, Path: "/", HttpOnly: true, Secure: h.secureCookies,
		SameSite: http.SameSiteLaxMode, Expires: expires}
	if value == "" {
		cookie.MaxAge = -1
	}
	http.SetCookie(ctx.Response(), cookie)
}

// MemberSessionCSRF derives the token required by browser-session mutations.
func MemberSessionCSRF(token string) string {
	mac := hmac.New(sha256.New, []byte(token))
	mac.Write([]byte("ones-session-csrf-v1"))
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

// ValidSessionCSRF requires exactly one CSRF header matching the session.
func ValidSessionCSRF(request *http.Request, sessionToken string) bool {
	values := request.Header.Values("X-CSRF-Token")
	return len(values) == 1 && hmac.Equal([]byte(values[0]), []byte(MemberSessionCSRF(sessionToken)))
}

func (h *Handler) authResponseHeaders(ctx kratoshttp.Context) (string, error) {
	headers := ctx.Response().Header()
	headers.Set("Cache-Control", "no-store")
	headers.Set("Referrer-Policy", "no-referrer")
	headers.Set("Pragma", "no-cache")
	return h.hooks.RequestID(ctx)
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

func (h *Handler) memberLoginFailure(ctx kratoshttp.Context, status int, code, message string) error {
	if memberLoginBrowserNavigation(ctx.Request()) {
		h.hooks.ObserveErrorCode(ctx, code)
		switch code {
		case "member_login_unavailable":
			return memberLoginRedirect(ctx, "/?login=unavailable")
		case "member_identity_not_bound":
			return memberLoginRedirect(ctx, "/?login=unbound")
		default:
			return memberLoginRedirect(ctx, "/?login=failed")
		}
	}
	return h.hooks.WriteError(ctx, status, code, message)
}

func (h *Handler) memberLoginError(ctx kratoshttp.Context, requestID string, err error) error {
	if public, ok := errs.As(err); ok && public.Status < 500 && memberLoginBrowserNavigation(ctx.Request()) {
		return h.memberLoginFailure(ctx, public.Status, public.Code, public.Message)
	}
	return h.hooks.ReportError(ctx, requestID, err)
}

func (h *Handler) startMemberLogin(ctx kratoshttp.Context) error {
	requestID, err := h.authResponseHeaders(ctx)
	if err != nil {
		return h.hooks.ReportError(ctx, requestID, err)
	}
	if h.memberOIDC == nil {
		return h.memberLoginFailure(ctx, http.StatusServiceUnavailable, "member_login_unavailable", "member login is not configured")
	}
	tenants := ctx.Request().URL.Query()["tenantId"]
	if len(tenants) != 1 || !h.hooks.ValidIdentifier(tenants[0]) {
		return h.memberLoginFailure(ctx, http.StatusBadRequest, "invalid_identifier", "supply one tenantId")
	}
	if h.service == nil {
		return h.hooks.ReportError(ctx, requestID, errNotConfigured)
	}
	attempt, err := h.service.StartMemberLogin(ctx, tenants[0], h.memberOIDC.Issuer())
	if err != nil {
		return h.memberLoginError(ctx, requestID, err)
	}
	h.setMemberCookie(ctx, h.loginCookieName(), attempt.BrowserToken, attempt.ExpiresAt)
	ctx.Response().Header().Set("Location", h.memberOIDC.AuthorizationURL(attempt.State, attempt.Nonce, attempt.PKCEVerifier))
	ctx.Response().WriteHeader(http.StatusFound)
	return nil
}

func (h *Handler) completeMemberLogin(ctx kratoshttp.Context) error {
	requestID, err := h.authResponseHeaders(ctx)
	if err != nil {
		return h.hooks.ReportError(ctx, requestID, err)
	}
	if h.memberOIDC == nil {
		return h.memberLoginFailure(ctx, http.StatusServiceUnavailable, "member_login_unavailable", "member login is not configured")
	}
	query := ctx.Request().URL.Query()
	states, codes := query["state"], query["code"]
	cookies := ctx.Request().CookiesNamed(h.loginCookieName())
	if len(states) != 1 || states[0] == "" || len(states[0]) > 128 || len(codes) != 1 || codes[0] == "" || len(codes[0]) > 8192 || len(cookies) != 1 ||
		query.Has("error") {
		return h.memberLoginFailure(ctx, http.StatusBadRequest, "invalid_member_login", "restart member login to get a new authorization response")
	}
	if h.service == nil {
		return h.hooks.ReportError(ctx, requestID, errNotConfigured)
	}
	challenge, err := h.service.ConsumeMemberLogin(ctx, states[0], cookies[0].Value)
	if err != nil {
		return h.memberLoginError(ctx, requestID, err)
	}
	h.setMemberCookie(ctx, h.loginCookieName(), "", time.Unix(1, 0))
	if challenge.Issuer != h.memberOIDC.Issuer() {
		return h.memberLoginFailure(ctx, http.StatusUnauthorized, "invalid_member_login", "restart member login to use the current identity provider")
	}
	if issuers := query["iss"]; len(issuers) != 0 && (len(issuers) != 1 || issuers[0] != challenge.Issuer) {
		return h.memberLoginFailure(ctx, http.StatusUnauthorized, "invalid_member_login", "the authorization issuer does not match the login request")
	}
	identity, err := h.memberOIDC.Exchange(ctx, codes[0], challenge.Nonce, challenge.PKCEVerifier)
	if err != nil {
		return h.memberLoginFailure(ctx, http.StatusUnauthorized, "invalid_member_login", "the identity provider response could not be verified")
	}
	provider := domain.MemberSessionProvider{ClientID: identity.ClientID, SessionID: identity.SessionID}
	credential, err := h.service.CreateMemberSession(ctx, challenge.TenantID, challenge.Issuer, identity.Subject, provider)
	if err != nil {
		return h.memberLoginError(ctx, requestID, err)
	}
	h.hooks.ObserveMember(ctx, credential.TenantID, credential.MemberID)
	h.setMemberCookie(ctx, SessionCookieName(h.secureCookies), credential.Token, credential.ExpiresAt)
	if memberLoginBrowserNavigation(ctx.Request()) {
		return memberLoginRedirect(ctx, "/")
	}
	ctx.Response().WriteHeader(http.StatusNoContent)
	return nil
}

// ReadMemberSession normalizes invalid cookie tokens for both session endpoints and the HTTP guard.
func ReadMemberSession(ctx context.Context, service Service, raw string) (domain.MemberSession, error) {
	if service == nil || len(raw) > 128 || !strings.HasPrefix(raw, domain.MemberSessionTokenPrefix) {
		return domain.MemberSession{}, ErrUnauthenticated
	}
	session, err := service.ResolveMemberSession(ctx, raw)
	if public, ok := errs.As(err); ok && public.Status == http.StatusUnauthorized {
		return domain.MemberSession{}, ErrUnauthenticated
	}
	return session, err
}

func (h *Handler) memberSession(ctx kratoshttp.Context) error {
	requestID, err := h.authResponseHeaders(ctx)
	if err != nil {
		return h.hooks.ReportError(ctx, requestID, err)
	}
	cookies := ctx.Request().CookiesNamed(SessionCookieName(h.secureCookies))
	if len(cookies) != 1 || len(ctx.Header().Values("Authorization")) != 0 {
		return h.hooks.WriteError(ctx, http.StatusUnauthorized, "unauthenticated", "a valid member session cookie is required")
	}
	session, err := ReadMemberSession(ctx, h.service, cookies[0].Value)
	if errors.Is(err, ErrUnauthenticated) {
		return h.hooks.WriteError(ctx, http.StatusUnauthorized, "unauthenticated", "a valid member session cookie is required")
	}
	if err != nil {
		return h.hooks.ReportError(ctx, requestID, err)
	}
	h.hooks.ObserveMember(ctx, session.TenantID, session.MemberID)
	return ctx.JSON(http.StatusOK, struct {
		domain.MemberSession
		CSRFToken string `json:"csrfToken"`
	}{MemberSession: session, CSRFToken: MemberSessionCSRF(cookies[0].Value)})
}

func (h *Handler) logoutMemberSession(ctx kratoshttp.Context) error {
	requestID, err := h.authResponseHeaders(ctx)
	if err != nil {
		return h.hooks.ReportError(ctx, requestID, err)
	}
	cookies := ctx.Request().CookiesNamed(SessionCookieName(h.secureCookies))
	if len(cookies) > 1 || len(ctx.Header().Values("Authorization")) != 0 {
		return h.hooks.WriteError(ctx, http.StatusUnauthorized, "unauthenticated", "use the current member session cookie")
	}
	if len(cookies) == 1 {
		token := cookies[0].Value
		session, err := ReadMemberSession(ctx, h.service, token)
		if err == nil {
			h.hooks.ObserveMember(ctx, session.TenantID, session.MemberID)
			if !ValidSessionCSRF(ctx.Request(), token) {
				return h.hooks.WriteError(ctx, http.StatusForbidden, "csrf_token_required", "supply the current session CSRF token")
			}
			if err := h.service.RevokeMemberSession(ctx, token); err != nil {
				return h.hooks.ReportError(ctx, requestID, err)
			}
		} else if !errors.Is(err, ErrUnauthenticated) {
			return h.hooks.ReportError(ctx, requestID, err)
		}
	}
	h.setMemberCookie(ctx, SessionCookieName(h.secureCookies), "", time.Unix(1, 0))
	ctx.Response().WriteHeader(http.StatusNoContent)
	return nil
}
