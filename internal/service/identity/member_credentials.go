package identity

import (
	"net/http"
	"net/url"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	identitybiz "github.com/AsterLabsHQ/aster-server/internal/biz/identity"
	"github.com/AsterLabsHQ/aster-server/internal/conf"
)

func (h *Handler) resolveSite(ctx kratoshttp.Context) (Site, error) {
	if h.hooks.ResolveSite == nil {
		return Site{}, errNotConfigured
	}
	return h.hooks.ResolveSite(ctx, ctx.Request())
}

func (h *Handler) organizationSite(ctx kratoshttp.Context) (Site, error) {
	site, err := h.resolveSite(ctx)
	if err == nil && site.TenantID == "" {
		return Site{}, errs.Unauthorized("unauthenticated", "a valid organization host is required")
	}
	return site, err
}

func (h *Handler) accountSite(ctx kratoshttp.Context) (Site, error) {
	site, err := h.resolveSite(ctx)
	if err == nil && !site.Account {
		return Site{}, errs.Unauthorized("unauthenticated", "a valid account host is required")
	}
	return site, err
}

func authRateExceeded() error {
	return errs.TooManyRequests("rate_limit_exceeded", "too many authentication attempts; try again later")
}

func (h *Handler) publicAuth(ctx kratoshttp.Context) (string, error) {
	requestID, err := h.authResponseHeaders(ctx)
	if err != nil {
		return requestID, err
	}
	if !h.rateLimiter.allowIP(ctx.Request(), h.trustedAuthProxyCIDRs) {
		return requestID, authRateExceeded()
	}
	if h.service == nil {
		return requestID, errNotConfigured
	}
	return requestID, nil
}

func (h *Handler) signInMethods(ctx kratoshttp.Context) error {
	requestID, err := h.authResponseHeaders(ctx)
	if err != nil {
		return h.hooks.ReportError(ctx, requestID, err)
	}
	site, err := h.organizationSite(ctx)
	if err == nil && h.service == nil {
		err = errNotConfigured
	}
	if err != nil {
		return h.hooks.ReportError(ctx, requestID, err)
	}
	name, err := h.service.TenantName(ctx, site.TenantID)
	if err != nil {
		return h.hooks.ReportError(ctx, requestID, err)
	}
	return ctx.JSON(http.StatusOK, struct {
		Password   bool   `json:"password"`
		TenantName string `json:"tenantName"`
	}{true, name})
}

func (h *Handler) openMemberSession(ctx kratoshttp.Context, credential identitybiz.MemberSessionCredential) error {
	h.hooks.ObserveMember(ctx, credential.TenantID, credential.MemberID)
	h.setMemberCookie(ctx, SessionCookieName(h.secureCookies), credential.Token, credential.ExpiresAt)
	ctx.Response().WriteHeader(http.StatusNoContent)
	return nil
}

func (h *Handler) passwordLogin(ctx kratoshttp.Context) error {
	requestID, err := h.publicAuth(ctx)
	if err != nil {
		return h.hooks.ReportError(ctx, requestID, err)
	}
	site, err := h.organizationSite(ctx)
	if err != nil {
		return h.hooks.ReportError(ctx, requestID, err)
	}
	input, ok := readJSON[identitybiz.PasswordLoginInput](h, ctx)
	if !ok {
		return nil
	}
	if !h.rateLimiter.allowLogin(identitybiz.PasswordRateLimitKey(site.TenantID, input.Login)) {
		return h.hooks.ReportError(ctx, requestID, authRateExceeded())
	}
	credential, err := h.service.PasswordLogin(ctx, site.TenantID, input)
	if err != nil {
		return h.hooks.ReportError(ctx, requestID, err)
	}
	return h.openMemberSession(ctx, credential)
}

type passwordSetupRequest struct {
	Token    string `json:"token"`
	Password string `json:"password"`
}

type changePasswordRequest struct {
	CurrentPassword string `json:"currentPassword"`
	NewPassword     string `json:"newPassword"`
}

func (h *Handler) inspectPasswordSetup(ctx kratoshttp.Context) error {
	requestID, err := h.publicAuth(ctx)
	if err != nil {
		return h.hooks.ReportError(ctx, requestID, err)
	}
	site, err := h.organizationSite(ctx)
	if err != nil {
		return h.hooks.ReportError(ctx, requestID, err)
	}
	input, ok := readJSON[struct {
		Token string `json:"token"`
	}](h, ctx)
	if !ok {
		return nil
	}
	invitation, err := h.admittedPasswordSetup(ctx, site.TenantID, input.Token)
	if err != nil {
		return h.hooks.ReportError(ctx, requestID, err)
	}
	return ctx.JSON(http.StatusOK, invitation)
}

func (h *Handler) completePasswordSetup(ctx kratoshttp.Context) error {
	requestID, err := h.publicAuth(ctx)
	if err != nil {
		return h.hooks.ReportError(ctx, requestID, err)
	}
	site, err := h.organizationSite(ctx)
	if err != nil {
		return h.hooks.ReportError(ctx, requestID, err)
	}
	input, ok := readJSON[passwordSetupRequest](h, ctx)
	if !ok {
		return nil
	}
	if _, err := h.admittedPasswordSetup(ctx, site.TenantID, input.Token); err != nil {
		return h.hooks.ReportError(ctx, requestID, err)
	}
	credential, err := h.service.CompleteMemberPasswordSetup(ctx, site.TenantID, input.Token, input.Password)
	if err != nil {
		return h.hooks.ReportError(ctx, requestID, err)
	}
	return h.openMemberSession(ctx, credential)
}

