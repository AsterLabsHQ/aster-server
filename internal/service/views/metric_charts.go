package views

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"unicode/utf8"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"

	viewsmodel "github.com/AsterLabsHQ/aster-server/internal/biz/views/model"
)

var panoramaMetricDecimalPattern = regexp.MustCompile(`^-?(?:0|[1-9][0-9]*)(?:\.[0-9]+)?(?:[eE][+-]?[0-9]+)?$`)

func (h *WriteHandler) PanoramaMetricCharts(ctx kratoshttp.Context, actor viewsmodel.Actor) error {
	if !h.ensureService(ctx, actor.RequestID) {
		return nil
	}
	items, err := h.service.PanoramaMetricCharts(ctx, actor, ctx.Vars().Get("viewId"))
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	if items == nil {
		items = []viewsmodel.MetricChart{}
	}
	return ctx.JSON(http.StatusOK, itemList[viewsmodel.MetricChart]{Items: items})
}

func (h *WriteHandler) PanoramaMetricChart(ctx kratoshttp.Context, actor viewsmodel.Actor) error {
	if !h.ensureService(ctx, actor.RequestID) {
		return nil
	}
	vars := ctx.Vars()
	chart, err := h.service.PanoramaMetricChart(ctx, actor, vars.Get("viewId"), vars.Get("chartId"))
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, chart)
}

func (h *WriteHandler) CreatePanoramaMetricChart(ctx kratoshttp.Context, actor viewsmodel.Actor) error {
	input, ok := h.readMetricChartInput(ctx, false)
	if !ok {
		return nil
	}
	if !h.ensureService(ctx, actor.RequestID) {
		return nil
	}
	viewID := ctx.Vars().Get("viewId")
	chart, err := h.service.CreatePanoramaMetricChart(ctx, actor, viewID, input)
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	ctx.Response().Header().Set("Location", "/open/v1/panorama-views/"+url.PathEscape(viewID)+"/charts/"+url.PathEscape(chart.ID))
	return ctx.JSON(http.StatusCreated, chart)
}

func (h *WriteHandler) UpdatePanoramaMetricChart(ctx kratoshttp.Context, actor viewsmodel.Actor) error {
	input, ok := h.readMetricChartInput(ctx, true)
	if !ok {
		return nil
	}
	if !h.ensureService(ctx, actor.RequestID) {
		return nil
	}
	vars := ctx.Vars()
	chart, err := h.service.UpdatePanoramaMetricChart(ctx, actor, vars.Get("viewId"), vars.Get("chartId"), input)
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, chart)
}

func (h *WriteHandler) DeletePanoramaMetricChart(ctx kratoshttp.Context, actor viewsmodel.Actor) error {
	revision, ok := h.readMetricChartDeleteRevision(ctx)
	if !ok {
		return nil
	}
	if !h.ensureService(ctx, actor.RequestID) {
		return nil
	}
	vars := ctx.Vars()
	if err := h.service.DeletePanoramaMetricChart(ctx, actor, vars.Get("viewId"), vars.Get("chartId"), revision); err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	ctx.Response().WriteHeader(http.StatusNoContent)
	return nil
}

func (h *WriteHandler) PanoramaMetricChartRecycleBin(ctx kratoshttp.Context, actor viewsmodel.Actor) error {
	query, ok := h.hooks.ReadRecycleBinPage(ctx)
	if !ok {
		return nil
	}
	if !h.ensureService(ctx, actor.RequestID) {
		return nil
	}
	page, err := h.service.PanoramaMetricChartRecycleBin(ctx, actor, ctx.Vars().Get("viewId"), query)
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	if page.Items == nil {
		page.Items = []viewsmodel.MetricChartRecycleBinEntry{}
	}
	return ctx.JSON(http.StatusOK, page)
}

func (h *WriteHandler) RestorePanoramaMetricChartFromRecycleBin(ctx kratoshttp.Context, actor viewsmodel.Actor) error {
	revision, ok := h.hooks.ReadRecycleBinRestoreRev(ctx, "chart")
	if !ok {
		return nil
	}
	if !h.ensureService(ctx, actor.RequestID) {
		return nil
	}
	vars := ctx.Vars()
	entry, err := h.service.RestorePanoramaMetricChartFromRecycleBin(ctx, actor, vars.Get("viewId"), vars.Get("chartId"), revision)
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, entry)
}

