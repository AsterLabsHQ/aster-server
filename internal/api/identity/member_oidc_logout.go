package identity

import (
	"io"
	"mime"
	"net/http"
	"net/url"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"

	domain "ones.local/backend/internal/domain/identity"
)

const maxMemberLogoutForm = 16 << 10

func (h *Handler) logoutMemberProviderSession(ctx kratoshttp.Context) error {
	requestID, err := h.authResponseHeaders(ctx)
	if err != nil {
		return h.hooks.WriteOAuthError(ctx, http.StatusBadRequest, "invalid_request", "could not process the logout request")
	}
	if h.memberOIDC == nil {
		return h.hooks.WriteOAuthError(ctx, http.StatusBadRequest, "invalid_request", "member OIDC is not configured")
	}
	request := ctx.Request()
	mediaType, _, err := mime.ParseMediaType(request.Header.Get("Content-Type"))
	if err != nil || mediaType != "application/x-www-form-urlencoded" || request.URL.RawQuery != "" {
		return h.hooks.WriteOAuthError(ctx, http.StatusBadRequest, "invalid_request", "send the logout token in the form body")
	}
	body := h.hooks.LimitRequestBody(ctx, maxMemberLogoutForm)
	defer body.Close()
	encoded, err := io.ReadAll(body)
	if err != nil {
		return h.hooks.WriteOAuthError(ctx, http.StatusBadRequest, "invalid_request", "could not read the logout request body")
	}
	form, err := url.ParseQuery(string(encoded))
	if err != nil || len(form["logout_token"]) != 1 || form.Get("logout_token") == "" {
		return h.hooks.WriteOAuthError(ctx, http.StatusBadRequest, "invalid_request", "supply one logout token")
	}
	logout, err := h.memberOIDC.VerifyLogout(ctx, form.Get("logout_token"))
	if err != nil {
		return h.hooks.WriteOAuthError(ctx, http.StatusBadRequest, "invalid_request", "could not verify the logout token")
	}
	provider := domain.MemberSessionProvider{ClientID: logout.ClientID, SessionID: logout.SessionID}
	if h.service == nil {
		h.hooks.LogFailure(ctx, "member OIDC back-channel logout failed", requestID, errNotConfigured)
		return h.hooks.WriteOAuthError(ctx, http.StatusBadRequest, "server_error", "could not complete the logout request")
	}
	if err := h.service.RevokeMemberProviderSession(ctx, h.memberOIDC.Issuer(), provider, logout.Subject); err != nil {
		h.hooks.LogFailure(ctx, "member OIDC back-channel logout failed", requestID, err)
		return h.hooks.WriteOAuthError(ctx, http.StatusBadRequest, "server_error", "could not complete the logout request")
	}
	ctx.Response().WriteHeader(http.StatusOK)
	return nil
}
