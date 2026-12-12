// Package panorama implements the narrow L5 HTTP adapter for read-only panorama
// view query, panorama/space workload timeline, workload navigation, and
// workload source options endpoints.
package panorama

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"
	"github.com/google/uuid"

	querypanorama "ones.local/backend/internal/app/query/panorama"
	"ones.local/backend/internal/kernel/authz"
	"ones.local/backend/internal/platform/errs"
)

const (
	maxPanoramaQueryJSONBody    = 1 << 16
	maxPanoramaWorkloadJSONBody = 1 << 19
)

var identifierPattern = regexp.MustCompile(`^[a-zA-Z0-9_.-]{1,128}$`)

var panoramaWorkloadPreferenceProperties = []string{
	"scope", "teamIds", "memberIds", "includeDirectSubtasks", "includeUnscheduled", "includeNodeTasks", "onlyScheduledMembers",
	"nodeFilters", "memberSort",
}

// Reader is the narrow read-only query interface required by the panorama HTTP adapter.
type Reader interface {
	QueryPanoramaView(ctx context.Context, subject authz.Subject, viewID string, input querypanorama.ViewQueryInput) (querypanorama.ViewPage, error)
	QueryPanoramaWorkloadTimeline(ctx context.Context, subject authz.Subject, viewID string, input querypanorama.WorkloadTimelineInput) (querypanorama.PanoramaWorkloadTimelinePage, error)
	QuerySpaceWorkloadTimeline(ctx context.Context, subject authz.Subject, spaceID string, input querypanorama.WorkloadTimelineInput) (querypanorama.WorkloadTimelinePage, error)
	PanoramaWorkloadNavigation(ctx context.Context, subject authz.Subject, spaceID string) (querypanorama.WorkloadNavigation, error)
	PanoramaWorkloadSourceOptions(ctx context.Context, subject authz.Subject, projectID string) (querypanorama.WorkloadSourceOptions, error)
}

