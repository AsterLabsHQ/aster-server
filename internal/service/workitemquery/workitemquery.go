// Package workitemquery implements the HTTP adapter for read-only
// single-project work-item list/query, cross-project work-item query, and
// CSV/XLSX work-item export endpoints.
package workitemquery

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
	"strconv"
	"strings"
	"unicode/utf8"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"

	workitempb "github.com/AsterLabsHQ/aster-proto/business/workitem/v1"
	sharedworkitempb "github.com/AsterLabsHQ/aster-proto/common/workitem/v1"
	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	workitemquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/workitem"
	"github.com/AsterLabsHQ/aster-server/internal/biz/validate"
	viewsmodel "github.com/AsterLabsHQ/aster-server/internal/biz/views/model"
	"github.com/AsterLabsHQ/aster-server/internal/service/httperr"
	routeauth "github.com/AsterLabsHQ/aster-server/internal/service/route"
)

const (
	maxRecordValueJSONBody = 1 << 18
	scopeWorkItemsRead     = "work_items:read"
)

var identifierPattern = regexp.MustCompile(`^[a-zA-Z0-9_.-]{1,128}$`)

// Route pairs one authorization boundary entry with its authenticated handler.
type Route struct {
	Entry   routeauth.HTTPEntry
	Handler func(ctx kratoshttp.Context, caller workitemquery.Caller, requestID string) error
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

// Handler serves the read-only work-item query and export HTTP routes.
type Handler struct {
	reader           workitemquery.Reader
	observeErrorCode func(context.Context, string)
	logFailure       func(context.Context, string, string, error)
}

// NewHandler creates a work-item query/export HTTP handler.
func NewHandler(reader workitemquery.Reader, opts ...Option) *Handler {
	h := &Handler{reader: reader}
	for _, opt := range opts {
		if opt != nil {
			opt(h)
		}
	}
	return h
}

// ListRecordsRoute returns the GET /open/v1/projects/{projectId}/records route.
func (h *Handler) ListRecordsRoute() Route {
	return Route{
		Entry: routeauth.HTTPEntry{
			Binding:           routeauth.HTTP(sharedworkitempb.OperationRecordsAPIListRecords),
			Credentials:       authz.MemberOrInstallationCredentials,
			ApplicationScopes: [][]string{{scopeWorkItemsRead}},
		},
		Handler: h.listRecords,
	}
}

// QueryRecordsRoute returns the POST /open/v1/projects/{projectId}/records:query route.
func (h *Handler) QueryRecordsRoute() Route {
	return Route{
		Entry: routeauth.HTTPEntry{
			Binding:           routeauth.HTTP(sharedworkitempb.OperationRecordsAPIQueryRecords),
			Credentials:       authz.MemberOrInstallationCredentials,
			ApplicationScopes: [][]string{{scopeWorkItemsRead}},
		},
		Handler: h.queryRecords,
	}
}

// GroupRecordsRoute returns the POST /open/v1/projects/{projectId}/records:group route.
func (h *Handler) GroupRecordsRoute() Route {
	return Route{
		Entry: routeauth.HTTPEntry{
			Binding:     routeauth.HTTP(workitempb.OperationBusinessRecordsAPIGroupRecords),
			Credentials: authz.MemberCredentials,
		},
		Handler: h.groupRecords,
	}
}

// SelectRecordsRoute returns the POST /open/v1/projects/{projectId}/records:select route.
func (h *Handler) SelectRecordsRoute() Route {
	return Route{
		Entry: routeauth.HTTPEntry{
			Binding:     routeauth.HTTP(workitempb.OperationBusinessRecordsAPISelectRecords),
			Credentials: authz.MemberCredentials,
		},
		Handler: h.selectRecords,
	}
}

// ListRecordChangesRoute returns the POST /open/v1/projects/{projectId}/records:changes route.
func (h *Handler) ListRecordChangesRoute() Route {
	return Route{
		Entry: routeauth.HTTPEntry{
			Binding:     routeauth.HTTP(workitempb.OperationBusinessRecordsAPIListRecordChanges),
			Credentials: authz.MemberCredentials,
		},
		Handler: h.listRecordChanges,
	}
}

// QueryRecordsAcrossProjectsRoute returns the POST /open/v1/records:query route.
func (h *Handler) QueryRecordsAcrossProjectsRoute() Route {
	return Route{
		Entry: routeauth.HTTPEntry{
			Binding:           routeauth.HTTP(sharedworkitempb.OperationRecordsAPIQueryRecordsAcrossProjects),
			Credentials:       authz.MemberOrInstallationCredentials,
			ApplicationScopes: [][]string{{scopeWorkItemsRead}},
		},
		Handler: h.queryRecordsAcrossProjects,
	}
}

// ExportRecordsRoute returns the POST /open/v1/projects/{projectId}/records:export route.
func (h *Handler) ExportRecordsRoute() Route {
	return Route{
		Entry: routeauth.HTTPEntry{
			Binding:           routeauth.HTTP(sharedworkitempb.OperationRecordsAPIExportRecords),
			Credentials:       authz.MemberOrInstallationCredentials,
			ApplicationScopes: [][]string{{scopeWorkItemsRead}},
		},
		Handler: h.exportRecords,
	}
}

func (h *Handler) listRecords(ctx kratoshttp.Context, caller workitemquery.Caller, requestID string) error {
	params, err := routeauth.Query(ctx)
	if err != nil {
		return h.writeError(ctx, http.StatusBadRequest, errs.CodeInvalidQuery, "supply valid query parameters", nil)
	}
	for key, values := range params {
		switch key {
		case "typeId", "statusId":
		case "search", "assigneeId", "businessLineId", "hasNewWorkflowVersion", "sort", "limit", "cursor":
			if len(values) > 1 {
				return h.writeError(ctx, http.StatusBadRequest, errs.CodeInvalidQuery, "supply a single value for "+key, nil)
			}
		default:
			return h.writeError(ctx, http.StatusBadRequest, errs.CodeInvalidQuery, "unknown record list query parameter", nil)
		}
	}
	input := workitemquery.RecordQueryInput{
		TypeIDs:        params["typeId"],
		StatusIDs:      params["statusId"],
		Search:         params.Get("search"),
		AssigneeID:     params.Get("assigneeId"),
		BusinessLineID: params.Get("businessLineId"),
		Sort:           params.Get("sort"),
		Cursor:         params.Get("cursor"),
	}
	if params.Has("businessLineId") && !validIdentifier(input.BusinessLineID) {
		return h.writeError(ctx, http.StatusBadRequest, errs.CodeInvalidQuery, "supply a valid business line identifier", nil)
	}
	if params.Has("hasNewWorkflowVersion") {
		value := params.Get("hasNewWorkflowVersion")
		if value != "true" && value != "false" {
			return h.writeError(ctx, http.StatusBadRequest, errs.CodeInvalidQuery, "hasNewWorkflowVersion must be true or false", nil)
		}
		hasNewVersion := value == "true"
		input.HasNewWorkflowVersion = &hasNewVersion
	}
	if params.Has("limit") {
		limit, err := strconv.Atoi(params.Get("limit"))
		if err != nil || limit < 1 || limit > 100 {
			return h.writeError(ctx, http.StatusBadRequest, "invalid_limit", "limit must be between 1 and 100", nil)
		}
		input.Limit = limit
	}
	return h.respondRecordQuery(ctx, caller, requestID, input)
}

func (h *Handler) queryRecords(ctx kratoshttp.Context, caller workitemquery.Caller, requestID string) error {
	var input workitemquery.RecordQueryInput
	if !h.readJSON(ctx, ValidateRecordQueryJSON, &input) {
		return nil
	}
	return h.respondRecordQuery(ctx, caller, requestID, input)
}

func (h *Handler) respondRecordQuery(ctx kratoshttp.Context, caller workitemquery.Caller, requestID string, input workitemquery.RecordQueryInput) error {
	projectID := ctx.Vars().Get("projectId")
	if !validIdentifier(projectID) {
		return h.writeError(ctx, http.StatusBadRequest, "invalid_identifier", "invalid project identifier", nil)
	}
	if h.reader == nil {
		return h.handleError(ctx, requestID, errors.New("workitem query service not configured"))
	}
	result, err := h.reader.QueryRecords(ctx, caller, projectID, input)
	if err != nil {
		return h.handleError(ctx, requestID, err)
	}
	if result.Items == nil {
		result.Items = []workitemquery.RecordQueryItem{}
	}
	return ctx.JSON(http.StatusOK, result)
}

func (h *Handler) groupRecords(ctx kratoshttp.Context, caller workitemquery.Caller, requestID string) error {
	var input workitemquery.RecordGroupInput
	if !h.readJSON(ctx, validateRecordGroupJSON, &input) {
		return nil
	}
	if !input.ValidWindows() {
		return h.writeError(ctx, http.StatusBadRequest, "invalid_record_group", "请按状态指定有效且不重复的看板窗口，最多 25 个窗口，每个最多 50 条，合计最多 200 条", nil)
	}
	projectID := ctx.Vars().Get("projectId")
	if !validIdentifier(projectID) {
		return h.writeError(ctx, http.StatusBadRequest, "invalid_identifier", "invalid project identifier", nil)
	}
	if h.reader == nil {
		return h.handleError(ctx, requestID, errors.New("workitem query service not configured"))
	}
	result, err := h.reader.GroupRecords(ctx, caller, projectID, input)
	if err != nil {
		return h.handleError(ctx, requestID, err)
	}
	if result.Groups == nil {
		result.Groups = []workitemquery.RecordGroup{}
	}
	return ctx.JSON(http.StatusOK, result)
}

func (h *Handler) selectRecords(ctx kratoshttp.Context, caller workitemquery.Caller, requestID string) error {
	var input workitemquery.RecordSelectionInput
	if !h.readJSON(ctx, validateRecordSelectionJSON, &input) {
		return nil
	}
	projectID := ctx.Vars().Get("projectId")
	if !validIdentifier(projectID) {
		return h.writeError(ctx, http.StatusBadRequest, "invalid_identifier", "invalid project identifier", nil)
	}
	if h.reader == nil {
		return h.handleError(ctx, requestID, errors.New("workitem query service not configured"))
	}
	result, err := h.reader.SelectRecords(ctx, caller, projectID, input)
	if err != nil {
		return h.handleError(ctx, requestID, err)
	}
	if result.Items == nil {
		result.Items = []workitemquery.RecordSelectionItem{}
	}
	return ctx.JSON(http.StatusOK, result)
}

func (h *Handler) listRecordChanges(ctx kratoshttp.Context, caller workitemquery.Caller, requestID string) error {
	var input workitemquery.RecordChangeInput
	if !h.readJSON(ctx, validateRecordChangeJSON, &input) {
		return nil
	}
	projectID := ctx.Vars().Get("projectId")
	if !validIdentifier(projectID) {
		return h.writeError(ctx, http.StatusBadRequest, "invalid_identifier", "invalid project identifier", nil)
	}
	if h.reader == nil {
		return h.handleError(ctx, requestID, errors.New("workitem query service not configured"))
	}
	result, err := h.reader.RecordChanges(ctx, caller, projectID, input)
	if err != nil {
		return h.handleError(ctx, requestID, err)
	}
	return ctx.JSON(http.StatusOK, result)
}

func validateRecordChangeJSON(raw []byte) error {
	if err := validateObjectProperties(raw, "cursor", "recordIds"); err != nil {
		return err
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return err
	}
	for name, value := range fields {
		if string(value) == "null" || name == "cursor" && string(value) == `""` {
			return errors.New(name + " cannot be null or empty")
		}
	}
	return nil
}

func validateRecordSelectionJSON(raw []byte) error {
	if err := validateObjectProperties(raw, "query", "offset", "limit"); err != nil {
		return err
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return err
	}
	if err := validateRangeJSON(fields, "offset", 0, 1_000_000); err != nil {
		return err
	}
	if err := validateRangeJSON(fields, "limit", 1, 5000); err != nil {
		return err
	}
	return validateRecordSetJSON(fields["query"])
}

// validateRangeJSON accepts an absent member or a whole number in the range.
func validateRangeJSON(fields map[string]json.RawMessage, name string, least, most int) error {
	var number int
	if value := fields[name]; value != nil &&
		(json.Unmarshal(value, &number) != nil || string(value) == "null" || number < least || number > most) {
		return errors.New(name + " is out of range")
	}
	return nil
}

// validateRecordSetJSON accepts an absent query or one without paging members.
func validateRecordSetJSON(raw json.RawMessage) error {
	if raw == nil {
		return nil
	}
	if err := validateObjectProperties(raw, "typeIds", "statusIds", "search", "assigneeId", "unassigned", "businessLineId", "businessLineFilter",
		"hasNewWorkflowVersion", "displayCode", "viewId", "quickFilterIds", "filter", "sort", "formulaSort", "fieldSorts"); err != nil {
		return err
	}
	return ValidateRecordQueryJSON(raw)
}

func validateRecordGroupJSON(raw []byte) error {
	if err := validateObjectProperties(raw, "query", "groupBy", "swimlaneBy", "search", "limit", "windows", "fieldIds"); err != nil {
		return err
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return err
	}
	if err := validateRecordSetJSON(fields["query"]); err != nil {
		return err
	}
	if err := validateRangeJSON(fields, "limit", 1, workitemquery.MaxRecordGroups); err != nil {
		return err
	}
	if value := fields["windows"]; value != nil {
		var windows []json.RawMessage
		if err := json.Unmarshal(value, &windows); err != nil {
			return err
		}
		for _, window := range windows {
			if err := validateObjectProperties(window, "statusId", "laneKey", "offset", "limit"); err != nil {
				return err
			}
		}
		if fields["search"] != nil {
			return errs.Invalid("invalid_record_group", "看板窗口不能与标签搜索一起使用")
		}
	}
	var search *string
	if value := fields["search"]; value != nil &&
		(json.Unmarshal(value, &search) != nil || search == nil || utf8.RuneCountInString(*search) > 200) {
		return errors.New("search must be a text of up to 200 characters")
	}
	for _, name := range []string{"groupBy", "swimlaneBy"} {
		dimension := fields[name]
		if dimension == nil && name == "swimlaneBy" {
			continue
		}
		if err := validateObjectProperties(dimension, "fieldId", "property"); err != nil {
			return err
		}
		var by map[string]string
		if err := json.Unmarshal(dimension, &by); err != nil || len(by) != 1 {
			return errors.New("分组维度须指定一个字段或内置属性")
		}
	}
	return nil
}

func (h *Handler) queryRecordsAcrossProjects(ctx kratoshttp.Context, caller workitemquery.Caller, requestID string) error {
	var input workitemquery.CrossProjectRecordQueryInput
	if !h.readJSON(ctx, validateCrossProjectRecordQueryJSON, &input) {
		return nil
	}
	if h.reader == nil {
		return h.handleError(ctx, requestID, errors.New("workitem query service not configured"))
	}
	result, err := h.reader.QueryRecordsAcrossProjects(ctx, caller, input)
	if err != nil {
		return h.handleError(ctx, requestID, err)
	}
	if result.Items == nil {
		result.Items = []workitemquery.CrossProjectRecordQueryItem{}
	}
	if result.ProjectRevisions == nil {
		result.ProjectRevisions = []workitemquery.CrossRecordProjectRevision{}
	}
	return ctx.JSON(http.StatusOK, result)
}

func (h *Handler) exportRecords(ctx kratoshttp.Context, caller workitemquery.Caller, requestID string) error {
	projectID := ctx.Vars().Get("projectId")
	if !validIdentifier(projectID) {
		return h.writeError(ctx, http.StatusBadRequest, "invalid_identifier", "invalid project identifier", nil)
	}
	var input workitemquery.RecordExportInput
	if !h.readJSON(ctx, ValidateRecordExportJSON, &input) {
		return nil
	}
	if h.reader == nil {
		return h.handleError(ctx, requestID, errors.New("workitem query service not configured"))
	}
	result, err := h.reader.ExportRecords(ctx, caller, projectID, input)
	if err != nil {
		return h.handleError(ctx, requestID, err)
	}
	filename := result.Filename
	if filename == "" {
		if input.Format == workitemquery.FormatXLSX {
			filename = "work-items.xlsx"
		} else {
			filename = "work-items.csv"
		}
	}
	contentType := result.ContentType
	if contentType == "" {
		if input.Format == workitemquery.FormatXLSX {
			contentType = workitemquery.ContentTypeXLSX
		} else {
			contentType = workitemquery.ContentTypeCSV
		}
	}
	payload := result.Content
	if payload == nil {
		payload = result.CSV
	}
	headers := ctx.Response().Header()
	headers.Set("Content-Disposition", `attachment; filename="`+filename+`"`)
	headers.Set("Cache-Control", "no-store")
	headers.Set("X-Content-Type-Options", "nosniff")
	headers.Set("X-Exported-Records", strconv.Itoa(result.Count))
	return ctx.Blob(http.StatusOK, contentType, payload)
}

func (h *Handler) readJSON(ctx kratoshttp.Context, validate func([]byte) error, target any) bool {
	contentType, _, err := mime.ParseMediaType(ctx.Request().Header.Get("Content-Type"))
	if err != nil || contentType != "application/json" {
		_ = h.writeError(ctx, http.StatusUnsupportedMediaType, errs.CodeUnsupportedMediaType, "send an application/json body", nil)
		return false
	}
	response := ctx.Response()
	if unwrapper, ok := response.(interface{ Unwrap() http.ResponseWriter }); ok {
		response = unwrapper.Unwrap()
	}
	reader := http.MaxBytesReader(response, ctx.Request().Body, maxRecordValueJSONBody)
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
		if domain, ok := errs.As(err); ok {
			_ = h.writeError(ctx, domain.Status, domain.Code, domain.Message, domain.Details)
		} else {
			h.writeJSONError(ctx, err)
		}
		return false
	}
	if err := routeauth.DecodeJSON(ctx, raw, target); err != nil {
		h.writeJSONError(ctx, err)
		return false
	}
	return true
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

// Pure JSON schema validators (shared with other read adapters via internal/server).
func validIdentifier(value string) bool {
	return identifierPattern.MatchString(value)
}

func validIdentifiers(values []string) bool {
	for _, value := range values {
		if !validIdentifier(value) {
			return false
		}
	}
	return true
}

func validateObject(raw []byte) error {
	return validateObjectMembers(raw, true, nil)
}

func validateObjectMembers(raw []byte, foldNames bool, visit func(string, json.RawMessage) error, nullableFields ...string) error {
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
		if bytes.Equal(value, []byte("null")) && !slices.Contains(nullableFields, name) {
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

// ValidateRecordQueryJSON validates a single-project work-item query payload.
func ValidateRecordQueryJSON(raw []byte) error {
	if err := validateObject(raw); err != nil {
		return err
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return err
	}
	orders := 0
	for _, name := range []string{"sort", "formulaSort", "fieldSorts"} {
		if fields[name] != nil {
			orders++
		}
	}
	if orders > 1 {
		return errors.New("choose one of sort, formulaSort and fieldSorts")
	}
	if fields["cursor"] != nil && (fields["offset"] != nil || fields["positionOf"] != nil) {
		return errors.New("a cursor cannot be combined with offset or positionOf")
	}
	if fields["assigneeId"] != nil && fields["unassigned"] != nil {
		return errors.New("choose one of assigneeId and unassigned")
	}
	for key, value := range fields {
		switch key {
		case "typeIds", "statusIds", "search", "assigneeId", "viewId", "fieldIds", "sort", "cursor":
		case "quickFilterIds":
			var ids []string
			if json.Unmarshal(value, &ids) != nil || ids == nil || !validate.ValidDefinitionIDs(ids, viewsmodel.MaxViewQuickFilters) {
				return errors.New("quickFilterIds must be an array of up to 10 unique identifiers")
			}
		case "formulaSort":
			if err := ValidateRecordFormulaSortJSON(value); err != nil {
				return err
			}
		case "fieldSorts":
			if err := ValidateRecordFieldSortsJSON(value); err != nil {
				return err
			}
		case "includeTotal":
			if string(value) != "true" && string(value) != "false" {
				return errors.New("includeTotal must be a boolean")
			}
		case "offset":
			var offset int
			if json.Unmarshal(value, &offset) != nil || string(value) == "null" || offset < 0 || offset > 1_000_000 {
				return errors.New("offset must be between 0 and 1000000")
			}
		case "positionOf":
			var id string
			if json.Unmarshal(value, &id) != nil || !validIdentifier(id) {
				return errors.New("invalid work item identifier")
			}
		case "unassigned":
			if string(value) != "true" {
				return errors.New("unassigned accepts only true")
			}
		case "displayCode":
			var code string
			if json.Unmarshal(value, &code) != nil || code == "" {
				return errors.New("invalid work item display code")
			}
		case "businessLineId":
			var id string
			if json.Unmarshal(value, &id) != nil || !validIdentifier(id) {
				return errors.New("invalid business line identifier")
			}
		case "businessLineFilter":
			if err := ValidateBusinessLineFilterJSON(value); err != nil {
				return err
			}
		case "hasNewWorkflowVersion":
			if string(value) != "true" && string(value) != "false" {
				return errors.New("hasNewWorkflowVersion must be a boolean")
			}
		case "limit":
			var limit int
			if json.Unmarshal(value, &limit) != nil || limit < 1 || limit > 100 {
				return errors.New("invalid record query page size")
			}
		case "filter":
			nodes := viewsmodel.MaxRecordFilterNodes
			if err := ValidateRecordFilterJSON(value, 1, &nodes); err != nil {
				return err
			}
		default:
			return errors.New("unknown record query property")
		}
	}
	return nil
}

// ValidateRecordFormulaSortJSON validates a formulaSort object.
func ValidateRecordFormulaSortJSON(raw json.RawMessage) error {
	if err := validateObjectProperties(raw, "fieldId", "direction"); err != nil {
		return err
	}
	var sort struct {
		FieldID   string `json:"fieldId"`
		Direction string `json:"direction"`
	}
	if json.Unmarshal(raw, &sort) != nil || !validIdentifier(sort.FieldID) || (sort.Direction != "asc" && sort.Direction != "desc") {
		return errors.New("formulaSort requires a valid fieldId and direction asc or desc")
	}
	return nil
}

// ValidateRecordFieldSortsJSON validates a fieldSorts list.
func ValidateRecordFieldSortsJSON(raw json.RawMessage) error {
	var sorts []json.RawMessage
	if json.Unmarshal(raw, &sorts) != nil || len(sorts) == 0 || len(sorts) > 3 {
		return errors.New("fieldSorts requires one to three sort keys")
	}
	for _, item := range sorts {
		if err := validateObjectProperties(item, "fieldId", "property", "direction"); err != nil {
			return err
		}
		var sort struct {
			FieldID   *string `json:"fieldId"`
			Property  *string `json:"property"`
			Direction string  `json:"direction"`
		}
		if json.Unmarshal(item, &sort) != nil || (sort.FieldID == nil) == (sort.Property == nil) ||
			(sort.FieldID != nil && !validIdentifier(*sort.FieldID)) || (sort.Direction != "asc" && sort.Direction != "desc") {
			return errors.New("a sort key requires either fieldId or property and direction asc or desc")
		}
	}
	return nil
}

// ValidateBusinessLineFilterJSON validates a businessLineFilter object.
func ValidateBusinessLineFilterJSON(raw json.RawMessage) error {
	if err := validateObjectProperties(raw, "lineIds", "routingKeys", "includeDescendants", "includeUnassigned"); err != nil {
		return err
	}
	return validateObjectMembers(raw, false, func(name string, value json.RawMessage) error {
		switch name {
		case "lineIds", "routingKeys":
			var ids []string
			if json.Unmarshal(value, &ids) != nil || len(ids) > 40 {
				return errors.New("invalid business line filter selectors")
			}
			for _, id := range ids {
				if !validIdentifier(id) {
					return errors.New("invalid business line filter identifier")
				}
			}
		case "includeDescendants", "includeUnassigned":
			var enabled bool
			if json.Unmarshal(value, &enabled) != nil {
				return errors.New("invalid business line filter option")
			}
		}
		return nil
	})
}

// ValidateRecordFilterJSON validates a record filter tree without anchor fields.
func ValidateRecordFilterJSON(raw []byte, depth int, nodes *int) error {
	return ValidateRecordFilterWithAnchorJSON(raw, depth, nodes, false)
}

// ValidateRecordFilterWithAnchorJSON validates a record filter tree, optionally allowing anchorFieldId.
func ValidateRecordFilterWithAnchorJSON(raw []byte, depth int, nodes *int, allowAnchor bool) error {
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
		case "fieldId", "property", "part", "operator", "value":
		case "includeCurrentMember":
			if string(value) != "true" {
				return errors.New("includeCurrentMember must be true")
			}
		case "relativeDate":
			if err := validateRelativeDateJSON(value); err != nil {
				return err
			}
		case "anchorFieldId":
			var fieldID, anchorFieldID, operator string
			if !allowAnchor || len(fields) != 3 || json.Unmarshal(value, &anchorFieldID) != nil ||
				json.Unmarshal(fields["fieldId"], &fieldID) != nil || json.Unmarshal(fields["operator"], &operator) != nil ||
				!validIdentifier(fieldID) || !validIdentifier(anchorFieldID) || operator != "eq" {
				return errors.New("anchorFieldId requires fieldId and operator eq in a related view source")
			}
		case "all", "any":
			var children []json.RawMessage
			if len(fields) != 1 || json.Unmarshal(value, &children) != nil || len(children) == 0 || len(children) > *nodes {
				return errors.New("invalid record filter group")
			}
			for _, child := range children {
				if err := ValidateRecordFilterWithAnchorJSON(child, depth+1, nodes, allowAnchor); err != nil {
					return err
				}
			}
		default:
			return errors.New("unknown record filter property")
		}
	}
	return nil
}

func validateRelativeDateJSON(raw json.RawMessage) error {
	if err := validateObjectProperties(raw, "unit", "from", "to"); err != nil {
		return err
	}
	var dates struct {
		Unit *string `json:"unit"`
		From *int    `json:"from"`
		To   *int    `json:"to"`
	}
	if json.Unmarshal(raw, &dates) != nil || dates.Unit == nil || dates.From == nil || dates.To == nil {
		return errors.New("relativeDate requires unit, from and to")
	}
	return nil
}

func validateCrossProjectRecordQueryJSON(raw []byte) error {
	var hasProjects bool
	err := validateObjectMembers(raw, false, func(name string, value json.RawMessage) error {
		switch name {
		case "projects":
			hasProjects = true
			var projects []json.RawMessage
			if json.Unmarshal(value, &projects) != nil || len(projects) < 1 || len(projects) > workitemquery.MaxCrossRecordProjects {
				return errors.New("supply between one and two hundred projects")
			}
			for _, project := range projects {
				if err := validateCrossRecordProjectJSON(project); err != nil {
					return err
				}
			}
		case "shared":
			return validateCrossProjectRecordSharedJSON(value)
		case "sort":
			return validateCrossProjectRecordSortJSON(value)
		case "limit":
			var limit int
			if json.Unmarshal(value, &limit) != nil || limit < 1 || limit > 100 {
				return errors.New("invalid record query page size")
			}
		case "cursor":
		default:
			return errors.New("unknown cross-project record query property")
		}
		return nil
	})
	if err == nil && !hasProjects {
		return errors.New("projects is required")
	}
	return err
}

func validateCrossProjectRecordSortJSON(raw []byte) error {
	if err := validateObjectProperties(raw, "fieldKey", "fieldKind", "direction"); err != nil {
		return err
	}
	var sort workitemquery.CrossProjectRecordSort
	if json.Unmarshal(raw, &sort) != nil || !sort.Valid() {
		return errors.New("sort requires a field key, a supported scalar field kind, and an asc or desc direction")
	}
	return nil
}

func validateCrossProjectRecordSharedJSON(raw []byte) error {
	if !utf8.Valid(raw) {
		return errors.New("shared criteria must use valid UTF-8")
	}
	var hasCriterion bool
	err := validateObjectMembers(raw, false, func(name string, value json.RawMessage) error {
		hasCriterion = true
		switch name {
		case "typeKeys":
			var keys []string
			if json.Unmarshal(value, &keys) != nil || len(keys) == 0 || len(keys) > 80 || !validIdentifiers(keys) {
				return errors.New("supply between one and eighty valid shared type keys")
			}
			seen := make(map[string]bool, len(keys))
			for _, key := range keys {
				if seen[key] {
					return errors.New("shared type keys must be distinct")
				}
				seen[key] = true
			}
		case "search":
			var search string
			if json.Unmarshal(value, &search) != nil {
				return errors.New("shared search must be a string")
			}
			if strings.TrimSpace(search) == "" || utf8.RuneCountInString(search) > 200 || strings.ContainsRune(search, 0) {
				return errors.New("shared search must have between one and two hundred characters")
			}
		case "filter":
			remaining := 32
			return ValidatePortableFilterWithAnchorJSON(value, 1, &remaining, false)
		default:
			return errors.New("unknown shared query property")
		}
		return nil
	})
	if err == nil && !hasCriterion {
		return errors.New("shared query requires at least one criterion")
	}
	return err
}

// ValidatePortableFilterWithAnchorJSON validates a portable cross-project filter tree.
func ValidatePortableFilterWithAnchorJSON(raw []byte, depth int, remaining *int, allowAnchor bool) error {
	if depth > 4 || *remaining == 0 {
		return errors.New("portable filter exceeds its complexity limit")
	}
	(*remaining)--
	var properties int
	var children []json.RawMessage
	var fieldKey, fieldKind, operator string
	var hasValue, hasAnchor bool
	err := validateObjectMembers(raw, false, func(name string, value json.RawMessage) error {
		properties++
		switch name {
		case "all", "any":
			return json.Unmarshal(value, &children)
		case "fieldKey":
			return json.Unmarshal(value, &fieldKey)
		case "fieldKind":
			return json.Unmarshal(value, &fieldKind)
		case "operator":
			return json.Unmarshal(value, &operator)
		case "value":
			hasValue = true
			return validateCrossProjectPortableFilterValueJSON(value)
		case "anchorFieldId":
			var fieldID string
			if !allowAnchor || json.Unmarshal(value, &fieldID) != nil || !validIdentifier(fieldID) {
				return errors.New("anchorFieldId must identify a field in a related view source")
			}
			hasAnchor = true
			return nil
		default:
			return errors.New("unknown portable filter property")
		}
	})
	if err != nil {
		return err
	}
	if children != nil {
		if properties != 1 || len(children) == 0 || len(children) > *remaining {
			return errors.New("invalid portable filter group")
		}
		for _, child := range children {
			if err := ValidatePortableFilterWithAnchorJSON(child, depth+1, remaining, allowAnchor); err != nil {
				return err
			}
		}
		return nil
	}
	if !validIdentifier(fieldKey) || fieldKind == "" || operator == "" {
		return errors.New("portable filter requires a field key, kind, and operator")
	}
	if hasAnchor {
		if hasValue || operator != "eq" {
			return errors.New("anchorFieldId requires operator eq and excludes a literal value")
		}
		switch fieldKind {
		case "text", "number", "percentage", "boolean", "date", "url":
			return nil
		default:
			return errors.New("anchorFieldId requires a supported scalar kind")
		}
	}
	if requiresValue := operator != "is_empty" && operator != "is_set"; requiresValue != hasValue {
		return errors.New("invalid portable filter value presence")
	}
	return nil
}

func validateCrossProjectPortableFilterValueJSON(raw json.RawMessage) error {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return errors.New("empty portable filter value")
	}
	switch trimmed[0] {
	case '{':
		return validateFieldDateRangeJSON(raw)
	case '[':
		var values []*string
		if json.Unmarshal(raw, &values) != nil || len(values) > 100 {
			return errors.New("portable multi-value filter requires at most one hundred strings")
		}
		for _, value := range values {
			if value == nil || *value == "" || utf8.RuneCountInString(*value) > 120 {
				return errors.New("invalid portable multi-value filter entry")
			}
		}
	}
	return nil
}

