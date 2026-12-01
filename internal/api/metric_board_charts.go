package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"regexp"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"
	"ones.local/backend/internal/store"
)

func (s service) metricBoardCharts(ctx kratoshttp.Context, actor store.Principal) error {
	items, err := s.storage.MetricBoardCharts(ctx, actor, ctx.Vars().Get("boardId"))
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	if items == nil {
		items = []store.MetricBoardChart{}
	}
	return ctx.JSON(http.StatusOK, itemList[store.MetricBoardChart]{Items: items})
}

func (s service) metricBoardChart(ctx kratoshttp.Context, actor store.Principal) error {
	vars := ctx.Vars()
	chart, err := s.storage.MetricBoardChart(ctx, actor, vars.Get("boardId"), vars.Get("chartId"))
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, chart)
}

func (s service) createMetricBoardChart(ctx kratoshttp.Context, actor store.Principal) error {
	input, ok := readMetricBoardChartInput(ctx, false)
	if !ok {
		return nil
	}
	boardID := ctx.Vars().Get("boardId")
	chart, err := s.storage.CreateMetricBoardChart(ctx, actor, boardID, input)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	ctx.Response().Header().Set("Location", metricBoardsPath+url.PathEscape(boardID)+"/charts/"+url.PathEscape(chart.ID))
	return ctx.JSON(http.StatusCreated, chart)
}

func (s service) updateMetricBoardChart(ctx kratoshttp.Context, actor store.Principal) error {
	input, ok := readMetricBoardChartInput(ctx, true)
	if !ok {
		return nil
	}
	vars := ctx.Vars()
	chart, err := s.storage.UpdateMetricBoardChart(ctx, actor, vars.Get("boardId"), vars.Get("chartId"), input)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, chart)
}

func (s service) deleteMetricBoardChart(ctx kratoshttp.Context, actor store.Principal) error {
	revision, ok := readMetricChartDeleteRevision(ctx)
	if !ok {
		return nil
	}
	vars := ctx.Vars()
	if err := s.storage.DeleteMetricBoardChart(ctx, actor, vars.Get("boardId"), vars.Get("chartId"), revision); err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	ctx.Response().WriteHeader(http.StatusNoContent)
	return nil
}

func (s service) metricBoardChartRecycleBin(ctx kratoshttp.Context, actor store.Principal) error {
	query, ok := readRecycleBinPage(ctx)
	if !ok {
		return nil
	}
	page, err := s.storage.MetricBoardChartRecycleBin(ctx, actor, ctx.Vars().Get("boardId"), query)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	if page.Items == nil {
		page.Items = []store.MetricChartRecycleBinEntry{}
	}
	return ctx.JSON(http.StatusOK, page)
}

func (s service) restoreMetricBoardChartFromRecycleBin(ctx kratoshttp.Context, actor store.Principal) error {
	revision, ok := readRecycleBinRestoreRevision(ctx, "chart")
	if !ok {
		return nil
	}
	vars := ctx.Vars()
	entry, err := s.storage.RestoreMetricBoardChartFromRecycleBin(ctx, actor, vars.Get("boardId"), vars.Get("chartId"), revision)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, entry)
}

func (s service) queryMetricBoardChart(ctx kratoshttp.Context, actor store.Principal) error {
	if !validateSavedMetricChartQueryRequest(ctx) {
		return nil
	}
	vars := ctx.Vars()
	result, err := s.storage.QueryMetricBoardChart(ctx, actor, vars.Get("boardId"), vars.Get("chartId"))
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, result)
}

func (s service) drilldownMetricBoardChart(ctx kratoshttp.Context, actor store.Principal) error {
	if ctx.Request().URL.RawQuery != "" {
		return writeError(ctx, http.StatusBadRequest, "invalid_query", "send drilldown parameters in the JSON body")
	}
	input, ok := readJSONWithValidator[store.MetricBoardChartDrilldownInput](ctx, maxRecordValueJSONBody, validateMetricBoardDrilldownJSON)
	if !ok {
		return nil
	}
	vars := ctx.Vars()
	result, err := s.storage.DrilldownMetricBoardChart(ctx, actor, vars.Get("boardId"), vars.Get("chartId"), input)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, result)
}

var metricBoardSourceRevisionPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{42}[AEIMQUYcgkosw048]$`)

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

func readMetricBoardChartInput(ctx kratoshttp.Context, update bool) (store.MetricBoardChartInput, bool) {
	input, ok := readJSONWithValidator[store.MetricBoardChartInput](ctx, maxRecordValueJSONBody, func(raw []byte) error {
		return validateMetricBoardChartJSON(raw, update)
	})
	if ok && update && input.Revision < 1 {
		_ = writeError(ctx, http.StatusBadRequest, "invalid_revision", "supply the current chart revision")
		return store.MetricBoardChartInput{}, false
	}
	return input, ok
}

func validateMetricBoardChartJSON(raw []byte, update bool) error {
	if err := validateMetricChartJSON(raw, update, "source", "layout"); err != nil {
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
	return validateMetricBoardChartSourceJSON(input.Source)
}

func validateMetricBoardChartSourceJSON(raw json.RawMessage) error {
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
		if validIdentifier(source.ProjectID) {
			return validateObjectProperties(raw, "kind", "projectId")
		}
	case "project_view":
		if validIdentifier(source.ProjectID) && validIdentifier(source.ViewID) {
			return validateObjectProperties(raw, "kind", "projectId", "viewId")
		}
	case "panorama_view":
		if validIdentifier(source.ViewID) {
			return validateObjectProperties(raw, "kind", "viewId")
		}
	case "cross_project":
		if err := validateObjectProperties(raw, "kind", "sources", "columns"); err != nil {
			return err
		}
		var entries []json.RawMessage
		if err := json.Unmarshal(source.Sources, &entries); err != nil || len(entries) == 0 {
			return errors.New("cross-project charts require at least one source")
		}
		if err := visitPanoramaViewArray(source.Sources, store.MaxPanoramaSources, validatePanoramaViewSourceJSON); err != nil {
			return err
		}
		if len(source.Columns) != 0 {
			return visitPanoramaViewArray(source.Columns, 20, validatePanoramaViewColumnJSON)
		}
		return nil
	}
	return errors.New("invalid metric board chart source")
}
