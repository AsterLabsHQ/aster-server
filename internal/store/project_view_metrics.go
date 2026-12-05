package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"strings"

	"ones.local/backend/internal/authzsql"
)

type projectViewMetricCriteria struct {
	view       SavedView
	formulaIDs *[]string
}

type projectViewMetricSourceState struct {
	BusinessLineDirectoryRevision *int64
	FormulaRecords                string
}

func validateProjectViewMetricQuery(ctx context.Context, tx *sql.Tx, actor Principal, projectID string,
	view SavedView, query PanoramaMetricQueryInput,
) error {
	_, err := prepareProjectViewMetricPlan(ctx, tx, nil, actor, projectID, view, query, false)
	return err
}

func evaluateProjectViewMetricChart(ctx context.Context, tx *sql.Tx, holidays RegionalHolidayReader, actor Principal, projectID string,
	view SavedView, chart MetricChart,
) (ProjectViewMetricResult, error) {
	revision, err := projectViewMetricReadRevision(ctx, tx, actor, projectID, view)
	if err != nil {
		return ProjectViewMetricResult{}, err
	}
	if chart.UpdateMode == metricChartSnapshotMode {
		snapshot, err := queryLatestMetricSnapshot(ctx, tx, actor, MetricChartRef{Kind: metricChartProjectViewOwner, ProjectID: projectID, ViewID: view.ID, ChartID: chart.ID})
		if err != nil {
			return ProjectViewMetricResult{}, err
		}
		return snapshotMetricResult(snapshot, revision, chart.Revision), nil
	}
	plan, err := prepareProjectViewMetricPlan(ctx, tx, holidays, actor, projectID, view, *chart.Query, true)
	if err != nil {
		return ProjectViewMetricResult{}, projectViewMetricChartQueryError(err)
	}
	display, err := normalizeMetricChartDisplay(*chart.Display, plan.input)
	if err != nil {
		return ProjectViewMetricResult{}, projectViewMetricChartQueryError(err)
	}
	result, err := queryPreparedPanoramaMetrics(ctx, tx, actor, revision, plan)
	if err != nil {
		return ProjectViewMetricResult{}, projectViewMetricChartQueryError(err)
	}
	if err := applyMetricChartDisplay(display, &result); err != nil {
		return ProjectViewMetricResult{}, projectViewMetricChartQueryError(err)
	}
	result.ChartRevision = chart.Revision
	return result, nil
}

func drilldownProjectViewMetricChart(ctx context.Context, tx *sql.Tx, holidays RegionalHolidayReader, actor Principal, projectID string,
	view SavedView, chart MetricChart, input ProjectViewMetricDrilldownInput,
) (ProjectViewMetricDrilldownPage, error) {
	if err := normalizeProjectViewMetricDrilldown(&input, view.ID, true); err != nil {
		return ProjectViewMetricDrilldownPage{}, err
	}
	if err := requireProjectViewMetricSource(view); err != nil {
		return ProjectViewMetricDrilldownPage{}, err
	}
	if chart.UpdateMode == metricChartSnapshotMode {
		return ProjectViewMetricDrilldownPage{}, metricChartSnapshotDrilldownUnsupported()
	}
	plan, err := prepareProjectViewMetricPlan(ctx, tx, holidays, actor, projectID, view, *chart.Query, true)
	if err != nil {
		return ProjectViewMetricDrilldownPage{}, projectViewMetricChartQueryError(err)
	}
	if _, err := normalizeMetricChartDisplay(*chart.Display, plan.input); err != nil {
		return ProjectViewMetricDrilldownPage{}, projectViewMetricChartQueryError(err)
	}
	revision, err := projectViewMetricReadRevision(ctx, tx, actor, projectID, view)
	if err != nil {
		return ProjectViewMetricDrilldownPage{}, err
	}
	if input.ViewRevision != revision {
		return ProjectViewMetricDrilldownPage{}, conflict("stale_view_revision", "视图已更改，请刷新后重试")
	}
	if input.ChartRevision != chart.Revision {
		return ProjectViewMetricDrilldownPage{}, staleMetricChartRevision()
	}
	order := recordQueryTitleAsc
	if view.Descending {
		order = recordQueryTitleDesc
	}
	state, calendar, err := metricDrilldownSourceState(ctx, tx, actor, revision, order, plan)
	if err != nil {
		return ProjectViewMetricDrilldownPage{}, projectViewMetricChartQueryError(err)
	}
	page, err := queryMetricDrilldown(ctx, tx, actor, view.ID, order, chart.ID, state, calendar, plan, input)
	return page, projectViewMetricChartQueryError(err)
}

