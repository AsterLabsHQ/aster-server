// Package errs defines the standardized domain and transport error type,
// the E6 public error code catalog, and canonical HTTP error mapping.
package errs

import (
	"errors"
	"net/http"
)

// Error represents a public domain or request error carrying a stable machine
// code, user-facing message, HTTP status, optional structured details, and an
// optional internal cause that is never exposed over HTTP.
type Error struct {
	Code    string
	Message string
	Status  int
	Details any
	cause   error
}

// Error implements the error interface.
func (e *Error) Error() string {
	if e == nil {
		return ""
	}
	return e.Message
}

// Unwrap exposes the optional internal cause for errors.Is / errors.As.
func (e *Error) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.cause
}

// WithDetails returns a shallow copy of e with structured client-safe details attached.
func (e *Error) WithDetails(details any) *Error {
	if e == nil {
		return nil
	}
	cloned := *e
	cloned.Details = details
	return &cloned
}

// WithCause returns a shallow copy of e wrapping an internal cause for server-side diagnostics.
func (e *Error) WithCause(cause error) *Error {
	if e == nil {
		return nil
	}
	cloned := *e
	cloned.cause = cause
	return &cloned
}

// New constructs a public error with an explicit HTTP status code.
func New(status int, code, message string) *Error {
	return &Error{Status: status, Code: code, Message: message}
}

// Invalid constructs a 400 Bad Request error.
func Invalid(code, message string) *Error {
	return New(http.StatusBadRequest, code, message)
}

// Unauthorized constructs a 401 Unauthorized error.
func Unauthorized(code, message string) *Error {
	return New(http.StatusUnauthorized, code, message)
}

// Forbidden constructs a 403 Forbidden error.
func Forbidden(code, message string) *Error {
	return New(http.StatusForbidden, code, message)
}

// NotFound constructs a 404 Not Found error.
func NotFound(code, message string) *Error {
	return New(http.StatusNotFound, code, message)
}

// Concealed constructs a 404 Not Found error intentionally masking an unauthorized
// or out-of-scope resource to preserve non-interference (E6 concealed denial).
func Concealed(code, message string) *Error {
	return New(http.StatusNotFound, code, message)
}

// Conflict constructs a 409 Conflict error.
func Conflict(code, message string) *Error {
	return New(http.StatusConflict, code, message)
}

// PayloadTooLarge constructs a 413 Request Entity Too Large error.
func PayloadTooLarge(code, message string) *Error {
	return New(http.StatusRequestEntityTooLarge, code, message)
}

// UnsupportedMediaType constructs a 415 Unsupported Media Type error.
func UnsupportedMediaType(code, message string) *Error {
	return New(http.StatusUnsupportedMediaType, code, message)
}

// Unprocessable constructs a 422 Unprocessable Entity error.
func Unprocessable(code, message string) *Error {
	return New(http.StatusUnprocessableEntity, code, message)
}

// TooManyRequests constructs a 429 Too Many Requests error.
func TooManyRequests(code, message string) *Error {
	return New(http.StatusTooManyRequests, code, message)
}

// As extracts *Error from err using errors.As.
func As(err error) (*Error, bool) {
	var target *Error
	if errors.As(err, &target) && target != nil {
		return target, true
	}
	return nil, false
}

// HasCode reports whether err wraps an *Error with the given machine code.
func HasCode(err error, code string) bool {
	target, ok := As(err)
	return ok && target.Code == code
}
