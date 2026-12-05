package store

import (
	"context"
	"database/sql"
	"errors"
)

func (s *Store) ProjectViewMetricCharts(ctx context.Context, actor Principal, projectID, viewID string) ([]MetricChart, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	view, err := findProjectViewMetricOwner(ctx, tx, actor, projectID, viewID, false)
	if err != nil {
		return nil, err
	}
	charts, err := listMetricCharts(ctx, tx, actor.TenantID, projectViewMetricChartOwner(projectID, view.ID))
	if err != nil {
		return nil, err
	}
	for i := range charts {
		if err := projectViewMetricChartMetadata(ctx, tx, actor, projectID, view, &charts[i]); err != nil {
			return nil, err
		}
	}
	return charts, tx.Commit()
}

func (s *Store) ProjectViewMetricChart(ctx context.Context, actor Principal, projectID, viewID, chartID string) (MetricChart, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return MetricChart{}, err
	}
	defer tx.Rollback()
	view, chart, err := findProjectViewMetricChart(ctx, tx, actor, projectID, viewID, chartID)
	if err != nil {
		return MetricChart{}, err
	}
	if err := projectViewMetricChartMetadata(ctx, tx, actor, projectID, view, &chart); err != nil {
		return MetricChart{}, err
	}
	return chart, tx.Commit()
}

func (s *Store) QueryProjectViewMetricChart(ctx context.Context, actor Principal, projectID, viewID, chartID string) (ProjectViewMetricResult, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return ProjectViewMetricResult{}, err
	}
	defer tx.Rollback()
	view, chart, err := findProjectViewMetricChart(ctx, tx, actor, projectID, viewID, chartID)
	if err != nil {
		return ProjectViewMetricResult{}, err
	}
	result, err := evaluateProjectViewMetricChart(ctx, tx, s.regionalHolidays, actor, projectID, view, chart)
	if err != nil {
		return ProjectViewMetricResult{}, err
	}
	return result, tx.Commit()
}

func (s *Store) DrilldownProjectViewMetricChart(ctx context.Context, actor Principal, projectID, viewID, chartID string,
	input ProjectViewMetricDrilldownInput,
) (ProjectViewMetricDrilldownPage, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return ProjectViewMetricDrilldownPage{}, err
	}
	defer tx.Rollback()
	view, chart, err := findProjectViewMetricChart(ctx, tx, actor, projectID, viewID, chartID)
	if err != nil {
		return ProjectViewMetricDrilldownPage{}, err
	}
	page, err := drilldownProjectViewMetricChart(ctx, tx, s.regionalHolidays, actor, projectID, view, chart, input)
	if err != nil {
		return ProjectViewMetricDrilldownPage{}, err
	}
	return page, tx.Commit()
}

func findProjectViewMetricChart(ctx context.Context, tx *sql.Tx, actor Principal, projectID, viewID, chartID string) (SavedView, MetricChart, error) {
	view, err := findProjectViewMetricOwner(ctx, tx, actor, projectID, viewID, false)
	if err != nil {
		return SavedView{}, MetricChart{}, err
	}
	chart, err := findMetricChart(ctx, tx, actor.TenantID, projectViewMetricChartOwner(projectID, view.ID), chartID)
	return view, chart, err
}

const applicationProjectViewVisibilitySQL = `project_views.deleted_at IS NULL
	AND project_views.visibility='shared' AND project_views.access_mode='project'
	AND (NULLIF(project_views.settings->>'typeId','') IS NULL OR EXISTS (
		SELECT 1 FROM entity_types kind WHERE (kind.tenant_id,kind.project_id,kind.id)=
		(project_views.tenant_id,project_views.project_id,project_views.settings->>'typeId') AND cardinality(kind.read_group_ids)=0))`

