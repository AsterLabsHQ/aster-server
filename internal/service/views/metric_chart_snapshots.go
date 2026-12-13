package views

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strings"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"

	notificationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/notification/model"
	viewsmodel "github.com/AsterLabsHQ/aster-server/internal/biz/views/model"
)

func (h *WriteHandler) RefreshMetricChartSnapshot(ctx kratoshttp.Context, actor viewsmodel.Actor) error {
	if ctx.Request().URL.RawQuery != "" {
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_query", "send the chart and revision in the JSON body")
	}
	var input viewsmodel.MetricChartSnapshotRefreshInput
	if !h.hooks.ReadJSON(ctx, h.hooks.JSONBodyLimit, &input, func(raw []byte) error {
		return h.hooks.validateMetricChartReferenceInputJSON(raw, true)
	}) {
		return nil
	}
	if !h.ensureService(ctx, actor.RequestID) {
		return nil
	}
	snapshot, err := h.service.RefreshMetricChartSnapshot(ctx, actor, input)
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	ctx.Response().Header().Set("Location", metricChartSnapshotsPath+"/"+url.PathEscape(snapshot.ID))
	return ctx.JSON(http.StatusCreated, snapshot)
}

func (hooks Hooks) validateMetricChartReferenceInputJSON(raw []byte, requireRevision bool) error {
	properties := []string{"chart"}
	if requireRevision {
		properties = append(properties, "chartRevision")
	}
	if err := hooks.ValidateObjectProperties(raw, properties...); err != nil {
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
	_, err := DecodeMetricChartRefJSON(input.Chart)
	return err
}

// DecodeMetricChartRefJSON decodes and strictly validates a MetricChartRef JSON
// payload (also reused by automation authoring validation).
func DecodeMetricChartRefJSON(raw json.RawMessage) (notificationmodel.MetricChartRef, error) {
	var ref notificationmodel.MetricChartRef
	if err := json.Unmarshal(raw, &ref); err != nil {
		return ref, err
	}
	if !viewsmodel.ValidMetricChartID(ref.ChartID) {
		return ref, errors.New("supply a valid chart ID")
	}
	switch ref.Kind {
	case "panorama_view":
		if identifierPattern.MatchString(ref.ViewID) {
			return ref, validateExactObjectProperties(raw, "kind", "chartId", "viewId")
		}
	case "project_view":
		if identifierPattern.MatchString(ref.ProjectID) && identifierPattern.MatchString(ref.ViewID) {
			return ref, validateExactObjectProperties(raw, "kind", "chartId", "projectId", "viewId")
		}
	case "metric_board":
		if viewsmodel.ValidMetricBoardID(ref.BoardID) {
			return ref, validateExactObjectProperties(raw, "kind", "chartId", "boardId")
		}
	case "work_item_type_detail":
		if identifierPattern.MatchString(ref.ProjectID) && viewsmodel.ValidWorkItemID(ref.RecordID) {
			return ref, validateExactObjectProperties(raw, "kind", "chartId", "projectId", "recordId")
		}
	}
	return ref, errors.New("supply the owner identifiers for the chart kind")
}

func validateExactObjectProperties(raw []byte, properties ...string) error {
	folded := make(map[string]struct{})
	if err := validateObjectMembers(raw, func(name string, _ json.RawMessage) error {
		lower := strings.ToLower(name)
		if _, duplicate := folded[lower]; duplicate {
			return errors.New("duplicate object field")
		}
		folded[lower] = struct{}{}
		if !slices.Contains(properties, name) {
			return errors.New("unknown object property")
		}
		return nil
	}); err != nil {
		return err
	}
	return nil
}
