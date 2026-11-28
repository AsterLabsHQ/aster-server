package api

import (
	"errors"
	"io"
	"mime"
	"net/http"
	"net/url"
	"strings"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"
	"ones.local/backend/internal/store"
)

func (s service) applicationToken(ctx kratoshttp.Context) error {
	headers := ctx.Response().Header()
	headers.Set("Cache-Control", "no-store")
	headers.Set("Pragma", "no-cache")
	requestID, err := ensureRequestID(ctx)
	if err != nil {
		return writeOAuthError(ctx, http.StatusInternalServerError, "server_error", "the server could not process the request")
	}
	request := ctx.Request()
	mediaType, _, err := mime.ParseMediaType(request.Header.Get("Content-Type"))
	if err != nil || mediaType != "application/x-www-form-urlencoded" || request.URL.RawQuery != "" {
		return writeOAuthError(ctx, http.StatusBadRequest, "invalid_request", "send parameters in an application/x-www-form-urlencoded request body")
	}
	body := limitRequestBody(ctx, 4096)
	defer body.Close()
	encoded, err := io.ReadAll(body)
	if err != nil {
		return writeOAuthError(ctx, http.StatusBadRequest, "invalid_request", "unable to read the token request body")
	}
	form, err := url.ParseQuery(string(encoded))
	if err != nil || len(form["grant_type"]) != 1 || form.Get("grant_type") == "" || len(form["scope"]) > 1 || form.Has("client_id") || form.Has("client_secret") {
		return writeOAuthError(ctx, http.StatusBadRequest, "invalid_request", "supply one grant_type and authenticate with HTTP Basic")
	}
	if form.Get("grant_type") != "client_credentials" {
		return writeOAuthError(ctx, http.StatusBadRequest, "unsupported_grant_type", "client_credentials is supported")
	}
	clientID, secret, ok := request.BasicAuth()
	if !ok || len(request.Header.Values("Authorization")) != 1 || !validIdentifier(clientID) || secret == "" || len(secret) > 512 {
		return writeOAuthError(ctx, http.StatusUnauthorized, "invalid_client", "invalid client credentials")
	}
	var scopes []string
	if scope := form.Get("scope"); scope != "" {
		scopes = strings.Split(scope, " ")
		for _, scope := range scopes {
			if scope == "" || strings.ContainsAny(scope, "\t\r\n") {
				return writeOAuthError(ctx, http.StatusBadRequest, "invalid_scope", "provide a space-delimited list of application scopes")
			}
		}
	}
	issued, err := s.storage.IssueApplicationToken(ctx, clientID, secret, scopes)
	if err != nil {
		var domain *store.Error
		if errors.As(err, &domain) {
			switch domain.Code {
			case "invalid_client":
				return writeOAuthError(ctx, http.StatusUnauthorized, "invalid_client", "invalid client credentials")
			case "invalid_scope":
				return writeOAuthError(ctx, http.StatusBadRequest, "invalid_scope", "requested scopes are unavailable for this installation")
			}
		}
		logRequestFailure(ctx, "application token request failed", requestID, err)
		return writeOAuthError(ctx, http.StatusInternalServerError, "server_error", "the server could not process the request")
	}
	captureAccessLogActor(ctx, store.Principal{InstallationID: clientID})
	return ctx.JSON(http.StatusOK, issued)
}

func writeOAuthError(ctx kratoshttp.Context, status int, code, description string) error {
	captureAccessLogErrorCode(ctx, code)
	if status == http.StatusUnauthorized {
		ctx.Response().Header().Set("WWW-Authenticate", `Basic realm="ones-applications"`)
	}
	return ctx.JSON(status, struct {
		Error       string `json:"error"`
		Description string `json:"error_description"`
	}{code, description})
}
