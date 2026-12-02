package store

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
)

const (
	maxMetricChartsPerOwner      = 50
	metricChartPanoramaViewOwner = "panorama_view"
	metricChartProjectViewOwner  = "project_view"
	metricChartBoardOwner        = "metric_board"
)

type MetricChartOwner struct {
	Kind      string `json:"kind"`
	ID        string `json:"id"`
	ProjectID string `json:"projectId,omitempty"`
}

type MetricChartInput struct {
	Name       string                   `json:"name"`
	Query      PanoramaMetricQueryInput `json:"query"`
	Display    MetricChartDisplay       `json:"display"`
	Revision   int64                    `json:"revision,omitempty"`
	UpdateMode string                   `json:"updateMode,omitempty"`
}

type MetricChart struct {
	ID                  string                    `json:"id"`
	Name                string                    `json:"name"`
	Owner               MetricChartOwner          `json:"owner"`
	Revision            int64                     `json:"revision"`
	Query               *PanoramaMetricQueryInput `json:"query,omitempty"`
	Display             *MetricChartDisplay       `json:"display,omitempty"`
	Available           bool                      `json:"available"`
	UpdateMode          string                    `json:"updateMode"`
	board               *metricBoardChartSettings
	panoramaPublication *panoramaMetricSourcePublication
}