func projectViewMetricReadRevision(ctx context.Context, tx *sql.Tx, actor Principal, projectID string, view SavedView) (ProjectViewReadRevision, error) {
	access, err := loadRecordAccess(ctx, tx, actor, projectID)
	if err != nil {
		return "", err
	}
	return projectViewReadRevision(ctx, access, view)
}

func projectViewMetricChartQueryError(err error) error {
	var issue *Error
	if errors.As(err, &issue) {
		switch issue.Code {
		case "invalid_record_query", "record_filter_requires_type", "invalid_business_line_filter", "planning_team_unavailable":
			return conflict("metric_chart_unavailable", "图表的部分查询配置已不可用")
		}
	}
	return panoramaMetricChartQueryError(err)
}

func prepareProjectViewMetricPlan(ctx context.Context, tx *sql.Tx, holidays RegionalHolidayReader, actor Principal, projectID string,
	view SavedView, input PanoramaMetricQueryInput, execute bool,
) (panoramaMetricPlan, error) {
	if err := requireProjectViewMetricSource(view); err != nil {
		return panoramaMetricPlan{}, err
	}
	plan, err := newPanoramaMetricPlan(input)
	if err != nil {
		return panoramaMetricPlan{}, err
	}
	plan.holidays = holidays
	revision, admin, err := projectRecordReadAccess(ctx, tx, actor, projectID)
	if err != nil {
		return panoramaMetricPlan{}, err
	}
	if actor.IsApplication() && panoramaMetricUsesMemberSchedule(plan.input.Object) {
		return panoramaMetricPlan{}, applicationOperationForbidden()
	}
	access := newRecordAccess(tx, actor, projectID)
	access.admin = admin
	plan.permissionFiltered = !admin
	plan.projectViewCriteriaAudience = view.CriteriaAudience
	project, spaceName, editor, err := projectViewMetricProject(ctx, access)
	if err != nil {
		return panoramaMetricPlan{}, err
	}
	access.projectEditor = editor
	sources, kinds, err := loadProjectViewMetricSources(ctx, access, project, spaceName, view.TypeID, revision, plan.input)
	if err != nil {
		return panoramaMetricPlan{}, err
	}
	if err := plan.resolveSources(ctx, tx, actor, project.SpaceID, sources, kinds); err != nil {
		return panoramaMetricPlan{}, err
	}
	if err := validateMetricPlanApplicationAccess(plan, actor); err != nil {
		return panoramaMetricPlan{}, err
	}
	// Formula ordering is a presentation preference. Membership still uses
	// the same native conditions and bounded formula operands as the view.
	view.FormulaSort = nil
	state := []any{projectID, revision}
	for i := range plan.sources {
		source := &plan.sources[i]
		source.projectViewCriteria = &projectViewMetricCriteria{view: view}
		criteriaState, err := plan.prepareProjectViewSourceCriteria(ctx, source, execute)
		if err != nil {
			return panoramaMetricPlan{}, err
		}
		state = append(state, criteriaState)
	}
	encoded, err := json.Marshal(state)
	if err != nil {
		return panoramaMetricPlan{}, err
	}
	plan.sourceState = recordQueryChecksum(encoded)
	return plan, nil
}

func requireProjectViewMetricSource(view SavedView) error {
	if view.Mode == projectViewModeTree {
		return conflict("metric_chart_unavailable", "树形视图暂不支持指标图表查询")
	}
	return nil
}

func (plan panoramaMetricPlan) prepareProjectViewSourceCriteria(ctx context.Context, source *panoramaQuerySource,
	execute bool,
) (projectViewMetricSourceState, error) {
	query := newRecordQueryStatement(source.access)
	query.allowFormulaCriteria = true
	if err := source.addRecordCriteria(ctx, query, RecordQueryInput{Search: plan.input.Search}); err != nil {
		return projectViewMetricSourceState{}, err
	}
	state := projectViewMetricSourceState{BusinessLineDirectoryRevision: query.businessLineDirectoryRevision}
	if !execute || query.formulaPlan == nil {
		return state, nil
	}
	if plan.input.Object == "" && plan.input.Filter != nil {
		// The chart predicate narrows candidates before loading formula operands.
		// Object filters apply to expanded child objects instead.
		filter := panoramaMetricViewFilter{filter: plan.input.Filter, ids: collectRecordFilterFields(*plan.input.Filter, nil), columns: plan.columns}
		if err := source.addMappedMetricFilter(query, &filter); err != nil {
			return projectViewMetricSourceState{}, err
		}
	}
	ids, err := query.formulaRecordIDs(ctx, source.access, recordQueryOrderFor(recordQueryCreatedDesc, SavedView{}))
	if err != nil {
		return projectViewMetricSourceState{}, err
	}
	ids = sliceOrEmpty(ids)
	source.projectViewCriteria.formulaIDs = &ids
	state.FormulaRecords = recordQueryChecksum([]byte(strings.Join(ids, "\n")))
	return state, nil
}

