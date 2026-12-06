package store

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

func (s *Store) PanoramaMetricCharts(ctx context.Context, actor Principal, viewID string) ([]MetricChart, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	view, err := findPanoramaMetricReadView(ctx, tx, actor, viewID)
	if err != nil {
		return nil, err
	}
	charts, err := listMetricCharts(ctx, tx, actor.TenantID, panoramaMetricChartOwner(view.ID))
	if err != nil {
		return nil, err
	}
	visible := make([]MetricChart, 0, len(charts))
	for i := range charts {
		effective, err := panoramaSavedMetricReadScope(ctx, tx, actor, view, charts[i])
		if err != nil {
			if actor.IsApplication() && panoramaSourceUnavailable(err) {
				continue
			}
			return nil, err
		}
		sources, err := loadPanoramaMetricReadSources(ctx, tx, actor, effective, false)
		if err != nil {
			if actor.IsApplication() && panoramaSourceUnavailable(err) {
				continue
			}
			return nil, err
		}
		if err := projectPanoramaMetricChart(ctx, tx, actor, effective, sources, &charts[i]); err != nil {
			return nil, err
		}
		visible = append(visible, charts[i])
	}
	if actor.IsApplication() && len(visible) == 0 {
		return nil, missing("panorama_view_not_found", "全景视图不存在或无法访问")
	}
	return visible, tx.Commit()
}

func (s *Store) PanoramaMetricChart(ctx context.Context, actor Principal, viewID, chartID string) (MetricChart, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return MetricChart{}, err
	}
	defer tx.Rollback()
	view, err := findPanoramaMetricReadView(ctx, tx, actor, viewID)
	if err != nil {
		return MetricChart{}, err
	}
	chart, err := findMetricChart(ctx, tx, actor.TenantID, panoramaMetricChartOwner(view.ID), chartID)
	if err != nil {
		return MetricChart{}, err
	}
	view, err = panoramaSavedMetricReadScope(ctx, tx, actor, view, chart)
	if err != nil {
		return MetricChart{}, err
	}
	sources, err := loadPanoramaMetricReadSources(ctx, tx, actor, view, false)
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
	view, err := findPanoramaMetricReadView(ctx, tx, actor, viewID)
	if err != nil {
		return PanoramaMetricResult{}, err
	}
	chart, err := findMetricChart(ctx, tx, actor.TenantID, panoramaMetricChartOwner(view.ID), chartID)
	if err != nil {
		return PanoramaMetricResult{}, err
	}
	result, err := evaluatePanoramaMetricChart(ctx, tx, s.regionalHolidays, actor, view, chart)
	if err != nil {
		return PanoramaMetricResult{}, err
	}
	return result, tx.Commit()
}

func evaluatePanoramaMetricChart(ctx context.Context, tx *sql.Tx, holidays RegionalHolidayReader, actor Principal, view PanoramaView, chart MetricChart) (PanoramaMetricResult, error) {
	view, err := panoramaSavedMetricReadScope(ctx, tx, actor, view, chart)
	if err != nil {
		return PanoramaMetricResult{}, err
	}
	if chart.UpdateMode == metricChartSnapshotMode {
		snapshot, err := queryLatestMetricSnapshot(ctx, tx, actor, MetricChartRef{Kind: metricChartPanoramaViewOwner, ViewID: view.ID, ChartID: chart.ID})
		if err != nil {
			return PanoramaMetricResult{}, err
		}
		revision, err := panoramaSnapshotReadRevision(actor, view.ID, chart, snapshot)
		if err != nil {
			return PanoramaMetricResult{}, err
		}
		return snapshotMetricResult(snapshot, revision, chart.Revision), nil
	}
	display, err := normalizeMetricChartDisplay(*chart.Display, *chart.Query)
	if err != nil {
		return PanoramaMetricResult{}, panoramaMetricChartQueryError(err)
	}
	result, err := queryPanoramaMetrics(ctx, tx, holidays, actor, view, chart.ID, chart.Revision, *chart.Query)
	if err != nil {
		return PanoramaMetricResult{}, panoramaMetricChartQueryError(err)
	}
	if err := applyMetricChartDisplay(display, &result); err != nil {
		return PanoramaMetricResult{}, panoramaMetricChartQueryError(err)
	}
	result.ChartRevision = chart.Revision
	return result, nil
}

const applicationPanoramaMetricVisibilitySQL = `v.deleted_at IS NULL AND v.visibility='shared' AND v.access_mode='space'`

