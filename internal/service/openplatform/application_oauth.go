package openplatform

import (
	"io"
	"mime"
	"net/http"
	"net/url"
	"strings"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"

	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
)

func (h *Handler) applicationToken(ctx kratoshttp.Context) error {
	headers := ctx.Response().Header()
	headers.Set("Cache-Control", "no-store")
	headers.Set("Pragma", "no-cache")
	requestID, err := h.hooks.RequestID(ctx)
	if err != nil {
		return h.hooks.WriteOAuthError(ctx, http.StatusInternalServerError, "server_error", "the server could not process the request")
	}
	request := ctx.Request()
	mediaType, _, err := mime.ParseMediaType(request.Header.Get("Content-Type"))
	if err != nil || mediaType != "application/x-www-form-urlencoded" || request.URL.RawQuery != "" {
		return h.hooks.WriteOAuthError(ctx, http.StatusBadRequest, "invalid_request", "send parameters in an application/x-www-form-urlencoded request body")
	}
	body := h.hooks.LimitRequestBody(ctx, 4096)
	defer body.Close()
	encoded, err := io.ReadAll(body)
	if err != nil {
		return h.hooks.WriteOAuthError(ctx, http.StatusBadRequest, "invalid_request", "unable to read the token request body")
	}
	form, err := url.ParseQuery(string(encoded))
	if err != nil || len(form["grant_type"]) != 1 || form.Get("grant_type") == "" || len(form["scope"]) > 1 || form.Has("client_id") || form.Has("client_secret") {
		return h.hooks.WriteOAuthError(ctx, http.StatusBadRequest, "invalid_request", "supply one grant_type and authenticate with HTTP Basic")
	}
	if form.Get("grant_type") != "client_credentials" {
		return h.hooks.WriteOAuthError(ctx, http.StatusBadRequest, "unsupported_grant_type", "client_credentials is supported")
	}
	clientID, secret, ok := request.BasicAuth()
	if !ok || len(request.Header.Values("Authorization")) != 1 || !h.hooks.ValidIdentifier(clientID) || secret == "" || len(secret) > 512 {
		return h.hooks.WriteOAuthError(ctx, http.StatusUnauthorized, "invalid_client", "invalid client credentials")
	}
	var scopes []string
	if scope := form.Get("scope"); scope != "" {
		scopes = strings.Split(scope, " ")
		for _, scope := range scopes {
			if scope == "" || strings.ContainsAny(scope, "\t\r\n") {
				return h.hooks.WriteOAuthError(ctx, http.StatusBadRequest, "invalid_scope", "provide a space-delimited list of application scopes")
			}
		}
	}
	if h.service == nil {
		return h.hooks.WriteOAuthError(ctx, http.StatusInternalServerError, "server_error", "the server could not process the request")
	}
	tenantID, err := h.hooks.Organization(ctx, request)
	if err != nil {
		if mapped, ok := errs.As(err); !ok || mapped.Status >= http.StatusInternalServerError {
			h.hooks.LogFailure(ctx, "application token organization failed", requestID, err)
			return h.hooks.WriteOAuthError(ctx, http.StatusInternalServerError, "server_error", "the server could not process the request")
		}
	}
	if err != nil || tenantID == "" {
		return h.hooks.WriteOAuthError(ctx, http.StatusUnauthorized, "invalid_client", "invalid client credentials")
	}
	issued, err := h.service.IssueApplicationToken(ctx, tenantID, clientID, secret, scopes)
	if err != nil {
		if mapped, ok := errs.As(err); ok {
			switch mapped.Code {
			case "invalid_client":
				return h.hooks.WriteOAuthError(ctx, http.StatusUnauthorized, "invalid_client", "invalid client credentials")
			case "invalid_scope":
				return h.hooks.WriteOAuthError(ctx, http.StatusBadRequest, "invalid_scope", "requested scopes are unavailable for this installation")
			}
		}
		h.hooks.LogFailure(ctx, "application token request failed", requestID, err)
		return h.hooks.WriteOAuthError(ctx, http.StatusInternalServerError, "server_error", "the server could not process the request")
	}
	h.hooks.ObserveInstallation(ctx, clientID)
	return ctx.JSON(http.StatusOK, issued)
}
