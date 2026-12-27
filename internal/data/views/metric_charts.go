package views

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"unicode/utf8"

	metricsquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/metrics"
)

const (
	applicationScopeWorkItemsRead          = "work_items:read"
	maxMetricBoardChartLayoutBytes         = 8 * 1024
	applicationPanoramaMetricVisibilitySQL = `v.deleted_at IS NULL AND v.visibility='shared' AND v.access_mode='space'`
	applicationProjectViewVisibilitySQL    = `project_views.deleted_at IS NULL
	AND project_views.visibility='shared' AND project_views.access_mode='project'
	AND (NULLIF(project_views.settings->>'typeId','') IS NULL OR EXISTS (
		SELECT 1 FROM entity_types kind WHERE (kind.tenant_id,kind.project_id,kind.id)=
		(project_views.tenant_id,project_views.project_id,project_views.settings->>'typeId') AND cardinality(kind.read_group_ids)=0))`
	metricChartOwnerColumnsSQL  = `owner_kind,COALESCE(panorama_view_id,project_view_id,metric_board_id::text),COALESCE(project_id,'')`
	metricChartSelectPrefixSQL  = `SELECT id,name,` + metricChartOwnerColumnsSQL + `,revision,query_definition,display,board_settings,update_mode FROM metric_charts WHERE `
	metricChartRecyclePrefixSQL = `SELECT id,name,` + metricChartOwnerColumnsSQL + `,revision,deleted_at,COALESCE(deleted_by_member_id,'')
	FROM metric_charts WHERE `
	metricChartOwnerProjectViewWhereSQL = `(tenant_id,project_view_id,project_id)=($1,$2,$3) AND owner_kind='project_view'`
	metricChartOwnerBoardWhereSQL       = `(tenant_id,metric_board_id)=($1,$2) AND owner_kind='metric_board' AND NULLIF($3,'') IS NULL`
	metricChartOwnerPanoramaWhereSQL    = `(tenant_id,panorama_view_id)=($1,$2) AND owner_kind='panorama_view' AND project_id IS NOT DISTINCT FROM NULLIF($3,'')`
)

type metricChartQueryData struct {
	Bindings ColumnBindings `json:"columnBindings,omitempty"`
	PanoramaMetricQueryInput
	PanoramaPublication *PanoramaMetricSourcePublication `json:"panoramaPublication,omitempty"`
}

func panoramaMetricChartOwner(viewID string) MetricChartOwner {
	return MetricChartOwner{Kind: metricChartPanoramaOwner, ID: viewID}
}

func projectViewMetricChartOwner(projectID, viewID string) MetricChartOwner {
	return MetricChartOwner{Kind: metricChartProjectOwner, ID: viewID, ProjectID: projectID}
}

func metricBoardChartOwner(boardID string) MetricChartOwner {
	return MetricChartOwner{Kind: metricChartBoardOwner, ID: boardID}
}

func metricChartOwnerArgs(owner MetricChartOwner, tenantID string, extra ...any) []any {
	return append([]any{tenantID, owner.ID, owner.ProjectID}, extra...)
}

func metricChartNotFound() error {
	return missing("metric_chart_not_found", "指标图表不存在或无法访问")
}

func staleMetricChartRevision() error {
	return conflict("stale_metric_chart_revision", "指标图表已变更，请刷新后再编辑")
}

func metricBoardChartEditForbidden() error {
	return forbidden("metric_board_edit_forbidden", "需要度量看板协作者或管理员权限")
}