func (h *WriteHandler) ProjectViewMetricCharts(ctx kratoshttp.Context, actor viewsmodel.Actor) error {
	if !h.ensureService(ctx, actor.RequestID) {
		return nil
	}
	vars := ctx.Vars()
	items, err := h.service.ProjectViewMetricCharts(ctx, actor, vars.Get("projectId"), vars.Get("viewId"))
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	if items == nil {
		items = []viewsmodel.MetricChart{}
	}
	return ctx.JSON(http.StatusOK, itemList[viewsmodel.MetricChart]{Items: items})
}

func (h *WriteHandler) ProjectViewMetricChart(ctx kratoshttp.Context, actor viewsmodel.Actor) error {
	if !h.ensureService(ctx, actor.RequestID) {
		return nil
	}
	vars := ctx.Vars()
	chart, err := h.service.ProjectViewMetricChart(ctx, actor, vars.Get("projectId"), vars.Get("viewId"), vars.Get("chartId"))
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, chart)
}

func (h *WriteHandler) PreviewProjectViewMetricChart(ctx kratoshttp.Context, actor viewsmodel.Actor) error {
	input, ok := h.readMetricChartInput(ctx, false)
	if !ok || !h.ensureService(ctx, actor.RequestID) {
		return nil
	}
	vars := ctx.Vars()
	result, err := h.service.PreviewProjectViewMetricChart(ctx, actor, vars.Get("projectId"), vars.Get("viewId"), input)
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, result)
}

func (h *WriteHandler) CreateProjectViewMetricChart(ctx kratoshttp.Context, actor viewsmodel.Actor) error {
	input, ok := h.readMetricChartInput(ctx, false)
	if !ok {
		return nil
	}
	if !h.ensureService(ctx, actor.RequestID) {
		return nil
	}
	vars := ctx.Vars()
	projectID, viewID := vars.Get("projectId"), vars.Get("viewId")
	chart, err := h.service.CreateProjectViewMetricChart(ctx, actor, projectID, viewID, input)
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	ctx.Response().Header().Set("Location", "/open/v1/projects/"+url.PathEscape(projectID)+"/views/"+url.PathEscape(viewID)+"/charts/"+url.PathEscape(chart.ID))
	return ctx.JSON(http.StatusCreated, chart)
}

func (h *WriteHandler) UpdateProjectViewMetricChart(ctx kratoshttp.Context, actor viewsmodel.Actor) error {
	input, ok := h.readMetricChartInput(ctx, true)
	if !ok {
		return nil
	}
	if !h.ensureService(ctx, actor.RequestID) {
		return nil
	}
	vars := ctx.Vars()
	chart, err := h.service.UpdateProjectViewMetricChart(ctx, actor, vars.Get("projectId"), vars.Get("viewId"), vars.Get("chartId"), input)
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, chart)
}

func (h *WriteHandler) DeleteProjectViewMetricChart(ctx kratoshttp.Context, actor viewsmodel.Actor) error {
	revision, ok := h.readMetricChartDeleteRevision(ctx)
	if !ok {
		return nil
	}
	if !h.ensureService(ctx, actor.RequestID) {
		return nil
	}
	vars := ctx.Vars()
	if err := h.service.DeleteProjectViewMetricChart(ctx, actor, vars.Get("projectId"), vars.Get("viewId"), vars.Get("chartId"), revision); err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	ctx.Response().WriteHeader(http.StatusNoContent)
	return nil
}

func (h *WriteHandler) ProjectViewMetricChartRecycleBin(ctx kratoshttp.Context, actor viewsmodel.Actor) error {
	query, ok := h.hooks.ReadRecycleBinPage(ctx)
	if !ok {
		return nil
	}
	if !h.ensureService(ctx, actor.RequestID) {
		return nil
	}
	vars := ctx.Vars()
	page, err := h.service.ProjectViewMetricChartRecycleBin(ctx, actor, vars.Get("projectId"), vars.Get("viewId"), query)
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	if page.Items == nil {
		page.Items = []viewsmodel.MetricChartRecycleBinEntry{}
	}
	return ctx.JSON(http.StatusOK, page)
}