func validateCrossRecordProjectJSON(raw []byte) error {
	var hasID, hasQuery, hasTypeQueries bool
	err := validateObjectMembers(raw, false, func(name string, value json.RawMessage) error {
		switch name {
		case "projectId":
			var id string
			if json.Unmarshal(value, &id) != nil || !validIdentifier(id) {
				return errors.New("invalid project identifier")
			}
			hasID = true
		case "typeMappings":
			return validateCrossProjectRecordTypeMappingsJSON(value)
		case "fieldMappings":
			return validateCrossProjectRecordFieldMappingsJSON(value)
		case "query":
			hasQuery = true
			return validateCrossProjectRecordLocalQueryJSON(value, false)
		case "typeQueries":
			hasTypeQueries = true
			return validateCrossProjectRecordTypeQueriesJSON(value)
		default:
			return errors.New("unknown project query property")
		}
		return nil
	})
	if err != nil {
		return err
	}
	if !hasID {
		return errors.New("projectId is required")
	}
	if hasQuery && hasTypeQueries {
		return errors.New("use either the project query or typeQueries")
	}
	return nil
}

func validateCrossProjectRecordLocalQueryJSON(raw []byte, typeScoped bool) error {
	allowed := []string{"statusIds", "search", "displayCode", "assigneeId", "businessLineId", "businessLineFilter", "filter", "fieldIds"}
	if !typeScoped {
		allowed = append(allowed, "typeIds")
	}
	if err := validateObjectProperties(raw, allowed...); err != nil {
		return err
	}
	return ValidateRecordQueryJSON(raw)
}

