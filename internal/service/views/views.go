// Package views implements the HTTP adapter for project view read
// endpoints (list saved views, get saved view detail, and query project tree view).
package views

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"regexp"
	"strings"
	"unicode/utf8"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"

	insightspb "github.com/AsterLabsHQ/aster-proto/business/insights/v1"
	sharedinsightspb "github.com/AsterLabsHQ/aster-proto/common/insights/v1"
	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	platformid "github.com/AsterLabsHQ/aster-server/internal/biz/id"
	viewsquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/views"
	"github.com/AsterLabsHQ/aster-server/internal/service/httperr"
	routeauth "github.com/AsterLabsHQ/aster-server/internal/service/route"
)

const (
	maxTreeQueryJSONBody = 1 << 16
	scopeWorkItemsRead   = "work_items:read"
)

var identifierPattern = regexp.MustCompile(`^[a-zA-Z0-9_.-]{1,128}$`)

// Route pairs one authorization boundary entry with its authenticated handler.
type Route struct {
	Entry   routeauth.HTTPEntry
	Handler func(ctx kratoshttp.Context, caller viewsquery.Caller, requestID string) error
}

// Option configures optional observability hooks on Handler.
type Option func(*Handler)

// WithErrorCodeObserver records the error code on the active access log entry.
func WithErrorCodeObserver(observe func(context.Context, string)) Option {
	return func(h *Handler) { h.observeErrorCode = observe }
}

// WithFailureLogger logs masked internal errors on the active request context.
func WithFailureLogger(logFn func(context.Context, string, string, error)) Option {
	return func(h *Handler) { h.logFailure = logFn }
}

// Handler serves the migrated project views read HTTP routes.
type Handler struct {
	reader           viewsquery.Reader
	observeErrorCode func(context.Context, string)
	logFailure       func(context.Context, string, string, error)
}

// NewHandler creates a project views read HTTP handler.
func NewHandler(reader viewsquery.Reader, opts ...Option) *Handler {
	h := &Handler{reader: reader}
	for _, opt := range opts {
		if opt != nil {
			opt(h)
		}
	}
	return h
}

// ListViewsRoute returns the GET /open/v1/projects/{projectId}/views route.
func (h *Handler) ListViewsRoute() Route {
	return Route{
		Entry: routeauth.HTTPEntry{
			Binding:     routeauth.HTTP(insightspb.OperationBusinessViewsAPIListSavedViews),
			Credentials: authz.MemberCredentials,
		},
		Handler: h.listViews,
	}
}

// GetViewRoute returns the GET /open/v1/projects/{projectId}/views/{viewId} route.
func (h *Handler) GetViewRoute() Route {
	return Route{
		Entry: routeauth.HTTPEntry{
			Binding:     routeauth.HTTP(insightspb.OperationBusinessViewsAPIGetSavedView),
			Credentials: authz.MemberCredentials,
		},
		Handler: h.getView,
	}
}

// QueryProjectViewTreeRoute returns the POST /open/v1/projects/{projectId}/views/{viewId}/records:query-tree route.
func (h *Handler) QueryProjectViewTreeRoute() Route {
	return Route{
		Entry: routeauth.HTTPEntry{
			Binding:           routeauth.HTTP(sharedinsightspb.OperationViewsAPIQueryProjectViewTree),
			Credentials:       authz.MemberOrInstallationCredentials,
			ApplicationScopes: [][]string{{scopeWorkItemsRead}},
		},
		Handler: h.queryProjectViewTree,
	}
}

func (h *Handler) listViews(ctx kratoshttp.Context, caller viewsquery.Caller, requestID string) error {
	if h.reader == nil {
		return h.handleError(ctx, requestID, errors.New("views query service not configured"))
	}
	items, err := h.reader.Views(ctx, caller.Subject, ctx.Vars().Get("projectId"))
	if err != nil {
		return h.handleError(ctx, requestID, err)
	}
	if items == nil {
		items = []viewsquery.ProjectViewSettings{}
	}
	return ctx.JSON(http.StatusOK, map[string]any{"items": items})
}

func (h *Handler) getView(ctx kratoshttp.Context, caller viewsquery.Caller, requestID string) error {
	if h.reader == nil {
		return h.handleError(ctx, requestID, errors.New("views query service not configured"))
	}
	vars := ctx.Vars()
	item, err := h.reader.View(ctx, caller.Subject, vars.Get("projectId"), vars.Get("viewId"))
	if err != nil {
		return h.handleError(ctx, requestID, err)
	}
	return ctx.JSON(http.StatusOK, item)
}