func (h *WriteHandler) RestoreProjectViewMetricChartFromRecycleBin(ctx kratoshttp.Context, actor viewsmodel.Actor) error {
	revision, ok := h.hooks.ReadRecycleBinRestoreRev(ctx, "chart")
	if !ok {
		return nil
	}
	if !h.ensureService(ctx, actor.RequestID) {
		return nil
	}
	vars := ctx.Vars()
	entry, err := h.service.RestoreProjectViewMetricChartFromRecycleBin(ctx, actor, vars.Get("projectId"), vars.Get("viewId"), vars.Get("chartId"), revision)
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, entry)
}

func (h *WriteHandler) MetricBoardCharts(ctx kratoshttp.Context, actor viewsmodel.Actor) error {
	if !h.ensureService(ctx, actor.RequestID) {
		return nil
	}
	items, err := h.service.MetricBoardCharts(ctx, actor, ctx.Vars().Get("boardId"))
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	if items == nil {
		items = []viewsmodel.MetricBoardChart{}
	}
	return ctx.JSON(http.StatusOK, itemList[viewsmodel.MetricBoardChart]{Items: items})
}

func (h *WriteHandler) MetricBoardChart(ctx kratoshttp.Context, actor viewsmodel.Actor) error {
	if !h.ensureService(ctx, actor.RequestID) {
		return nil
	}
	vars := ctx.Vars()
	chart, err := h.service.MetricBoardChart(ctx, actor, vars.Get("boardId"), vars.Get("chartId"))
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, chart)
}

func (h *WriteHandler) PreviewMetricBoardChart(ctx kratoshttp.Context, actor viewsmodel.Actor) error {
	input, ok := h.readMetricBoardChartInput(ctx, false)
	if !ok || !h.ensureService(ctx, actor.RequestID) {
		return nil
	}
	result, err := h.service.PreviewMetricBoardChart(ctx, actor, ctx.Vars().Get("boardId"), input)
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, result)
}

func (h *WriteHandler) CreateMetricBoardChart(ctx kratoshttp.Context, actor viewsmodel.Actor) error {
	input, ok := h.readMetricBoardChartInput(ctx, false)
	if !ok {
		return nil
	}
	if !h.ensureService(ctx, actor.RequestID) {
		return nil
	}
	boardID := ctx.Vars().Get("boardId")
	chart, err := h.service.CreateMetricBoardChart(ctx, actor, boardID, input)
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	ctx.Response().Header().Set("Location", metricBoardsPath+url.PathEscape(boardID)+"/charts/"+url.PathEscape(chart.ID))
	return ctx.JSON(http.StatusCreated, chart)
}

func (h *WriteHandler) UpdateMetricBoardChart(ctx kratoshttp.Context, actor viewsmodel.Actor) error {
	input, ok := h.readMetricBoardChartInput(ctx, true)
	if !ok {
		return nil
	}
	if !h.ensureService(ctx, actor.RequestID) {
		return nil
	}
	vars := ctx.Vars()
	chart, err := h.service.UpdateMetricBoardChart(ctx, actor, vars.Get("boardId"), vars.Get("chartId"), input)
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, chart)
}

func (h *WriteHandler) DeleteMetricBoardChart(ctx kratoshttp.Context, actor viewsmodel.Actor) error {
	revision, ok := h.readMetricChartDeleteRevision(ctx)
	if !ok {
		return nil
	}
	if !h.ensureService(ctx, actor.RequestID) {
		return nil
	}
	vars := ctx.Vars()
	if err := h.service.DeleteMetricBoardChart(ctx, actor, vars.Get("boardId"), vars.Get("chartId"), revision); err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	ctx.Response().WriteHeader(http.StatusNoContent)
	return nil
}

func (h *WriteHandler) MetricBoardChartRecycleBin(ctx kratoshttp.Context, actor viewsmodel.Actor) error {
	query, ok := h.hooks.ReadRecycleBinPage(ctx)
	if !ok {
		return nil
	}
	if !h.ensureService(ctx, actor.RequestID) {
		return nil
	}
	page, err := h.service.MetricBoardChartRecycleBin(ctx, actor, ctx.Vars().Get("boardId"), query)
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	if page.Items == nil {
		page.Items = []viewsmodel.MetricChartRecycleBinEntry{}
	}
	return ctx.JSON(http.StatusOK, page)
}