func findProjectViewMetricOwner(ctx context.Context, tx *sql.Tx, actor Principal, projectID, viewID string, write bool) (SavedView, error) {
	if actor.IsApplication() {
		if write {
			return SavedView{}, applicationOperationForbidden()
		}
		if _, err := applicationProjectRevision(ctx, tx, actor, projectID, ApplicationScopeWorkItemsRead, false); err != nil {
			return SavedView{}, err
		}
		view, err := scanAccessibleView(tx.QueryRowContext(ctx, `SELECT id,revision,settings,access_mode,''::text,false,active_generation FROM project_views
			WHERE (project_views.tenant_id,project_views.project_id,project_views.id)=($1,$2,$3) AND `+applicationProjectViewVisibilitySQL,
			actor.TenantID, projectID, viewID))
		if errors.Is(err, sql.ErrNoRows) {
			return SavedView{}, missing("view_not_found", "视图不存在或无法访问")
		}
		if err != nil {
			return SavedView{}, err
		}
		return view, requireProjectViewQueryAudience(view, false)
	}
	permissionID := "project_view.read"
	if write {
		permissionID = "project_view.edit"
	}
	role, err := projectViewRole(ctx, tx, actor, projectID, permissionID, write)
	if err != nil {
		return SavedView{}, err
	}
	view, err := findView(ctx, tx, actor, projectID, viewID, role == "admin")
	if errors.Is(err, sql.ErrNoRows) {
		return SavedView{}, missing("view_not_found", "视图不存在或无法访问")
	}
	if err != nil {
		return SavedView{}, err
	}
	if err := requireProjectViewQueryAudience(view, role == "admin"); err != nil {
		return SavedView{}, err
	}
	applyProjectViewCapabilities(&view, role)
	if write {
		if err := allowViewEdit(ctx, tx, actor, projectID, view, role); err != nil {
			return SavedView{}, err
		}
		if err := requireViewTypeWriteAccess(ctx, tx, actor, projectID, view.TypeID, role); err != nil {
			return SavedView{}, err
		}
	}
	return view, nil
}

func projectViewMetricChartMetadata(ctx context.Context, tx *sql.Tx, actor Principal, projectID string, view SavedView, chart *MetricChart) error {
	display, err := normalizeMetricChartDisplay(*chart.Display, *chart.Query)
	if err == nil {
		err = validateProjectViewMetricQuery(ctx, tx, actor, projectID, view, *chart.Query)
	}
	if err != nil {
		var problem *Error
		if !errors.As(projectViewMetricChartQueryError(err), &problem) ||
			(problem.Code != "metric_chart_unavailable" && !(actor.IsApplication() && problem.Code == "application_operation_forbidden")) {
			return err
		}
		chart.Available, chart.Query, chart.Display = false, nil, nil
		return nil
	}
	chart.Available, chart.Display = true, &display
	if !view.CanEdit {
		chart.Query = nil
	}
	return nil
}

func (s *Store) CreateProjectViewMetricChart(ctx context.Context, actor Principal, projectID, viewID string, input MetricChartInput) (MetricChart, error) {
	if input.Revision != 0 {
		return MetricChart{}, invalid("invalid_metric_chart", "新建图表时请省略修订号")
	}
	return s.saveProjectViewMetricChart(ctx, actor, projectID, viewID, "", input)
}

func (s *Store) UpdateProjectViewMetricChart(ctx context.Context, actor Principal, projectID, viewID, chartID string,
	input MetricChartInput,
) (MetricChart, error) {
	if !ValidMetricChartID(chartID) || input.Revision < 1 {
		return MetricChart{}, invalid("invalid_metric_chart", "请选择有效的指标图表和当前修订号")
	}
	return s.saveProjectViewMetricChart(ctx, actor, projectID, viewID, chartID, input)
}

func (s *Store) saveProjectViewMetricChart(ctx context.Context, actor Principal, projectID, viewID, chartID string,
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
	view, err := findProjectViewMetricOwner(ctx, tx, actor, projectID, viewID, true)
	if err != nil {
		return MetricChart{}, err
	}
	chart.ID, chart.Owner = chartID, projectViewMetricChartOwner(projectID, view.ID)
	action, err := persistMetricChart(ctx, tx, actor.TenantID, &chart, input.Revision, func() error {
		return validateProjectViewMetricQuery(ctx, tx, actor, projectID, view, *chart.Query)
	})
	if err != nil {
		return MetricChart{}, err
	}
	if action != "" {
		if err := appendProjectViewMetricChartEvent(ctx, tx, actor, view, chart, action); err != nil {
			return MetricChart{}, err
		}
	}
	return chart, tx.Commit()
}

