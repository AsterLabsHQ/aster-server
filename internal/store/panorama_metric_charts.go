package store

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"
)

const maxPanoramaMetricCharts = 50

const metricChartPanoramaViewOwner = "panorama_view"

type MetricChartOwner struct {
	Kind string `json:"kind"`
	ID   string `json:"id"`
}

type MetricChartInput struct {
	Name     string                   `json:"name"`
	Query    PanoramaMetricQueryInput `json:"query"`
	Display  MetricChartDisplay       `json:"display"`
	Revision int64                    `json:"revision,omitempty"`
}

type MetricChart struct {
	ID        string                    `json:"id"`
	Name      string                    `json:"name"`
	Owner     MetricChartOwner          `json:"owner"`
	Revision  int64                     `json:"revision"`
	Query     *PanoramaMetricQueryInput `json:"query,omitempty"`
	Display   *MetricChartDisplay       `json:"display,omitempty"`
	Available bool                      `json:"available"`
}

// ValidMetricChartID reports whether id is a canonical UUIDv7 chart identifier.
func ValidMetricChartID(id string) bool {
	return validSystemID(id)
}

func (s *Store) PanoramaMetricCharts(ctx context.Context, actor Principal, viewID string) ([]MetricChart, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	view, err := findPanoramaView(ctx, tx, actor, viewID)
	if err != nil {
		return nil, err
	}
	charts, err := queryRows(ctx, tx, scanPanoramaMetricChart, panoramaMetricChartSelect+` ORDER BY name COLLATE "C",id`, actor.TenantID, view.ID)
	if err != nil {
		return nil, err
	}
	if len(charts) > 0 {
		sources, err := loadPanoramaQuerySources(ctx, tx, actor, view, false)
		if err != nil {
			return nil, err
		}
		for i := range charts {
			if err := projectPanoramaMetricChart(ctx, tx, actor, view, sources, &charts[i]); err != nil {
				return nil, err
			}
		}
	}
	return charts, tx.Commit()
}

func (s *Store) PanoramaMetricChart(ctx context.Context, actor Principal, viewID, chartID string) (MetricChart, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return MetricChart{}, err
	}
	defer tx.Rollback()
	view, err := findPanoramaView(ctx, tx, actor, viewID)
	if err != nil {
		return MetricChart{}, err
	}
	chart, err := findPanoramaMetricChart(ctx, tx, actor.TenantID, view.ID, chartID)
	if err != nil {
		return MetricChart{}, err
	}
	sources, err := loadPanoramaQuerySources(ctx, tx, actor, view, false)
	if err != nil {
		return MetricChart{}, err
	}
	if err := projectPanoramaMetricChart(ctx, tx, actor, view, sources, &chart); err != nil {
		return MetricChart{}, err
	}
	return chart, tx.Commit()
}

func (s *Store) QueryPanoramaMetricChart(ctx context.Context, actor Principal, viewID, chartID string) (PanoramaMetricResult, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return PanoramaMetricResult{}, err
	}
	defer tx.Rollback()
	view, err := findPanoramaView(ctx, tx, actor, viewID)
	if err != nil {
		return PanoramaMetricResult{}, err
	}
	chart, err := findPanoramaMetricChart(ctx, tx, actor.TenantID, view.ID, chartID)
	if err != nil {
		return PanoramaMetricResult{}, err
	}
	display, err := normalizeMetricChartDisplay(*chart.Display, *chart.Query)
	if err != nil {
		return PanoramaMetricResult{}, panoramaMetricChartQueryError(err)
	}
	result, err := queryPanoramaMetrics(ctx, tx, actor, view, *chart.Query)
	if err != nil {
		return PanoramaMetricResult{}, panoramaMetricChartQueryError(err)
	}
	if err := applyMetricChartDisplay(display, &result); err != nil {
		return PanoramaMetricResult{}, panoramaMetricChartQueryError(err)
	}
	result.ChartRevision = chart.Revision
	return result, tx.Commit()
}

func panoramaMetricChartQueryError(err error) error {
	var problem *Error
	if errors.As(err, &problem) {
		switch problem.Code {
		case "invalid_panorama_metric_query", "invalid_panorama_metric_formula", "invalid_panorama_metric_date_range",
			"invalid_panorama_metric_actual_date_range", "invalid_panorama_view_column", "invalid_record_filter", "invalid_metric_chart_display":
			return conflict("metric_chart_unavailable", "全景图表的部分查询配置已不可用")
		}
	}
	return err
}