// ValidMetricChartID reports whether id is a canonical UUIDv7 chart identifier.
func ValidMetricChartID(id string) bool {
	return validSystemID(id)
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

func (owner MetricChartOwner) where() string {
	switch owner.Kind {
	case metricChartProjectViewOwner:
		return `(tenant_id,project_view_id,project_id)=($1,$2,$3) AND owner_kind='project_view'`
	case metricChartBoardOwner:
		return `(tenant_id,metric_board_id)=($1,$2) AND owner_kind='metric_board' AND NULLIF($3,'') IS NULL`
	default:
		return `(tenant_id,panorama_view_id)=($1,$2) AND owner_kind='panorama_view' AND project_id IS NOT DISTINCT FROM NULLIF($3,'')`
	}
}

func (owner MetricChartOwner) args(tenantID string, extra ...any) []any {
	return append([]any{tenantID, owner.ID, owner.ProjectID}, extra...)
}

const metricChartOwnerColumns = `owner_kind,COALESCE(panorama_view_id,project_view_id,metric_board_id::text),COALESCE(project_id,'')`

const metricChartColumns = `SELECT id,name,` + metricChartOwnerColumns + `,revision,query_definition,display,board_settings,update_mode FROM metric_charts WHERE `

func listMetricCharts(ctx context.Context, tx *sql.Tx, tenantID string, owner MetricChartOwner) ([]MetricChart, error) {
	return queryRows(ctx, tx, scanMetricChart, metricChartColumns+owner.where()+`
		AND deleted_at IS NULL ORDER BY name COLLATE "C",id`, owner.args(tenantID)...)
}

func findMetricChart(ctx context.Context, tx *sql.Tx, tenantID string, owner MetricChartOwner, chartID string) (MetricChart, error) {
	if !ValidMetricChartID(chartID) {
		return MetricChart{}, invalid("invalid_metric_chart", "请选择有效的指标图表")
	}
	chart, err := scanMetricChart(tx.QueryRowContext(ctx, metricChartColumns+owner.where()+` AND deleted_at IS NULL AND id=$4`,
		owner.args(tenantID, chartID)...))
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
		if err := json.Unmarshal(boardSettings, &chart.board); err != nil {
			return MetricChart{}, err
		}
	}
	chart.Query, chart.Display = &query.PanoramaMetricQueryInput, &display
	chart.panoramaPublication = query.PanoramaPublication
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
	display, err := normalizeMetricChartDisplay(input.Display, query)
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

func encodeMetricChartQuery(query PanoramaMetricQueryInput, publication *panoramaMetricSourcePublication) ([]byte, error) {
	definition, err := json.Marshal(metricChartQueryData{PanoramaMetricQueryInput: query, PanoramaPublication: publication})
	if err == nil && len(definition) > maxProjectDefinitionBytes {
		return nil, invalid("invalid_metric_chart", "单个指标图表配置最多 1 MiB")
	}
	return definition, err
}

// The caller holds the owner write scope while checking and adding an active chart.
func checkMetricChartCapacity(ctx context.Context, tx *sql.Tx, tenantID string, owner MetricChartOwner) error {
	var count int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM metric_charts WHERE `+owner.where()+` AND deleted_at IS NULL`,
		owner.args(tenantID)...).Scan(&count); err != nil {
		return err
	}
	if count >= maxMetricChartsPerOwner {
		return conflict("metric_chart_limit", "每个视图或度量看板最多保存 50 张图表")
	}
	return nil
}

func persistMetricChart(ctx context.Context, tx *sql.Tx, tenantID string, chart *MetricChart, expectedRevision int64,
	validate func() error,
) (string, error) {
	definition, err := encodeMetricChartQuery(*chart.Query, chart.panoramaPublication)
	if err != nil {
		return "", err
	}
	display, err := json.Marshal(chart.Display)
	if err != nil {
		return "", err
	}
	boardSettings, err := encodeMetricBoardChartSettings(chart.board)
	if err != nil {
		return "", err
	}
	var before MetricChart
	if chart.ID != "" {
		before, err = findMetricChart(ctx, tx, tenantID, chart.Owner, chart.ID)
		if err != nil {
			return "", err
		}
		if before.Revision != expectedRevision {
			return "", staleMetricChartRevision()
		}
	}
	if err := validate(); err != nil {
		return "", err
	}
	if chart.ID == "" {
		return "created", insertMetricChart(ctx, tx, tenantID, chart, definition, display, boardSettings)
	}
	changed, err := updateMetricChart(ctx, tx, tenantID, before, chart, definition, display, boardSettings)
	if err != nil || !changed {
		return "", err
	}
	return "updated", nil
}

func insertMetricChart(ctx context.Context, tx *sql.Tx, tenantID string, chart *MetricChart, definition, display []byte, boardSettings *string) error {
	if err := checkMetricChartCapacity(ctx, tx, tenantID, chart.Owner); err != nil {
		return err
	}
	id, err := newSystemID()
	if err != nil {
		return err
	}
	chart.ID, chart.Revision = id, 1
	_, err = tx.ExecContext(ctx, `INSERT INTO metric_charts
		(tenant_id,owner_kind,panorama_view_id,project_view_id,project_id,id,name,revision,query_definition,display,metric_board_id,board_settings,update_mode)
		VALUES ($1,$2,CASE WHEN $2='panorama_view' THEN $3::text END,CASE WHEN $2='project_view' THEN $3::text END,
			NULLIF($4,''),$5,$6,$7,$8,$9,CASE WHEN $2='metric_board' THEN ($3::text)::uuid END,$10,$11)`,
		tenantID, chart.Owner.Kind, chart.Owner.ID, chart.Owner.ProjectID, chart.ID, chart.Name, chart.Revision,
		string(definition), string(display), boardSettings, chart.UpdateMode)
	if err != nil {
		return err
	}
	return writeCatalogSearchTitle(ctx, tx, tenantID, chart.Owner.ProjectID, "chart", chart.ID, chart.Name)
}

func updateMetricChart(ctx context.Context, tx *sql.Tx, tenantID string, before MetricChart,
	chart *MetricChart, definition, display []byte, boardSettings *string,
) (bool, error) {
	chart.Revision = before.Revision
	if before.Name == chart.Name && before.UpdateMode == chart.UpdateMode {
		if previous, err := normalizePanoramaMetricQuery(*before.Query); err == nil {
			encoded, err := encodeMetricChartQuery(previous, before.panoramaPublication)
			if err != nil {
				return false, err
			}
			previousDisplay, err := json.Marshal(before.Display)
			if err != nil {
				return false, err
			}
			if bytes.Equal(encoded, definition) && bytes.Equal(previousDisplay, display) {
				previousSettings, err := encodeMetricBoardChartSettings(before.board)
				if err != nil {
					return false, err
				}
				same, err := sameMetricBoardChartSettings(ctx, tx, previousSettings, boardSettings)
				if err != nil || same {
					return false, err
				}
			}
		}
	}
	err := tx.QueryRowContext(ctx, `UPDATE metric_charts SET name=$6,query_definition=$7,display=$8,board_settings=$9,update_mode=$10,revision=revision+1
		WHERE `+chart.Owner.where()+` AND (id,revision)=($4,$5) AND deleted_at IS NULL RETURNING revision`,
		chart.Owner.args(tenantID, chart.ID, before.Revision, chart.Name, string(definition), string(display), boardSettings, chart.UpdateMode)...).Scan(&chart.Revision)
	if errors.Is(err, sql.ErrNoRows) {
		return false, staleMetricChartRevision()
	}
	if err != nil {
		return false, err
	}
	if before.Name != chart.Name {
		if err := writeCatalogSearchTitle(ctx, tx, tenantID, chart.Owner.ProjectID, "chart", chart.ID, chart.Name); err != nil {
			return false, err
		}
	}
	return true, nil
}

func deleteMetricChart(ctx context.Context, tx *sql.Tx, actor Principal, owner MetricChartOwner, chartID string, revision int64) (MetricChart, error) {
	chart, err := findMetricChart(ctx, tx, actor.TenantID, owner, chartID)
	if err != nil {
		return MetricChart{}, err
	}
	if chart.Revision != revision {
		return MetricChart{}, staleMetricChartRevision()
	}
	err = tx.QueryRowContext(ctx, `UPDATE metric_charts SET deleted_at=clock_timestamp(),deleted_by_member_id=$6,revision=revision+1
		WHERE `+owner.where()+` AND (id,revision)=($4,$5) AND deleted_at IS NULL RETURNING revision`,
		owner.args(actor.TenantID, chartID, revision, actor.MemberID)...).Scan(&chart.Revision)
	if errors.Is(err, sql.ErrNoRows) {
		return MetricChart{}, staleMetricChartRevision()
	}
	if err != nil {
		return MetricChart{}, err
	}
	return chart, writeCatalogSearchTitle(ctx, tx, actor.TenantID, chart.Owner.ProjectID, "chart", chart.ID, "")
}

func metricChartEventDetails(chart MetricChart) map[string]any {
	return map[string]any{"chartId": chart.ID, "ownerKind": chart.Owner.Kind, "ownerId": chart.Owner.ID, "revision": chart.Revision}
}
