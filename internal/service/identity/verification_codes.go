package identity

import (
	"net/http"
	"time"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"

	identitybiz "github.com/AsterLabsHQ/aster-server/internal/biz/identity"
)

// VerifyCookieName selects the browser-binding cookie for verification challenges.
func VerifyCookieName(secure bool) string {
	if secure {
		return "__Host-ones_verify"
	}
	return "ones_verify"
}

func (h *Handler) verifyCookieName() string {
	return VerifyCookieName(h.secureCookies)
}

func (h *Handler) verifyBrowserToken(request *http.Request) string {
	cookies := request.CookiesNamed(h.verifyCookieName())
	if len(cookies) != 1 {
		return ""
	}
	return cookies[0].Value
}

func (h *Handler) requestVerificationCode(ctx kratoshttp.Context) error {
	requestID, err := h.publicAuth(ctx)
	if err != nil {
		return h.hooks.ReportError(ctx, requestID, err)
	}
	site, err := h.accountSite(ctx)
	if err != nil {
		return h.hooks.ReportError(ctx, requestID, err)
	}
	input, ok := readJSON[identitybiz.RequestVerificationCodeInput](h, ctx)
	if !ok {
		return nil
	}
	input.SingleAddress = site.Single
	var accountToken string
	if input.Purpose == identitybiz.VerificationPurposeAddContact || input.Purpose == identitybiz.VerificationPurposeEmergency {
		accountToken, err = AccountSessionToken(ctx.Request(), h.secureCookies, true)
		if err != nil {
			return h.hooks.ReportError(ctx, requestID, err)
		}
	}
	challenge, err := h.service.RequestVerificationCode(ctx, accountToken, input)
	if err != nil {
		return h.hooks.ReportError(ctx, requestID, err)
	}
	h.setMemberCookie(ctx, h.verifyCookieName(), challenge.BrowserToken, challenge.ExpiresAt)
	return ctx.JSON(http.StatusAccepted, challenge)
}

func (h *Handler) accountLoginByCode(ctx kratoshttp.Context) error {
	requestID, err := h.publicAuth(ctx)
	if err != nil {
		return h.hooks.ReportError(ctx, requestID, err)
	}
	site, err := h.accountSite(ctx)
	if err != nil {
		return h.hooks.ReportError(ctx, requestID, err)
	}
	input, ok := readJSON[identitybiz.VerifyCodeInput](h, ctx)
	if !ok {
		return nil
	}
	account, member, err := h.service.AccountCodeLogin(ctx, site.TenantID, input.ChallengeID, input.Code, h.verifyBrowserToken(ctx.Request()))
	if err != nil {
		return h.hooks.ReportError(ctx, requestID, err)
	}
	h.setMemberCookie(ctx, h.verifyCookieName(), "", time.Unix(1, 0))
	if member != nil {
		h.setMemberCookie(ctx, SessionCookieName(h.secureCookies), member.Token, member.ExpiresAt)
	}
	return h.openAccountSession(ctx, account)
}

func (h *Handler) registerAccount(ctx kratoshttp.Context) error {
	requestID, err := h.publicAuth(ctx)
	if err != nil {
		return h.hooks.ReportError(ctx, requestID, err)
	}
	site, err := h.accountSite(ctx)
	if err != nil {
		return h.hooks.ReportError(ctx, requestID, err)
	}
	input, ok := readJSON[identitybiz.RegisterAccountInput](h, ctx)
	if !ok {
		return nil
	}
	credential, err := h.service.RegisterAccount(ctx, site.Single, input, h.verifyBrowserToken(ctx.Request()))
	if err != nil {
		return h.hooks.ReportError(ctx, requestID, err)
	}
	h.setMemberCookie(ctx, h.verifyCookieName(), "", time.Unix(1, 0))
	return h.openAccountSession(ctx, credential)
}

func (h *Handler) resetAccountPassword(ctx kratoshttp.Context) error {
	requestID, err := h.publicAuth(ctx)
	if err != nil {
		return h.hooks.ReportError(ctx, requestID, err)
	}
	if _, err = h.accountSite(ctx); err != nil {
		return h.hooks.ReportError(ctx, requestID, err)
	}
	input, ok := readJSON[identitybiz.ResetAccountPasswordInput](h, ctx)
	if !ok {
		return nil
	}
	credential, err := h.service.ResetAccountPassword(ctx, input.ChallengeID, input.Code, h.verifyBrowserToken(ctx.Request()), input.NewPassword)
	if err != nil {
		return h.hooks.ReportError(ctx, requestID, err)
	}
	h.setMemberCookie(ctx, h.verifyCookieName(), "", time.Unix(1, 0))
	return h.openAccountSession(ctx, credential)
}

func (h *Handler) accountContacts(ctx kratoshttp.Context) error {
	requestID, raw, err := h.accountCredential(ctx, false)
	if err != nil {
		return h.hooks.ReportError(ctx, requestID, err)
	}
	contacts, err := h.service.AccountContacts(ctx, raw)
	if err != nil {
		return h.hooks.ReportError(ctx, requestID, err)
	}
	return listItems(ctx, contacts)
}

func (h *Handler) addAccountContact(ctx kratoshttp.Context) error {
	requestID, raw, err := h.accountCredential(ctx, true)
	if err != nil {
		return h.hooks.ReportError(ctx, requestID, err)
	}
	if !h.rateLimiter.allowIP(ctx.Request(), h.trustedAuthProxyCIDRs) {
		return h.hooks.ReportError(ctx, requestID, authRateExceeded())
	}
	input, ok := readJSON[identitybiz.VerifyCodeInput](h, ctx)
	if !ok {
		return nil
	}
	contact, err := h.service.AddAccountContact(ctx, raw, input.ChallengeID, input.Code, h.verifyBrowserToken(ctx.Request()))
	if err != nil {
		return h.hooks.ReportError(ctx, requestID, err)
	}
	h.setMemberCookie(ctx, h.verifyCookieName(), "", time.Unix(1, 0))
	return ctx.JSON(http.StatusCreated, contact)
}

func (h *Handler) deleteAccountContact(ctx kratoshttp.Context) error {
	requestID, raw, err := h.accountCredential(ctx, true)
	if err != nil {
		return h.hooks.ReportError(ctx, requestID, err)
	}
	if err := h.service.DeleteAccountContact(ctx, raw, ctx.Vars().Get("kind"), ctx.Vars().Get("value")); err != nil {
		return h.hooks.ReportError(ctx, requestID, err)
	}
	ctx.Response().WriteHeader(http.StatusNoContent)
	return nil
}