func (h *WriteHandler) RestoreMetricBoardChartFromRecycleBin(ctx kratoshttp.Context, actor viewsmodel.Actor) error {
	revision, ok := h.hooks.ReadRecycleBinRestoreRev(ctx, "chart")
	if !ok {
		return nil
	}
	if !h.ensureService(ctx, actor.RequestID) {
		return nil
	}
	vars := ctx.Vars()
	entry, err := h.service.RestoreMetricBoardChartFromRecycleBin(ctx, actor, vars.Get("boardId"), vars.Get("chartId"), revision)
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, entry)
}

func (h *WriteHandler) readMetricChartInput(ctx kratoshttp.Context, update bool) (viewsmodel.MetricChartInput, bool) {
	var input viewsmodel.MetricChartInput
	ok := h.hooks.ReadJSON(ctx, h.hooks.RecordValueJSONBodyLimit, &input, func(raw []byte) error {
		return h.hooks.validateMetricChartJSON(raw, update)
	})
	if ok && update && input.Revision < 1 {
		_ = h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_revision", "supply the current chart revision")
		return viewsmodel.MetricChartInput{}, false
	}
	return input, ok
}

func (h *WriteHandler) readMetricBoardChartInput(ctx kratoshttp.Context, update bool) (viewsmodel.MetricBoardChartInput, bool) {
	var input viewsmodel.MetricBoardChartInput
	ok := h.hooks.ReadJSON(ctx, h.hooks.RecordValueJSONBodyLimit, &input, func(raw []byte) error {
		return h.hooks.validateMetricBoardChartJSON(raw, update)
	})
	if ok && update && input.Revision < 1 {
		_ = h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_revision", "supply the current chart revision")
		return viewsmodel.MetricBoardChartInput{}, false
	}
	return input, ok
}

func (hooks Hooks) validateMetricChartJSON(raw []byte, update bool, additionalProperties ...string) error {
	properties := []string{"name", "query", "display", "updateMode"}
	if update {
		properties = append(properties, "revision", "rebindFields")
	}
	properties = append(properties, additionalProperties...)
	if err := hooks.ValidateObjectProperties(raw, properties...); err != nil {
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
	return hooks.ValidateMetricChartContents(present.Name, present.Query, present.Display, present.UpdateMode)
}

// ValidateMetricChartContents validates the shared metric chart name, query,
// updateMode, and display fields (also reused by detail metric chart definitions).
func (hooks Hooks) ValidateMetricChartContents(name string, query, display json.RawMessage, mode *string) error {
	name = strings.TrimSpace(name)
	if name == "" || utf8.RuneCountInString(name) > 120 || strings.ContainsRune(name, 0) {
		return errors.New("metric chart name is required and can contain up to 120 characters")
	}
	if err := hooks.validatePanoramaMetricQueryJSON(query); err != nil {
		return err
	}
	if mode != nil && *mode != "live" && *mode != "snapshot" {
		return errors.New("metric chart updateMode must be live or snapshot")
	}
	return hooks.ValidateMetricDisplay(display)
}

func (hooks Hooks) validatePanoramaMetricQueryJSON(raw []byte) error {
	if err := hooks.ValidateObjectProperties(raw, "object", "includeDirectSubtasks", "teamIds", "dateRange", "actualDateRange", "search", "filter", "dimensions", "measures"); err != nil {
		return err
	}
	hasMeasures := false
	err := hooks.ValidateObjectMembers(raw, false, func(name string, value json.RawMessage) error {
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
			return hooks.ValidateTeamIDs(value)
		case "dateRange", "actualDateRange":
			return hooks.validateFieldDateRangeJSON(value)
		case "search":
			var search string
			if json.Unmarshal(value, &search) != nil || utf8.RuneCountInString(strings.TrimSpace(search)) > 200 || strings.ContainsRune(search, 0) {
				return errors.New("metric search must be text up to 200 characters")
			}
		case "filter":
			return hooks.ValidateRecordFilter(value)
		case "dimensions":
			return hooks.validatePanoramaMetricDimensionsJSON(value)
		case "measures":
			hasMeasures = true
			return hooks.validatePanoramaMetricMeasuresJSON(value)
		}
		return nil
	})
	if err != nil {
		return err
	}
	if !hasMeasures {
		return errors.New("metric measures are required")
	}
	return nil
}

