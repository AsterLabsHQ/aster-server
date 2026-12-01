package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/url"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"
	"ones.local/backend/internal/store"
)

const metricChartSnapshotsPath = "/open/v1/metric-chart-snapshots"

type metricChartReferenceInput struct {
	Chart store.MetricChartRef `json:"chart"`
}

func (s service) refreshMetricChartSnapshot(ctx kratoshttp.Context, actor store.Principal) error {
	if ctx.Request().URL.RawQuery != "" {
		return writeError(ctx, http.StatusBadRequest, "invalid_query", "send the chart and revision in the JSON body")
	}
	input, ok := readJSONWithValidator[store.MetricChartSnapshotRefreshInput](ctx, maxJSONBody, func(raw []byte) error {
		return validateMetricChartReferenceInputJSON(raw, true)
	})
	if !ok {
		return nil
	}
	snapshot, err := s.storage.RefreshMetricChartSnapshot(ctx, actor, input)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	ctx.Response().Header().Set("Location", metricChartSnapshotsPath+"/"+url.PathEscape(snapshot.ID))
	return ctx.JSON(http.StatusCreated, snapshot)
}

func (s service) metricChartSnapshotHistory(ctx kratoshttp.Context, actor store.Principal) error {
	if ctx.Request().URL.RawQuery != "" {
		return writeError(ctx, http.StatusBadRequest, "invalid_query", "send the chart in the JSON body")
	}
	input, ok := readJSONWithValidator[metricChartReferenceInput](ctx, maxJSONBody, func(raw []byte) error {
		return validateMetricChartReferenceInputJSON(raw, false)
	})
	if !ok {
		return nil
	}
	items, err := s.storage.MetricChartSnapshotHistory(ctx, actor, input.Chart)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	if items == nil {
		items = []store.MetricChartSnapshot{}
	}
	return ctx.JSON(http.StatusOK, itemList[store.MetricChartSnapshot]{Items: items})
}

func (s service) metricChartSnapshot(ctx kratoshttp.Context, actor store.Principal) error {
	if ctx.Request().URL.RawQuery != "" {
		return writeError(ctx, http.StatusBadRequest, "invalid_query", "snapshot reads do not accept query parameters")
	}
	snapshot, err := s.storage.MetricChartSnapshot(ctx, actor, ctx.Vars().Get("snapshotId"))
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, snapshot)
}

func validateMetricChartReferenceInputJSON(raw []byte, requireRevision bool) error {
	properties := []string{"chart"}
	if requireRevision {
		properties = append(properties, "chartRevision")
	}
	if err := validateObjectProperties(raw, properties...); err != nil {
		return err
	}
	var input struct {
		Chart         json.RawMessage `json:"chart"`
		ChartRevision int64           `json:"chartRevision"`
	}
	if err := json.Unmarshal(raw, &input); err != nil {
		return err
	}
	if requireRevision && input.ChartRevision < 1 {
		return errors.New("supply the current chart revision")
	}
	_, err := decodeMetricChartRefJSON(input.Chart)
	return err
}

func decodeMetricChartRefJSON(raw json.RawMessage) (store.MetricChartRef, error) {
	var ref store.MetricChartRef
	if err := json.Unmarshal(raw, &ref); err != nil {
		return ref, err
	}
	if !store.ValidMetricChartID(ref.ChartID) {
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
		if store.ValidMetricBoardID(ref.BoardID) {
			return ref, validateObjectProperties(raw, "kind", "chartId", "boardId")
		}
	case "work_item_type_detail":
		if validIdentifier(ref.ProjectID) && store.ValidWorkItemID(ref.RecordID) {
			return ref, validateObjectProperties(raw, "kind", "chartId", "projectId", "recordId")
		}
	}
	return ref, errors.New("supply the owner identifiers for the chart kind")
}