func validateMetricBoardChartVersion(chartID string, revision int64) error {
	if !ValidMetricChartID(chartID) || revision < 1 {
		return invalid("invalid_metric_chart", "请选择有效的指标图表和当前修订号")
	}
	return nil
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

func (s *Service) PanoramaMetricCharts(ctx context.Context, actor Actor, viewID string) ([]MetricChart, error) {
	return readValue(ctx, s, func(tx *sql.Tx) ([]MetricChart, error) {
		view, err := s.findPanoramaMetricReadView(ctx, tx, actor, viewID)
		if err != nil {
			return nil, err
		}
		charts, err := listMetricCharts(ctx, tx, actor.TenantID(), panoramaMetricChartOwner(view.ID))
		if err != nil {
			return nil, err
		}
		visible := make([]MetricChart, 0, len(charts))
		for i := range charts {
			skip, err := s.collaborators.Metrics.ProjectPanoramaChart(ctx, tx, actor, view, &charts[i], true)
			if err != nil {
				return nil, err
			}
			if skip {
				continue
			}
			visible = append(visible, charts[i])
		}
		if actor.IsApplication() && len(visible) == 0 {
			return nil, missing("panorama_view_not_found", "全景视图不存在或无法访问")
		}
		return visible, nil
	})
}

func (s *Service) PanoramaMetricChart(ctx context.Context, actor Actor, viewID, chartID string) (MetricChart, error) {
	return readValue(ctx, s, func(tx *sql.Tx) (MetricChart, error) {
		view, err := s.findPanoramaMetricReadView(ctx, tx, actor, viewID)
		if err != nil {
			return MetricChart{}, err
		}
		chart, err := findMetricChart(ctx, tx, actor.TenantID(), panoramaMetricChartOwner(view.ID), chartID)
		if err != nil {
			return MetricChart{}, err
		}
		if _, err := s.collaborators.Metrics.ProjectPanoramaChart(ctx, tx, actor, view, &chart, false); err != nil {
			return MetricChart{}, err
		}
		return chart, nil
	})
}

func (s *Service) CreatePanoramaMetricChart(ctx context.Context, actor Actor, viewID string, input MetricChartInput) (MetricChart, error) {
	if input.Revision != 0 {
		return MetricChart{}, invalid("invalid_metric_chart", "新建图表时请省略修订号")
	}
	return s.savePanoramaMetricChart(ctx, actor, viewID, "", input)
}

func (s *Service) UpdatePanoramaMetricChart(ctx context.Context, actor Actor, viewID, chartID string, input MetricChartInput) (MetricChart, error) {
	if !ValidMetricChartID(chartID) || input.Revision < 1 {
		return MetricChart{}, invalid("invalid_metric_chart", "请选择有效的全景图表和当前修订号")
	}
	return s.savePanoramaMetricChart(ctx, actor, viewID, chartID, input)
}

func (s *Service) savePanoramaMetricChart(ctx context.Context, actor Actor, viewID, chartID string, input MetricChartInput) (MetricChart, error) {
	if actor.IsApplication() {
		return MetricChart{}, applicationOperationForbidden()
	}
	chart, err := s.collaborators.Metrics.NormalizeMetricChart(input)
	if err != nil {
		return MetricChart{}, err
	}
	return writeValue(ctx, s, func(tx *sql.Tx) (MetricChart, error) {
		view, err := s.lockPanoramaMetricChartView(ctx, tx, actor, viewID, true)
		if err != nil {
			return MetricChart{}, err
		}
		chart.ID, chart.Owner = chartID, panoramaMetricChartOwner(view.ID)
		chart.PanoramaPublication, err = s.collaborators.Metrics.CapturePanoramaPublication(ctx, tx, actor, view)
		if err != nil {
			return MetricChart{}, panoramaMetricChartQueryError(err)
		}
		action, err := s.persistMetricChart(ctx, tx, actor.TenantID(), &chart, input.Revision, input.RebindFields, func() error {
			return s.collaborators.Metrics.ValidatePanoramaMetricQuery(ctx, tx, actor, view, chart.Query)
		})
		if err != nil {
			return MetricChart{}, err
		}
		if action != "" {
			if err := s.appendPanoramaMetricChartEvent(ctx, tx, actor, view, chart, action); err != nil {
				return MetricChart{}, err
			}
		}
		return chart, nil
	})
}

func (s *Service) DeletePanoramaMetricChart(ctx context.Context, actor Actor, viewID, chartID string, revision int64) error {
	if actor.IsApplication() {
		return applicationOperationForbidden()
	}
	if !ValidMetricChartID(chartID) || revision < 1 {
		return invalid("invalid_metric_chart", "请选择有效的全景图表和当前修订号")
	}
	return s.tx.ReadWrite(ctx, func(tx *sql.Tx) error {
		view, err := s.lockPanoramaMetricChartView(ctx, tx, actor, viewID, false)
		if err != nil {
			return err
		}
		chart, err := s.deleteMetricChart(ctx, tx, actor, panoramaMetricChartOwner(view.ID), chartID, revision)
		if err != nil {
			return err
		}
		return s.appendPanoramaMetricChartEvent(ctx, tx, actor, view, chart, "deleted")
	})
}

func (s *Service) PanoramaMetricChartRecycleBin(ctx context.Context, actor Actor, viewID string, input RecordPageQuery) (MetricChartRecycleBinPage, error) {
	if actor.IsApplication() {
		return MetricChartRecycleBinPage{}, applicationOperationForbidden()
	}
	if !configIdentifier.MatchString(viewID) {
		return MetricChartRecycleBinPage{}, invalid("invalid_metric_chart", "请选择有效的全景视图")
	}
	return readValue(ctx, s, func(tx *sql.Tx) (MetricChartRecycleBinPage, error) {
		view, err := findPanoramaView(ctx, tx, actor, viewID)
		if err != nil {
			return MetricChartRecycleBinPage{}, err
		}
		if !view.CanEdit {
			return MetricChartRecycleBinPage{}, panoramaViewEditForbidden()
		}
		return listDeletedMetricCharts(ctx, tx, actor, panoramaMetricChartOwner(view.ID), input)
	})
}

func (s *Service) RestorePanoramaMetricChartFromRecycleBin(ctx context.Context, actor Actor, viewID, chartID string, revision int64) (MetricChartRecycleBinEntry, error) {
	if actor.IsApplication() {
		return MetricChartRecycleBinEntry{}, applicationOperationForbidden()
	}
	if !configIdentifier.MatchString(viewID) || !ValidMetricChartID(chartID) || revision < 1 {
		return MetricChartRecycleBinEntry{}, invalid("invalid_metric_chart", "请选择有效的全景图表和当前修订号")
	}
	return writeValue(ctx, s, func(tx *sql.Tx) (MetricChartRecycleBinEntry, error) {
		view, err := s.lockPanoramaMetricChartView(ctx, tx, actor, viewID, false)
		if err != nil {
			return MetricChartRecycleBinEntry{}, err
		}
		entry, err := s.restoreMetricChart(ctx, tx, actor.TenantID(), panoramaMetricChartOwner(view.ID), chartID, revision)
		if err != nil {
			return MetricChartRecycleBinEntry{}, err
		}
		chart := MetricChart{ID: entry.ID, Name: entry.Name, Owner: entry.Owner, Revision: entry.Revision}
		if err := s.appendPanoramaMetricChartEvent(ctx, tx, actor, view, chart, "restored"); err != nil {
			return MetricChartRecycleBinEntry{}, err
		}
		return entry, nil
	})
}

func (s *Service) findPanoramaMetricReadView(ctx context.Context, tx *sql.Tx, actor Actor, viewID string) (PanoramaView, error) {
	if !actor.IsApplication() {
		return findPanoramaView(ctx, tx, actor, viewID)
	}
	authorization, err := tenantAuthContext(tx, actor, "metric_chart.read_panorama_host")
	if err != nil {
		return PanoramaView{}, err
	}
	if err := s.collaborators.Metrics.AuthorizeInstallation(ctx, authorization.Transaction(), actor, authorization.Permission().InstallationScope, false); err != nil {
		return PanoramaView{}, err
	}
	view, err := scanPanoramaView(authorization.Transaction().QueryRowContext(ctx, `SELECT `+panoramaViewRowColumnsSQL+`,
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

func (s *Service) lockPanoramaMetricChartView(ctx context.Context, tx *sql.Tx, actor Actor, viewID string, lockSources bool) (PanoramaView, error) {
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
		if err := s.collaborators.PanoramaViews.LockProjectsForWrite(ctx, tx, actor, before.Sources, nil); err != nil {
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
		return PanoramaView{}, stalePanoramaViewRevision()
	}
	if err := lockPanoramaGroupCollaborator(ctx, tx, actor, view); err != nil {
		return PanoramaView{}, err
	}
	if lockSources {
		if err := s.collaborators.PanoramaViews.LockSourceGroupsForWrite(ctx, tx, actor, view.Sources, nil); err != nil {
			return PanoramaView{}, err
		}
	}
	return view, nil
}

func (s *Service) appendPanoramaMetricChartEvent(ctx context.Context, tx *sql.Tx, actor Actor, view PanoramaView, chart MetricChart, action string) error {
	if view.Visibility != "shared" {
		return nil
	}
	data := metricChartEventDetails(chart)
	return s.appendSpaceEvent(ctx, tx, actor, view.SpaceID, "space.metric_chart_"+action, "metric_chart", chart.ID, chart.Name, chart.Revision, data, data)
}

func (s *Service) ProjectViewMetricCharts(ctx context.Context, actor Actor, projectID, viewID string) ([]MetricChart, error) {
	return readValue(ctx, s, func(tx *sql.Tx) ([]MetricChart, error) {
		view, err := s.findProjectViewMetricOwner(ctx, tx, actor, projectID, viewID, false)
		if err != nil {
			return nil, err
		}
		charts, err := listMetricCharts(ctx, tx, actor.TenantID(), projectViewMetricChartOwner(projectID, view.ID))
		if err != nil {
			return nil, err
		}
		for i := range charts {
			if err := s.collaborators.Metrics.ProjectProjectViewChart(ctx, tx, actor, projectID, view, &charts[i]); err != nil {
				return nil, err
			}
		}
		return charts, nil
	})
}

func (s *Service) ProjectViewMetricChart(ctx context.Context, actor Actor, projectID, viewID, chartID string) (MetricChart, error) {
	return readValue(ctx, s, func(tx *sql.Tx) (MetricChart, error) {
		view, err := s.findProjectViewMetricOwner(ctx, tx, actor, projectID, viewID, false)
		if err != nil {
			return MetricChart{}, err
		}
		chart, err := findMetricChart(ctx, tx, actor.TenantID(), projectViewMetricChartOwner(projectID, view.ID), chartID)
		if err != nil {
			return MetricChart{}, err
		}
		if err := s.collaborators.Metrics.ProjectProjectViewChart(ctx, tx, actor, projectID, view, &chart); err != nil {
			return MetricChart{}, err
		}
		return chart, nil
	})
}

func validateNewMetricChart(input MetricChartInput) error {
	if input.Revision != 0 || input.RebindFields {
		return invalid("invalid_metric_chart", "新建图表时请省略修订号和重新绑定选项")
	}
	return nil
}

func (s *Service) PreviewProjectViewMetricChart(ctx context.Context, actor Actor, projectID, viewID string, input MetricChartInput) (metricsquery.ProjectViewMetricResult, error) {
	if err := validateNewMetricChart(input); err != nil {
		return metricsquery.ProjectViewMetricResult{}, err
	}
	if actor.IsApplication() {
		return metricsquery.ProjectViewMetricResult{}, applicationOperationForbidden()
	}
	chart, err := s.collaborators.Metrics.NormalizeMetricChart(input)
	if err != nil {
		return metricsquery.ProjectViewMetricResult{}, err
	}
	return readValue(ctx, s, func(tx *sql.Tx) (metricsquery.ProjectViewMetricResult, error) {
		if _, err := tenantAuthContext(tx, actor, "metric_chart.preview"); err != nil {
			return metricsquery.ProjectViewMetricResult{}, err
		}
		chart.Owner = projectViewMetricChartOwner(projectID, viewID)
		result, err := s.collaborators.Metrics.PreviewProjectViewChart(ctx, tx, actor, projectID, viewID, chart)
		if err != nil {
			return metricsquery.ProjectViewMetricResult{}, err
		}
		if err := checkPreviewChart(ctx, tx, actor, chart); err != nil {
			return metricsquery.ProjectViewMetricResult{}, err
		}
		return result, nil
	})
}

func checkPreviewChart(ctx context.Context, tx *sql.Tx, actor Actor, chart MetricChart) error {
	if _, err := encodeMetricChartQuery(*chart.Query, chart.PanoramaPublication); err != nil {
		return err
	}
	return checkMetricChartCapacity(ctx, tx, actor.TenantID(), chart.Owner)
}

func (s *Service) CreateProjectViewMetricChart(ctx context.Context, actor Actor, projectID, viewID string, input MetricChartInput) (MetricChart, error) {
	if err := validateNewMetricChart(input); err != nil {
		return MetricChart{}, err
	}
	return s.saveProjectViewMetricChart(ctx, actor, projectID, viewID, "", input)
}

func (s *Service) UpdateProjectViewMetricChart(ctx context.Context, actor Actor, projectID, viewID, chartID string, input MetricChartInput) (MetricChart, error) {
	if !ValidMetricChartID(chartID) || input.Revision < 1 {
		return MetricChart{}, invalid("invalid_metric_chart", "请选择有效的指标图表和当前修订号")
	}
	return s.saveProjectViewMetricChart(ctx, actor, projectID, viewID, chartID, input)
}

func (s *Service) saveProjectViewMetricChart(ctx context.Context, actor Actor, projectID, viewID, chartID string, input MetricChartInput) (MetricChart, error) {
	if actor.IsApplication() {
		return MetricChart{}, applicationOperationForbidden()
	}
	chart, err := s.collaborators.Metrics.NormalizeMetricChart(input)
	if err != nil {
		return MetricChart{}, err
	}
	return writeValue(ctx, s, func(tx *sql.Tx) (MetricChart, error) {
		view, err := s.findProjectViewMetricOwner(ctx, tx, actor, projectID, viewID, true)
		if err != nil {
			return MetricChart{}, err
		}
		chart.ID, chart.Owner = chartID, projectViewMetricChartOwner(projectID, view.ID)
		action, err := s.persistMetricChart(ctx, tx, actor.TenantID(), &chart, input.Revision, input.RebindFields, func() error {
			return s.collaborators.Metrics.ValidateProjectViewMetricQuery(ctx, tx, actor, projectID, view, chart.Query)
		})
		if err != nil {
			return MetricChart{}, err
		}
		if action != "" {
			if err := s.appendProjectViewMetricChartEvent(ctx, tx, actor, view, chart, action); err != nil {
				return MetricChart{}, err
			}
		}
		return chart, nil
	})
}

func (s *Service) DeleteProjectViewMetricChart(ctx context.Context, actor Actor, projectID, viewID, chartID string, revision int64) error {
	if actor.IsApplication() {
		return applicationOperationForbidden()
	}
	if !ValidMetricChartID(chartID) || revision < 1 {
		return invalid("invalid_metric_chart", "请选择有效的指标图表和当前修订号")
	}
	return s.tx.ReadWrite(ctx, func(tx *sql.Tx) error {
		view, err := s.findProjectViewMetricOwner(ctx, tx, actor, projectID, viewID, true)
		if err != nil {
			return err
		}
		chart, err := s.deleteMetricChart(ctx, tx, actor, projectViewMetricChartOwner(projectID, view.ID), chartID, revision)
		if err != nil {
			return err
		}
		return s.appendProjectViewMetricChartEvent(ctx, tx, actor, view, chart, "deleted")
	})
}

func (s *Service) ProjectViewMetricChartRecycleBin(ctx context.Context, actor Actor, projectID, viewID string, input RecordPageQuery) (MetricChartRecycleBinPage, error) {
	if actor.IsApplication() {
		return MetricChartRecycleBinPage{}, applicationOperationForbidden()
	}
	return readValue(ctx, s, func(tx *sql.Tx) (MetricChartRecycleBinPage, error) {
		view, err := s.findProjectViewMetricOwner(ctx, tx, actor, projectID, viewID, false)
		if err != nil {
			return MetricChartRecycleBinPage{}, err
		}
		if !view.CanEdit {
			return MetricChartRecycleBinPage{}, forbidden("project_admin_required", "需要项目管理员或视图协作者权限")
		}
		return listDeletedMetricCharts(ctx, tx, actor, projectViewMetricChartOwner(projectID, view.ID), input)
	})
}

func (s *Service) RestoreProjectViewMetricChartFromRecycleBin(ctx context.Context, actor Actor, projectID, viewID, chartID string, revision int64) (MetricChartRecycleBinEntry, error) {
	if actor.IsApplication() {
		return MetricChartRecycleBinEntry{}, applicationOperationForbidden()
	}
	if !ValidMetricChartID(chartID) || revision < 1 {
		return MetricChartRecycleBinEntry{}, invalid("invalid_metric_chart", "请选择有效的指标图表和当前修订号")
	}
	return writeValue(ctx, s, func(tx *sql.Tx) (MetricChartRecycleBinEntry, error) {
		view, err := s.findProjectViewMetricOwner(ctx, tx, actor, projectID, viewID, true)
		if err != nil {
			return MetricChartRecycleBinEntry{}, err
		}
		entry, err := s.restoreMetricChart(ctx, tx, actor.TenantID(), projectViewMetricChartOwner(projectID, view.ID), chartID, revision)
		if err != nil {
			return MetricChartRecycleBinEntry{}, err
		}
		chart := MetricChart{ID: entry.ID, Name: entry.Name, Owner: entry.Owner, Revision: entry.Revision}
		if err := s.appendProjectViewMetricChartEvent(ctx, tx, actor, view, chart, "restored"); err != nil {
			return MetricChartRecycleBinEntry{}, err
		}
		return entry, nil
	})
}

func (s *Service) findProjectViewMetricOwner(ctx context.Context, tx *sql.Tx, actor Actor, projectID, viewID string, write bool) (SavedView, error) {
	if actor.IsApplication() {
		if write {
			return SavedView{}, applicationOperationForbidden()
		}
		if _, err := s.collaborators.Metrics.AuthorizeInstallationProject(ctx, tx, actor, projectID, applicationScopeWorkItemsRead, false); err != nil {
			return SavedView{}, err
		}
		view, err := s.scanProjectView(tx.QueryRowContext(ctx, `SELECT id,revision,settings,access_mode,''::text,false,active_generation FROM project_views
			WHERE (project_views.tenant_id,project_views.project_id,project_views.id)=($1,$2,$3) AND `+applicationProjectViewVisibilitySQL,
			actor.TenantID(), projectID, viewID), true, true)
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
	view, err := s.findView(ctx, tx, actor, projectID, viewID, role == "admin")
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

func (s *Service) appendProjectViewMetricChartEvent(ctx context.Context, tx *sql.Tx, actor Actor, view SavedView, chart MetricChart, action string) error {
	if view.Visibility != "shared" {
		return nil
	}
	return s.appendProjectEvent(ctx, tx, actor, chart.Owner.ProjectID, "project.metric_chart_"+action,
		"metric_chart", chart.ID, chart.Revision, metricChartEventDetails(chart))
}

func (s *Service) MetricBoardCharts(ctx context.Context, actor Actor, boardID string) ([]MetricBoardChart, error) {
	return readValue(ctx, s, func(tx *sql.Tx) ([]MetricBoardChart, error) {
		board, err := s.findMetricBoard(ctx, tx, actor, boardID, false)
		if err != nil {
			return nil, err
		}
		charts, err := listMetricCharts(ctx, tx, actor.TenantID(), metricBoardChartOwner(board.ID))
		if err != nil {
			return nil, err
		}
		results := make([]MetricBoardChart, len(charts))
		for i, chart := range charts {
			results[i], err = s.collaborators.Metrics.ProjectMetricBoardChart(ctx, tx, actor, board, chart)
			if err != nil {
				return nil, err
			}
		}
		return results, nil
	})
}

func (s *Service) MetricBoardChart(ctx context.Context, actor Actor, boardID, chartID string) (MetricBoardChart, error) {
	return readValue(ctx, s, func(tx *sql.Tx) (MetricBoardChart, error) {
		board, err := s.findMetricBoard(ctx, tx, actor, boardID, false)
		if err != nil {
			return MetricBoardChart{}, err
		}
		chart, err := findMetricChart(ctx, tx, actor.TenantID(), metricBoardChartOwner(board.ID), chartID)
		if err != nil {
			return MetricBoardChart{}, err
		}
		return s.collaborators.Metrics.ProjectMetricBoardChart(ctx, tx, actor, board, chart)
	})
}

func (s *Service) PreviewMetricBoardChart(ctx context.Context, actor Actor, boardID string, input MetricBoardChartInput) (metricsquery.MetricBoardChartResult, error) {
	if err := validateNewMetricChart(input.MetricChartInput); err != nil {
		return metricsquery.MetricBoardChartResult{}, err
	}
	chart, err := s.normalizeBoardChart(actor, input)
	if err != nil {
		return metricsquery.MetricBoardChartResult{}, err
	}
	return readValue(ctx, s, func(tx *sql.Tx) (metricsquery.MetricBoardChartResult, error) {
		if _, err := tenantAuthContext(tx, actor, "metric_chart.preview"); err != nil {
			return metricsquery.MetricBoardChartResult{}, err
		}
		board, err := s.editableChartBoard(ctx, tx, actor, boardID)
		if err != nil {
			return metricsquery.MetricBoardChartResult{}, err
		}
		chart.Owner = metricBoardChartOwner(board.ID)
		chart.BoardSettings.Layout, err = canonicalMetricBoardChartLayout(ctx, tx, chart.BoardSettings.Layout)
		if err != nil {
			return metricsquery.MetricBoardChartResult{}, err
		}
		if _, err := encodeMetricBoardChartSettings(chart.BoardSettings); err != nil {
			return metricsquery.MetricBoardChartResult{}, err
		}
		result, err := s.collaborators.Metrics.PreviewBoardChart(ctx, tx, actor, board, &chart)
		if err != nil {
			return metricsquery.MetricBoardChartResult{}, err
		}
		if err := checkPreviewChart(ctx, tx, actor, chart); err != nil {
			return metricsquery.MetricBoardChartResult{}, err
		}
		return result, nil
	})
}

func (s *Service) CreateMetricBoardChart(ctx context.Context, actor Actor, boardID string, input MetricBoardChartInput) (MetricBoardChart, error) {
	if err := validateNewMetricChart(input.MetricChartInput); err != nil {
		return MetricBoardChart{}, err
	}
	return s.saveMetricBoardChart(ctx, actor, boardID, "", input)
}

func (s *Service) UpdateMetricBoardChart(ctx context.Context, actor Actor, boardID, chartID string, input MetricBoardChartInput) (MetricBoardChart, error) {
	if err := validateMetricBoardChartVersion(chartID, input.Revision); err != nil {
		return MetricBoardChart{}, err
	}
	return s.saveMetricBoardChart(ctx, actor, boardID, chartID, input)
}

func (s *Service) normalizeBoardChart(actor Actor, input MetricBoardChartInput) (MetricChart, error) {
	if actor.IsApplication() {
		return MetricChart{}, applicationOperationForbidden()
	}
	chart, err := s.collaborators.Metrics.NormalizeMetricChart(input.MetricChartInput)
	if err != nil {
		return MetricChart{}, err
	}
	source, err := s.collaborators.Metrics.NormalizeBoardChartSource(input.Source)
	if err != nil {
		return MetricChart{}, err
	}
	layout, err := normalizeMetricBoardChartLayout(input.Layout)
	if err != nil {
		return MetricChart{}, err
	}
	chart.BoardSettings = &MetricBoardChartSettings{Source: source, Layout: layout}
	return chart, nil
}

func (s *Service) editableChartBoard(ctx context.Context, tx *sql.Tx, actor Actor, boardID string) (MetricBoard, error) {
	board, err := s.findMetricBoard(ctx, tx, actor, boardID, false)
	if err != nil {
		return MetricBoard{}, err
	}
	if !board.CanEdit {
		return MetricBoard{}, metricBoardChartEditForbidden()
	}
	return board, nil
}

func (s *Service) saveMetricBoardChart(ctx context.Context, actor Actor, boardID, chartID string, input MetricBoardChartInput) (MetricBoardChart, error) {
	chart, err := s.normalizeBoardChart(actor, input)
	if err != nil {
		return MetricBoardChart{}, err
	}
	source := chart.BoardSettings.Source
	return writeValue(ctx, s, func(tx *sql.Tx) (MetricBoardChart, error) {
		if err := lockTenantDirectory(ctx, tx, actor.TenantID()); err != nil {
			return MetricBoardChart{}, err
		}
		board, err := s.editableChartBoard(ctx, tx, actor, boardID)
		if err != nil {
			return MetricBoardChart{}, err
		}
		chart.PanoramaPublication, err = s.collaborators.Metrics.LockMetricBoardChartSourceProjects(ctx, tx, actor, board, source)
		if err != nil {
			return MetricBoardChart{}, err
		}
		board, err = s.findMetricBoard(ctx, tx, actor, boardID, true)
		if err != nil {
			return MetricBoardChart{}, err
		}
		layout, err := canonicalMetricBoardChartLayout(ctx, tx, chart.BoardSettings.Layout)
		if err != nil {
			return MetricBoardChart{}, err
		}
		chart.ID, chart.Owner = chartID, metricBoardChartOwner(board.ID)
		chart.BoardSettings.Layout = layout
		action, err := s.persistMetricChart(ctx, tx, actor.TenantID(), &chart, input.Revision, input.RebindFields, func() error {
			return s.collaborators.Metrics.ValidateMetricBoardChartPlan(ctx, tx, actor, board, source, chart.PanoramaPublication, chart.Query)
		})
		if err != nil {
			return MetricBoardChart{}, err
		}
		if action != "" {
			if err := s.appendMetricBoardChartEvent(ctx, tx, actor, board, chart, action); err != nil {
				return MetricBoardChart{}, err
			}
		}
		return MetricBoardChart{MetricChart: chart, Source: &source, Layout: layout}, nil
	})
}

func (s *Service) DeleteMetricBoardChart(ctx context.Context, actor Actor, boardID, chartID string, revision int64) error {
	if err := validateMetricBoardChartVersion(chartID, revision); err != nil {
		return err
	}
	return s.tx.ReadWrite(ctx, func(tx *sql.Tx) error {
		board, err := s.findMetricBoard(ctx, tx, actor, boardID, true)
		if err != nil {
			return err
		}
		chart, err := s.deleteMetricChart(ctx, tx, actor, metricBoardChartOwner(board.ID), chartID, revision)
		if err != nil {
			return err
		}
		return s.appendMetricBoardChartEvent(ctx, tx, actor, board, chart, "deleted")
	})
}

func (s *Service) MetricBoardChartRecycleBin(ctx context.Context, actor Actor, boardID string, input RecordPageQuery) (MetricChartRecycleBinPage, error) {
	if actor.IsApplication() {
		return MetricChartRecycleBinPage{}, applicationOperationForbidden()
	}
	return readValue(ctx, s, func(tx *sql.Tx) (MetricChartRecycleBinPage, error) {
		board, err := s.findMetricBoard(ctx, tx, actor, boardID, false)
		if err != nil {
			return MetricChartRecycleBinPage{}, err
		}
		if !board.CanEdit {
			return MetricChartRecycleBinPage{}, metricBoardChartEditForbidden()
		}
		return listDeletedMetricCharts(ctx, tx, actor, metricBoardChartOwner(board.ID), input)
	})
}

func (s *Service) RestoreMetricBoardChartFromRecycleBin(ctx context.Context, actor Actor, boardID, chartID string, revision int64) (MetricChartRecycleBinEntry, error) {
	if err := validateMetricBoardChartVersion(chartID, revision); err != nil {
		return MetricChartRecycleBinEntry{}, err
	}
	return writeValue(ctx, s, func(tx *sql.Tx) (MetricChartRecycleBinEntry, error) {
		board, err := s.findMetricBoard(ctx, tx, actor, boardID, true)
		if err != nil {
			return MetricChartRecycleBinEntry{}, err
		}
		entry, err := s.restoreMetricChart(ctx, tx, actor.TenantID(), metricBoardChartOwner(board.ID), chartID, revision)
		if err != nil {
			return MetricChartRecycleBinEntry{}, err
		}
		chart := MetricChart{ID: entry.ID, Name: entry.Name, Owner: entry.Owner, Revision: entry.Revision}
		if err := s.appendMetricBoardChartEvent(ctx, tx, actor, board, chart, "restored"); err != nil {
			return MetricChartRecycleBinEntry{}, err
		}
		return entry, nil
	})
}

func (s *Service) appendMetricBoardChartEvent(ctx context.Context, tx *sql.Tx, actor Actor, board MetricBoard, chart MetricChart, action string) error {
	details := metricChartEventDetails(chart)
	if board.ProjectID != "" {
		return s.appendProjectEvent(ctx, tx, actor, board.ProjectID, "project.metric_chart_"+action,
			"metric_chart", chart.ID, chart.Revision, details)
	}
	return s.appendSpaceEvent(ctx, tx, actor, board.SpaceID, "space.metric_chart_"+action,
		"metric_chart", chart.ID, chart.Name, chart.Revision, details, details)
}

func listMetricCharts(ctx context.Context, tx *sql.Tx, tenantID string, owner MetricChartOwner) ([]MetricChart, error) {
	args := metricChartOwnerArgs(owner, tenantID)
	var (
		rows *sql.Rows
		err  error
	)
	switch owner.Kind {
	case metricChartProjectOwner:
		rows, err = tx.QueryContext(ctx, metricChartSelectPrefixSQL+metricChartOwnerProjectViewWhereSQL+` AND deleted_at IS NULL ORDER BY name COLLATE "C",id`, args...)
	case metricChartBoardOwner:
		rows, err = tx.QueryContext(ctx, metricChartSelectPrefixSQL+metricChartOwnerBoardWhereSQL+` AND deleted_at IS NULL ORDER BY name COLLATE "C",id`, args...)
	default:
		rows, err = tx.QueryContext(ctx, metricChartSelectPrefixSQL+metricChartOwnerPanoramaWhereSQL+` AND deleted_at IS NULL ORDER BY name COLLATE "C",id`, args...)
	}
	return scanRows(rows, err, scanMetricChart)
}

func findMetricChart(ctx context.Context, tx *sql.Tx, tenantID string, owner MetricChartOwner, chartID string) (MetricChart, error) {
	if !ValidMetricChartID(chartID) {
		return MetricChart{}, invalid("invalid_metric_chart", "请选择有效的指标图表")
	}
	args := metricChartOwnerArgs(owner, tenantID, chartID)
	var row *sql.Row
	switch owner.Kind {
	case metricChartProjectOwner:
		row = tx.QueryRowContext(ctx, metricChartSelectPrefixSQL+metricChartOwnerProjectViewWhereSQL+` AND deleted_at IS NULL AND id=$4`, args...)
	case metricChartBoardOwner:
		row = tx.QueryRowContext(ctx, metricChartSelectPrefixSQL+metricChartOwnerBoardWhereSQL+` AND deleted_at IS NULL AND id=$4`, args...)
	default:
		row = tx.QueryRowContext(ctx, metricChartSelectPrefixSQL+metricChartOwnerPanoramaWhereSQL+` AND deleted_at IS NULL AND id=$4`, args...)
	}
	chart, err := scanMetricChart(row)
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
	query.PanoramaMetricQueryInput.Bindings = query.Bindings
	if pub := query.PanoramaPublication; pub != nil && pub.DefaultOperations != nil {
		pub.DefaultOperations.Bindings = pub.DefaultBindings
	}
	chart.Query, chart.Display = &query.PanoramaMetricQueryInput, &display
	chart.PanoramaPublication = query.PanoramaPublication
	return chart, nil
}

func encodeMetricChartQuery(query PanoramaMetricQueryInput, publication *PanoramaMetricSourcePublication) ([]byte, error) {
	definition, err := json.Marshal(metricChartQueryData{PanoramaMetricQueryInput: query, Bindings: query.Bindings, PanoramaPublication: publication})
	if err == nil && len(definition) > maxProjectDefinitionBytes {
		return nil, invalid("invalid_metric_chart", "单个指标图表配置最多 1 MiB")
	}
	return definition, err
}

func checkMetricChartCapacity(ctx context.Context, tx *sql.Tx, tenantID string, owner MetricChartOwner) error {
	args := metricChartOwnerArgs(owner, tenantID)
	var count int
	var err error
	switch owner.Kind {
	case metricChartProjectOwner:
		err = tx.QueryRowContext(ctx, `SELECT count(*) FROM metric_charts WHERE `+metricChartOwnerProjectViewWhereSQL+` AND deleted_at IS NULL`, args...).Scan(&count)
	case metricChartBoardOwner:
		err = tx.QueryRowContext(ctx, `SELECT count(*) FROM metric_charts WHERE `+metricChartOwnerBoardWhereSQL+` AND deleted_at IS NULL`, args...).Scan(&count)
	default:
		err = tx.QueryRowContext(ctx, `SELECT count(*) FROM metric_charts WHERE `+metricChartOwnerPanoramaWhereSQL+` AND deleted_at IS NULL`, args...).Scan(&count)
	}
	if err != nil {
		return err
	}
	if count >= maxMetricChartsPerOwner {
		return conflict("metric_chart_limit", "每个视图或度量看板最多保存 50 张图表")
	}
	return nil
}

func (s *Service) persistMetricChart(ctx context.Context, tx *sql.Tx, tenantID string, chart *MetricChart, expectedRevision int64,
	rebind bool, validate func() error,
) (string, error) {
	chart.Query.Bindings = nil
	defer func() {
		chart.Query.Bindings = nil
		chart.PanoramaPublication = nil
	}()
	display, err := json.Marshal(chart.Display)
	if err != nil {
		return "", err
	}
	boardSettings, err := encodeMetricBoardChartSettings(chart.BoardSettings)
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
		if !rebind {
			chart.Query.Bindings = before.Query.Bindings
		}
	}
	if err := validate(); err != nil {
		return "", err
	}
	definition, err := encodeMetricChartQuery(*chart.Query, chart.PanoramaPublication)
	if err != nil {
		return "", err
	}
	if chart.ID == "" {
		return "created", s.insertMetricChart(ctx, tx, tenantID, chart, definition, display, boardSettings)
	}
	changed, err := s.updateMetricChart(ctx, tx, tenantID, before, chart, definition, display, boardSettings)
	if err != nil || !changed {
		return "", err
	}
	return "updated", nil
}

func (s *Service) insertMetricChart(ctx context.Context, tx *sql.Tx, tenantID string, chart *MetricChart, definition, display []byte, boardSettings *string) error {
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
	return s.writeCatalogSearchTitle(ctx, tx, tenantID, chart.Owner.ProjectID, "chart", chart.ID, chart.Name)
}

func (s *Service) updateMetricChart(ctx context.Context, tx *sql.Tx, tenantID string, before MetricChart,
	chart *MetricChart, definition, display []byte, boardSettings *string,
) (bool, error) {
	chart.Revision = before.Revision
	if before.Name == chart.Name && before.UpdateMode == chart.UpdateMode {
		if previous, err := s.collaborators.Metrics.NormalizeMetricQuery(*before.Query); err == nil {
			encoded, err := encodeMetricChartQuery(previous, before.PanoramaPublication)
			if err != nil {
				return false, err
			}
			previousDisplay, err := json.Marshal(before.Display)
			if err != nil {
				return false, err
			}
			if bytes.Equal(encoded, definition) && bytes.Equal(previousDisplay, display) {
				previousSettings, err := encodeMetricBoardChartSettings(before.BoardSettings)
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
	args := metricChartOwnerArgs(chart.Owner, tenantID, chart.ID, before.Revision, chart.Name, string(definition), string(display), boardSettings, chart.UpdateMode)
	var err error
	switch chart.Owner.Kind {
	case metricChartProjectOwner:
		err = tx.QueryRowContext(ctx, updateMetricChartSQL+metricChartOwnerProjectViewWhereSQL+` AND (id,revision)=($4,$5) AND deleted_at IS NULL RETURNING revision`, args...).Scan(&chart.Revision)
	case metricChartBoardOwner:
		err = tx.QueryRowContext(ctx, updateMetricChartSQL+metricChartOwnerBoardWhereSQL+` AND (id,revision)=($4,$5) AND deleted_at IS NULL RETURNING revision`, args...).Scan(&chart.Revision)
	default:
		err = tx.QueryRowContext(ctx, updateMetricChartSQL+metricChartOwnerPanoramaWhereSQL+` AND (id,revision)=($4,$5) AND deleted_at IS NULL RETURNING revision`, args...).Scan(&chart.Revision)
	}
	if errors.Is(err, sql.ErrNoRows) {
		return false, staleMetricChartRevision()
	}
	if err != nil {
		return false, err
	}
	if before.Name != chart.Name {
		if err := s.writeCatalogSearchTitle(ctx, tx, tenantID, chart.Owner.ProjectID, "chart", chart.ID, chart.Name); err != nil {
			return false, err
		}
	}
	return true, nil
}

const (
	updateMetricChartSQL = `UPDATE metric_charts SET name=$6,query_definition=$7,display=$8,board_settings=$9,update_mode=$10,revision=revision+1,
		search_metadata_changed_at=CASE WHEN name IS DISTINCT FROM $6
			THEN ` + searchMetadataChangeClockSQL + ` ELSE search_metadata_changed_at END
		WHERE `
	deleteMetricChartSQL = `UPDATE metric_charts SET deleted_at=clock_timestamp(),deleted_by_member_id=$6,revision=revision+1,
		search_metadata_changed_at=` + searchMetadataChangeClockSQL + ` WHERE `
	restoreMetricChartSQL = `UPDATE metric_charts SET deleted_at=NULL,deleted_by_member_id=NULL,revision=revision+1,
		search_metadata_changed_at=` + searchMetadataChangeClockSQL + ` WHERE `
)

func (s *Service) deleteMetricChart(ctx context.Context, tx *sql.Tx, actor Actor, owner MetricChartOwner, chartID string, revision int64) (MetricChart, error) {
	chart, err := findMetricChart(ctx, tx, actor.TenantID(), owner, chartID)
	if err != nil {
		return MetricChart{}, err
	}
	if chart.Revision != revision {
		return MetricChart{}, staleMetricChartRevision()
	}
	args := metricChartOwnerArgs(owner, actor.TenantID(), chartID, revision, actor.MemberID())
	switch owner.Kind {
	case metricChartProjectOwner:
		err = tx.QueryRowContext(ctx, deleteMetricChartSQL+metricChartOwnerProjectViewWhereSQL+` AND (id,revision)=($4,$5) AND deleted_at IS NULL RETURNING revision`, args...).Scan(&chart.Revision)
	case metricChartBoardOwner:
		err = tx.QueryRowContext(ctx, deleteMetricChartSQL+metricChartOwnerBoardWhereSQL+` AND (id,revision)=($4,$5) AND deleted_at IS NULL RETURNING revision`, args...).Scan(&chart.Revision)
	default:
		err = tx.QueryRowContext(ctx, deleteMetricChartSQL+metricChartOwnerPanoramaWhereSQL+` AND (id,revision)=($4,$5) AND deleted_at IS NULL RETURNING revision`, args...).Scan(&chart.Revision)
	}
	if errors.Is(err, sql.ErrNoRows) {
		return MetricChart{}, staleMetricChartRevision()
	}
	if err != nil {
		return MetricChart{}, err
	}
	return chart, s.writeCatalogSearchTitle(ctx, tx, actor.TenantID(), chart.Owner.ProjectID, "chart", chart.ID, "")
}

func listDeletedMetricCharts(ctx context.Context, tx *sql.Tx, actor Actor, owner MetricChartOwner, input RecordPageQuery) (MetricChartRecycleBinPage, error) {
	limit, position, err := recycleBinPagination(input, actor, "metric_chart:"+owner.Kind, owner.ProjectID+"/"+owner.ID)
	if err != nil {
		return MetricChartRecycleBinPage{}, err
	}
	if position.DeletedAt != nil && !ValidMetricChartID(position.ID) {
		return MetricChartRecycleBinPage{}, invalid("invalid_cursor", "回收站分页标识无效")
	}
	args := metricChartOwnerArgs(owner, actor.TenantID(), position.DeletedAt, position.ID, limit+1)
	var rows *sql.Rows
	switch owner.Kind {
	case metricChartProjectOwner:
		rows, err = tx.QueryContext(ctx, metricChartRecyclePrefixSQL+metricChartOwnerProjectViewWhereSQL+`
			AND deleted_at IS NOT NULL AND ($4::timestamptz IS NULL OR (deleted_at,id)<($4,NULLIF($5,'')::uuid))
			ORDER BY deleted_at DESC,id DESC LIMIT $6`, args...)
	case metricChartBoardOwner:
		rows, err = tx.QueryContext(ctx, metricChartRecyclePrefixSQL+metricChartOwnerBoardWhereSQL+`
			AND deleted_at IS NOT NULL AND ($4::timestamptz IS NULL OR (deleted_at,id)<($4,NULLIF($5,'')::uuid))
			ORDER BY deleted_at DESC,id DESC LIMIT $6`, args...)
	default:
		rows, err = tx.QueryContext(ctx, metricChartRecyclePrefixSQL+metricChartOwnerPanoramaWhereSQL+`
			AND deleted_at IS NOT NULL AND ($4::timestamptz IS NULL OR (deleted_at,id)<($4,NULLIF($5,'')::uuid))
			ORDER BY deleted_at DESC,id DESC LIMIT $6`, args...)
	}
	items, err := scanRows(rows, err, scanMetricChartRecycleEntry)
	if err != nil {
		return MetricChartRecycleBinPage{}, err
	}
	page := MetricChartRecycleBinPage{Items: sliceOrEmpty(items)}
	if len(items) > limit {
		page.Items = items[:limit]
		last := page.Items[limit-1]
		page.NextCursor, err = recycleBinCursor(position.Scope, last.ID, last.DeletedAt)
		if err != nil {
			return MetricChartRecycleBinPage{}, err
		}
	}
	return page, nil
}

func (s *Service) restoreMetricChart(ctx context.Context, tx *sql.Tx, tenantID string, owner MetricChartOwner, chartID string, revision int64) (MetricChartRecycleBinEntry, error) {
	findArgs := metricChartOwnerArgs(owner, tenantID, chartID)
	var row *sql.Row
	switch owner.Kind {
	case metricChartProjectOwner:
		row = tx.QueryRowContext(ctx, metricChartRecyclePrefixSQL+metricChartOwnerProjectViewWhereSQL+` AND deleted_at IS NOT NULL AND id=$4`, findArgs...)
	case metricChartBoardOwner:
		row = tx.QueryRowContext(ctx, metricChartRecyclePrefixSQL+metricChartOwnerBoardWhereSQL+` AND deleted_at IS NOT NULL AND id=$4`, findArgs...)
	default:
		row = tx.QueryRowContext(ctx, metricChartRecyclePrefixSQL+metricChartOwnerPanoramaWhereSQL+` AND deleted_at IS NOT NULL AND id=$4`, findArgs...)
	}
	entry, err := scanMetricChartRecycleEntry(row)
	if errors.Is(err, sql.ErrNoRows) {
		return MetricChartRecycleBinEntry{}, metricChartNotFound()
	}
	if err != nil {
		return MetricChartRecycleBinEntry{}, err
	}
	if entry.Revision != revision {
		return MetricChartRecycleBinEntry{}, staleMetricChartRevision()
	}
	if err := checkMetricChartCapacity(ctx, tx, tenantID, owner); err != nil {
		return MetricChartRecycleBinEntry{}, err
	}
	updateArgs := metricChartOwnerArgs(owner, tenantID, chartID, revision)
	switch owner.Kind {
	case metricChartProjectOwner:
		err = tx.QueryRowContext(ctx, restoreMetricChartSQL+metricChartOwnerProjectViewWhereSQL+` AND (id,revision)=($4,$5) AND deleted_at IS NOT NULL RETURNING revision`, updateArgs...).Scan(&entry.Revision)
	case metricChartBoardOwner:
		err = tx.QueryRowContext(ctx, restoreMetricChartSQL+metricChartOwnerBoardWhereSQL+` AND (id,revision)=($4,$5) AND deleted_at IS NOT NULL RETURNING revision`, updateArgs...).Scan(&entry.Revision)
	default:
		err = tx.QueryRowContext(ctx, restoreMetricChartSQL+metricChartOwnerPanoramaWhereSQL+` AND (id,revision)=($4,$5) AND deleted_at IS NOT NULL RETURNING revision`, updateArgs...).Scan(&entry.Revision)
	}
	if errors.Is(err, sql.ErrNoRows) {
		return MetricChartRecycleBinEntry{}, staleMetricChartRevision()
	}
	if err != nil {
		return MetricChartRecycleBinEntry{}, err
	}
	if err := s.writeCatalogSearchTitle(ctx, tx, tenantID, entry.Owner.ProjectID, "chart", entry.ID, entry.Name); err != nil {
		return MetricChartRecycleBinEntry{}, err
	}
	return entry, nil
}

func scanMetricChartRecycleEntry(row scanner) (MetricChartRecycleBinEntry, error) {
	var entry MetricChartRecycleBinEntry
	err := row.Scan(&entry.ID, &entry.Name, &entry.Owner.Kind, &entry.Owner.ID, &entry.Owner.ProjectID,
		&entry.Revision, &entry.DeletedAt, &entry.DeletedByMemberID)
	entry.DeletedAt = entry.DeletedAt.UTC()
	return entry, err
}

func metricChartEventDetails(chart MetricChart) map[string]any {
	return map[string]any{"chartId": chart.ID, "ownerKind": chart.Owner.Kind, "ownerId": chart.Owner.ID, "revision": chart.Revision}
}

func normalizeMetricBoardChartLayout(layout json.RawMessage) (json.RawMessage, error) {
	if len(layout) == 0 {
		return nil, nil
	}
	trimmed := bytes.TrimSpace(layout)
	if len(layout) > maxProjectDefinitionBytes || len(trimmed) == 0 || trimmed[0] != '{' || !utf8.Valid(trimmed) || !json.Valid(trimmed) {
		return nil, invalidMetricBoardChartLayout()
	}
	decoder := json.NewDecoder(bytes.NewReader(trimmed))
	decoder.UseNumber()
	var properties map[string]any
	if err := decoder.Decode(&properties); err != nil {
		return nil, err
	}
	encoded, err := json.Marshal(properties)
	if err == nil && len(encoded) > maxMetricBoardChartLayoutBytes {
		return nil, invalidMetricBoardChartLayout()
	}
	return encoded, err
}

func invalidMetricBoardChartLayout() error {
	return invalid("invalid_metric_chart_layout", "度量看板图表的布局必须是最多 8 KiB 且可保存的 JSON 对象")
}

func canonicalMetricBoardChartLayout(ctx context.Context, tx *sql.Tx, layout json.RawMessage) (json.RawMessage, error) {
	if len(layout) == 0 {
		return nil, nil
	}
	var canonical string
	if err := tx.QueryRowContext(ctx, `SELECT ($1::text)::jsonb::text`, string(layout)).Scan(&canonical); err != nil {
		var postgresError interface{ SQLState() string }
		if errors.As(err, &postgresError) {
			switch postgresError.SQLState() {
			case "22P02", "22P05", "22003", "54001":
				return nil, invalidMetricBoardChartLayout()
			}
		}
		return nil, err
	}
	if len(canonical) > maxMetricBoardChartLayoutBytes {
		return nil, invalidMetricBoardChartLayout()
	}
	return json.RawMessage(canonical), nil
}

func encodeMetricBoardChartSettings(settings *MetricBoardChartSettings) (*string, error) {
	if settings == nil {
		return nil, nil
	}
	data := *settings
	layout, err := normalizeMetricBoardChartLayout(data.Layout)
	if err != nil {
		return nil, err
	}
	data.Layout = layout
	serialized, err := json.Marshal(data)
	if err != nil {
		return nil, err
	}
	if len(serialized) > maxProjectDefinitionBytes {
		return nil, invalid("invalid_metric_chart", "单个看板图表的数据源和布局配置最多 1 MiB")
	}
	encoded := string(serialized)
	return &encoded, nil
}

func sameMetricBoardChartSettings(ctx context.Context, tx *sql.Tx, a, b *string) (bool, error) {
	if a == nil || b == nil {
		return a == b, nil
	}
	if *a == *b {
		return true, nil
	}
	var same bool
	err := tx.QueryRowContext(ctx, `SELECT $1::jsonb=$2::jsonb`, *a, *b).Scan(&same)
	return same, err
}