func (hooks Hooks) validateFieldDateRangeJSON(raw json.RawMessage) error {
	if err := hooks.ValidateObjectProperties(raw, "startDate", "endDate"); err != nil {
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

func (hooks Hooks) parsePanoramaMetricDimensionJSON(raw json.RawMessage) (viewsmodel.PanoramaMetricDimension, error) {
	if err := hooks.ValidateObjectProperties(raw, "kind", "columnId", "property", "granularity"); err != nil {
		return viewsmodel.PanoramaMetricDimension{}, err
	}
	var dimension struct {
		Kind        string  `json:"kind"`
		ColumnID    *string `json:"columnId"`
		Property    *string `json:"property"`
		Granularity *string `json:"granularity"`
	}
	if err := json.Unmarshal(raw, &dimension); err != nil {
		return viewsmodel.PanoramaMetricDimension{}, err
	}
	granularity := ""
	if dimension.Granularity != nil {
		if !viewsmodel.ValidMetricDateGranularity(*dimension.Granularity) {
			return viewsmodel.PanoramaMetricDimension{}, errors.New("metric date granularity must be day, week, month, or quarter")
		}
		granularity = *dimension.Granularity
	}
	switch dimension.Kind {
	case "project":
		if dimension.ColumnID == nil && dimension.Property == nil && dimension.Granularity == nil {
			return viewsmodel.PanoramaMetricDimension{Kind: dimension.Kind}, nil
		}
	case "column":
		if dimension.ColumnID != nil && hooks.ValidIdentifier(*dimension.ColumnID) && dimension.Property == nil {
			return viewsmodel.PanoramaMetricDimension{Kind: dimension.Kind, ColumnID: *dimension.ColumnID, Granularity: granularity}, nil
		}
	case "property":
		if dimension.Property != nil && viewsmodel.ValidMetricProperty(*dimension.Property, granularity) && dimension.ColumnID == nil {
			return viewsmodel.PanoramaMetricDimension{Kind: dimension.Kind, Property: *dimension.Property, Granularity: granularity}, nil
		}
	}
	return viewsmodel.PanoramaMetricDimension{}, errors.New("metric dimensions require project, a readable mapped column, or a work item property")
}

func (hooks Hooks) validatePanoramaMetricDimensionsJSON(raw json.RawMessage) error {
	var dimensions []json.RawMessage
	if json.Unmarshal(raw, &dimensions) != nil || len(dimensions) < 1 || len(dimensions) > maxPanoramaMetricDims {
		return errors.New("supply 1 to 4 metric dimensions")
	}
	seen := make(map[viewsmodel.PanoramaMetricDimension]struct{}, len(dimensions))
	for _, value := range dimensions {
		dimension, err := hooks.parsePanoramaMetricDimensionJSON(value)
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

func (hooks Hooks) validatePanoramaMetricMeasuresJSON(raw json.RawMessage) error {
	var measures []json.RawMessage
	if json.Unmarshal(raw, &measures) != nil || len(measures) == 0 || len(measures) > 8 {
		return errors.New("supply 1 to 8 metric measures")
	}
	ids := make(map[string]struct{}, len(measures))
	for _, value := range measures {
		if err := hooks.ValidateObjectProperties(value, "id", "operation", "columnId", "filter", "formula"); err != nil {
			return err
		}
		var measure struct {
			ID        string          `json:"id"`
			Operation string          `json:"operation"`
			ColumnID  *string         `json:"columnId"`
			Filter    json.RawMessage `json:"filter"`
			Formula   json.RawMessage `json:"formula"`
		}
		if json.Unmarshal(value, &measure) != nil || !hooks.ValidIdentifier(measure.ID) {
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
			if measure.ColumnID == nil || !hooks.ValidIdentifier(*measure.ColumnID) {
				return errors.New("numeric metric measures require a mapped column identifier")
			}
		case "formula":
			if measure.ColumnID != nil || measure.Filter != nil {
				return errors.New("formula measures cannot specify columnId or filter")
			}
			if err := hooks.validatePanoramaMetricFormulaJSON(measure.Formula); err != nil {
				return err
			}
		default:
			return errors.New("unsupported metric measure operation")
		}
		if measure.Operation != "formula" && measure.Formula != nil {
			return errors.New("a formula requires the formula measure operation")
		}
		if measure.Filter != nil {
			if err := hooks.ValidateRecordFilter(measure.Filter); err != nil {
				return err
			}
		}
	}
	return nil
}

func (hooks Hooks) validatePanoramaMetricFormulaJSON(raw json.RawMessage) error {
	if err := hooks.ValidateObjectProperties(raw, "operator", "left", "right"); err != nil {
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
	if err := hooks.validatePanoramaMetricFormulaOperandJSON(formula.Left); err != nil {
		return err
	}
	return hooks.validatePanoramaMetricFormulaOperandJSON(formula.Right)
}

func (hooks Hooks) validatePanoramaMetricFormulaOperandJSON(raw json.RawMessage) error {
	if err := hooks.ValidateObjectProperties(raw, "measureId", "value"); err != nil {
		return err
	}
	var operand struct {
		MeasureID *string `json:"measureId"`
		Value     *string `json:"value"`
	}
	if err := json.Unmarshal(raw, &operand); err != nil {
		return err
	}
	if operand.MeasureID != nil && operand.Value == nil && hooks.ValidIdentifier(*operand.MeasureID) {
		return nil
	}
	if operand.MeasureID == nil && operand.Value != nil && len(*operand.Value) <= 4096 && panoramaMetricDecimalPattern.MatchString(*operand.Value) {
		return nil
	}
	return errors.New("metric formula operands require a measureId or an exact decimal string up to 4096 bytes")
}

func (hooks Hooks) validateMetricBoardChartJSON(raw []byte, update bool) error {
	if err := hooks.validateMetricChartJSON(raw, update, "source", "layout"); err != nil {
		return err
	}
	var input struct {
		Source json.RawMessage `json:"source"`
		Layout json.RawMessage `json:"layout"`
	}
	if err := json.Unmarshal(raw, &input); err != nil {
		return err
	}
	if len(input.Layout) != 0 {
		var layout map[string]json.RawMessage
		if err := json.Unmarshal(input.Layout, &layout); err != nil || layout == nil {
			return errors.New("metric board chart layout must be an object")
		}
	}
	return hooks.validateMetricBoardChartSourceJSON(input.Source)
}

func (hooks Hooks) validateMetricBoardChartSourceJSON(raw json.RawMessage) error {
	var source struct {
		Kind      string          `json:"kind"`
		ProjectID string          `json:"projectId"`
		ViewID    string          `json:"viewId"`
		Sources   json.RawMessage `json:"sources"`
		Columns   json.RawMessage `json:"columns"`
	}
	if err := json.Unmarshal(raw, &source); err != nil {
		return err
	}
	switch source.Kind {
	case "project":
		if hooks.ValidIdentifier(source.ProjectID) {
			return hooks.ValidateObjectProperties(raw, "kind", "projectId")
		}
	case "project_view":
		if hooks.ValidIdentifier(source.ProjectID) && hooks.ValidIdentifier(source.ViewID) {
			return hooks.ValidateObjectProperties(raw, "kind", "projectId", "viewId")
		}
	case "panorama_view":
		if hooks.ValidIdentifier(source.ViewID) {
			return hooks.ValidateObjectProperties(raw, "kind", "viewId")
		}
	case "cross_project":
		if err := hooks.ValidateObjectProperties(raw, "kind", "sources", "columns"); err != nil {
			return err
		}
		var entries []json.RawMessage
		if err := json.Unmarshal(source.Sources, &entries); err != nil || len(entries) == 0 {
			return errors.New("cross-project charts require at least one source")
		}
		if err := visitPanoramaViewArray(source.Sources, viewsmodel.MaxPanoramaSources, hooks.validatePanoramaViewSourceJSON); err != nil {
			return err
		}
		if len(source.Columns) != 0 {
			return visitPanoramaViewArray(source.Columns, 20, hooks.validatePanoramaViewColumnJSON)
		}
		return nil
	}
	return errors.New("invalid metric board chart source")
}
