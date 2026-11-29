package api

import (
	"net/http"
	"net/url"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"
	"ones.local/backend/internal/store"
)

func (s service) signInMethods(ctx kratoshttp.Context) error {
	ctx.Response().Header().Set("Cache-Control", "no-store")
	return ctx.JSON(http.StatusOK, struct {
		Password bool `json:"password"`
		OIDC     bool `json:"oidc"`
	}{Password: true, OIDC: s.memberOIDC != nil})
}

// openMemberSession hands the browser its session cookie; the session itself is read from GET /open/v1/auth/session.
func (s service) openMemberSession(ctx kratoshttp.Context, credential store.MemberSessionCredential) error {
	captureAccessLogActor(ctx, store.Principal{TenantID: credential.TenantID, MemberID: credential.MemberID})
	s.setMemberCookie(ctx, s.sessionCookieName(), credential.Token, credential.ExpiresAt)
	ctx.Response().WriteHeader(http.StatusNoContent)
	return nil
}

func (s service) passwordLogin(ctx kratoshttp.Context) error {
	requestID, err := authResponseHeaders(ctx)
	if err != nil {
		return s.storeError(ctx, requestID, err)
	}
	input, ok := readJSON[store.PasswordLoginInput](ctx)
	if !ok {
		return nil
	}
	if input.TenantID != "" && !validIdentifier(input.TenantID) {
		return writeError(ctx, http.StatusBadRequest, "invalid_identifier", "invalid tenant identifier")
	}
	credential, err := s.storage.PasswordLogin(ctx, input)
	if err != nil {
		return s.storeError(ctx, requestID, err)
	}
	return s.openMemberSession(ctx, credential)
}

type passwordSetupRequest struct {
	Token    string `json:"token"`
	Password string `json:"password"`
}

func (s service) inspectPasswordSetup(ctx kratoshttp.Context) error {
	requestID, err := authResponseHeaders(ctx)
	if err != nil {
		return s.storeError(ctx, requestID, err)
	}
	input, ok := readJSON[passwordSetupRequest](ctx)
	if !ok {
		return nil
	}
	invitation, err := s.storage.PasswordSetupInvitation(ctx, input.Token)
	if err != nil {
		return s.storeError(ctx, requestID, err)
	}
	return ctx.JSON(http.StatusOK, invitation)
}

func (s service) completePasswordSetup(ctx kratoshttp.Context) error {
	requestID, err := authResponseHeaders(ctx)
	if err != nil {
		return s.storeError(ctx, requestID, err)
	}
	input, ok := readJSON[passwordSetupRequest](ctx)
	if !ok {
		return nil
	}
	credential, err := s.storage.CompletePasswordSetup(ctx, input.Token, input.Password)
	if err != nil {
		return s.storeError(ctx, requestID, err)
	}
	return s.openMemberSession(ctx, credential)
}

func (s service) changePassword(ctx kratoshttp.Context, actor store.Principal, sessionToken string) error {
	input, ok := readJSON[struct {
		CurrentPassword string `json:"currentPassword"`
		NewPassword     string `json:"newPassword"`
	}](ctx)
	if !ok {
		return nil
	}
	if err := s.storage.ChangePassword(ctx, actor, sessionToken, input.CurrentPassword, input.NewPassword); err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	ctx.Response().WriteHeader(http.StatusNoContent)
	return nil
}

func (s service) setTenantMemberLogin(ctx kratoshttp.Context, actor store.Principal) error {
	input, ok := readJSON[struct {
		Login string `json:"login"`
	}](ctx)
	if !ok {
		return nil
	}
	member, err := s.storage.SetTenantMemberLogin(ctx, actor, ctx.Vars().Get("memberId"), input.Login)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, member)
}

func (s service) issuePasswordSetup(ctx kratoshttp.Context, actor store.Principal, _ string) error {
	setup, err := s.storage.IssuePasswordSetup(ctx, actor, ctx.Vars().Get("memberId"))
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusCreated, setup)
}

func (s service) memberAccessTokens(ctx kratoshttp.Context, actor store.Principal) error {
	items, err := s.storage.MemberAccessTokens(ctx, actor, ctx.Vars().Get("memberId"))
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	if items == nil {
		items = []store.MemberAccessToken{}
	}
	return ctx.JSON(http.StatusOK, itemList[store.MemberAccessToken]{Items: items})
}

func (s service) issueMemberAccessToken(ctx kratoshttp.Context, actor store.Principal, _ string) error {
	input, ok := readJSON[store.IssueMemberAccessTokenInput](ctx)
	if !ok {
		return nil
	}
	memberID := ctx.Vars().Get("memberId")
	issued, err := s.storage.IssueMemberAccessToken(ctx, actor, memberID, input)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	ctx.Response().Header().Set("Location",
		"/open/v1/tenant/members/"+url.PathEscape(memberID)+"/access-tokens/"+url.PathEscape(issued.ID))
	return ctx.JSON(http.StatusCreated, issued)
}

func (s service) revokeMemberAccessToken(ctx kratoshttp.Context, actor store.Principal) error {
	if err := s.storage.RevokeMemberAccessToken(ctx, actor, ctx.Vars().Get("memberId"), ctx.Vars().Get("tokenId")); err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	ctx.Response().WriteHeader(http.StatusNoContent)
	return nil
}
