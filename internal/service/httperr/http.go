package httperr

import (
	"context"
	"errors"
	"net/http"

	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
)

// ResponseBody is the canonical JSON wire envelope frozen by api/openapi.yaml
// (components.schemas.Error) and the E6 error contract.
type ResponseBody struct {
	Code      string `json:"code"`
	Message   string `json:"message"`
	RequestID string `json:"requestId,omitempty"`
	Details   any    `json:"details,omitempty"`
}

// HTTPResponse captures the complete HTTP projection of an error: status code,
// machine code, safe message, optional details, optional WWW-Authenticate header,
// and whether the underlying error is an unexpected internal failure to log.
type HTTPResponse struct {
	Status          int
	Code            string
	Message         string
	Details         any
	WWWAuthenticate string
	Internal        bool
}

// Body builds the JSON wire envelope with the active request correlation ID.
func (r HTTPResponse) Body(requestID string) ResponseBody {
	return ResponseBody{
		Code:      r.Code,
		Message:   r.Message,
		RequestID: requestID,
		Details:   r.Details,
	}
}

// MapHTTP converts any Go error into the frozen E6 HTTP representation.
//
// *errs.Error values with a 4xx HTTP status are exposed directly to clients.
// A 5xx *errs.Error is exposed directly (with Internal: false) only when its
// code is registered in the catalog with PublicServerError: true and its status
// matches the registered catalog status; Details is forwarded only when the
// catalog entry also declares HasDetails: true. All other 5xx or unclassified
// errors are masked as 500 internal (Internal: true) — except
// context.DeadlineExceeded (504 timeout) and context.Canceled (503 cancelled) —
// so internal details and wrapped causes never leak across the HTTP boundary.
func MapHTTP(err error) HTTPResponse {
	if public, ok := errs.As(err); ok {
		if public.Status >= http.StatusBadRequest && public.Status < http.StatusInternalServerError {
			wwwAuth := wwwAuthenticateFor(public.Status, public.Code)
			return HTTPResponse{
				Status:          public.Status,
				Code:            public.Code,
				Message:         public.Message,
				Details:         public.Details,
				WWWAuthenticate: wwwAuth,
			}
		}
		if public.Status >= http.StatusInternalServerError && public.Status < 600 {
			if entry, found := Lookup(public.Code); found && entry.PublicServerError && entry.Status == public.Status {
				var details any
				if entry.HasDetails {
					details = public.Details
				}
				return HTTPResponse{
					Status:  public.Status,
					Code:    public.Code,
					Message: public.Message,
					Details: details,
				}
			}
		}
	}
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return HTTPResponse{
			Status:  http.StatusGatewayTimeout,
			Code:    errs.CodeTimeout,
			Message: "the request timed out",
		}
	case errors.Is(err, context.Canceled):
		return HTTPResponse{
			Status:  http.StatusServiceUnavailable,
			Code:    errs.CodeCancelled,
			Message: "the request was cancelled",
		}
	default:
		return HTTPResponse{
			Status:   http.StatusInternalServerError,
			Code:     errs.CodeInternal,
			Message:  "an internal error occurred",
			Internal: true,
		}
	}
}

func wwwAuthenticateFor(status int, code string) string {
	switch {
	case status == http.StatusUnauthorized && code == errs.CodeUnauthenticated:
		return WWWAuthenticateBearer
	case status == http.StatusUnauthorized && code == errs.CodeInvalidClient:
		return WWWAuthenticateBasicApplications
	case status == http.StatusUnauthorized:
		return WWWAuthenticateInvalidToken
	case code == errs.CodeInsufficientScope:
		return WWWAuthenticateInsufficientScope
	default:
		return ""
	}
}