func (s *Store) CreatePanoramaMetricChart(ctx context.Context, actor Principal, viewID string, input MetricChartInput) (MetricChart, error) {
	if input.Revision != 0 {
		return MetricChart{}, invalid("invalid_metric_chart", "新建图表时请省略修订号")
	}
	return s.savePanoramaMetricChart(ctx, actor, viewID, "", input)
}

func (s *Store) UpdatePanoramaMetricChart(ctx context.Context, actor Principal, viewID, chartID string,
	input MetricChartInput,
) (MetricChart, error) {
	if !ValidMetricChartID(chartID) || input.Revision < 1 {
		return MetricChart{}, invalid("invalid_metric_chart", "请选择有效的全景图表和当前修订号")
	}
	return s.savePanoramaMetricChart(ctx, actor, viewID, chartID, input)
}

func (s *Store) savePanoramaMetricChart(ctx context.Context, actor Principal, viewID, chartID string,
	input MetricChartInput,
) (MetricChart, error) {
	if actor.IsApplication() {
		return MetricChart{}, applicationOperationForbidden()
	}
	input.Name = strings.TrimSpace(input.Name)
	if !configText(input.Name, 120) {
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
	definition, err := encodePanoramaMetricChartQuery(query)
	if err != nil {
		return MetricChart{}, err
	}
	presentation, err := json.Marshal(display)
	if err != nil {
		return MetricChart{}, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return MetricChart{}, err
	}
	defer tx.Rollback()
	view, err := lockPanoramaMetricChartView(ctx, tx, actor, viewID, true)
	if err != nil {
		return MetricChart{}, err
	}
	chart := MetricChart{ID: chartID, Name: input.Name, Query: &query, Display: &display, Available: true,
		Owner: MetricChartOwner{Kind: metricChartPanoramaViewOwner, ID: view.ID}}
	var before MetricChart
	if chartID != "" {
		before, err = findPanoramaMetricChart(ctx, tx, actor.TenantID, view.ID, chartID)
		if err != nil {
			return MetricChart{}, err
		}
		if before.Revision != input.Revision {
			return MetricChart{}, stalePanoramaMetricChartRevision()
		}
	}
	if err := validatePanoramaMetricQuery(ctx, tx, actor, view, query); err != nil {
		return MetricChart{}, err
	}
	if chartID == "" {
		if err := insertPanoramaMetricChart(ctx, tx, actor, view, &chart, definition, presentation); err != nil {
			return MetricChart{}, err
		}
	} else if err := updatePanoramaMetricChart(ctx, tx, actor, view, before, &chart, definition, presentation); err != nil {
		return MetricChart{}, err
	}
	return chart, tx.Commit()
}

// The caller holds the view write scope while checking and adding an active chart.
func checkPanoramaMetricChartCapacity(ctx context.Context, tx *sql.Tx, tenantID, viewID string) error {
	var count int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM metric_charts WHERE `+panoramaMetricChartScope+`
		AND deleted_at IS NULL`, tenantID, viewID).Scan(&count); err != nil {
		return err
	}
	if count >= maxPanoramaMetricCharts {
		return conflict("metric_chart_limit", "每个全景视图最多保存 50 张指标图表")
	}
	return nil
}

func insertPanoramaMetricChart(ctx context.Context, tx *sql.Tx, actor Principal, view PanoramaView, chart *MetricChart,
	definition, presentation []byte,
) error {
	if err := checkPanoramaMetricChartCapacity(ctx, tx, actor.TenantID, view.ID); err != nil {
		return err
	}
	id, err := newSystemID()
	if err != nil {
		return err
	}
	chart.ID, chart.Revision = id, 1
	if _, err := tx.ExecContext(ctx, `INSERT INTO metric_charts (tenant_id,panorama_view_id,id,owner_kind,name,revision,query_definition,display)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8)`, actor.TenantID, view.ID, chart.ID, chart.Owner.Kind, chart.Name, chart.Revision,
		string(definition), string(presentation)); err != nil {
		return err
	}
	return appendPanoramaMetricChartEvent(ctx, tx, actor, view, *chart, "space.metric_chart_created")
}

func updatePanoramaMetricChart(ctx context.Context, tx *sql.Tx, actor Principal, view PanoramaView, before MetricChart,
	chart *MetricChart, definition, presentation []byte,
) error {
	chart.Revision = before.Revision
	previous, err := normalizePanoramaMetricQuery(*before.Query)
	if err == nil {
		encoded, err := encodePanoramaMetricChartQuery(previous)
		if err != nil {
			return err
		}
		previousDisplay, err := json.Marshal(before.Display)
		if err != nil {
			return err
		}
		if before.Name == chart.Name && bytes.Equal(encoded, definition) && bytes.Equal(previousDisplay, presentation) {
			return nil
		}
	}
	err = tx.QueryRowContext(ctx, `UPDATE metric_charts SET name=$5,query_definition=$6,display=$7,revision=revision+1
		WHERE `+panoramaMetricChartScope+` AND (id,revision)=($3,$4) AND deleted_at IS NULL RETURNING revision`,
		actor.TenantID, view.ID, chart.ID, before.Revision, chart.Name, string(definition), string(presentation)).Scan(&chart.Revision)
	if errors.Is(err, sql.ErrNoRows) {
		return stalePanoramaMetricChartRevision()
	}
	if err != nil {
		return err
	}
	return appendPanoramaMetricChartEvent(ctx, tx, actor, view, *chart, "space.metric_chart_updated")
}

func (s *Store) DeletePanoramaMetricChart(ctx context.Context, actor Principal, viewID, chartID string, revision int64) error {
	if actor.IsApplication() {
		return applicationOperationForbidden()
	}
	if !ValidMetricChartID(chartID) || revision < 1 {
		return invalid("invalid_metric_chart", "请选择有效的全景图表和当前修订号")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	view, err := lockPanoramaMetricChartView(ctx, tx, actor, viewID, false)
	if err != nil {
		return err
	}
	chart, err := findPanoramaMetricChart(ctx, tx, actor.TenantID, view.ID, chartID)
	if err != nil {
		return err
	}
	if chart.Revision != revision {
		return stalePanoramaMetricChartRevision()
	}
	err = tx.QueryRowContext(ctx, `UPDATE metric_charts SET deleted_at=clock_timestamp(),deleted_by_member_id=$5,revision=revision+1
		WHERE `+panoramaMetricChartScope+` AND (id,revision)=($3,$4) AND deleted_at IS NULL RETURNING revision`,
		actor.TenantID, view.ID, chart.ID, revision, actor.MemberID).Scan(&chart.Revision)
	if errors.Is(err, sql.ErrNoRows) {
		return stalePanoramaMetricChartRevision()
	}
	if err != nil {
		return err
	}
	if err := appendPanoramaMetricChartEvent(ctx, tx, actor, view, chart, "space.metric_chart_deleted"); err != nil {
		return err
	}
	return tx.Commit()
}

func lockPanoramaMetricChartView(ctx context.Context, tx *sql.Tx, actor Principal, viewID string, lockSources bool) (PanoramaView, error) {
	if err := lockPanoramaTenant(ctx, tx, actor); err != nil {
		return PanoramaView{}, err
	}
	before, err := findPanoramaView(ctx, tx, actor, viewID)
	if err != nil {
		return PanoramaView{}, err
	}
	if !before.CanEdit {
		return PanoramaView{}, panoramaViewEditForbidden()
	}
	if lockSources {
		// These source IDs come from the authorized definition. Project access
		// and field grants will still be resolved for the current chart editor.
		if err := lockPanoramaProjectsForWrite(ctx, tx, actor, before.Sources, nil); err != nil {
			return PanoramaView{}, err
		}
	}
	if _, err := spaceAccess(ctx, tx, actor, before.SpaceID, true); err != nil {
		return PanoramaView{}, err
	}
	view, err := findPanoramaView(ctx, tx, actor, viewID)
	if err != nil {
		return PanoramaView{}, err
	}
	if !view.CanEdit {
		return PanoramaView{}, panoramaViewEditForbidden()
	}
	if lockSources && view.Revision != before.Revision {
		return PanoramaView{}, stalePanoramaViewRevision()
	}
	if err := lockPanoramaGroupCollaborator(ctx, tx, actor, view); err != nil {
		return PanoramaView{}, err
	}
	if lockSources {
		if err := lockPanoramaSourceGroupsForWrite(ctx, tx, actor, view.Sources, nil); err != nil {
			return PanoramaView{}, err
		}
	}
	return view, nil
}

const panoramaMetricChartScope = `(tenant_id,panorama_view_id)=($1,$2) AND owner_kind='` + metricChartPanoramaViewOwner + `'`

const panoramaMetricChartSelect = `SELECT id,name,owner_kind,panorama_view_id,revision,query_definition,display FROM metric_charts
	WHERE ` + panoramaMetricChartScope + ` AND deleted_at IS NULL`

func findPanoramaMetricChart(ctx context.Context, tx *sql.Tx, tenantID, viewID, chartID string) (MetricChart, error) {
	if !ValidMetricChartID(chartID) {
		return MetricChart{}, invalid("invalid_metric_chart", "请选择有效的全景图表")
	}
	chart, err := scanPanoramaMetricChart(tx.QueryRowContext(ctx, panoramaMetricChartSelect+` AND id=$3`, tenantID, viewID, chartID))
	if errors.Is(err, sql.ErrNoRows) {
		return MetricChart{}, missing("metric_chart_not_found", "全景图表不存在或无法访问")
	}
	return chart, err
}

func scanPanoramaMetricChart(row scanner) (MetricChart, error) {
	var chart MetricChart
	var definition, presentation []byte
	if err := row.Scan(&chart.ID, &chart.Name, &chart.Owner.Kind, &chart.Owner.ID, &chart.Revision, &definition, &presentation); err != nil {
		return MetricChart{}, err
	}
	var query PanoramaMetricQueryInput
	if err := json.Unmarshal(definition, &query); err != nil {
		return MetricChart{}, err
	}
	var display MetricChartDisplay
	if err := json.Unmarshal(presentation, &display); err != nil {
		return MetricChart{}, err
	}
	chart.Query = &query
	chart.Display = &display
	return chart, nil
}

func projectPanoramaMetricChart(ctx context.Context, tx *sql.Tx, actor Principal, view PanoramaView,
	sources []panoramaQuerySource, chart *MetricChart,
) error {
	query, err := normalizePanoramaMetricQuery(*chart.Query)
	var display MetricChartDisplay
	if err == nil {
		display, err = normalizeMetricChartDisplay(*chart.Display, query)
	}
	if err == nil {
		_, _, err = resolvePanoramaMetricColumns(query, panoramaMetricKinds(view, sources, query))
	}
	if err == nil && len(query.TeamIDs) != 0 {
		// Chart metadata needs current discoverability but never the roster.
		_, _, err = resolvePanoramaPlanningTeamMembers(ctx, tx, actor, view.SpaceID, nil, query.TeamIDs)
		var problem *Error
		if err != nil && (!errors.As(err, &problem) || problem.Code != "planning_team_unavailable") {
			return err
		}
	}
	chart.Available = err == nil
	chart.Display, chart.Query = nil, nil
	if chart.Available {
		chart.Display = &display
		if view.CanEdit {
			chart.Query = &query
		}
	}
	return nil
}

func encodePanoramaMetricChartQuery(query PanoramaMetricQueryInput) ([]byte, error) {
	definition, err := json.Marshal(query)
	if err != nil {
		return nil, err
	}
	if len(definition) > maxProjectDefinitionBytes {
		return nil, invalid("invalid_metric_chart", "单个全景图表配置最多 1 MiB")
	}
	return definition, nil
}

func stalePanoramaMetricChartRevision() error {
	return conflict("stale_metric_chart_revision", "全景图表已变更，请刷新后再编辑")
}

func appendPanoramaMetricChartEvent(ctx context.Context, tx *sql.Tx, actor Principal, view PanoramaView, chart MetricChart, eventType string) error {
	if view.Visibility != "shared" {
		return nil
	}
	resource := eventResource{Type: "metric_chart", ID: chart.ID, Revision: chart.Revision}
	data := map[string]any{"chartId": chart.ID, "ownerKind": chart.Owner.Kind, "ownerId": chart.Owner.ID, "revision": chart.Revision}
	return appendSpaceEvent(ctx, tx, actor, view.SpaceID, eventType, resource, time.Now().UTC(), data, data)
}
