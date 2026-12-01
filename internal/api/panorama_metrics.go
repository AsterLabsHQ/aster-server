package api

import (
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"
	"ones.local/backend/internal/store"
)

func (s service) queryPanoramaMetrics(ctx kratoshttp.Context, actor store.Principal) error {
	input, ok := readJSONWithValidator[store.PanoramaMetricQueryInput](ctx, maxRecordValueJSONBody, validatePanoramaMetricQueryJSON)
	if !ok {
		return nil
	}
	result, err := s.storage.QueryPanoramaMetrics(ctx, actor, ctx.Vars().Get("viewId"), input)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, result)
}

func (s service) panoramaMetricCharts(ctx kratoshttp.Context, actor store.Principal) error {
	items, err := s.storage.PanoramaMetricCharts(ctx, actor, ctx.Vars().Get("viewId"))
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	if items == nil {
		items = []store.MetricChart{}
	}
	return ctx.JSON(http.StatusOK, itemList[store.MetricChart]{Items: items})
}

func (s service) panoramaMetricChart(ctx kratoshttp.Context, actor store.Principal) error {
	vars := ctx.Vars()
	chart, err := s.storage.PanoramaMetricChart(ctx, actor, vars.Get("viewId"), vars.Get("chartId"))
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, chart)
}

func (s service) createPanoramaMetricChart(ctx kratoshttp.Context, actor store.Principal) error {
	input, ok := readMetricChartInput(ctx, false)
	if !ok {
		return nil
	}
	viewID := ctx.Vars().Get("viewId")
	chart, err := s.storage.CreatePanoramaMetricChart(ctx, actor, viewID, input)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	ctx.Response().Header().Set("Location", "/open/v1/panorama-views/"+url.PathEscape(viewID)+"/charts/"+url.PathEscape(chart.ID))
	return ctx.JSON(http.StatusCreated, chart)
}

func (s service) updatePanoramaMetricChart(ctx kratoshttp.Context, actor store.Principal) error {
	input, ok := readMetricChartInput(ctx, true)
	if !ok {
		return nil
	}
	vars := ctx.Vars()
	chart, err := s.storage.UpdatePanoramaMetricChart(ctx, actor, vars.Get("viewId"), vars.Get("chartId"), input)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, chart)
}

func (s service) deletePanoramaMetricChart(ctx kratoshttp.Context, actor store.Principal) error {
	revision, ok := readMetricChartDeleteRevision(ctx)
	if !ok {
		return nil
	}
	vars := ctx.Vars()
	if err := s.storage.DeletePanoramaMetricChart(ctx, actor, vars.Get("viewId"), vars.Get("chartId"), revision); err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	ctx.Response().WriteHeader(http.StatusNoContent)
	return nil
}

func (s service) panoramaMetricChartRecycleBin(ctx kratoshttp.Context, actor store.Principal) error {
	query, ok := readRecycleBinPage(ctx)
	if !ok {
		return nil
	}
	page, err := s.storage.PanoramaMetricChartRecycleBin(ctx, actor, ctx.Vars().Get("viewId"), query)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	if page.Items == nil {
		page.Items = []store.MetricChartRecycleBinEntry{}
	}
	return ctx.JSON(http.StatusOK, page)
}

func (s service) restorePanoramaMetricChartFromRecycleBin(ctx kratoshttp.Context, actor store.Principal) error {
	revision, ok := readRecycleBinRestoreRevision(ctx, "chart")
	if !ok {
		return nil
	}
	vars := ctx.Vars()
	entry, err := s.storage.RestorePanoramaMetricChartFromRecycleBin(ctx, actor, vars.Get("viewId"), vars.Get("chartId"), revision)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, entry)
}

func (s service) queryPanoramaMetricChart(ctx kratoshttp.Context, actor store.Principal) error {
	if !validateSavedMetricChartQueryRequest(ctx) {
		return nil
	}
	vars := ctx.Vars()
	result, err := s.storage.QueryPanoramaMetricChart(ctx, actor, vars.Get("viewId"), vars.Get("chartId"))
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, result)
}

func readMetricChartInput(ctx kratoshttp.Context, update bool) (store.MetricChartInput, bool) {
	input, ok := readJSONWithValidator[store.MetricChartInput](ctx, maxRecordValueJSONBody, func(raw []byte) error {
		return validateMetricChartJSON(raw, update)
	})
	if ok && update && input.Revision < 1 {
		_ = writeError(ctx, http.StatusBadRequest, "invalid_revision", "supply the current chart revision")
		return store.MetricChartInput{}, false
	}
	return input, ok
}

func readMetricChartDeleteRevision(ctx kratoshttp.Context) (int64, bool) {
	return readMetricDeleteRevision(ctx, "chart")
}