func (s *Store) DeleteProjectViewMetricChart(ctx context.Context, actor Principal, projectID, viewID, chartID string, revision int64) error {
	if actor.IsApplication() {
		return applicationOperationForbidden()
	}
	if !ValidMetricChartID(chartID) || revision < 1 {
		return invalid("invalid_metric_chart", "请选择有效的指标图表和当前修订号")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	view, err := findProjectViewMetricOwner(ctx, tx, actor, projectID, viewID, true)
	if err != nil {
		return err
	}
	chart, err := deleteMetricChart(ctx, tx, actor, projectViewMetricChartOwner(projectID, view.ID), chartID, revision)
	if err != nil {
		return err
	}
	if err := appendProjectViewMetricChartEvent(ctx, tx, actor, view, chart, "deleted"); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) ProjectViewMetricChartRecycleBin(ctx context.Context, actor Principal, projectID, viewID string,
	input RecordPageQuery,
) (MetricChartRecycleBinPage, error) {
	if actor.IsApplication() {
		return MetricChartRecycleBinPage{}, applicationOperationForbidden()
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return MetricChartRecycleBinPage{}, err
	}
	defer tx.Rollback()
	view, err := findProjectViewMetricOwner(ctx, tx, actor, projectID, viewID, false)
	if err != nil {
		return MetricChartRecycleBinPage{}, err
	}
	if !view.CanEdit {
		return MetricChartRecycleBinPage{}, &Error{Code: "project_admin_required", Message: "需要项目管理员或视图协作者权限", Status: 403}
	}
	page, err := listDeletedMetricCharts(ctx, tx, actor, projectViewMetricChartOwner(projectID, view.ID), input)
	if err != nil {
		return MetricChartRecycleBinPage{}, err
	}
	return page, tx.Commit()
}

func (s *Store) RestoreProjectViewMetricChartFromRecycleBin(ctx context.Context, actor Principal, projectID, viewID, chartID string,
	revision int64,
) (MetricChartRecycleBinEntry, error) {
	if actor.IsApplication() {
		return MetricChartRecycleBinEntry{}, applicationOperationForbidden()
	}
	if !ValidMetricChartID(chartID) || revision < 1 {
		return MetricChartRecycleBinEntry{}, invalid("invalid_metric_chart", "请选择有效的指标图表和当前修订号")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return MetricChartRecycleBinEntry{}, err
	}
	defer tx.Rollback()
	view, err := findProjectViewMetricOwner(ctx, tx, actor, projectID, viewID, true)
	if err != nil {
		return MetricChartRecycleBinEntry{}, err
	}
	entry, err := restoreMetricChart(ctx, tx, actor.TenantID, projectViewMetricChartOwner(projectID, view.ID), chartID, revision)
	if err != nil {
		return MetricChartRecycleBinEntry{}, err
	}
	chart := MetricChart{ID: entry.ID, Owner: entry.Owner, Revision: entry.Revision}
	if err := appendProjectViewMetricChartEvent(ctx, tx, actor, view, chart, "restored"); err != nil {
		return MetricChartRecycleBinEntry{}, err
	}
	return entry, tx.Commit()
}

func appendProjectViewMetricChartEvent(ctx context.Context, tx *sql.Tx, actor Principal, view SavedView, chart MetricChart, action string) error {
	if view.Visibility != "shared" {
		return nil
	}
	return appendEvent(ctx, tx, actor, chart.Owner.ProjectID, "project.metric_chart_"+action,
		eventResource{Type: "metric_chart", ID: chart.ID, Revision: chart.Revision}, metricChartEventDetails(chart))
}
