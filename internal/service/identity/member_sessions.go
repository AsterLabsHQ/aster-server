package identity

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"net/http"
	"strings"
	"time"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	identitybiz "github.com/AsterLabsHQ/aster-server/internal/biz/identity"
)

// SessionCookieName selects the secure cookie name outside plain HTTP.
func SessionCookieName(secureCookies bool) string {
	if secureCookies {
		return "__Host-ones_session"
	}
	return "ones_session"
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

// ReadMemberSession normalizes invalid cookie tokens for both session endpoints and the HTTP guard.
func ReadMemberSession(ctx context.Context, service identitybiz.Repo, tenantID, raw string) (identitybiz.MemberSession, error) {
	if service == nil || tenantID == "" || len(raw) > 128 || !strings.HasPrefix(raw, identitybiz.MemberSessionTokenPrefix) {
		return identitybiz.MemberSession{}, ErrUnauthenticated
	}
	session, err := service.ResolveMemberSession(ctx, tenantID, raw)
	if public, ok := errs.As(err); ok && public.Status == http.StatusUnauthorized {
		return identitybiz.MemberSession{}, ErrUnauthenticated
	}
	return session, err
}

func (h *Handler) memberSession(ctx kratoshttp.Context) error {
	requestID, err := h.authResponseHeaders(ctx)
	if err != nil {
		return h.hooks.ReportError(ctx, requestID, err)
	}
	site, err := h.organizationSite(ctx)
	if err != nil {
		return h.hooks.ReportError(ctx, requestID, err)
	}
	cookies := ctx.Request().CookiesNamed(SessionCookieName(h.secureCookies))
	if len(cookies) != 1 || len(ctx.Header().Values("Authorization")) != 0 {
		return h.hooks.WriteError(ctx, http.StatusUnauthorized, "unauthenticated", "a valid member session cookie is required")
	}
	session, err := ReadMemberSession(ctx, h.service, site.TenantID, cookies[0].Value)
	if errors.Is(err, ErrUnauthenticated) {
		return h.hooks.WriteError(ctx, http.StatusUnauthorized, "unauthenticated", "a valid member session cookie is required")
	}
	if err != nil {
		return h.hooks.ReportError(ctx, requestID, err)
	}
	h.hooks.ObserveMember(ctx, session.TenantID, session.MemberID)
	return writeMemberSession(ctx, session, cookies[0].Value)
}

func writeMemberSession(ctx kratoshttp.Context, session identitybiz.MemberSession, token string) error {
	return ctx.JSON(http.StatusOK, struct {
		identitybiz.MemberSession
		CSRFToken string `json:"csrfToken"`
	}{MemberSession: session, CSRFToken: MemberSessionCSRF(token)})
}

func (h *Handler) renewMemberSession(ctx kratoshttp.Context) error {
	requestID, err := h.authResponseHeaders(ctx)
	if err != nil {
		return h.hooks.ReportError(ctx, requestID, err)
	}
	site, err := h.organizationSite(ctx)
	if err != nil {
		return h.hooks.ReportError(ctx, requestID, err)
	}
	cookies := ctx.Request().CookiesNamed(SessionCookieName(h.secureCookies))
	if len(cookies) != 1 || len(ctx.Header().Values("Authorization")) != 0 {
		return h.hooks.WriteError(ctx, http.StatusUnauthorized, "unauthenticated", "a valid member session cookie is required")
	}
	token := cookies[0].Value
	session, err := ReadMemberSession(ctx, h.service, site.TenantID, token)
	if err == nil {
		h.hooks.ObserveMember(ctx, session.TenantID, session.MemberID)
		if !ValidSessionCSRF(ctx.Request(), token) {
			return h.hooks.WriteError(ctx, http.StatusForbidden, "csrf_token_required", "supply the current session CSRF token")
		}
		session, err = h.service.RenewMemberSession(ctx, site.TenantID, token)
		if public, ok := errs.As(err); ok && public.Status == http.StatusUnauthorized {
			err = ErrUnauthenticated
		}
	}
	if errors.Is(err, ErrUnauthenticated) {
		return h.hooks.WriteError(ctx, http.StatusUnauthorized, "unauthenticated", "a valid member session cookie is required")
	}
	if err != nil {
		return h.hooks.ReportError(ctx, requestID, err)
	}
	h.setMemberCookie(ctx, SessionCookieName(h.secureCookies), token, session.ExpiresAt)
	return writeMemberSession(ctx, session, token)
}

func (h *Handler) activeMemberSessions(ctx kratoshttp.Context, actor authz.Subject, requestID, token string) error {
	items, err := h.service.ActiveMemberSessions(ctx, actor, token)
	if err != nil {
		return h.hooks.ReportError(ctx, requestID, err)
	}
	return listItems(ctx, items)
}

func (h *Handler) endMemberSession(ctx kratoshttp.Context, actor authz.Subject, requestID, token string) error {
	if err := h.service.EndMemberSession(ctx, actor, token, ctx.Vars().Get("sessionId")); err != nil {
		return h.hooks.ReportError(ctx, requestID, err)
	}
	ctx.Response().WriteHeader(http.StatusNoContent)
	return nil
}

func (h *Handler) endOtherMemberSessions(ctx kratoshttp.Context, actor authz.Subject, requestID, token string) error {
	if err := h.service.EndOtherMemberSessions(ctx, actor, token); err != nil {
		return h.hooks.ReportError(ctx, requestID, err)
	}
	ctx.Response().WriteHeader(http.StatusNoContent)
	return nil
}

func (h *Handler) logoutMemberSession(ctx kratoshttp.Context) error {
	requestID, err := h.authResponseHeaders(ctx)
	if err != nil {
		return h.hooks.ReportError(ctx, requestID, err)
	}
	site, err := h.organizationSite(ctx)
	if err != nil {
		return h.hooks.ReportError(ctx, requestID, err)
	}
	cookies := ctx.Request().CookiesNamed(SessionCookieName(h.secureCookies))
	if len(cookies) > 1 || len(ctx.Header().Values("Authorization")) != 0 {
		return h.hooks.WriteError(ctx, http.StatusUnauthorized, "unauthenticated", "use the current member session cookie")
	}
	if len(cookies) == 1 {
		token := cookies[0].Value
		session, err := ReadMemberSession(ctx, h.service, site.TenantID, token)
		if err == nil {
			h.hooks.ObserveMember(ctx, session.TenantID, session.MemberID)
			if !ValidSessionCSRF(ctx.Request(), token) {
				return h.hooks.WriteError(ctx, http.StatusForbidden, "csrf_token_required", "supply the current session CSRF token")
			}
			if err := h.service.RevokeMemberSession(ctx, site.TenantID, token); err != nil {
				return h.hooks.ReportError(ctx, requestID, err)
			}
		} else if errors.Is(err, ErrUnauthenticated) {
			return h.hooks.WriteError(ctx, http.StatusUnauthorized, "unauthenticated", "use the current member session cookie")
		} else {
			return h.hooks.ReportError(ctx, requestID, err)
		}
	}
	h.setMemberCookie(ctx, SessionCookieName(h.secureCookies), "", time.Unix(1, 0))
	ctx.Response().WriteHeader(http.StatusNoContent)
	return nil
}
