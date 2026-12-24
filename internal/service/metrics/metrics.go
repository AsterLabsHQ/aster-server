// Package metrics implements the HTTP adapter for the 14 read-only
// metric query, drilldown, snapshot read, and CSV export endpoints.
package metrics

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
	"github.com/google/uuid"

	insightspb "github.com/AsterLabsHQ/aster-proto/business/insights/v1"
	sharedinsightspb "github.com/AsterLabsHQ/aster-proto/common/insights/v1"
	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	metricsquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/metrics"
	viewsmodel "github.com/AsterLabsHQ/aster-server/internal/biz/views/model"
	"github.com/AsterLabsHQ/aster-server/internal/service/httperr"
	routeauth "github.com/AsterLabsHQ/aster-server/internal/service/route"
)

const (
	maxJSONBody            = 1 << 16
	maxRecordValueJSONBody = 1 << 19
	maxMetricDimensions    = 4
	scopeWorkItemsRead     = "work_items:read"
	csvContentType         = "text/csv; charset=utf-8"
	flowMetricsQueryPath   = "/open/v1/spaces/{spaceId}/flow-metrics:query"
)

var (
	identifierPattern                = regexp.MustCompile(`^[a-zA-Z0-9_.-]{1,128}$`)
	metricDecimalPattern             = regexp.MustCompile(`^-?(?:0|[1-9][0-9]*)(?:\.[0-9]+)?(?:[eE][+-]?[0-9]+)?$`)
	metricBoardSourceRevisionPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{42}[AEIMQUYcgkosw048]$`)
)

// Route pairs one authorization boundary entry with its authenticated handler.
type Route struct {
	Entry   routeauth.HTTPEntry
	Handler func(ctx kratoshttp.Context, caller metricsquery.Caller, requestID string) error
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

// Handler serves the 14 read-only metrics HTTP routes.
type Handler struct {
	reader           metricsquery.Reader
	observeErrorCode func(context.Context, string)
	logFailure       func(context.Context, string, string, error)
}

// NewHandler creates a metrics read-only HTTP handler.
func NewHandler(reader metricsquery.Reader, opts ...Option) *Handler {
	h := &Handler{reader: reader}
	for _, opt := range opts {
		if opt != nil {
			opt(h)
		}
	}
	return h
}

type itemList[T any] struct {
	Items []T `json:"items"`
}

type metricChartReferenceInput struct {
	Chart metricsquery.MetricChartRef `json:"chart"`
}

func (h *Handler) QueryPanoramaMetricsRoute() Route {
	return Route{
		Entry: routeauth.HTTPEntry{
			Binding:     routeauth.HTTP(insightspb.OperationBusinessChartsAPIQueryPanoramaMetrics),
			Credentials: authz.MemberCredentials,
		},
		Handler: h.queryPanoramaMetrics,
	}
}

func (h *Handler) DrilldownPanoramaMetricsRoute() Route {
	return Route{
		Entry: routeauth.HTTPEntry{
			Binding:     routeauth.HTTP(insightspb.OperationBusinessChartsAPIDrilldownPanoramaMetrics),
			Credentials: authz.MemberCredentials,
		},
		Handler: h.drilldownPanoramaMetrics,
	}
}

func (h *Handler) QueryPanoramaMetricChartRoute() Route {
	return Route{
		Entry: routeauth.HTTPEntry{
			Binding:           routeauth.HTTP(sharedinsightspb.OperationChartsAPIQueryPanoramaMetricChart),
			Credentials:       authz.MemberOrInstallationCredentials,
			ApplicationScopes: [][]string{{scopeWorkItemsRead}},
		},
		Handler: h.queryPanoramaMetricChart,
	}
}

func (h *Handler) DrilldownPanoramaMetricChartRoute() Route {
	return Route{
		Entry: routeauth.HTTPEntry{
			Binding:           routeauth.HTTP(sharedinsightspb.OperationChartsAPIDrilldownPanoramaMetricChart),
			Credentials:       authz.MemberOrInstallationCredentials,
			ApplicationScopes: [][]string{{scopeWorkItemsRead}},
		},
		Handler: h.drilldownPanoramaMetricChart,
	}
}

func (h *Handler) QueryProjectViewMetricChartRoute() Route {
	return Route{
		Entry: routeauth.HTTPEntry{
			Binding:           routeauth.HTTP(sharedinsightspb.OperationChartsAPIQueryProjectViewMetricChart),
			Credentials:       authz.MemberOrInstallationCredentials,
			ApplicationScopes: [][]string{{scopeWorkItemsRead}},
		},
		Handler: h.queryProjectViewMetricChart,
	}
}

func (h *Handler) DrilldownProjectViewMetricChartRoute() Route {
	return Route{
		Entry: routeauth.HTTPEntry{
			Binding:           routeauth.HTTP(sharedinsightspb.OperationChartsAPIDrilldownProjectViewMetricChart),
			Credentials:       authz.MemberOrInstallationCredentials,
			ApplicationScopes: [][]string{{scopeWorkItemsRead}},
		},
		Handler: h.drilldownProjectViewMetricChart,
	}
}

func (h *Handler) QueryMetricBoardChartRoute() Route {
	return Route{
		Entry: routeauth.HTTPEntry{
			Binding:           routeauth.HTTP(sharedinsightspb.OperationBoardsAPIQueryMetricBoardChart),
			Credentials:       authz.MemberOrInstallationCredentials,
			ApplicationScopes: [][]string{{scopeWorkItemsRead}},
		},
		Handler: h.queryMetricBoardChart,
	}
}

func (h *Handler) DrilldownMetricBoardChartRoute() Route {
	return Route{
		Entry: routeauth.HTTPEntry{
			Binding:           routeauth.HTTP(sharedinsightspb.OperationBoardsAPIDrilldownMetricBoardChart),
			Credentials:       authz.MemberOrInstallationCredentials,
			ApplicationScopes: [][]string{{scopeWorkItemsRead}},
		},
		Handler: h.drilldownMetricBoardChart,
	}
}

func (h *Handler) RecordDetailMetricChartsRoute() Route {
	return Route{
		Entry: routeauth.HTTPEntry{
			Binding:           routeauth.HTTP(sharedinsightspb.OperationChartsAPIListRecordDetailMetricCharts),
			Credentials:       authz.MemberOrInstallationCredentials,
			ApplicationScopes: [][]string{{scopeWorkItemsRead}},
		},
		Handler: h.recordDetailMetricCharts,
	}
}

func (h *Handler) QueryRecordDetailMetricChartRoute() Route {
	return Route{
		Entry: routeauth.HTTPEntry{
			Binding:           routeauth.HTTP(sharedinsightspb.OperationChartsAPIQueryRecordDetailMetricChart),
			Credentials:       authz.MemberOrInstallationCredentials,
			ApplicationScopes: [][]string{{scopeWorkItemsRead}},
		},
		Handler: h.queryRecordDetailMetricChart,
	}
}

func (h *Handler) DrilldownRecordDetailMetricChartRoute() Route {
	return Route{
		Entry: routeauth.HTTPEntry{
			Binding:           routeauth.HTTP(sharedinsightspb.OperationChartsAPIDrilldownRecordDetailMetricChart),
			Credentials:       authz.MemberOrInstallationCredentials,
			ApplicationScopes: [][]string{{scopeWorkItemsRead}},
		},
		Handler: h.drilldownRecordDetailMetricChart,
	}
}

func (h *Handler) MetricChartSnapshotHistoryRoute() Route {
	return Route{
		Entry: routeauth.HTTPEntry{
			Binding:           routeauth.HTTP(sharedinsightspb.OperationChartsAPIListMetricChartSnapshotHistory),
			Credentials:       authz.MemberOrInstallationCredentials,
			ApplicationScopes: [][]string{{scopeWorkItemsRead}},
		},
		Handler: h.metricChartSnapshotHistory,
	}
}

func (h *Handler) MetricChartSnapshotRoute() Route {
	return Route{
		Entry: routeauth.HTTPEntry{
			Binding:           routeauth.HTTP(sharedinsightspb.OperationChartsAPIGetMetricChartSnapshot),
			Credentials:       authz.MemberOrInstallationCredentials,
			ApplicationScopes: [][]string{{scopeWorkItemsRead}},
		},
		Handler: h.metricChartSnapshot,
	}
}

func (h *Handler) ExportMetricChartCSVRoute() Route {
	return Route{
		Entry: routeauth.HTTPEntry{
			Binding:           routeauth.HTTP(sharedinsightspb.OperationChartsAPIExportMetricChartCSV),
			Credentials:       authz.MemberOrInstallationCredentials,
			ApplicationScopes: [][]string{{scopeWorkItemsRead}},
		},
		Handler: h.exportMetricChartCSV,
	}
}

func (h *Handler) QueryFlowMetricsRoute() Route {
	return Route{
		Entry: routeauth.HTTPEntry{
			Binding:     routeauth.Binding{Method: http.MethodPost, Path: flowMetricsQueryPath},
			Credentials: authz.MemberCredentials,
		},
		Handler: h.queryFlowMetrics,
	}
}

func (h *Handler) queryPanoramaMetrics(ctx kratoshttp.Context, caller metricsquery.Caller, requestID string) error {
	var input metricsquery.PanoramaMetricQueryInput
	if !h.readJSON(ctx, maxRecordValueJSONBody, validatePanoramaMetricQueryJSON, &input) {
		return nil
	}
	if h.reader == nil {
		return h.handleError(ctx, requestID, errors.New("metrics query service not configured"))
	}
	result, err := h.reader.QueryPanoramaMetrics(ctx, caller, ctx.Vars().Get("viewId"), input)
	if err != nil {
		return h.handleError(ctx, requestID, err)
	}
	return ctx.JSON(http.StatusOK, result)
}

func (h *Handler) drilldownPanoramaMetrics(ctx kratoshttp.Context, caller metricsquery.Caller, requestID string) error {
	var input metricsquery.PanoramaMetricDrilldownInput
	if !h.readPanoramaMetricDrilldown(ctx, false, &input) {
		return nil
	}
	if h.reader == nil {
		return h.handleError(ctx, requestID, errors.New("metrics query service not configured"))
	}
	result, err := h.reader.DrilldownPanoramaMetrics(ctx, caller, ctx.Vars().Get("viewId"), input)
	if err != nil {
		return h.handleError(ctx, requestID, err)
	}
	return ctx.JSON(http.StatusOK, result)
}

func (h *Handler) queryPanoramaMetricChart(ctx kratoshttp.Context, caller metricsquery.Caller, requestID string) error {
	if !h.validateSavedMetricChartQueryRequest(ctx) {
		return nil
	}
	if h.reader == nil {
		return h.handleError(ctx, requestID, errors.New("metrics query service not configured"))
	}
	vars := ctx.Vars()
	result, err := h.reader.QueryPanoramaMetricChart(ctx, caller, vars.Get("viewId"), vars.Get("chartId"))
	if err != nil {
		return h.handleError(ctx, requestID, err)
	}
	return ctx.JSON(http.StatusOK, result)
}

func (h *Handler) drilldownPanoramaMetricChart(ctx kratoshttp.Context, caller metricsquery.Caller, requestID string) error {
	var input metricsquery.PanoramaMetricDrilldownInput
	if !h.readPanoramaMetricDrilldown(ctx, true, &input) {
		return nil
	}
	if h.reader == nil {
		return h.handleError(ctx, requestID, errors.New("metrics query service not configured"))
	}
	vars := ctx.Vars()
	result, err := h.reader.DrilldownPanoramaMetricChart(ctx, caller, vars.Get("viewId"), vars.Get("chartId"), input)
	if err != nil {
		return h.handleError(ctx, requestID, err)
	}
	return ctx.JSON(http.StatusOK, result)
}

func (h *Handler) queryProjectViewMetricChart(ctx kratoshttp.Context, caller metricsquery.Caller, requestID string) error {
	if !h.validateSavedMetricChartQueryRequest(ctx) {
		return nil
	}
	if h.reader == nil {
		return h.handleError(ctx, requestID, errors.New("metrics query service not configured"))
	}
	vars := ctx.Vars()
	result, err := h.reader.QueryProjectViewMetricChart(ctx, caller, vars.Get("projectId"), vars.Get("viewId"), vars.Get("chartId"))
	if err != nil {
		return h.handleError(ctx, requestID, err)
	}
	return ctx.JSON(http.StatusOK, result)
}

func (h *Handler) drilldownProjectViewMetricChart(ctx kratoshttp.Context, caller metricsquery.Caller, requestID string) error {
	var input metricsquery.ProjectViewMetricDrilldownInput
	if !h.readProjectViewMetricDrilldown(ctx, &input) {
		return nil
	}
	if h.reader == nil {
		return h.handleError(ctx, requestID, errors.New("metrics query service not configured"))
	}
	vars := ctx.Vars()
	result, err := h.reader.DrilldownProjectViewMetricChart(ctx, caller, vars.Get("projectId"), vars.Get("viewId"), vars.Get("chartId"), input)
	if err != nil {
		return h.handleError(ctx, requestID, err)
	}
	return ctx.JSON(http.StatusOK, result)
}

func (h *Handler) queryMetricBoardChart(ctx kratoshttp.Context, caller metricsquery.Caller, requestID string) error {
	if !h.validateSavedMetricChartQueryRequest(ctx) {
		return nil
	}
	if h.reader == nil {
		return h.handleError(ctx, requestID, errors.New("metrics query service not configured"))
	}
	vars := ctx.Vars()
	result, err := h.reader.QueryMetricBoardChart(ctx, caller, vars.Get("boardId"), vars.Get("chartId"))
	if err != nil {
		return h.handleError(ctx, requestID, err)
	}
	return ctx.JSON(http.StatusOK, result)
}

func (h *Handler) drilldownMetricBoardChart(ctx kratoshttp.Context, caller metricsquery.Caller, requestID string) error {
	if ctx.Request().URL.RawQuery != "" {
		return h.writeError(ctx, http.StatusBadRequest, "invalid_query", "send drilldown parameters in the JSON body", nil)
	}
	var input metricsquery.MetricBoardChartDrilldownInput
	if !h.readJSON(ctx, maxRecordValueJSONBody, validateMetricBoardDrilldownJSON, &input) {
		return nil
	}
	if h.reader == nil {
		return h.handleError(ctx, requestID, errors.New("metrics query service not configured"))
	}
	vars := ctx.Vars()
	result, err := h.reader.DrilldownMetricBoardChart(ctx, caller, vars.Get("boardId"), vars.Get("chartId"), input)
	if err != nil {
		return h.handleError(ctx, requestID, err)
	}
	return ctx.JSON(http.StatusOK, result)
}

func (h *Handler) recordDetailMetricCharts(ctx kratoshttp.Context, caller metricsquery.Caller, requestID string) error {
	if h.reader == nil {
		return h.handleError(ctx, requestID, errors.New("metrics query service not configured"))
	}
	vars := ctx.Vars()
	items, err := h.reader.RecordDetailMetricCharts(ctx, caller, vars.Get("projectId"), vars.Get("recordId"))
	if err != nil {
		return h.handleError(ctx, requestID, err)
	}
	if items == nil {
		items = []metricsquery.MetricChart{}
	}
	return ctx.JSON(http.StatusOK, itemList[metricsquery.MetricChart]{Items: items})
}

func (h *Handler) queryRecordDetailMetricChart(ctx kratoshttp.Context, caller metricsquery.Caller, requestID string) error {
	if !h.validateSavedMetricChartQueryRequest(ctx) {
		return nil
	}
	if h.reader == nil {
		return h.handleError(ctx, requestID, errors.New("metrics query service not configured"))
	}
	vars := ctx.Vars()
	result, err := h.reader.QueryRecordDetailMetricChart(ctx, caller, vars.Get("projectId"), vars.Get("recordId"), vars.Get("chartId"))
	if err != nil {
		return h.handleError(ctx, requestID, err)
	}
	return ctx.JSON(http.StatusOK, result)
}

func (h *Handler) drilldownRecordDetailMetricChart(ctx kratoshttp.Context, caller metricsquery.Caller, requestID string) error {
	if ctx.Request().URL.RawQuery != "" {
		return h.writeError(ctx, http.StatusBadRequest, "invalid_query", "send drilldown parameters in the JSON body", nil)
	}
	var input metricsquery.RecordDetailMetricChartDrilldownInput
	if !h.readJSON(ctx, maxRecordValueJSONBody, validateRecordDetailMetricDrilldownJSON, &input) {
		return nil
	}
	if h.reader == nil {
		return h.handleError(ctx, requestID, errors.New("metrics query service not configured"))
	}
	vars := ctx.Vars()
	result, err := h.reader.DrilldownRecordDetailMetricChart(ctx, caller, vars.Get("projectId"), vars.Get("recordId"), vars.Get("chartId"), input)
	if err != nil {
		return h.handleError(ctx, requestID, err)
	}
	return ctx.JSON(http.StatusOK, result)
}

func (h *Handler) metricChartSnapshotHistory(ctx kratoshttp.Context, caller metricsquery.Caller, requestID string) error {
	if ctx.Request().URL.RawQuery != "" {
		return h.writeError(ctx, http.StatusBadRequest, "invalid_query", "send the chart in the JSON body", nil)
	}
	var input metricChartReferenceInput
	if !h.readJSON(ctx, maxJSONBody, validateMetricChartReferenceInputJSON, &input) {
		return nil
	}
	if h.reader == nil {
		return h.handleError(ctx, requestID, errors.New("metrics query service not configured"))
	}
	items, err := h.reader.MetricChartSnapshotHistory(ctx, caller, input.Chart)
	if err != nil {
		return h.handleError(ctx, requestID, err)
	}
	if items == nil {
		items = []metricsquery.MetricChartSnapshot{}
	}
	return ctx.JSON(http.StatusOK, itemList[metricsquery.MetricChartSnapshot]{Items: items})
}

func (h *Handler) metricChartSnapshot(ctx kratoshttp.Context, caller metricsquery.Caller, requestID string) error {
	if ctx.Request().URL.RawQuery != "" {
		return h.writeError(ctx, http.StatusBadRequest, "invalid_query", "snapshot reads do not accept query parameters", nil)
	}
	if h.reader == nil {
		return h.handleError(ctx, requestID, errors.New("metrics query service not configured"))
	}
	snapshot, err := h.reader.MetricChartSnapshot(ctx, caller, ctx.Vars().Get("snapshotId"))
	if err != nil {
		return h.handleError(ctx, requestID, err)
	}
	return ctx.JSON(http.StatusOK, snapshot)
}

func (h *Handler) exportMetricChartCSV(ctx kratoshttp.Context, caller metricsquery.Caller, requestID string) error {
	if ctx.Request().URL.RawQuery != "" {
		return h.writeError(ctx, http.StatusBadRequest, "invalid_query", "send the chart reference in the JSON body", nil)
	}
	var input metricChartReferenceInput
	if !h.readJSON(ctx, maxJSONBody, validateMetricChartReferenceInputJSON, &input) {
		return nil
	}
	if h.reader == nil {
		return h.handleError(ctx, requestID, errors.New("metrics query service not configured"))
	}
	result, err := h.reader.ExportMetricChartCSV(ctx, caller, input.Chart)
	if err != nil {
		return h.handleError(ctx, requestID, err)
	}
	headers := ctx.Response().Header()
	headers.Set("Content-Disposition", `attachment; filename="metric-chart.csv"`)
	headers.Set("Cache-Control", "no-store")
	headers.Set("X-Content-Type-Options", "nosniff")
	headers.Set("X-Exported-Rows", strconv.Itoa(result.Count))
	return ctx.Blob(http.StatusOK, csvContentType, result.CSV)
}

func (h *Handler) queryFlowMetrics(ctx kratoshttp.Context, caller metricsquery.Caller, requestID string) error {
	if ctx.Request().URL.RawQuery != "" {
		return h.writeError(ctx, http.StatusBadRequest, "invalid_query", "send flow metric parameters in the JSON body", nil)
	}
	var input metricsquery.FlowMetricsQueryInput
	if !h.readJSON(ctx, maxJSONBody, validateFlowMetricsQueryJSON, &input) {
		return nil
	}
	if h.reader == nil {
		return h.handleError(ctx, requestID, errors.New("metrics query service not configured"))
	}
	result, err := h.reader.QueryFlowMetrics(ctx, caller, ctx.Vars().Get("spaceId"), input)
	if err != nil {
		return h.handleError(ctx, requestID, err)
	}
	return ctx.JSON(http.StatusOK, result)
}

func validateFlowMetricsQueryJSON(raw []byte) error {
	if err := validateObjectProperties(raw, "projectIds", "typeIds", "from", "to", "granularity"); err != nil {
		return err
	}
	var hasProjects, hasFrom, hasTo, hasGranularity bool
	err := validateObjectMembers(raw, false, func(name string, value json.RawMessage) error {
		switch name {
		case "projectIds":
			hasProjects = true
			var ids []string
			if json.Unmarshal(value, &ids) != nil || ids == nil {
				return errors.New("projectIds must be an array of strings")
			}
		case "typeIds":
			var ids []string
			if json.Unmarshal(value, &ids) != nil || ids == nil {
				return errors.New("typeIds must be an array of strings")
			}
		case "from":
			hasFrom = true
			var v string
			return json.Unmarshal(value, &v)
		case "to":
			hasTo = true
			var v string
			return json.Unmarshal(value, &v)
		case "granularity":
			hasGranularity = true
			var v string
			return json.Unmarshal(value, &v)
		}
		return nil
	})
	if err != nil {
		return err
	}
	if !hasProjects || !hasFrom || !hasTo || !hasGranularity {
		return errors.New("projectIds, from, to and granularity are required")
	}
	return nil
}

func (h *Handler) readPanoramaMetricDrilldown(ctx kratoshttp.Context, saved bool, target *metricsquery.PanoramaMetricDrilldownInput) bool {
	if ctx.Request().URL.RawQuery != "" {
		_ = h.writeError(ctx, http.StatusBadRequest, "invalid_query", "send drilldown parameters in the JSON body", nil)
		return false
	}
	return h.readJSON(ctx, maxRecordValueJSONBody, func(raw []byte) error {
		return validateMetricDrilldownPayload(raw, "viewRevision", saved, func(value json.RawMessage) bool {
			var revision metricsquery.PanoramaReadRevision
			return json.Unmarshal(value, &revision) == nil && metricsquery.ValidPanoramaReadRevision(revision)
		})
	}, target)
}

func (h *Handler) readProjectViewMetricDrilldown(ctx kratoshttp.Context, target *metricsquery.ProjectViewMetricDrilldownInput) bool {
	if ctx.Request().URL.RawQuery != "" {
		_ = h.writeError(ctx, http.StatusBadRequest, "invalid_query", "send drilldown parameters in the JSON body", nil)
		return false
	}
	return h.readJSON(ctx, maxRecordValueJSONBody, func(raw []byte) error {
		return validateMetricDrilldownPayload(raw, "viewRevision", true, func(value json.RawMessage) bool {
			var revision metricsquery.ProjectViewReadRevision
			return json.Unmarshal(value, &revision) == nil && metricsquery.ValidProjectViewReadRevision(revision)
		})
	}, target)
}

func (h *Handler) validateSavedMetricChartQueryRequest(ctx kratoshttp.Context) bool {
	request := ctx.Request()
	if request.URL.RawQuery != "" {
		_ = h.writeError(ctx, http.StatusBadRequest, "invalid_query", "saved metric chart queries take no query parameters", nil)
		return false
	}
	if request.Body == nil || request.Body == http.NoBody {
		return true
	}
	reader := limitRequestBody(ctx, maxJSONBody)
	defer reader.Close()
	body, err := io.ReadAll(reader)
	if err != nil {
		h.writeJSONError(ctx, err)
		return false
	}
	if len(body) == 0 {
		return true
	}
	contentType, _, err := mime.ParseMediaType(request.Header.Get("Content-Type"))
	if err != nil || contentType != "application/json" {
		_ = h.writeError(ctx, http.StatusUnsupportedMediaType, errs.CodeUnsupportedMediaType, "send an application/json body", nil)
		return false
	}
	if err := validateObjectProperties(body); err != nil {
		h.writeJSONError(ctx, err)
		return false
	}
	if err := routeauth.DecodeJSON(ctx, body, &struct{}{}); err != nil {
		h.writeJSONError(ctx, err)
		return false
	}
	return true
}

func (h *Handler) readJSON(ctx kratoshttp.Context, limit int64, validate func([]byte) error, target any) bool {
	contentType, _, err := mime.ParseMediaType(ctx.Request().Header.Get("Content-Type"))
	if err != nil || contentType != "application/json" {
		_ = h.writeError(ctx, http.StatusUnsupportedMediaType, errs.CodeUnsupportedMediaType, "send an application/json body", nil)
		return false
	}
	reader := limitRequestBody(ctx, limit)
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
	if validate != nil {
		if err := validate(raw); err != nil {
			h.writeJSONError(ctx, err)
			return false
		}
	}
	if err := routeauth.DecodeJSON(ctx, raw, target); err != nil {
		h.writeJSONError(ctx, err)
		return false
	}
	return true
}

func limitRequestBody(ctx kratoshttp.Context, maxBytes int64) io.ReadCloser {
	response := ctx.Response()
	if unwrapper, ok := response.(interface{ Unwrap() http.ResponseWriter }); ok {
		response = unwrapper.Unwrap()
	}
	return http.MaxBytesReader(response, ctx.Request().Body, maxBytes)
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

func validIdentifier(value string) bool {
	return identifierPattern.MatchString(value)
}

func canonicalPlanningUUID(id string) bool {
	parsed, err := uuid.Parse(id)
	return err == nil && parsed != uuid.Nil && parsed.String() == id
}

func validateObjectMembers(raw []byte, allowNull bool, visit func(string, json.RawMessage) error) error {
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
		if !allowNull && bytes.Equal(value, []byte("null")) {
			return errors.New("explicit null field")
		}
		if visit != nil {
			if err := visit(name, value); err != nil {
				return err
			}
		}
	}
	end, err := decoder.Token()
	if err != nil || end != json.Delim('}') {
		return errors.New("expected end of object")
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		return errors.New("unexpected trailing content")
	}
	return nil
}

func validateObjectProperties(raw []byte, allowed ...string) error {
	return validateObjectMembers(raw, false, func(name string, _ json.RawMessage) error {
		if !slices.Contains(allowed, name) {
			return errors.New("unknown property: " + name)
		}
		return nil
	})
}

func validatePanoramaMetricQueryJSON(raw []byte) error {
	if err := validateObjectProperties(raw, "object", "includeDirectSubtasks", "teamIds", "dateRange", "actualDateRange", "search", "filter", "dimension", "dimensions", "measures"); err != nil {
		return err
	}
	hasDimension, hasDimensions := false, false
	hasMeasures := false
	err := validateObjectMembers(raw, false, func(name string, value json.RawMessage) error {
		switch name {
		case "object":
			var object string
			if err := json.Unmarshal(value, &object); err != nil {
				return err
			}
			switch object {
			case "work_item", "node", "subtask", "node_contributor", "subtask_contributor",
				"node_personal_plan", "node_personal_workload", "node_team_workload",
				"work_item_personal_workload", "work_item_team_workload":
				return nil
			default:
				return errors.New("invalid metric object kind")
			}
		case "includeDirectSubtasks":
			var include bool
			return json.Unmarshal(value, &include)
		case "teamIds":
			return validatePlanningIdentifierList(value, 1, 20, canonicalPlanningUUID)
		case "dateRange", "actualDateRange":
			return validateFieldDateRangeJSON(value)
		case "search":
			var search string
			if json.Unmarshal(value, &search) != nil || utf8.RuneCountInString(strings.TrimSpace(search)) > 200 || strings.ContainsRune(search, 0) {
				return errors.New("metric search must be text up to 200 characters")
			}
		case "filter":
			return validatePanoramaMetricFilterJSON(value)
		case "dimension":
			hasDimension = true
			_, err := parsePanoramaMetricDimensionJSON(value)
			return err
		case "dimensions":
			hasDimensions = true
			return validatePanoramaMetricDimensionsJSON(value)
		case "measures":
			hasMeasures = true
			return validatePanoramaMetricMeasuresJSON(value)
		}
		return nil
	})
	if err != nil {
		return err
	}
	if hasDimension && hasDimensions {
		return errors.New("supply dimension or dimensions")
	}
	if !hasMeasures {
		return errors.New("metric measures are required")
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

func validatePanoramaMetricFilterJSON(raw json.RawMessage) error {
	nodes := viewsmodel.MaxRecordFilterNodes
	return validateRecordFilterJSON(raw, 1, &nodes)
}

func validateRecordFilterJSON(raw []byte, depth int, nodes *int) error {
	if depth > 4 || *nodes == 0 {
		return errors.New("record filter exceeds its complexity limit")
	}
	*nodes = *nodes - 1
	if err := validateObjectMembers(raw, false, nil); err != nil {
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

func validMetricDateProperty(property string) bool {
	switch property {
	case "created_at", "updated_at", "start_date", "due_date":
		return true
	default:
		return false
	}
}

func validMetricDateGranularity(granularity string) bool {
	switch granularity {
	case "day", "week", "month", "quarter":
		return true
	default:
		return false
	}
}

func parsePanoramaMetricDimensionJSON(raw json.RawMessage) (metricsquery.PanoramaMetricDimension, error) {
	if err := validateObjectProperties(raw, "kind", "columnId", "property", "granularity"); err != nil {
		return metricsquery.PanoramaMetricDimension{}, err
	}
	var dimension struct {
		Kind        string  `json:"kind"`
		ColumnID    *string `json:"columnId"`
		Property    *string `json:"property"`
		Granularity *string `json:"granularity"`
	}
	if err := json.Unmarshal(raw, &dimension); err != nil {
		return metricsquery.PanoramaMetricDimension{}, err
	}
	granularity := ""
	if dimension.Granularity != nil {
		if !validMetricDateGranularity(*dimension.Granularity) {
			return metricsquery.PanoramaMetricDimension{}, errors.New("metric date granularity must be day, week, month, or quarter")
		}
		granularity = *dimension.Granularity
	}
	switch dimension.Kind {
	case "project":
		if dimension.ColumnID == nil && dimension.Property == nil && dimension.Granularity == nil {
			return metricsquery.PanoramaMetricDimension{Kind: dimension.Kind}, nil
		}
	case "column":
		if dimension.ColumnID != nil && validIdentifier(*dimension.ColumnID) && dimension.Property == nil {
			return metricsquery.PanoramaMetricDimension{Kind: dimension.Kind, ColumnID: *dimension.ColumnID, Granularity: granularity}, nil
		}
	case "property":
		if dimension.Property != nil && validMetricDateProperty(*dimension.Property) && dimension.ColumnID == nil {
			return metricsquery.PanoramaMetricDimension{Kind: dimension.Kind, Property: *dimension.Property, Granularity: granularity}, nil
		}
	}
	return metricsquery.PanoramaMetricDimension{}, errors.New("metric dimensions require project, a readable mapped column, or a built-in date property")
}

func validatePanoramaMetricDimensionsJSON(raw json.RawMessage) error {
	var dimensions []json.RawMessage
	if json.Unmarshal(raw, &dimensions) != nil || len(dimensions) < 1 || len(dimensions) > maxMetricDimensions {
		return errors.New("supply 1 to 4 metric dimensions")
	}
	seen := make(map[metricsquery.PanoramaMetricDimension]struct{}, len(dimensions))
	for _, value := range dimensions {
		dimension, err := parsePanoramaMetricDimensionJSON(value)
		if err != nil {
			return err
		}
		if _, exists := seen[dimension]; exists {
			return errors.New("metric dimensions must be distinct")
		}
		seen[dimension] = struct{}{}
	}
	return nil
}

func validatePanoramaMetricMeasuresJSON(raw json.RawMessage) error {
	var measures []json.RawMessage
	if json.Unmarshal(raw, &measures) != nil || len(measures) == 0 || len(measures) > 8 {
		return errors.New("supply 1 to 8 metric measures")
	}
	ids := make(map[string]struct{}, len(measures))
	for _, value := range measures {
		if err := validateObjectProperties(value, "id", "operation", "columnId", "filter", "formula"); err != nil {
			return err
		}
		var measure struct {
			ID        string          `json:"id"`
			Operation string          `json:"operation"`
			ColumnID  *string         `json:"columnId"`
			Filter    json.RawMessage `json:"filter"`
			Formula   json.RawMessage `json:"formula"`
		}
		if json.Unmarshal(value, &measure) != nil || !validIdentifier(measure.ID) {
			return errors.New("metric measures require a valid id")
		}
		if _, exists := ids[measure.ID]; exists {
			return errors.New("metric measure ids must be distinct")
		}
		ids[measure.ID] = struct{}{}
		switch measure.Operation {
		case "count":
			if measure.ColumnID != nil {
				return errors.New("count does not take a columnId")
			}
		case "sum", "avg", "min", "max":
			if measure.ColumnID == nil || !validIdentifier(*measure.ColumnID) {
				return errors.New("numeric metric measures require a mapped column identifier")
			}
		case "formula":
			if measure.ColumnID != nil || measure.Filter != nil {
				return errors.New("formula measures cannot specify columnId or filter")
			}
			if err := validatePanoramaMetricFormulaJSON(measure.Formula); err != nil {
				return err
			}
		default:
			return errors.New("unsupported metric measure operation")
		}
		if measure.Operation != "formula" && measure.Formula != nil {
			return errors.New("a formula requires the formula measure operation")
		}
		if measure.Filter != nil {
			if err := validatePanoramaMetricFilterJSON(measure.Filter); err != nil {
				return err
			}
		}
	}
	return nil
}

func validatePanoramaMetricFormulaJSON(raw json.RawMessage) error {
	if err := validateObjectProperties(raw, "operator", "left", "right"); err != nil {
		return err
	}
	var formula struct {
		Operator string          `json:"operator"`
		Left     json.RawMessage `json:"left"`
		Right    json.RawMessage `json:"right"`
	}
	if err := json.Unmarshal(raw, &formula); err != nil {
		return err
	}
	switch formula.Operator {
	case "add", "subtract", "multiply", "divide":
	default:
		return errors.New("unsupported metric formula operator")
	}
	if err := validatePanoramaMetricFormulaOperandJSON(formula.Left); err != nil {
		return err
	}
	return validatePanoramaMetricFormulaOperandJSON(formula.Right)
}

func validatePanoramaMetricFormulaOperandJSON(raw json.RawMessage) error {
	if err := validateObjectProperties(raw, "measureId", "value"); err != nil {
		return err
	}
	var operand struct {
		MeasureID *string `json:"measureId"`
		Value     *string `json:"value"`
	}
	if err := json.Unmarshal(raw, &operand); err != nil {
		return err
	}
	if operand.MeasureID != nil && operand.Value == nil && validIdentifier(*operand.MeasureID) {
		return nil
	}
	if operand.MeasureID == nil && operand.Value != nil && len(*operand.Value) <= 4096 && metricDecimalPattern.MatchString(*operand.Value) {
		return nil
	}
	return errors.New("metric formula operands require a measureId or an exact decimal string up to 4096 bytes")
}

func validateMetricDrilldownJSON(raw []byte, ownerRevision string, saved bool, extraProperties ...string) error {
	return validateMetricDrilldownPayload(raw, ownerRevision, saved, func(value json.RawMessage) bool {
		var revision int64
		return json.Unmarshal(value, &revision) == nil && revision > 0
	}, extraProperties...)
}

func validateMetricDrilldownPayload(
	raw []byte,
	ownerRevision string,
	saved bool,
	validOwnerRevision func(json.RawMessage) bool,
	extraProperties ...string,
) error {
	if !utf8.Valid(raw) {
		return errors.New("metric drilldown must use valid UTF-8")
	}
	properties := []string{"keys", "measureId", ownerRevision, "limit", "cursor"}
	if saved {
		properties = append(properties, "chartRevision")
	} else {
		properties = append(properties, "query")
	}
	properties = append(properties, extraProperties...)
	var revisionValid bool
	if err := validateObjectMembers(raw, false, func(name string, value json.RawMessage) error {
		if !slices.Contains(properties, name) {
			return errors.New("unknown drilldown property")
		}
		if name == ownerRevision {
			revisionValid = validOwnerRevision(value)
		}
		return nil
	}); err != nil {
		return err
	}
	var request struct {
		Keys          []*string       `json:"keys"`
		MeasureID     string          `json:"measureId"`
		ChartRevision int64           `json:"chartRevision"`
		Query         json.RawMessage `json:"query"`
		Limit         *int            `json:"limit"`
		Cursor        string          `json:"cursor"`
	}
	if err := json.Unmarshal(raw, &request); err != nil {
		return err
	}
	if !validIdentifier(request.MeasureID) || !revisionValid || (saved && request.ChartRevision < 1) {
		return errors.New("supply the metric measure identifier and current revision")
	}
	if request.Keys == nil || len(request.Keys) > maxMetricDimensions {
		return errors.New("supply the ordered metric bucket keys, or an empty array for a grand total")
	}
	for _, key := range request.Keys {
		if key != nil && (*key == "" || len(*key) > 4096 || strings.ContainsRune(*key, 0)) {
			return errors.New("metric bucket keys must be null or nonempty text up to 4096 bytes")
		}
	}
	if request.Limit != nil && (*request.Limit < 1 || *request.Limit > 100) {
		return errors.New("drilldown page size must be between 1 and 100")
	}
	if len(request.Cursor) > 4096 {
		return errors.New("drilldown cursor exceeds the supported size")
	}
	if saved {
		return nil
	}
	return validatePanoramaMetricQueryJSON(request.Query)
}

func validateMetricBoardDrilldownJSON(raw []byte) error {
	if err := validateMetricDrilldownJSON(raw, "boardRevision", true, "sourceRevision"); err != nil {
		return err
	}
	var input struct {
		SourceRevision string `json:"sourceRevision"`
	}
	if err := json.Unmarshal(raw, &input); err != nil {
		return err
	}
	if !metricBoardSourceRevisionPattern.MatchString(input.SourceRevision) {
		return errors.New("supply the source revision returned by the metric board chart query")
	}
	return nil
}

func validateRecordDetailMetricDrilldownJSON(raw []byte) error {
	if err := validateMetricDrilldownJSON(raw, "definitionRevision", true, "recordRevision"); err != nil {
		return err
	}
	var input struct {
		RecordRevision metricsquery.WorkItemRevision `json:"recordRevision"`
	}
	if err := json.Unmarshal(raw, &input); err != nil {
		return err
	}
	if !input.RecordRevision.Valid() {
		return errors.New("supply the work item revision returned by the detail chart query")
	}
	return nil
}

func validateMetricChartReferenceInputJSON(raw []byte) error {
	if err := validateObjectProperties(raw, "chart"); err != nil {
		return err
	}
	var input struct {
		Chart json.RawMessage `json:"chart"`
	}
	if err := json.Unmarshal(raw, &input); err != nil {
		return err
	}
	_, err := decodeMetricChartRefJSON(input.Chart)
	return err
}

func decodeMetricChartRefJSON(raw json.RawMessage) (metricsquery.MetricChartRef, error) {
	var ref metricsquery.MetricChartRef
	if err := json.Unmarshal(raw, &ref); err != nil {
		return ref, err
	}
	if !metricsquery.ValidMetricChartID(ref.ChartID) {
		return ref, errors.New("supply a valid chart ID")
	}
	switch ref.Kind {
	case "panorama_view":
		if validIdentifier(ref.ViewID) {
			return ref, validateObjectProperties(raw, "kind", "chartId", "viewId")
		}
	case "project_view":
		if validIdentifier(ref.ProjectID) && validIdentifier(ref.ViewID) {
			return ref, validateObjectProperties(raw, "kind", "chartId", "projectId", "viewId")
		}
	case "metric_board":
		if metricsquery.ValidMetricBoardID(ref.BoardID) {
			return ref, validateObjectProperties(raw, "kind", "chartId", "boardId")
		}
	case "work_item_type_detail":
		if validIdentifier(ref.ProjectID) && metricsquery.ValidWorkItemID(ref.RecordID) {
			return ref, validateObjectProperties(raw, "kind", "chartId", "projectId", "recordId")
		}
	}
	return ref, errors.New("supply the owner identifiers for the chart kind")
}
