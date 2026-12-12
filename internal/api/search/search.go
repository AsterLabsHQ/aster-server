// Package search implements the narrow L5 HTTP adapter for global search,
// search suggestion, and recent search item read/write endpoints.
package search

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"unicode/utf8"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"

	querysearch "ones.local/backend/internal/app/query/search"
	domainsearch "ones.local/backend/internal/domain/search"
	"ones.local/backend/internal/kernel/authz"
	"ones.local/backend/internal/platform/errs"
	platformid "ones.local/backend/internal/platform/id"
	"ones.local/backend/internal/platform/validate"
)

const (
	maxSearchJSONBody       = 1 << 16
	maxRecentSearchItemBody = 4 << 10
	scopeWorkItemsRead      = "work_items:read"
	scopeProjectsRead       = "projects:read"
)

var identifierPattern = validate.ConfigIdentifierPattern

// Reader is the narrow read-only query interface required by the search HTTP adapter.
type Reader interface {
	GlobalSearch(ctx context.Context, caller querysearch.Caller, input querysearch.GlobalSearchInput) (querysearch.GlobalSearchResult, error)
	SuggestSearch(ctx context.Context, caller querysearch.Caller, query string) (querysearch.GlobalSearchResult, error)
	RecentSearchItems(ctx context.Context, caller querysearch.Caller) ([]querysearch.RecentSearchItem, error)
}

// Writer is the narrow write interface required by the search HTTP adapter.
type Writer interface {
	RecordRecentSearchItem(ctx context.Context, subject authz.Subject, ref domainsearch.RecentSearchItemRef) error
}

// Route pairs one authorization boundary entry with its authenticated handler.
type Route struct {
	Entry   authz.HTTPEntry
	Handler func(ctx kratoshttp.Context, caller querysearch.Caller, requestID string) error
}

// Option configures optional observability hooks on Handler.
type Option func(*Handler)

// WithWriter configures the search write domain service for mutating endpoints.
func WithWriter(writer Writer) Option {
	return func(h *Handler) { h.writer = writer }
}

// WithErrorCodeObserver records the error code on the active access log entry.
func WithErrorCodeObserver(observe func(context.Context, string)) Option {
	return func(h *Handler) { h.observeErrorCode = observe }
}

// WithFailureLogger logs masked internal errors on the active request context.
func WithFailureLogger(logFn func(context.Context, string, string, error)) Option {
	return func(h *Handler) { h.logFailure = logFn }
}

// Handler serves the search and recent items HTTP routes.
type Handler struct {
	reader           Reader
	writer           Writer
	observeErrorCode func(context.Context, string)
	logFailure       func(context.Context, string, string, error)
}

// NewHandler creates a search read HTTP handler.
func NewHandler(reader Reader, opts ...Option) *Handler {
	h := &Handler{reader: reader}
	for _, opt := range opts {
		if opt != nil {
			opt(h)
		}
	}
	return h
}

// RecentSearchItemsRoute returns the GET /open/v1/me/recent-items route.
func (h *Handler) RecentSearchItemsRoute() Route {
	return Route{
		Entry: authz.HTTPEntry{
			Method:      http.MethodGet,
			Path:        "/open/v1/me/recent-items",
			Credentials: authz.MemberCredentials,
		},
		Handler: h.recentSearchItems,
	}
}

// RecordRecentSearchItemRoute returns the POST /open/v1/me/recent-items route.
func (h *Handler) RecordRecentSearchItemRoute() Route {
	return Route{
		Entry: authz.HTTPEntry{
			Method:      http.MethodPost,
			Path:        "/open/v1/me/recent-items",
			Credentials: authz.MemberCredentials,
		},
		Handler: h.recordRecentSearchItem,
	}
}

// GlobalSearchRoute returns the POST /open/v1/search route.
func (h *Handler) GlobalSearchRoute() Route {
	return Route{
		Entry: authz.HTTPEntry{
			Method:            http.MethodPost,
			Path:              "/open/v1/search",
			Credentials:       authz.MemberOrInstallationCredentials,
			ApplicationScopes: [][]string{{scopeWorkItemsRead}, {scopeProjectsRead}},
		},
		Handler: h.globalSearch,
	}
}