func (h *Handler) queryProjectViewTree(ctx kratoshttp.Context, caller viewsquery.Caller, requestID string) error {
	if ctx.Request().URL.RawQuery != "" {
		return h.writeError(ctx, http.StatusBadRequest, "invalid_query", "supply tree query options in the request body", nil)
	}
	vars := ctx.Vars()
	projectID, viewID := vars.Get("projectId"), vars.Get("viewId")
	if !identifierPattern.MatchString(projectID) || !identifierPattern.MatchString(viewID) {
		return h.writeError(ctx, http.StatusBadRequest, "invalid_identifier", "supply valid projectId and viewId", nil)
	}
	input, ok := h.readTreeQueryJSON(ctx)
	if !ok {
		return nil
	}
	if h.reader == nil {
		return h.handleError(ctx, requestID, errors.New("views query service not configured"))
	}
	page, err := h.reader.QueryProjectViewTree(ctx, caller, projectID, viewID, input)
	if err != nil {
		return h.handleError(ctx, requestID, err)
	}
	return ctx.JSON(http.StatusOK, page)
}

func (h *Handler) readTreeQueryJSON(ctx kratoshttp.Context) (viewsquery.TreeQuery, bool) {
	var zero viewsquery.TreeQuery
	contentType, _, err := mime.ParseMediaType(ctx.Request().Header.Get("Content-Type"))
	if err != nil || contentType != "application/json" {
		_ = h.writeError(ctx, http.StatusUnsupportedMediaType, errs.CodeUnsupportedMediaType, "send an application/json body", nil)
		return zero, false
	}
	response := ctx.Response()
	if unwrapper, ok := response.(interface{ Unwrap() http.ResponseWriter }); ok {
		response = unwrapper.Unwrap()
	}
	reader := http.MaxBytesReader(response, ctx.Request().Body, maxTreeQueryJSONBody)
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
	if err := validateTreeQueryJSON(raw); err != nil {
		h.writeJSONError(ctx, err)
		return zero, false
	}
	var input viewsquery.TreeQuery
	if err := routeauth.DecodeJSON(ctx, raw, &input); err != nil {
		h.writeJSONError(ctx, err)
		return zero, false
	}
	return input, true
}

func validateTreeQueryJSON(raw []byte) error {
	var parent, level bool
	err := validateObjectMembers(raw, func(name string, value json.RawMessage) error {
		switch name {
		case "offset", "positionOf", "toggledIds":
			// The query checks the values.
		case "limit", "parentLevel", "expandDepth":
			if name == "parentLevel" {
				level = true
			}
			maximum := 10
			switch name {
			case "limit":
				maximum = 100
			case "parentLevel":
				maximum = 9
			}
			var number int
			if json.Unmarshal(value, &number) != nil || number < 1 || number > maximum {
				return errors.New("invalid tree query " + name)
			}
		case "parentId":
			parent = true
			var id string
			if json.Unmarshal(value, &id) != nil || !platformid.IsValidUUIDv7(id) {
				return errors.New("invalid tree parent work item id")
			}
		case "cursor":
			var cursor string
			if json.Unmarshal(value, &cursor) != nil || len(cursor) > 2048 {
				return errors.New("invalid tree cursor")
			}
		case "search":
			var search string
			if !utf8.Valid(value) || json.Unmarshal(value, &search) != nil ||
				strings.ContainsRune(search, 0) || utf8.RuneCountInString(strings.TrimSpace(search)) > 200 {
				return errors.New("invalid tree search")
			}
		case "quickFilterIds":
			var ids []string
			if json.Unmarshal(value, &ids) != nil || ids == nil || len(ids) > viewsquery.MaxViewQuickFilters {
				return errors.New("quickFilterIds must be an array of up to 10 unique identifiers")
			}
			seen := make(map[string]struct{}, len(ids))
			for _, id := range ids {
				if !identifierPattern.MatchString(id) {
					return errors.New("invalid quickFilterId")
				}
				if _, dup := seen[id]; dup {
					return errors.New("duplicate quickFilterId")
				}
				seen[id] = struct{}{}
			}
		default:
			return errors.New("unknown tree query property")
		}
		return nil
	})
	if err == nil && parent != level {
		return errors.New("parentId and parentLevel must be supplied together")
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
	mapped := httperr.MapHTTP(err)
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
	return ctx.JSON(status, httperr.ResponseBody{
		Code:      code,
		Message:   message,
		RequestID: ctx.Response().Header().Get("X-Request-ID"),
		Details:   details,
	})
}
