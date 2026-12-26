package identity

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"net/http"
	"time"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"

	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	identitybiz "github.com/AsterLabsHQ/aster-server/internal/biz/identity"
)

func AccountSessionCookieName(secure bool) string {
	if secure {
		return "__Host-ones_account_session"
	}
	return "ones_account_session"
}

func AccountSessionCSRF(raw string) string {
	mac := hmac.New(sha256.New, []byte(raw))
	mac.Write([]byte("ones-account-session-csrf-v1"))
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

// AccountSessionToken selects only the account cookie, even on a shared host.
func AccountSessionToken(request *http.Request, secure, write bool) (string, error) {
	cookies := request.CookiesNamed(AccountSessionCookieName(secure))
	if len(cookies) != 1 || len(request.Header.Values("Authorization")) != 0 {
		return "", ErrUnauthenticated
	}
	raw := cookies[0].Value
	if write {
		values := request.Header.Values("X-CSRF-Token")
		if len(values) != 1 || !hmac.Equal([]byte(values[0]), []byte(AccountSessionCSRF(raw))) {
			return "", errs.Forbidden("csrf_token_required", "supply the current account session CSRF token")
		}
	}
	return raw, nil
}

func (h *Handler) accountCredential(ctx kratoshttp.Context, write bool) (string, string, error) {
	requestID, raw, _, err := h.accountSiteCredential(ctx, write)
	return requestID, raw, err
}

func (h *Handler) accountSiteCredential(ctx kratoshttp.Context, write bool) (string, string, Site, error) {
	requestID, err := h.authResponseHeaders(ctx)
	if err != nil {
		return requestID, "", Site{}, err
	}
	site, err := h.accountSite(ctx)
	if err != nil {
		return requestID, "", Site{}, err
	}
	if h.service == nil {
		return requestID, "", Site{}, errNotConfigured
	}
	raw, err := AccountSessionToken(ctx.Request(), h.secureCookies, write)
	return requestID, raw, site, err
}

func (h *Handler) openAccountSession(ctx kratoshttp.Context, credential identitybiz.AccountSessionCredential) error {
	h.setMemberCookie(ctx, AccountSessionCookieName(h.secureCookies), credential.Token, credential.ExpiresAt)
	ctx.Response().WriteHeader(http.StatusNoContent)
	return nil
}

func (h *Handler) accountLogin(ctx kratoshttp.Context) error {
	requestID, err := h.publicAuth(ctx)
	if err != nil {
		return h.hooks.ReportError(ctx, requestID, err)
	}
	site, err := h.accountSite(ctx)
	if err != nil {
		return h.hooks.ReportError(ctx, requestID, err)
	}
	input, ok := readJSON[identitybiz.PasswordLoginInput](h, ctx)
	if !ok {
		return nil
	}
	if !h.rateLimiter.allowLogin(identitybiz.PasswordRateLimitKey("", input.Login)) {
		return h.hooks.ReportError(ctx, requestID, authRateExceeded())
	}
	account, member, err := h.service.AccountPasswordLogin(ctx, site.TenantID, input)
	if err != nil {
		return h.hooks.ReportError(ctx, requestID, err)
	}
	if member != nil {
		h.setMemberCookie(ctx, SessionCookieName(h.secureCookies), member.Token, member.ExpiresAt)
	}
	return h.openAccountSession(ctx, account)
}

func (h *Handler) accountSession(ctx kratoshttp.Context) error {
	requestID, raw, err := h.accountCredential(ctx, false)
	if err != nil {
		return h.hooks.ReportError(ctx, requestID, err)
	}
	session, err := h.service.ResolveAccountSession(ctx, raw)
	if err != nil {
		return h.hooks.ReportError(ctx, requestID, err)
	}
	return writeAccountSession(ctx, session, raw)
}

func (h *Handler) renewAccountSession(ctx kratoshttp.Context) error {
	requestID, raw, err := h.accountCredential(ctx, true)
	if err != nil {
		return h.hooks.ReportError(ctx, requestID, err)
	}
	session, err := h.service.RenewAccountSession(ctx, raw)
	if err != nil {
		return h.hooks.ReportError(ctx, requestID, err)
	}
	h.setMemberCookie(ctx, AccountSessionCookieName(h.secureCookies), raw, session.ExpiresAt)
	return writeAccountSession(ctx, session, raw)
}

func writeAccountSession(ctx kratoshttp.Context, session identitybiz.AccountSession, raw string) error {
	return ctx.JSON(http.StatusOK, struct {
		identitybiz.AccountSession
		CSRFToken string `json:"csrfToken"`
	}{AccountSession: session, CSRFToken: AccountSessionCSRF(raw)})
}

func (h *Handler) logoutAccountSession(ctx kratoshttp.Context) error {
	requestID, raw, err := h.accountCredential(ctx, true)
	if err != nil {
		return h.hooks.ReportError(ctx, requestID, err)
	}
	if err = h.service.RevokeAccountSession(ctx, raw); err != nil {
		return h.hooks.ReportError(ctx, requestID, err)
	}
	h.setMemberCookie(ctx, AccountSessionCookieName(h.secureCookies), "", time.Unix(1, 0))
	ctx.Response().WriteHeader(http.StatusNoContent)
	return nil
}

type accountOrganizationView struct {
	Slug string `json:"slug"`
	Name string `json:"name"`
	URL  string `json:"url"`
}

func (h *Handler) accountOrganizations(ctx kratoshttp.Context) error {
	requestID, raw, err := h.accountCredential(ctx, false)
	if err != nil {
		return h.hooks.ReportError(ctx, requestID, err)
	}
	organizations, err := h.service.AccountOrganizations(ctx, raw)
	if err != nil {
		return h.hooks.ReportError(ctx, requestID, err)
	}
	items := make([]accountOrganizationView, 0, len(organizations))
	for _, org := range organizations {
		origin, err := h.hooks.OrganizationOrigin(org.Slug)
		if err != nil {
			return h.hooks.ReportError(ctx, requestID, err)
		}
		if origin != h.hooks.AccountOrigin {
			origin += organizationEnterPath
		}
		items = append(items, accountOrganizationView{Slug: org.Slug, Name: org.Name, URL: origin})
	}
	return listItems(ctx, items)
}

func (h *Handler) accountSignInOptions(ctx kratoshttp.Context) error {
	requestID, err := h.authResponseHeaders(ctx)
	if err != nil {
		return h.hooks.ReportError(ctx, requestID, err)
	}
	site, err := h.accountSite(ctx)
	if err == nil && h.service == nil {
		err = errNotConfigured
	}
	if err != nil {
		return h.hooks.ReportError(ctx, requestID, err)
	}
	options, err := h.service.AccountSignInOptions(ctx, site.Single)
	if err != nil {
		return h.hooks.ReportError(ctx, requestID, err)
	}
	return ctx.JSON(http.StatusOK, options)
}

func (h *Handler) platformSettings(ctx kratoshttp.Context) error {
	requestID, raw, site, err := h.accountSiteCredential(ctx, false)
	if err != nil {
		return h.hooks.ReportError(ctx, requestID, err)
	}
	settings, err := h.service.PlatformSettings(ctx, raw, site.Single)
	if err != nil {
		return h.hooks.ReportError(ctx, requestID, err)
	}
	return ctx.JSON(http.StatusOK, settings)
}

func (h *Handler) updatePlatformSettings(ctx kratoshttp.Context) error {
	requestID, raw, _, err := h.accountSiteCredential(ctx, true)
	if err != nil {
		return h.hooks.ReportError(ctx, requestID, err)
	}
	input, ok := readJSON[identitybiz.PlatformSettings](h, ctx)
	if !ok {
		return nil
	}
	settings, err := h.service.UpdatePlatformSettings(ctx, raw, requestID, input)
	if err != nil {
		return h.hooks.ReportError(ctx, requestID, err)
	}
	return ctx.JSON(http.StatusOK, settings)
}

func (h *Handler) createAccountOrganization(ctx kratoshttp.Context) error {
	requestID, raw, site, err := h.accountSiteCredential(ctx, true)
	if err != nil {
		return h.hooks.ReportError(ctx, requestID, err)
	}
	input, ok := readJSON[identitybiz.CreateAccountOrganizationInput](h, ctx)
	if !ok {
		return nil
	}
	created, err := h.service.CreateAccountOrganization(ctx, raw, requestID, site.Single, input)
	if err != nil {
		return h.hooks.ReportError(ctx, requestID, err)
	}
	return ctx.JSON(http.StatusCreated, created)
}

func (h *Handler) changeAccountPassword(ctx kratoshttp.Context) error {
	requestID, raw, err := h.accountCredential(ctx, true)
	if err != nil {
		return h.hooks.ReportError(ctx, requestID, err)
	}
	if !h.rateLimiter.allowIP(ctx.Request(), h.trustedAuthProxyCIDRs) {
		return h.hooks.ReportError(ctx, requestID, authRateExceeded())
	}
	input, ok := readJSON[changePasswordRequest](h, ctx)
	if !ok {
		return nil
	}
	session, err := h.service.ResolveAccountSession(ctx, raw)
	if err != nil {
		return h.hooks.ReportError(ctx, requestID, err)
	}
	if !h.rateLimiter.allowLogin(passwordChangeRateLimitKey("", session.Login, "account:"+session.UserID)) {
		return h.hooks.ReportError(ctx, requestID, authRateExceeded())
	}
	credential, err := h.service.ChangeAccountPassword(ctx, raw, input.CurrentPassword, input.NewPassword)
	if err != nil {
		return h.hooks.ReportError(ctx, requestID, err)
	}
	return h.openAccountSession(ctx, credential)
}

func (h *Handler) inspectAccountPasswordSetup(ctx kratoshttp.Context) error {
	requestID, err := h.publicAuth(ctx)
	if err == nil {
		_, err = h.accountSite(ctx)
	}
	if err != nil {
		return h.hooks.ReportError(ctx, requestID, err)
	}
	input, ok := readJSON[struct {
		Token string `json:"token"`
	}](h, ctx)
	if !ok {
		return nil
	}
	invitation, err := h.service.AccountPasswordSetup(ctx, input.Token)
	if err != nil {
		return h.hooks.ReportError(ctx, requestID, err)
	}
	if !h.rateLimiter.allowLogin(identitybiz.PasswordRateLimitKey("", invitation.Login)) {
		return h.hooks.ReportError(ctx, requestID, authRateExceeded())
	}
	return ctx.JSON(http.StatusOK, invitation)
}

func (h *Handler) completeAccountPasswordSetup(ctx kratoshttp.Context) error {
	requestID, err := h.publicAuth(ctx)
	if err == nil {
		_, err = h.accountSite(ctx)
	}
	if err != nil {
		return h.hooks.ReportError(ctx, requestID, err)
	}
	input, ok := readJSON[passwordSetupRequest](h, ctx)
	if !ok {
		return nil
	}
	invitation, err := h.service.AccountPasswordSetup(ctx, input.Token)
	if err != nil {
		return h.hooks.ReportError(ctx, requestID, err)
	}
	if !h.rateLimiter.allowLogin(identitybiz.PasswordRateLimitKey("", invitation.Login)) {
		return h.hooks.ReportError(ctx, requestID, authRateExceeded())
	}
	credential, err := h.service.CompleteAccountPasswordSetup(ctx, input.Token, input.Password)
	if err != nil {
		return h.hooks.ReportError(ctx, requestID, err)
	}
	return h.openAccountSession(ctx, credential)
}
