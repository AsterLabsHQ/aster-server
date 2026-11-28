package api

import (
	"io"
	"mime"
	"net/http"
	"net/url"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"
	"ones.local/backend/internal/store"
)

const maxMemberLogoutForm = 16 << 10

func (s service) logoutMemberProviderSession(ctx kratoshttp.Context) error {
	requestID, err := authResponseHeaders(ctx)
	if err != nil {
		return writeOAuthError(ctx, http.StatusBadRequest, "invalid_request", "could not process the logout request")
	}
	if s.memberOIDC == nil {
		return writeOAuthError(ctx, http.StatusBadRequest, "invalid_request", "member OIDC is not configured")
	}
	request := ctx.Request()
	mediaType, _, err := mime.ParseMediaType(request.Header.Get("Content-Type"))
	if err != nil || mediaType != "application/x-www-form-urlencoded" || request.URL.RawQuery != "" {
		return writeOAuthError(ctx, http.StatusBadRequest, "invalid_request", "send the logout token in the form body")
	}
	body := limitRequestBody(ctx, maxMemberLogoutForm)
	defer body.Close()
	encoded, err := io.ReadAll(body)
	if err != nil {
		return writeOAuthError(ctx, http.StatusBadRequest, "invalid_request", "could not read the logout request body")
	}
	form, err := url.ParseQuery(string(encoded))
	if err != nil || len(form["logout_token"]) != 1 || form.Get("logout_token") == "" {
		return writeOAuthError(ctx, http.StatusBadRequest, "invalid_request", "supply one logout token")
	}
	logout, err := s.memberOIDC.VerifyLogout(ctx, form.Get("logout_token"))
	if err != nil {
		return writeOAuthError(ctx, http.StatusBadRequest, "invalid_request", "could not verify the logout token")
	}
	provider := store.MemberSessionProvider{ClientID: logout.ClientID, SessionID: logout.SessionID}
	if err := s.storage.RevokeMemberProviderSession(ctx, s.memberOIDC.Issuer(), provider, logout.Subject); err != nil {
		logRequestFailure(ctx, "member OIDC back-channel logout failed", requestID, err)
		return writeOAuthError(ctx, http.StatusBadRequest, "server_error", "could not complete the logout request")
	}
	ctx.Response().WriteHeader(http.StatusOK)
	return nil
}