// The host gate is independent of any chart's published source configuration.
// Callers must also authorize the chart publication before reading chart data.
func findPanoramaMetricReadView(ctx context.Context, tx *sql.Tx, actor Principal, viewID string) (PanoramaView, error) {
	if !actor.IsApplication() {
		return findPanoramaView(ctx, tx, actor, viewID)
	}
	authorization, err := metricTenantLookup(tx, actor, "metric_chart.read_panorama_host")
	if err != nil {
		return PanoramaView{}, err
	}
	if err := appInstallationAccess(ctx, authorization.Transaction(), actor, authorization.Permission().InstallationScope, false); err != nil {
		return PanoramaView{}, err
	}
	view, err := scanPanoramaView(authorization.Transaction().QueryRowContext(ctx, `SELECT `+panoramaViewRowColumns+`,
		v.access_mode,false,false,false,false FROM panorama_views v
		JOIN active_spaces s ON (s.tenant_id,s.id)=(v.tenant_id,v.space_id)
		WHERE (v.tenant_id,v.id)=($1,$2) AND `+applicationPanoramaMetricVisibilitySQL,
		authorization.TenantID(), viewID))
	if errors.Is(err, sql.ErrNoRows) {
		return PanoramaView{}, panoramaViewMissing()
	}
	if err != nil {
		return PanoramaView{}, err
	}

	return view, nil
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
	chart, err := normalizeMetricChart(input)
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
	chart.ID, chart.Owner = chartID, panoramaMetricChartOwner(view.ID)
	chart.panoramaPublication, err = capturePanoramaMetricPublication(ctx, tx, actor, view)
	if err != nil {
		return MetricChart{}, panoramaMetricChartQueryError(err)
	}
	action, err := persistMetricChart(ctx, tx, actor.TenantID, &chart, input.Revision, func() error {
		return validatePanoramaMetricQuery(ctx, tx, actor, view, *chart.Query)
	})
	if err != nil {
		return MetricChart{}, err
	}
	if action != "" {
		if err := s.appendPanoramaMetricChartEvent(ctx, tx, actor, view, chart, action); err != nil {
			return MetricChart{}, err
		}
	}
	return chart, tx.Commit()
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
	chart, err := deleteMetricChart(ctx, tx, actor, panoramaMetricChartOwner(view.ID), chartID, revision)
	if err != nil {
		return err
	}
	if err := s.appendPanoramaMetricChartEvent(ctx, tx, actor, view, chart, "deleted"); err != nil {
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
	if _, err := panoramaSpaceAccess(ctx, tx, actor, before.SpaceID, "panorama_view.edit", true); err != nil {
		return PanoramaView{}, err
	}
	view, err := findPanoramaView(ctx, tx, actor, viewID)
	if err != nil {
		return PanoramaView{}, err
	}
	if !view.CanEdit {
		return PanoramaView{}, panoramaViewEditForbidden()
	}
	if lockSources && view.rowRevision != before.rowRevision {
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

func projectPanoramaMetricChart(ctx context.Context, tx *sql.Tx, actor Principal, view PanoramaView,
	sources []panoramaQuerySource, chart *MetricChart,
) error {
	query, err := normalizePanoramaMetricQuery(*chart.Query)
	var display MetricChartDisplay
	if err == nil {
		display, err = normalizeMetricChartDisplay(*chart.Display, query)
	}
	if err == nil {
		var kinds map[string]string
		if query.Object == "" {
			_, _, kinds, err = panoramaRecordReadProjection(ctx, tx, actor, view, sources)
			if err != nil {
				return err
			}
		} else {
			kinds = panoramaMetricKinds(view, sources, query)
		}
		var columns map[string]panoramaOperationColumn
		_, columns, err = resolvePanoramaMetricColumns(query, kinds)
		if err == nil {
			err = validateMetricPlanApplicationAccess(panoramaMetricPlan{input: query, columns: columns}, actor)
		}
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

func (s *Store) appendPanoramaMetricChartEvent(ctx context.Context, tx *sql.Tx, actor Principal, view PanoramaView, chart MetricChart, action string) error {
	if view.Visibility != "shared" {
		return nil
	}
	resource := eventResource{Type: "metric_chart", ID: chart.ID, Revision: chart.Revision}
	data := metricChartEventDetails(chart)
	return s.appendSpaceEvent(ctx, tx, actor, view.SpaceID, "space.metric_chart_"+action, resource, time.Now().UTC(), data, data)
}