func validateCrossProjectRecordTypeQueriesJSON(raw []byte) error {
	var entries []json.RawMessage
	if json.Unmarshal(raw, &entries) != nil || len(entries) < 1 || len(entries) > workitemquery.MaxCrossProjectRecordSources {
		return errors.New("supply between one and two hundred project type queries")
	}
	seen := make(map[string]bool, len(entries))
	for _, entry := range entries {
		var typeID string
		err := validateObjectMembers(entry, false, func(name string, value json.RawMessage) error {
			switch name {
			case "typeId":
				if json.Unmarshal(value, &typeID) != nil || !validIdentifier(typeID) {
					return errors.New("invalid local work item type identifier")
				}
				return nil
			case "query":
				return validateCrossProjectRecordLocalQueryJSON(value, true)
			default:
				return errors.New("unknown project type query property")
			}
		})
		if err != nil {
			return err
		}
		if typeID == "" || seen[typeID] {
			return errors.New("project type queries require distinct typeId values")
		}
		seen[typeID] = true
	}
	return nil
}

func validateCrossProjectRecordTypeMappingsJSON(raw []byte) error {
	var entries []json.RawMessage
	if json.Unmarshal(raw, &entries) != nil || len(entries) < 1 || len(entries) > workitemquery.MaxCrossProjectRecordTypeMappings {
		return errors.New("supply between one and eighty project type mappings")
	}
	seen := make(map[string]bool, len(entries))
	for _, entry := range entries {
		var mapping workitemquery.CrossProjectRecordTypeMapping
		err := validateObjectMembers(entry, false, func(name string, value json.RawMessage) error {
			var key string
			if json.Unmarshal(value, &key) != nil || !validIdentifier(key) {
				return errors.New("invalid project type mapping key")
			}
			switch name {
			case "typeKey":
				mapping.TypeKey = key
			case "projectTypeKey":
				mapping.ProjectTypeKey = key
			default:
				return errors.New("unknown project type mapping property")
			}
			return nil
		})
		if err != nil {
			return err
		}
		if mapping.TypeKey == "" || mapping.ProjectTypeKey == "" || seen[mapping.TypeKey] {
			return errors.New("project type mapping requires a distinct typeKey and a projectTypeKey")
		}
		seen[mapping.TypeKey] = true
	}
	return nil
}