func readMetricDeleteRevision(ctx kratoshttp.Context, resource string) (int64, bool) {
	query, err := url.ParseQuery(ctx.Request().URL.RawQuery)
	if err != nil || len(query) != 1 || len(query["revision"]) != 1 {
		_ = writeError(ctx, http.StatusBadRequest, "invalid_revision", "supply one current "+resource+" revision")
		return 0, false
	}
	revision, err := strconv.ParseInt(query.Get("revision"), 10, 64)
	if err != nil || revision < 1 {
		_ = writeError(ctx, http.StatusBadRequest, "invalid_revision", "supply a positive "+resource+" revision")
		return 0, false
	}
	return revision, true
}

func validateSavedMetricChartQueryRequest(ctx kratoshttp.Context) bool {
	request := ctx.Request()
	if request.URL.RawQuery != "" {
		_ = writeError(ctx, http.StatusBadRequest, "invalid_query", "saved metric chart queries take no query parameters")
		return false
	}
	if request.Body == nil || request.Body == http.NoBody {
		return true
	}
	reader := limitRequestBody(ctx, maxJSONBody)
	defer reader.Close()
	body, err := io.ReadAll(reader)
	if err != nil {
		writeJSONError(ctx, err)
		return false
	}
	if len(body) == 0 {
		return true
	}
	contentType, _, err := mime.ParseMediaType(request.Header.Get("Content-Type"))
	if err != nil || contentType != "application/json" {
		_ = writeError(ctx, http.StatusUnsupportedMediaType, "unsupported_media_type", "send an application/json body")
		return false
	}
	if err := validateObjectProperties(body); err != nil {
		writeJSONError(ctx, err)
		return false
	}
	return true
}

func validateMetricChartJSON(raw []byte, update bool, additionalProperties ...string) error {
	properties := []string{"name", "query", "display", "updateMode"}
	if update {
		properties = append(properties, "revision")
	}
	properties = append(properties, additionalProperties...)
	if err := validateObjectProperties(raw, properties...); err != nil {
		return err
	}
	var present struct {
		Name       string          `json:"name"`
		Query      json.RawMessage `json:"query"`
		Display    json.RawMessage `json:"display"`
		UpdateMode *string         `json:"updateMode"`
	}
	if json.Unmarshal(raw, &present) != nil {
		return errors.New("invalid metric chart settings")
	}
	return validateMetricChartContents(present.Name, present.Query, present.Display, present.UpdateMode)
}

func validateMetricChartContents(name string, query, display json.RawMessage, mode *string) error {
	name = strings.TrimSpace(name)
	if name == "" || utf8.RuneCountInString(name) > 120 || strings.ContainsRune(name, 0) {
		return errors.New("metric chart name is required and can contain up to 120 characters")
	}
	if err := validatePanoramaMetricQueryJSON(query); err != nil {
		return err
	}
	if mode != nil && *mode != "live" && *mode != "snapshot" {
		return errors.New("metric chart updateMode must be live or snapshot")
	}
	return validateMetricChartDisplayJSON(display)
}

const maxPanoramaMetricDimensions = 4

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
	nodes := 32
	return validateRecordFilterJSON(raw, 1, &nodes)
}

func parsePanoramaMetricDimensionJSON(raw json.RawMessage) (store.PanoramaMetricDimension, error) {
	if err := validateObjectProperties(raw, "kind", "columnId"); err != nil {
		return store.PanoramaMetricDimension{}, err
	}
	var dimension struct {
		Kind     string  `json:"kind"`
		ColumnID *string `json:"columnId"`
	}
	if err := json.Unmarshal(raw, &dimension); err != nil {
		return store.PanoramaMetricDimension{}, err
	}
	if dimension.Kind == "project" && dimension.ColumnID == nil {
		return store.PanoramaMetricDimension{Kind: dimension.Kind}, nil
	}
	if dimension.Kind == "column" && dimension.ColumnID != nil && validIdentifier(*dimension.ColumnID) {
		return store.PanoramaMetricDimension{Kind: dimension.Kind, ColumnID: *dimension.ColumnID}, nil
	}
	return store.PanoramaMetricDimension{}, errors.New("metric dimensions require project or a readable mapped column identifier")
}

func validatePanoramaMetricDimensionsJSON(raw json.RawMessage) error {
	var dimensions []json.RawMessage
	if json.Unmarshal(raw, &dimensions) != nil || len(dimensions) < 1 || len(dimensions) > maxPanoramaMetricDimensions {
		return errors.New("supply 1 to 4 metric dimensions")
	}
	seen := make(map[store.PanoramaMetricDimension]struct{}, len(dimensions))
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

var panoramaMetricDecimalPattern = regexp.MustCompile(`^-?(?:0|[1-9][0-9]*)(?:\.[0-9]+)?(?:[eE][+-]?[0-9]+)?$`)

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
	if operand.MeasureID == nil && operand.Value != nil && len(*operand.Value) <= 4096 && panoramaMetricDecimalPattern.MatchString(*operand.Value) {
		return nil
	}
	return errors.New("metric formula operands require a measureId or an exact decimal string up to 4096 bytes")
}
