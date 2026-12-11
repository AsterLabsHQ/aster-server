package identity

import (
	"context"
	"net/http"
	"net/url"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"

	"ones.local/backend/internal/authz"
	domain "ones.local/backend/internal/domain/identity"
	"ones.local/backend/internal/platform/errs"
)

func (h *Handler) signInMethods(ctx kratoshttp.Context) error {
	ctx.Response().Header().Set("Cache-Control", "no-store")
	return ctx.JSON(http.StatusOK, struct {
		Password bool `json:"password"`
		OIDC     bool `json:"oidc"`
	}{Password: true, OIDC: h.memberOIDC != nil})
}

// openMemberSession hands the browser its session cookie; the session itself is read from GET /open/v1/auth/session.
func (h *Handler) openMemberSession(ctx kratoshttp.Context, credential domain.MemberSessionCredential) error {
	h.hooks.ObserveMember(ctx, credential.TenantID, credential.MemberID)
	h.setMemberCookie(ctx, SessionCookieName(h.secureCookies), credential.Token, credential.ExpiresAt)
	ctx.Response().WriteHeader(http.StatusNoContent)
	return nil
}

func (h *Handler) passwordLogin(ctx kratoshttp.Context) error {
	requestID, err := h.authResponseHeaders(ctx)
	if err != nil {
		return h.hooks.ReportError(ctx, requestID, err)
	}
	if !h.rateLimiter.allowIP(ctx.Request(), h.trustedAuthProxyCIDRs) {
		return h.hooks.WriteError(ctx, http.StatusTooManyRequests, "rate_limit_exceeded", "too many authentication attempts; try again later")
	}
	input, ok := readJSON[domain.PasswordLoginInput](h, ctx)
	if !ok {
		return nil
	}
	if !h.rateLimiter.allowLogin(input.Login) {
		return h.hooks.WriteError(ctx, http.StatusTooManyRequests, "rate_limit_exceeded", "too many authentication attempts; try again later")
	}
	if input.TenantID != "" && !h.hooks.ValidIdentifier(input.TenantID) {
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_identifier", "invalid tenant identifier")
	}
	if h.service == nil {
		return h.hooks.ReportError(ctx, requestID, errNotConfigured)
	}
	credential, err := h.service.PasswordLogin(ctx, input)
	if err != nil {
		return h.hooks.ReportError(ctx, requestID, err)
	}
	return h.openMemberSession(ctx, credential)
}

type passwordSetupRequest struct {
	Token    string `json:"token"`
	Password string `json:"password"`
}

func (h *Handler) inspectPasswordSetup(ctx kratoshttp.Context) error {
	requestID, err := h.authResponseHeaders(ctx)
	if err != nil {
		return h.hooks.ReportError(ctx, requestID, err)
	}
	if !h.rateLimiter.allowIP(ctx.Request(), h.trustedAuthProxyCIDRs) {
		return h.hooks.WriteError(ctx, http.StatusTooManyRequests, "rate_limit_exceeded", "too many authentication attempts; try again later")
	}
	input, ok := readJSON[passwordSetupRequest](h, ctx)
	if !ok {
		return nil
	}
	invitation, err := h.admittedPasswordSetup(ctx, input.Token)
	if err != nil {
		return h.hooks.ReportError(ctx, requestID, err)
	}
	return ctx.JSON(http.StatusOK, invitation)
}

func (h *Handler) completePasswordSetup(ctx kratoshttp.Context) error {
	requestID, err := h.authResponseHeaders(ctx)
	if err != nil {
		return h.hooks.ReportError(ctx, requestID, err)
	}
	if !h.rateLimiter.allowIP(ctx.Request(), h.trustedAuthProxyCIDRs) {
		return h.hooks.WriteError(ctx, http.StatusTooManyRequests, "rate_limit_exceeded", "too many authentication attempts; try again later")
	}
	input, ok := readJSON[passwordSetupRequest](h, ctx)
	if !ok {
		return nil
	}
	if _, err := h.admittedPasswordSetup(ctx, input.Token); err != nil {
		return h.hooks.ReportError(ctx, requestID, err)
	}
	credential, err := h.service.CompletePasswordSetup(ctx, input.Token, input.Password)
	if err != nil {
		return h.hooks.ReportError(ctx, requestID, err)
	}
	return h.openMemberSession(ctx, credential)
}

func (h *Handler) admittedPasswordSetup(ctx context.Context, token string) (domain.PasswordSetupInvitation, error) {
	if h.service == nil {
		return domain.PasswordSetupInvitation{}, errNotConfigured
	}
	invitation, err := h.service.PasswordSetupInvitation(ctx, token)
	if err != nil {
		return domain.PasswordSetupInvitation{}, err
	}
	if !h.rateLimiter.allowLogin(invitation.Login) {
		return domain.PasswordSetupInvitation{}, errs.TooManyRequests("rate_limit_exceeded", "too many authentication attempts; try again later")
	}
	return invitation, nil
}

func (h *Handler) changePassword(ctx kratoshttp.Context, actor authz.Subject, requestID, sessionToken string) error {
	input, ok := readJSON[struct {
		CurrentPassword string `json:"currentPassword"`
		NewPassword     string `json:"newPassword"`
	}](h, ctx)
	if !ok {
		return nil
	}
	if err := h.service.ChangePassword(ctx, actor, sessionToken, input.CurrentPassword, input.NewPassword); err != nil {
		return h.hooks.ReportError(ctx, requestID, err)
	}
	ctx.Response().WriteHeader(http.StatusNoContent)
	return nil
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
	return ctx.JSON(http.StatusCreated, setup)
}

func (h *Handler) memberAccessTokens(ctx kratoshttp.Context, actor authz.Subject, requestID string) error {
	items, err := h.service.MemberAccessTokens(ctx, actor, ctx.Vars().Get("memberId"))
	if err != nil {
		return h.hooks.ReportError(ctx, requestID, err)
	}
	return listItems(ctx, items)
}

func (h *Handler) issueMemberAccessToken(ctx kratoshttp.Context, actor authz.Subject, requestID string) error {
	input, ok := readJSON[domain.IssueMemberAccessTokenInput](h, ctx)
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