// SuggestSearchRoute returns the GET /open/v1/search:suggest route.
func (h *Handler) SuggestSearchRoute() Route {
	return Route{
		Entry: authz.HTTPEntry{
			Method:            http.MethodGet,
			Path:              "/open/v1/search:suggest",
			Credentials:       authz.MemberOrInstallationCredentials,
			ApplicationScopes: [][]string{{scopeWorkItemsRead}, {scopeProjectsRead}},
		},
		Handler: h.suggestSearch,
	}
}

type recentSearchItemsResult struct {
	Items []querysearch.RecentSearchItem `json:"items"`
}

func (h *Handler) recentSearchItems(ctx kratoshttp.Context, caller querysearch.Caller, requestID string) error {
	if ctx.Request().URL.RawQuery != "" {
		return h.writeError(ctx, http.StatusBadRequest, errs.CodeInvalidQuery, "recent items do not accept query parameters", nil)
	}
	if h.reader == nil {
		return h.handleError(ctx, requestID, errors.New("search query service not configured"))
	}
	items, err := h.reader.RecentSearchItems(ctx, caller)
	if err != nil {
		return h.handleError(ctx, requestID, err)
	}
	if items == nil {
		items = []querysearch.RecentSearchItem{}
	}
	return ctx.JSON(http.StatusOK, recentSearchItemsResult{Items: items})
}

func (h *Handler) recordRecentSearchItem(ctx kratoshttp.Context, caller querysearch.Caller, requestID string) error {
	if ctx.Request().URL.RawQuery != "" {
		return h.writeError(ctx, http.StatusBadRequest, errs.CodeInvalidQuery, "send the item reference in the JSON body", nil)
	}
	input, ok := h.readRecentSearchItemJSON(ctx)
	if !ok {
		return nil
	}
	if h.writer == nil {
		return h.handleError(ctx, requestID, errors.New("search write service not configured"))
	}
	if err := h.writer.RecordRecentSearchItem(ctx, caller.Subject, input); err != nil {
		return h.handleError(ctx, requestID, err)
	}
	ctx.Response().WriteHeader(http.StatusNoContent)
	return nil
}

func (h *Handler) readRecentSearchItemJSON(ctx kratoshttp.Context) (domainsearch.RecentSearchItemRef, bool) {
	var zero domainsearch.RecentSearchItemRef
	contentType, _, err := mime.ParseMediaType(ctx.Request().Header.Get("Content-Type"))
	if err != nil || contentType != "application/json" {
		_ = h.writeError(ctx, http.StatusUnsupportedMediaType, errs.CodeUnsupportedMediaType, "send an application/json body", nil)
		return zero, false
	}
	response := ctx.Response()
	if unwrapper, ok := response.(interface{ Unwrap() http.ResponseWriter }); ok {
		response = unwrapper.Unwrap()
	}
	reader := http.MaxBytesReader(response, ctx.Request().Body, maxRecentSearchItemBody)
	defer reader.Close()

	decoder := json.NewDecoder(reader)
	var raw json.RawMessage
	if err := decoder.Decode(&raw); err != nil {
		h.writeJSONError(ctx, err)
		return zero, false
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		h.writeJSONError(ctx, err)
		return zero, false
	}
	if err := validateRecentSearchItemJSON(raw); err != nil {
		h.writeJSONError(ctx, err)
		return zero, false
	}
	typed := json.NewDecoder(bytes.NewReader(raw))
	typed.DisallowUnknownFields()
	typed.UseNumber()
	var input domainsearch.RecentSearchItemRef
	if err := typed.Decode(&input); err != nil {
		h.writeJSONError(ctx, err)
		return zero, false
	}
	return input, true
}