func validateCrossProjectRecordFieldMappingsJSON(raw []byte) error {
	var entries []json.RawMessage
	if json.Unmarshal(raw, &entries) != nil || len(entries) < 1 || len(entries) > workitemquery.MaxCrossProjectRecordFieldMappings {
		return errors.New("supply between one and thirty-two project field mappings")
	}
	seen := make(map[[2]string]bool, len(entries))
	for _, entry := range entries {
		var mapping workitemquery.CrossProjectRecordFieldMapping
		err := validateObjectMembers(entry, false, func(name string, value json.RawMessage) error {
			if name == "optionMappings" {
				return validateCrossProjectRecordOptionMappingsJSON(value)
			}
			var key string
			if json.Unmarshal(value, &key) != nil || !validIdentifier(key) {
				return errors.New("invalid project field mapping key")
			}
			switch name {
			case "fieldKey":
				mapping.FieldKey = key
			case "projectFieldKey":
				mapping.ProjectFieldKey = key
			case "typeKey":
				mapping.TypeKey = key
			default:
				return errors.New("unknown project field mapping property")
			}
			return nil
		})
		if err != nil {
			return err
		}
		if mapping.FieldKey == "" || mapping.ProjectFieldKey == "" {
			return errors.New("project field mapping requires fieldKey and projectFieldKey")
		}
		pair := [2]string{mapping.FieldKey, mapping.TypeKey}
		if seen[pair] {
			return errors.New("project field mappings must have distinct fieldKey and typeKey pairs")
		}
		seen[pair] = true
	}
	return nil
}