func (h *Handler) admittedPasswordSetup(ctx kratoshttp.Context, tenantID, token string) (identitybiz.PasswordSetupInvitation, error) {
	invitation, err := h.service.MemberPasswordSetup(ctx, tenantID, token)
	if err != nil {
		return identitybiz.PasswordSetupInvitation{}, err
	}
	if !h.rateLimiter.allowLogin(identitybiz.PasswordRateLimitKey(tenantID, invitation.Login)) {
		return identitybiz.PasswordSetupInvitation{}, authRateExceeded()
	}
	return invitation, nil
}

func passwordChangeRateLimitKey(tenantID, login, fallback string) string {
	if login != "" {
		return identitybiz.PasswordRateLimitKey(tenantID, login)
	}
	return fallback
}

func (h *Handler) changePassword(ctx kratoshttp.Context, actor authz.Subject, requestID, sessionToken string) error {
	if !h.rateLimiter.allowIP(ctx.Request(), h.trustedAuthProxyCIDRs) {
		return h.hooks.ReportError(ctx, requestID, authRateExceeded())
	}
	input, ok := readJSON[changePasswordRequest](h, ctx)
	if !ok {
		return nil
	}
	session, err := h.service.ResolveMemberSession(ctx, actor.TenantID(), sessionToken)
	if err != nil {
		return h.hooks.ReportError(ctx, requestID, err)
	}
	if !h.rateLimiter.allowLogin(passwordChangeRateLimitKey(actor.TenantID(), session.Login, "member:"+actor.TenantID()+":"+actor.MemberID())) {
		return h.hooks.ReportError(ctx, requestID, authRateExceeded())
	}
	credential, err := h.service.ChangePassword(ctx, actor, sessionToken, input.CurrentPassword, input.NewPassword)
	if err != nil {
		return h.hooks.ReportError(ctx, requestID, err)
	}
	return h.openMemberSession(ctx, credential)
}

func (h *Handler) setTenantMemberRole(ctx kratoshttp.Context, actor authz.Subject, requestID, sessionToken string) error {
	input, ok := readJSON[struct {
		Role string `json:"role"`
	}](h, ctx)
	if !ok {
		return nil
	}
	member, err := h.service.SetTenantMemberRole(ctx, actor, requestID, ctx.Vars().Get("memberId"), input.Role, sessionToken)
	if err != nil {
		return h.hooks.ReportError(ctx, requestID, err)
	}
	return ctx.JSON(http.StatusOK, member)
}

func (h *Handler) setTenantMemberLogin(ctx kratoshttp.Context, actor authz.Subject, requestID string) error {
	input, ok := readJSON[struct {
		Login string `json:"login"`
	}](h, ctx)
	if !ok {
		return nil
	}
	member, err := h.service.SetTenantMemberLogin(ctx, actor, ctx.Vars().Get("memberId"), input.Login)
	if err != nil {
		return h.hooks.ReportError(ctx, requestID, err)
	}
	return ctx.JSON(http.StatusOK, member)
}

func (h *Handler) issuePasswordSetup(ctx kratoshttp.Context, actor authz.Subject, requestID string) error {
	setup, err := h.service.IssuePasswordSetup(ctx, actor, ctx.Vars().Get("memberId"))
	if err != nil {
		return h.hooks.ReportError(ctx, requestID, err)
	}
	site, err := h.organizationSite(ctx)
	if err != nil {
		return h.hooks.ReportError(ctx, requestID, err)
	}
	return ctx.JSON(http.StatusCreated, struct {
		identitybiz.PasswordSetup
		URL string `json:"url"`
	}{setup, conf.PasswordSetupURL(site.Origin, false, setup.Token)})
}

func (h *Handler) memberAccessTokens(ctx kratoshttp.Context, actor authz.Subject, requestID string) error {
	items, err := h.service.MemberAccessTokens(ctx, actor, ctx.Vars().Get("memberId"))
	if err != nil {
		return h.hooks.ReportError(ctx, requestID, err)
	}
	return listItems(ctx, items)
}

func (h *Handler) issueMemberAccessToken(ctx kratoshttp.Context, actor authz.Subject, requestID string) error {
	input, ok := readJSON[identitybiz.IssueMemberAccessTokenInput](h, ctx)
	if !ok {
		return nil
	}
	memberID := ctx.Vars().Get("memberId")
	issued, err := h.service.IssueMemberAccessToken(ctx, actor, memberID, input)
	if err != nil {
		return h.hooks.ReportError(ctx, requestID, err)
	}
	ctx.Response().Header().Set("Location",
		"/open/v1/tenant/members/"+url.PathEscape(memberID)+"/access-tokens/"+url.PathEscape(issued.ID))
	return ctx.JSON(http.StatusCreated, issued)
}

func (h *Handler) revokeMemberAccessToken(ctx kratoshttp.Context, actor authz.Subject, requestID string) error {
	if err := h.service.RevokeMemberAccessToken(ctx, actor, ctx.Vars().Get("memberId"), ctx.Vars().Get("tokenId")); err != nil {
		return h.hooks.ReportError(ctx, requestID, err)
	}
	ctx.Response().WriteHeader(http.StatusNoContent)
	return nil
}