func validateRecentSearchItemJSON(raw []byte) error {
	if !utf8.Valid(raw) {
		return errors.New("recent item must use valid UTF-8")
	}
	var ref domainsearch.RecentSearchItemRef
	if err := validateObjectMembers(raw, func(name string, value json.RawMessage) error {
		switch name {
		case "kind":
			return json.Unmarshal(value, &ref.Kind)
		case "id":
			return json.Unmarshal(value, &ref.ID)
		case "projectId":
			if json.Unmarshal(value, &ref.ProjectID) != nil || !identifierPattern.MatchString(ref.ProjectID) {
				return errors.New("invalid recent item project identifier")
			}
		default:
			return errors.New("unknown recent item property")
		}
		return nil
	}); err != nil {
		return err
	}
	switch ref.Kind {
	case "work_item":
		if ref.ProjectID != "" && platformid.IsValidUUIDv7(ref.ID) {
			return nil
		}
	case "view":
		if identifierPattern.MatchString(ref.ID) {
			return nil
		}
	case "dashboard":
		if platformid.IsValidUUIDv7(ref.ID) {
			return nil
		}
	}
	return errors.New("invalid recent item reference")
}

func (h *Handler) globalSearch(ctx kratoshttp.Context, caller querysearch.Caller, requestID string) error {
	if ctx.Request().URL.RawQuery != "" {
		return h.writeError(ctx, http.StatusBadRequest, errs.CodeInvalidQuery, "send search parameters in the JSON body", nil)
	}
	input, ok := h.readGlobalSearchJSON(ctx)
	if !ok {
		return nil
	}
	if h.reader == nil {
		return h.handleError(ctx, requestID, errors.New("search query service not configured"))
	}
	result, err := h.reader.GlobalSearch(ctx, caller, input)
	if err != nil {
		return h.handleError(ctx, requestID, err)
	}
	return ctx.JSON(http.StatusOK, result)
}

func (h *Handler) suggestSearch(ctx kratoshttp.Context, caller querysearch.Caller, requestID string) error {
	params, err := url.ParseQuery(ctx.Request().URL.RawQuery)
	if err != nil {
		return h.writeError(ctx, http.StatusBadRequest, errs.CodeInvalidQuery, "supply valid query parameters", nil)
	}
	for key, values := range params {
		if key != "q" || len(values) != 1 {
			return h.writeError(ctx, http.StatusBadRequest, errs.CodeInvalidQuery, "supply at most one q parameter", nil)
		}
	}
	keyword := params.Get("q")
	if !utf8.ValidString(keyword) || strings.ContainsRune(keyword, 0) {
		return h.writeError(ctx, http.StatusBadRequest, errs.CodeInvalidQuery, "supply a valid search keyword", nil)
	}
	if h.reader == nil {
		return h.handleError(ctx, requestID, errors.New("search query service not configured"))
	}
	result, err := h.reader.SuggestSearch(ctx, caller, keyword)
	if err != nil {
		return h.handleError(ctx, requestID, err)
	}
	return ctx.JSON(http.StatusOK, result)
}

func (h *Handler) readGlobalSearchJSON(ctx kratoshttp.Context) (querysearch.GlobalSearchInput, bool) {
	var zero querysearch.GlobalSearchInput
	contentType, _, err := mime.ParseMediaType(ctx.Request().Header.Get("Content-Type"))
	if err != nil || contentType != "application/json" {
		_ = h.writeError(ctx, http.StatusUnsupportedMediaType, errs.CodeUnsupportedMediaType, "send an application/json body", nil)
		return zero, false
	}
	response := ctx.Response()
	if unwrapper, ok := response.(interface{ Unwrap() http.ResponseWriter }); ok {
		response = unwrapper.Unwrap()
	}
	reader := http.MaxBytesReader(response, ctx.Request().Body, maxSearchJSONBody)
	defer reader.Close()

	decoder := json.NewDecoder(reader)
	var raw json.RawMessage
	if err := decoder.Decode(&raw); err != nil {
		h.writeJSONError(ctx, err)
		return zero, false
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		h.writeJSONError(ctx, err)
		return zero, false
	}
	if err := validateGlobalSearchJSON(raw); err != nil {
		h.writeJSONError(ctx, err)
		return zero, false
	}
	typed := json.NewDecoder(bytes.NewReader(raw))
	typed.DisallowUnknownFields()
	typed.UseNumber()
	var input querysearch.GlobalSearchInput
	if err := typed.Decode(&input); err != nil {
		h.writeJSONError(ctx, err)
		return zero, false
	}
	return input, true
}

