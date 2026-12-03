package api

import (
	"encoding/json"
	"errors"
	"net/http"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"
	"ones.local/backend/internal/store"
)

func (s service) recordDetailMetricCharts(ctx kratoshttp.Context, actor store.Principal) error {
	vars := ctx.Vars()
	items, err := s.storage.RecordDetailMetricCharts(ctx, actor, vars.Get("projectId"), vars.Get("recordId"))
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	if items == nil {
		items = []store.MetricChart{}
	}
	return ctx.JSON(http.StatusOK, itemList[store.MetricChart]{Items: items})
}

func (s service) queryRecordDetailMetricChart(ctx kratoshttp.Context, actor store.Principal) error {
	if !validateSavedMetricChartQueryRequest(ctx) {
		return nil
	}
	vars := ctx.Vars()
	result, err := s.storage.QueryRecordDetailMetricChart(ctx, actor, vars.Get("projectId"), vars.Get("recordId"), vars.Get("chartId"))
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, result)
}

func (s service) drilldownRecordDetailMetricChart(ctx kratoshttp.Context, actor store.Principal) error {
	if ctx.Request().URL.RawQuery != "" {
		return writeError(ctx, http.StatusBadRequest, "invalid_query", "send drilldown parameters in the JSON body")
	}
	input, ok := readJSONWithValidator[store.RecordDetailMetricChartDrilldownInput](ctx, maxRecordValueJSONBody, validateRecordDetailMetricDrilldownJSON)
	if !ok {
		return nil
	}
	vars := ctx.Vars()
	result, err := s.storage.DrilldownRecordDetailMetricChart(ctx, actor, vars.Get("projectId"), vars.Get("recordId"), vars.Get("chartId"), input)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, result)
}

func validateRecordDetailMetricDrilldownJSON(raw []byte) error {
	if err := validateMetricDrilldownJSON(raw, "definitionRevision", true, "recordRevision"); err != nil {
		return err
	}
	var input struct {
		RecordRevision store.WorkItemRevision `json:"recordRevision"`
	}
	if err := json.Unmarshal(raw, &input); err != nil {
		return err
	}
	if !input.RecordRevision.Valid() {
		return errors.New("supply the work item revision returned by the detail chart query")
	}
	return nil
}