// Route pairs one authorization boundary entry with its authenticated handler.
type Route struct {
	Entry   authz.HTTPEntry
	Handler func(ctx kratoshttp.Context, subject authz.Subject, requestID string) error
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

// Handler serves the 5 read-only panorama HTTP routes.
type Handler struct {
	reader           Reader
	observeErrorCode func(context.Context, string)
	logFailure       func(context.Context, string, string, error)
}

// NewHandler creates a panorama read-only HTTP handler.
func NewHandler(reader Reader, opts ...Option) *Handler {
	h := &Handler{reader: reader}
	for _, opt := range opts {
		if opt != nil {
			opt(h)
		}
	}
	return h
}

// QueryPanoramaViewRoute returns POST /open/v1/panorama-views/{viewId}/records:query.
func (h *Handler) QueryPanoramaViewRoute() Route {
	return Route{
		Entry: authz.HTTPEntry{
			Method:      http.MethodPost,
			Path:        "/open/v1/panorama-views/{viewId}/records:query",
			Credentials: authz.MemberCredentials,
		},
		Handler: h.queryPanoramaView,
	}
}

// QueryPanoramaWorkloadTimelineRoute returns POST /open/v1/panorama-views/{viewId}/workload-timeline:query.
func (h *Handler) QueryPanoramaWorkloadTimelineRoute() Route {
	return Route{
		Entry: authz.HTTPEntry{
			Method:      http.MethodPost,
			Path:        "/open/v1/panorama-views/{viewId}/workload-timeline:query",
			Credentials: authz.MemberCredentials,
		},
		Handler: h.queryPanoramaWorkloadTimeline,
	}
}

// PanoramaWorkloadNavigationRoute returns GET /open/v1/spaces/{spaceId}/workload-navigation.
func (h *Handler) PanoramaWorkloadNavigationRoute() Route {
	return Route{
		Entry: authz.HTTPEntry{
			Method:      http.MethodGet,
			Path:        "/open/v1/spaces/{spaceId}/workload-navigation",
			Credentials: authz.MemberCredentials,
		},
		Handler: h.panoramaWorkloadNavigation,
	}
}

// QuerySpaceWorkloadTimelineRoute returns POST /open/v1/spaces/{spaceId}/workload-timeline:query.
func (h *Handler) QuerySpaceWorkloadTimelineRoute() Route {
	return Route{
		Entry: authz.HTTPEntry{
			Method:      http.MethodPost,
			Path:        "/open/v1/spaces/{spaceId}/workload-timeline:query",
			Credentials: authz.MemberCredentials,
		},
		Handler: h.querySpaceWorkloadTimeline,
	}
}

// PanoramaWorkloadSourceOptionsRoute returns GET /open/v1/projects/{projectId}/workload-source-options.
func (h *Handler) PanoramaWorkloadSourceOptionsRoute() Route {
	return Route{
		Entry: authz.HTTPEntry{
			Method:      http.MethodGet,
			Path:        "/open/v1/projects/{projectId}/workload-source-options",
			Credentials: authz.MemberCredentials,
		},
		Handler: h.panoramaWorkloadSourceOptions,
	}
}

func (h *Handler) queryPanoramaView(ctx kratoshttp.Context, subject authz.Subject, requestID string) error {
	var input querypanorama.ViewQueryInput
	if !h.readJSON(ctx, maxPanoramaQueryJSONBody, validatePanoramaQueryJSON, &input) {
		return nil
	}
	if h.reader == nil {
		return h.handleError(ctx, requestID, errors.New("panorama query service not configured"))
	}
	result, err := h.reader.QueryPanoramaView(ctx, subject, ctx.Vars().Get("viewId"), input)
	if err != nil {
		return h.handleError(ctx, requestID, err)
	}
	if result.Items == nil {
		result.Items = []querypanorama.ViewItem{}
	}
	return ctx.JSON(http.StatusOK, result)
}

func (h *Handler) queryPanoramaWorkloadTimeline(ctx kratoshttp.Context, subject authz.Subject, requestID string) error {
	var input querypanorama.WorkloadTimelineInput
	if !h.readJSON(ctx, maxPanoramaWorkloadJSONBody, func(raw []byte) error {
		return validateWorkloadTimelineJSON(raw, true)
	}, &input) {
		return nil
	}
	if h.reader == nil {
		return h.handleError(ctx, requestID, errors.New("panorama query service not configured"))
	}
	page, err := h.reader.QueryPanoramaWorkloadTimeline(ctx, subject, ctx.Vars().Get("viewId"), input)
	if err != nil {
		return h.handleError(ctx, requestID, err)
	}
	return ctx.JSON(http.StatusOK, page)
}

func (h *Handler) querySpaceWorkloadTimeline(ctx kratoshttp.Context, subject authz.Subject, requestID string) error {
	var input querypanorama.WorkloadTimelineInput
	if !h.readJSON(ctx, maxPanoramaWorkloadJSONBody, func(raw []byte) error {
		return validateWorkloadTimelineJSON(raw, false)
	}, &input) {
		return nil
	}
	if h.reader == nil {
		return h.handleError(ctx, requestID, errors.New("panorama query service not configured"))
	}
	page, err := h.reader.QuerySpaceWorkloadTimeline(ctx, subject, ctx.Vars().Get("spaceId"), input)
	if err != nil {
		return h.handleError(ctx, requestID, err)
	}
	return ctx.JSON(http.StatusOK, page)
}

func (h *Handler) panoramaWorkloadNavigation(ctx kratoshttp.Context, subject authz.Subject, requestID string) error {
	if h.reader == nil {
		return h.handleError(ctx, requestID, errors.New("panorama query service not configured"))
	}
	navigation, err := h.reader.PanoramaWorkloadNavigation(ctx, subject, ctx.Vars().Get("spaceId"))
	if err != nil {
		return h.handleError(ctx, requestID, err)
	}
	if navigation.System == nil {
		navigation.System = []querypanorama.WorkloadNavigationView{}
	}
	if navigation.Personal == nil {
		navigation.Personal = []querypanorama.WorkloadViewPin{}
	}
	return ctx.JSON(http.StatusOK, navigation)
}

func (h *Handler) panoramaWorkloadSourceOptions(ctx kratoshttp.Context, subject authz.Subject, requestID string) error {
	if h.reader == nil {
		return h.handleError(ctx, requestID, errors.New("panorama query service not configured"))
	}
	options, err := h.reader.PanoramaWorkloadSourceOptions(ctx, subject, ctx.Vars().Get("projectId"))
	if err != nil {
		return h.handleError(ctx, requestID, err)
	}
	if options.Types == nil {
		options.Types = []querypanorama.WorkloadSourceOption{}
	}
	for i := range options.Types {
		option := &options.Types[i]
		if option.ScheduleKinds == nil {
			option.ScheduleKinds = []string{}
		}
		if option.Nodes == nil {
			option.Nodes = []querypanorama.WorkloadSourceNode{}
		}
	}
	return ctx.JSON(http.StatusOK, options)
}

// ValidateWorkloadTimelineDefaultsJSON validates the workloadTimelineDefaults object
// embedded in panorama view create/update requests.
func ValidateWorkloadTimelineDefaultsJSON(raw json.RawMessage) error {
	if err := validateObjectProperties(raw, panoramaWorkloadPreferenceProperties...); err != nil {
		return err
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return err
	}
	return validatePanoramaWorkloadPreferences(fields, true)
}

func (h *Handler) readJSON(ctx kratoshttp.Context, sizeLimit int64, validate func([]byte) error, target any) bool {
	contentType, _, err := mime.ParseMediaType(ctx.Request().Header.Get("Content-Type"))
	if err != nil || contentType != "application/json" {
		_ = h.writeError(ctx, http.StatusUnsupportedMediaType, errs.CodeUnsupportedMediaType, "send an application/json body", nil)
		return false
	}
	response := ctx.Response()
	if unwrapper, ok := response.(interface{ Unwrap() http.ResponseWriter }); ok {
		response = unwrapper.Unwrap()
	}
	reader := http.MaxBytesReader(response, ctx.Request().Body, sizeLimit)
	defer reader.Close()

	decoder := json.NewDecoder(reader)
	var raw json.RawMessage
	if err := decoder.Decode(&raw); err != nil {
		h.writeJSONError(ctx, err)
		return false
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		h.writeJSONError(ctx, err)
		return false
	}
	if err := validate(raw); err != nil {
		h.writeJSONError(ctx, err)
		return false
	}
	typed := json.NewDecoder(bytes.NewReader(raw))
	typed.DisallowUnknownFields()
	typed.UseNumber()
	if err := typed.Decode(target); err != nil {
		h.writeJSONError(ctx, err)
		return false
	}
	return true
}

func validatePanoramaQueryJSON(raw []byte) error {
	if err := validateObjectProperties(raw, "search", "limit", "cursor", "filter", "sortColumnId", "sortDirection", "groupColumnId", "skipViewDefaults"); err != nil {
		return err
	}
	return validateObjectMembers(raw, false, func(name string, value json.RawMessage) error {
		switch name {
		case "limit":
			var limit int
			if json.Unmarshal(value, &limit) != nil || limit < 1 || limit > 100 {
				return errors.New("invalid panorama query page size")
			}
		case "skipViewDefaults":
			var skip *bool
			if json.Unmarshal(value, &skip) != nil || skip == nil {
				return errors.New("panorama defaults override must be a boolean")
			}
		case "filter":
			nodes := 32
			return validateRecordFilterJSON(value, 1, &nodes)
		case "sortColumnId", "groupColumnId":
			var id string
			if json.Unmarshal(value, &id) != nil || !validIdentifier(id) {
				return errors.New("invalid view column identifier")
			}
		case "sortDirection":
			var direction string
			if json.Unmarshal(value, &direction) != nil || (direction != "asc" && direction != "desc") {
				return errors.New("invalid view column sort direction")
			}
		}
		return nil
	})
}

func validateWorkloadTimelineJSON(raw []byte, savedView bool) error {
	if !utf8.Valid(raw) {
		return errors.New("workload timeline must use valid UTF-8")
	}
	properties := append([]string{"dateRange", "search", "limit", "cursor", "useViewDefaults"}, panoramaWorkloadPreferenceProperties...)
	if err := validateObjectProperties(raw, properties...); err != nil {
		return err
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return err
	}
	if err := validateFieldDateRangeJSON(fields["dateRange"]); err != nil {
		return err
	}
	if err := validatePanoramaWorkloadPreferences(fields, false); err != nil {
		return err
	}
	var input querypanorama.WorkloadTimelineInput
	if err := json.Unmarshal(raw, &input); err != nil {
		return err
	}
	if savedView && input.UseViewDefaults {
		for _, property := range panoramaWorkloadPreferenceProperties {
			if _, supplied := fields[property]; supplied {
				return errors.New("useViewDefaults cannot be combined with explicit workload timeline preferences")
			}
		}
	}
	if utf8.RuneCountInString(strings.TrimSpace(input.Search)) > 200 || strings.ContainsRune(input.Search, 0) {
		return errors.New("workload timeline search must contain up to 200 characters")
	}
	if _, ok := fields["limit"]; ok && (input.Limit < 1 || input.Limit > 200) {
		return errors.New("workload timeline page size must be between 1 and 200")
	}
	return nil
}

func validatePanoramaWorkloadPreferences(fields map[string]json.RawMessage, saved bool) error {
	var scope string
	if value, supplied := fields["scope"]; supplied {
		if json.Unmarshal(value, &scope) != nil || (scope != "personal" && scope != "team") {
			return errors.New("workload timeline scope must be personal or team")
		}
	}
	if value, supplied := fields["teamIds"]; supplied {
		if saved && scope != "team" {
			return errors.New("saved teamIds require team scope")
		}
		if err := validatePlanningIdentifierList(value, 1, 20, canonicalPlanningUUID); err != nil {
			return err
		}
	}
	if value, supplied := fields["memberIds"]; supplied {
		if saved && scope != "team" {
			return errors.New("saved memberIds require team scope")
		}
		if err := validatePlanningIdentifierList(value, 1, 100, validIdentifier); err != nil {
			return err
		}
	}
	if value, supplied := fields["nodeFilters"]; supplied {
		if err := validatePanoramaWorkloadNodeFiltersJSON(value); err != nil {
			return err
		}
	}
	if value, supplied := fields["memberSort"]; supplied {
		var order string
		if err := json.Unmarshal(value, &order); err != nil {
			return err
		}
		switch order {
		case "allocated_minutes_asc", "allocated_minutes_desc", "scheduled_work_items_asc", "scheduled_work_items_desc":
		default:
			return errors.New("invalid workload timeline member sort")
		}
	}
	return nil
}

func validatePanoramaWorkloadNodeFiltersJSON(raw json.RawMessage) error {
	var entries []json.RawMessage
	if err := json.Unmarshal(raw, &entries); err != nil {
		return err
	}
	if len(entries) == 0 || len(entries) > querypanorama.MaxSources {
		return errors.New("nodeFilters must contain 1 to 200 source pairs")
	}
	seen := make(map[[2]string]bool, len(entries))
	for _, entry := range entries {
		if err := validateObjectProperties(entry, "projectId", "typeId", "nodeIds"); err != nil {
			return err
		}
		var filter struct {
			ProjectID string          `json:"projectId"`
			TypeID    string          `json:"typeId"`
			NodeIDs   json.RawMessage `json:"nodeIds"`
		}
		if err := json.Unmarshal(entry, &filter); err != nil {
			return err
		}
		key := [2]string{filter.ProjectID, filter.TypeID}
		if !validIdentifier(filter.ProjectID) || !validIdentifier(filter.TypeID) || seen[key] {
			return errors.New("nodeFilters must name distinct valid source pairs")
		}
		if err := validatePlanningIdentifierList(filter.NodeIDs, 1, 100, validIdentifier); err != nil {
			return err
		}
		seen[key] = true
	}
	return nil
}

func validateFieldDateRangeJSON(raw json.RawMessage) error {
	if err := validateObjectProperties(raw, "startDate", "endDate"); err != nil {
		return err
	}
	var bounds struct {
		StartDate *string `json:"startDate"`
		EndDate   *string `json:"endDate"`
	}
	if json.Unmarshal(raw, &bounds) != nil || bounds.StartDate == nil || bounds.EndDate == nil {
		return errors.New("date range requires startDate and endDate strings")
	}
	return nil
}

func validateRecordFilterJSON(raw []byte, depth int, nodes *int) error {
	if depth > 4 || *nodes == 0 {
		return errors.New("record filter exceeds its complexity limit")
	}
	*nodes = *nodes - 1
	if err := validateObject(raw); err != nil {
		return err
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return err
	}
	for key, value := range fields {
		switch key {
		case "fieldId", "operator", "value":
		case "anchorFieldId":
			return errors.New("anchorFieldId requires fieldId and operator eq in a related view source")
		case "all", "any":
			var children []json.RawMessage
			if len(fields) != 1 || json.Unmarshal(value, &children) != nil || len(children) == 0 || len(children) > *nodes {
				return errors.New("invalid record filter group")
			}
			for _, child := range children {
				if err := validateRecordFilterJSON(child, depth+1, nodes); err != nil {
					return err
				}
			}
		default:
			return errors.New("unknown record filter property")
		}
	}
	return nil
}

func validatePlanningIdentifierList(raw json.RawMessage, minItems, maxItems int, validID func(string) bool) error {
	var ids []string
	if json.Unmarshal(raw, &ids) != nil || ids == nil || len(ids) < minItems || len(ids) > maxItems {
		return errors.New("expected an identifier array within the allowed size")
	}
	seen := make(map[string]bool, len(ids))
	for _, id := range ids {
		if !validID(id) || seen[id] {
			return errors.New("identifier array entries must be valid and distinct")
		}
		seen[id] = true
	}
	return nil
}

func canonicalPlanningUUID(id string) bool {
	parsed, err := uuid.Parse(id)
	return err == nil && parsed != uuid.Nil && parsed.String() == id
}

func validIdentifier(value string) bool {
	return identifierPattern.MatchString(value)
}

func validateObject(raw []byte) error {
	return validateObjectMembers(raw, true, nil)
}

func validateObjectMembers(raw []byte, foldNames bool, visit func(string, json.RawMessage) error) error {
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
		field, ok := token.(string)
		if !ok {
			return errors.New("expected an object field")
		}
		name := field
		if foldNames {
			name = strings.ToLower(field)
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
		if visit != nil {
			if err := visit(name, value); err != nil {
				return err
			}
		}
	}
	return nil
}

func validateObjectProperties(raw []byte, properties ...string) error {
	if err := validateObject(raw); err != nil {
		return err
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return err
	}
	for key := range fields {
		if !slices.Contains(properties, key) {
			return errors.New("unknown object property")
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