func validateGlobalSearchJSON(raw []byte) error {
	if !utf8.Valid(raw) {
		return errors.New("search must use valid UTF-8")
	}
	var hasQuery bool
	err := validateObjectMembers(raw, func(name string, value json.RawMessage) error {
		switch name {
		case "query":
			hasQuery = true
			var keyword string
			if json.Unmarshal(value, &keyword) != nil || strings.ContainsRune(keyword, 0) {
				return errors.New("invalid search keyword")
			}
		case "categories", "spaceIds", "projectIds", "typeIds", "creatorIds", "participantIds", "matchScopes":
			var values []string
			if json.Unmarshal(value, &values) != nil || slices.Contains(values, "") {
				return errors.New("search filters require nonempty string values")
			}
		case "cursors":
			return validateObjectMembers(value, func(_ string, cursor json.RawMessage) error {
				var token string
				return json.Unmarshal(cursor, &token)
			})
		case "limit":
			var limit int
			if json.Unmarshal(value, &limit) != nil || limit < 1 {
				return errors.New("invalid search page limit")
			}
		case "createdFrom", "createdTo", "updatedFrom", "updatedTo", "includeCompleted", "includeArchived":
			// The typed decoder validates timestamps and booleans.
		default:
			return errors.New("unknown search property")
		}
		return nil
	})
	if err == nil && !hasQuery {
		return errors.New("search query is required")
	}
	return err
}

func validateObjectMembers(raw []byte, visit func(string, json.RawMessage) error) error {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	start, err := decoder.Token()
	if err != nil || start != json.Delim('{') {
		return errors.New("expected an object")
	}
	names := make(map[string]struct{})
	for decoder.More() {
		token, err := decoder.Token()
		if err != nil {
			return err
		}
		name, ok := token.(string)
		if !ok {
			return errors.New("expected an object field")
		}
		if _, seen := names[name]; seen {
			return errors.New("duplicate object field")
		}
		names[name] = struct{}{}
		var value json.RawMessage
		if err := decoder.Decode(&value); err != nil {
			return err
		}
		if bytes.Equal(value, []byte("null")) {
			return errors.New("explicit null field")
		}
		if err := visit(name, value); err != nil {
			return err
		}
	}
	return nil
}

func (h *Handler) writeJSONError(ctx kratoshttp.Context, err error) {
	var limit *http.MaxBytesError
	if errors.As(err, &limit) {
		_ = h.writeError(ctx, http.StatusRequestEntityTooLarge, errs.CodeBodyTooLarge, "the request body exceeds this operation's limit", nil)
		return
	}
	_ = h.writeError(ctx, http.StatusBadRequest, errs.CodeInvalidJSON, "expected one JSON object matching the operation schema", nil)
}

func (h *Handler) handleError(ctx kratoshttp.Context, requestID string, err error) error {
	mapped := errs.MapHTTP(err)
	if mapped.WWWAuthenticate != "" {
		ctx.Response().Header().Set("WWW-Authenticate", mapped.WWWAuthenticate)
	}
	if mapped.Internal && h.logFailure != nil {
		h.logFailure(ctx, "API request failed", requestID, err)
	}
	return h.writeError(ctx, mapped.Status, mapped.Code, mapped.Message, mapped.Details)
}

func (h *Handler) writeError(ctx kratoshttp.Context, status int, code, message string, details any) error {
	if h.observeErrorCode != nil {
		h.observeErrorCode(ctx, code)
	}
	return ctx.JSON(status, errs.ResponseBody{
		Code:      code,
		Message:   message,
		RequestID: ctx.Response().Header().Get("X-Request-ID"),
		Details:   details,
	})
}