func projectViewMetricProject(ctx context.Context, access recordAccess) (Project, string, bool, error) {
	var row projectRow
	var spaceName string
	var editor bool
	err := access.tx.QueryRowContext(ctx, `SELECT `+projectRowColumns+`, CASE WHEN EXISTS (
		SELECT 1 FROM space_effective_members member
		WHERE (member.tenant_id,member.space_id,member.member_id)=(p.tenant_id,p.space_id,$3)
	) THEN space.name ELSE '' END, COALESCE(project_member.role='editor', false)
	FROM active_projects p JOIN spaces space ON (space.tenant_id,space.id)=(p.tenant_id,p.space_id)
	LEFT JOIN project_members project_member ON (project_member.tenant_id,project_member.project_id,project_member.member_id)=
		(p.tenant_id,p.id,$3)
	WHERE (p.tenant_id,p.id)=($1,$2)`, access.actor.TenantID, access.projectID, access.memberID()).
		Scan(append(row.targets(), &spaceName, &editor)...)
	return row.value(), spaceName, editor, err
}

func loadProjectViewMetricSources(ctx context.Context, access recordAccess, project Project, spaceName, typeID string,
	revision int64, input PanoramaMetricQueryInput,
) ([]panoramaQuerySource, map[string]string, error) {
	var typeIDs []string
	if typeID != "" {
		typeIDs = []string{typeID}
	}
	sources, kinds, err := loadProjectMetricSources(ctx, access, project, spaceName, typeIDs, revision, input)
	if err == nil && len(sources) == 0 && typeID != "" {
		err = conflict("metric_chart_unavailable", "视图的工作项类型已不可用")
	}
	return sources, kinds, err
}

// A nil type set selects the project catalog. An empty set selects no types.
func loadProjectMetricSources(ctx context.Context, access recordAccess, project Project, spaceName string, typeIDs []string,
	revision int64, input PanoramaMetricQueryInput,
) ([]panoramaQuerySource, map[string]string, error) {
	types, err := queryRows(ctx, access.tx, scanType, projectTypesQuery+`
		AND ($3::text[] IS NULL OR t.id=ANY($3::text[])) AND ($4::boolean OR cardinality(t.read_group_ids)=0 OR `+
		authzsql.ActivePermissionGroup(authzsql.Ref("t.tenant_id"), authzsql.Ref("t.project_id"), authzsql.Param(5), authzsql.GroupIDsColumn(authzsql.Table("t")))+`) ORDER BY t.position,t.id`,
		access.actor.TenantID, project.ID, typeIDs, access.admin, access.memberID())
	if err != nil {
		return nil, nil, err
	}
	sources := make([]panoramaQuerySource, 0, len(types))
	kinds, unavailable := make(map[string]string), make(map[string]bool)
	requested := panoramaMetricColumnIDs(input)
	for _, kind := range types {
		source := panoramaQuerySource{
			source: PanoramaViewSource{ProjectID: project.ID, TypeID: kind.ID}, access: access,
			project: project, spaceName: spaceName, typeName: kind.Name, configRevision: revision, isTask: kind.IsTask,
			typeUnrestricted: entityTypeUnrestricted(kind),
			overallSchedule:  kind.OverallSchedule, teamWorkloadEnabled: kind.ActionPolicy != nil && kind.ActionPolicy.TeamWorkload != nil,
		}
		if input.Object == "" {
			for _, field := range kind.Fields {
				if !slices.Contains(requested, field.ID) {
					continue
				}
				allowed, err := access.allowsField(ctx, Record{}, fieldDefinitionAccess(field).read, false)
				if err != nil {
					return nil, nil, err
				}
				fieldKind := panoramaFieldKind(field)
				if previous := kinds[field.ID]; !allowed || (previous != "" && previous != fieldKind) {
					unavailable[field.ID] = true
					continue
				}
				kinds[field.ID] = fieldKind
				source.mappings = append(source.mappings, panoramaQueryColumn{id: field.ID, field: field})
			}
		}
		sources = append(sources, source)
	}
	if input.Object != "" {
		return sources, panoramaMetricKinds(PanoramaView{}, sources, input), nil
	}
	for id := range unavailable {
		delete(kinds, id)
	}
	return sources, kinds, nil
}
