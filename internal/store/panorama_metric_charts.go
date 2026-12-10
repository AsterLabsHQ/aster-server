package store

import (
	"context"
	"database/sql"
	"errors"

	"ones.local/backend/internal/definitionkit/configengine"
)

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

func lockPanoramaMetricChartView(ctx context.Context, tx *sql.Tx, actor Principal, viewID string, lockSources bool) (PanoramaView, error) {
	if actor.IsApplication() {
		return PanoramaView{}, applicationOperationForbidden()
	}
	if err := lockTenantDirectory(ctx, tx, actor.TenantID, false); err != nil {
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
	if lockSources && view.RowRevision != before.RowRevision {
		return PanoramaView{}, conflict("stale_panorama_view_revision", "全景视图已变更，请刷新后再编辑")
	}
	if err := lockPanoramaMetricGroupCollaborator(ctx, tx, actor, view); err != nil {
		return PanoramaView{}, err
	}
	if lockSources {
		if err := lockPanoramaSourceGroupsForWrite(ctx, tx, actor, view.Sources, nil); err != nil {
			return PanoramaView{}, err
		}
	}
	return view, nil
}

func lockPanoramaMetricGroupCollaborator(ctx context.Context, tx *sql.Tx, actor Principal, view PanoramaView) error {
	if view.Visibility == "private" || view.CanManageAccess || view.MemberGrantDirect {
		return nil
	}
	groups, err := queryRows(ctx, tx, func(row scanner) (string, error) {
		var id string
		err := row.Scan(&id)
		return id, err
	}, `SELECT group_id FROM panorama_view_group_grants WHERE (tenant_id,view_id)=($1,$2) AND role='collaborator'`,
		actor.TenantID, view.ID)
	if err != nil {
		return err
	}
	allowed, err := matchesPermissionGroup(ctx, tx, actor, permissionGroupScope{spaceID: view.SpaceID}, groups, true)
	if err != nil {
		return err
	}
	if !allowed {
		return panoramaViewEditForbidden()
	}
	return nil
}

func panoramaViewEditForbidden() error {
	return &Error{Code: "space_admin_required", Message: "需要空间管理员或全景视图协作者权限", Status: 403}
}

func projectPanoramaMetricChart(ctx context.Context, tx *sql.Tx, actor Principal, view PanoramaView,
	sources []panoramaQuerySource, chart *MetricChart,
) error {
	query, err := normalizePanoramaMetricQuery(*chart.Query)
	var display MetricChartDisplay
	if err == nil {
		display, err = configengine.NormalizeMetricChartDisplay(*chart.Display, query)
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
