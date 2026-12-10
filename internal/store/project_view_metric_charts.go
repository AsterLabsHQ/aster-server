package store

import (
	"context"
	"database/sql"
	"errors"

	"ones.local/backend/internal/definitionkit/configengine"
)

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
	display, err := configengine.NormalizeMetricChartDisplay(*chart.Display, *chart.Query)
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
