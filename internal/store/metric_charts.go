package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"

	"ones.local/backend/internal/definitionkit/configengine"
	"ones.local/backend/internal/viewskit"
)

const (
	maxMetricChartsPerOwner      = 50
	metricChartPanoramaViewOwner = "panorama_view"
	metricChartProjectViewOwner  = "project_view"
	metricChartBoardOwner        = "metric_board"
)

type (
	MetricChartOwner = viewskit.MetricChartOwner
	MetricChartInput = viewskit.MetricChartInput
	MetricChart      = viewskit.MetricChart
)

// ValidMetricChartID reports whether id is a canonical UUIDv7 chart identifier.
func ValidMetricChartID(id string) bool {
	return viewskit.ValidMetricChartID(id)
}

func panoramaMetricChartOwner(viewID string) MetricChartOwner {
	return MetricChartOwner{Kind: metricChartPanoramaViewOwner, ID: viewID}
}

func projectViewMetricChartOwner(projectID, viewID string) MetricChartOwner {
	return MetricChartOwner{Kind: metricChartProjectViewOwner, ID: viewID, ProjectID: projectID}
}

func metricBoardChartOwner(boardID string) MetricChartOwner {
	return MetricChartOwner{Kind: metricChartBoardOwner, ID: boardID}
}

func metricChartOwnerWhere(owner MetricChartOwner) string {
	switch owner.Kind {
	case metricChartProjectViewOwner:
		return `(tenant_id,project_view_id,project_id)=($1,$2,$3) AND owner_kind='project_view'`
	case metricChartBoardOwner:
		return `(tenant_id,metric_board_id)=($1,$2) AND owner_kind='metric_board' AND NULLIF($3,'') IS NULL`
	default:
		return `(tenant_id,panorama_view_id)=($1,$2) AND owner_kind='panorama_view' AND project_id IS NOT DISTINCT FROM NULLIF($3,'')`
	}
}

func metricChartOwnerArgs(owner MetricChartOwner, tenantID string, extra ...any) []any {
	return append([]any{tenantID, owner.ID, owner.ProjectID}, extra...)
}

const metricChartOwnerColumns = `owner_kind,COALESCE(panorama_view_id,project_view_id,metric_board_id::text),COALESCE(project_id,'')`

const metricChartColumns = `SELECT id,name,` + metricChartOwnerColumns + `,revision,query_definition,display,board_settings,update_mode FROM metric_charts WHERE `

func findMetricChart(ctx context.Context, tx *sql.Tx, tenantID string, owner MetricChartOwner, chartID string) (MetricChart, error) {
	if !ValidMetricChartID(chartID) {
		return MetricChart{}, invalid("invalid_metric_chart", "请选择有效的指标图表")
	}
	chart, err := scanMetricChart(tx.QueryRowContext(ctx, metricChartColumns+metricChartOwnerWhere(owner)+` AND deleted_at IS NULL AND id=$4`,
		metricChartOwnerArgs(owner, tenantID, chartID)...))
	if errors.Is(err, sql.ErrNoRows) {
		return MetricChart{}, metricChartNotFound()
	}
	return chart, err
}

func scanMetricChart(row scanner) (MetricChart, error) {
	var chart MetricChart
	var definition, presentation, boardSettings []byte
	if err := row.Scan(&chart.ID, &chart.Name, &chart.Owner.Kind, &chart.Owner.ID, &chart.Owner.ProjectID,
		&chart.Revision, &definition, &presentation, &boardSettings, &chart.UpdateMode); err != nil {
		return MetricChart{}, err
	}
	var query metricChartQueryData
	if err := json.Unmarshal(definition, &query); err != nil {
		return MetricChart{}, err
	}
	var display MetricChartDisplay
	if err := json.Unmarshal(presentation, &display); err != nil {
		return MetricChart{}, err
	}
	if boardSettings != nil {
		if err := json.Unmarshal(boardSettings, &chart.BoardSettings); err != nil {
			return MetricChart{}, err
		}
	}
	chart.Query, chart.Display = &query.PanoramaMetricQueryInput, &display
	chart.PanoramaPublication = query.PanoramaPublication
	return chart, nil
}

func metricChartNotFound() error {
	return missing("metric_chart_not_found", "指标图表不存在或无法访问")
}

func staleMetricChartRevision() error {
	return conflict("stale_metric_chart_revision", "指标图表已变更，请刷新后再编辑")
}

func normalizeMetricChart(input MetricChartInput) (MetricChart, error) {
	name := strings.TrimSpace(input.Name)
	if !configText(name, 120) {
		return MetricChart{}, invalid("invalid_metric_chart", "图表名称须为 1 至 120 字")
	}
	query, err := normalizePanoramaMetricQuery(input.Query)
	if err != nil {
		return MetricChart{}, err
	}
	display, err := configengine.NormalizeMetricChartDisplay(input.Display, query)
	if err != nil {
		return MetricChart{}, err
	}
	mode, err := normalizeMetricChartUpdateMode(input.UpdateMode)
	if err != nil {
		return MetricChart{}, err
	}
	return MetricChart{Name: name, Query: &query, Display: &display, Available: true, UpdateMode: mode}, nil
}

type metricChartQueryData struct {
	PanoramaMetricQueryInput
	PanoramaPublication *panoramaMetricSourcePublication `json:"panoramaPublication,omitempty"`
}