func validateCrossProjectRecordOptionMappingsJSON(raw []byte) error {
	var entries []json.RawMessage
	if json.Unmarshal(raw, &entries) != nil || len(entries) == 0 || len(entries) > workitemquery.MaxCrossProjectRecordOptionMappings {
		return errors.New("supply between one and eighty project option mappings")
	}
	for _, entry := range entries {
		var properties int
		err := validateObjectMembers(entry, false, func(name string, value json.RawMessage) error {
			if name != "label" && name != "projectLabel" {
				return errors.New("unknown project option mapping property")
			}
			var label string
			if !utf8.Valid(value) || json.Unmarshal(value, &label) != nil || label == "" || strings.TrimSpace(label) != label ||
				utf8.RuneCountInString(label) > 120 || strings.ContainsRune(label, 0) {
				return errors.New("project option mapping labels must contain one to one hundred twenty characters without surrounding whitespace")
			}
			properties++
			return nil
		})
		if err != nil {
			return err
		}
		if properties != 2 {
			return errors.New("project option mapping requires label and projectLabel")
		}
	}
	return nil
}

// ValidateRecordExportJSON validates the request of a direct or background export.
func ValidateRecordExportJSON(raw []byte) error {
	var selection, query, omitUnavailable bool
	err := validateObjectMembers(raw, false, func(name string, value json.RawMessage) error {
		switch name {
		case "columns":
			return nil
		case "format":
			var format string
			if json.Unmarshal(value, &format) != nil || (format != workitemquery.FormatCSV && format != workitemquery.FormatXLSX) {
				return errors.New("format must be csv or xlsx")
			}
			return nil
		case "importable":
			var enabled bool
			if json.Unmarshal(value, &enabled) != nil {
				return errors.New("importable must be a boolean")
			}
			return nil
		case "omitUnavailable":
			omitUnavailable = true
			return nil
		case "recordIds":
			selection = true
			var ids []string
			if json.Unmarshal(value, &ids) != nil || len(ids) == 0 {
				return errors.New("explicit export selection must contain records")
			}
			return nil
		case "query":
			query = true
			if err := validateObjectProperties(value, "typeIds", "statusIds", "search", "assigneeId", "unassigned", "businessLineId", "businessLineFilter", "viewId", "quickFilterIds", "filter", "sort", "formulaSort", "fieldSorts"); err != nil {
				return err
			}
			return ValidateRecordQueryJSON(value)
		default:
			return errors.New("unknown record export property")
		}
	})
	if err == nil && selection && query {
		return errors.New("choose either a query or specific records")
	}
	if err == nil && omitUnavailable && !selection {
		return errors.New("omitUnavailable requires recordIds")
	}
	return err
}
