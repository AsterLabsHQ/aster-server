package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"strings"
)

type projectViewMetricCriteria struct {
	view       SavedView
	formulaIDs *[]string
}

func validateProjectViewMetricQuery(ctx context.Context, tx *sql.Tx, actor Principal, projectID string,
	view SavedView, query PanoramaMetricQueryInput,
) error {
	_, err := prepareProjectViewMetricPlan(ctx, tx, actor, projectID, view, query, false)
	return err
}

func evaluateProjectViewMetricChart(ctx context.Context, tx *sql.Tx, actor Principal, projectID string,
	view SavedView, chart MetricChart,
) (PanoramaMetricResult, error) {
	plan, err := prepareProjectViewMetricPlan(ctx, tx, actor, projectID, view, *chart.Query, true)
	if err != nil {
		return PanoramaMetricResult{}, projectViewMetricChartQueryError(err)
	}
	display, err := normalizeMetricChartDisplay(*chart.Display, plan.input)
	if err != nil {
		return PanoramaMetricResult{}, projectViewMetricChartQueryError(err)
	}
	result, err := queryPreparedPanoramaMetrics(ctx, tx, actor, view.Revision, plan)
	if err != nil {
		return PanoramaMetricResult{}, projectViewMetricChartQueryError(err)
	}
	if err := applyMetricChartDisplay(display, &result); err != nil {
		return PanoramaMetricResult{}, projectViewMetricChartQueryError(err)
	}
	result.ChartRevision = chart.Revision
	return result, nil
}

func drilldownProjectViewMetricChart(ctx context.Context, tx *sql.Tx, actor Principal, projectID string,
	view SavedView, chart MetricChart, input PanoramaMetricDrilldownInput,
) (PanoramaMetricDrilldownPage, error) {
	if err := normalizePanoramaMetricDrilldown(&input, view.ID, true); err != nil {
		return PanoramaMetricDrilldownPage{}, err
	}
	if input.ViewRevision != view.Revision {
		return PanoramaMetricDrilldownPage{}, conflict("stale_view_revision", "视图已更改，请刷新后重试")
	}
	if input.ChartRevision != chart.Revision {
		return PanoramaMetricDrilldownPage{}, staleMetricChartRevision()
	}
	plan, err := prepareProjectViewMetricPlan(ctx, tx, actor, projectID, view, *chart.Query, true)
	if err != nil {
		return PanoramaMetricDrilldownPage{}, projectViewMetricChartQueryError(err)
	}
	if _, err := normalizeMetricChartDisplay(*chart.Display, plan.input); err != nil {
		return PanoramaMetricDrilldownPage{}, projectViewMetricChartQueryError(err)
	}
	order := recordQueryTitleAsc
	if view.Descending {
		order = recordQueryTitleDesc
	}
	page, err := queryPanoramaMetricDrilldown(ctx, tx, actor,
		PanoramaView{ID: view.ID, PanoramaViewInput: PanoramaViewInput{Revision: view.Revision, Sort: order}}, chart.ID, plan, input)
	return page, projectViewMetricChartQueryError(err)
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

func prepareProjectViewMetricPlan(ctx context.Context, tx *sql.Tx, actor Principal, projectID string,
	view SavedView, input PanoramaMetricQueryInput, execute bool,
) (panoramaMetricPlan, error) {
	plan, err := newPanoramaMetricPlan(input)
	if err != nil {
		return panoramaMetricPlan{}, err
	}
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
	if actor.IsApplication() && plan.input.Object != "" {
		_, usesActualMinutes := plan.columns[panoramaMetricActualMinutes]
		if usesActualMinutes || panoramaMetricByContributor(plan.input.Object) {
			return panoramaMetricPlan{}, applicationOperationForbidden()
		}
	}
	// Formula ordering is a presentation preference. Membership still uses
	// the same native conditions and bounded formula operands as the view.
	view.FormulaSort = nil
	state := []any{projectID, revision}
	for i := range plan.sources {
		source := &plan.sources[i]
		source.projectViewCriteria = &projectViewMetricCriteria{view: view}
		query := newRecordQueryStatement(access)
		query.allowFormulaCriteria = true
		if err := source.addRecordCriteria(ctx, query, RecordQueryInput{Search: plan.input.Search}); err != nil {
			return panoramaMetricPlan{}, err
		}
		state = append(state, query.businessLineDirectoryRevision)
		if execute && query.formulaPlan != nil {
			if plan.input.Object == "" && plan.input.Filter != nil {
				// The same chart predicate can narrow the candidate set before
				// loading native formula operands. Object filters run on children.
				ids := collectRecordFilterFields(*plan.input.Filter, nil)
				projection := panoramaMappedRecordColumns(*source, ids, plan.columns, query.bind)
				predicate, err := panoramaMetricFilter(plan.input.Filter, plan.columns, query.bind)
				if err != nil {
					return panoramaMetricPlan{}, err
				}
				query.predicates = append(query.predicates,
					"EXISTS (SELECT 1 FROM LATERAL ("+projection+") AS mapped WHERE "+predicate+")")
			}
			ids, err := query.formulaRecordIDs(ctx, access, recordQueryOrderFor(recordQueryCreatedDesc, SavedView{}))
			if err != nil {
				return panoramaMetricPlan{}, err
			}
			ids = sliceOrEmpty(ids)
			source.projectViewCriteria.formulaIDs = &ids
			state = append(state, recordQueryChecksum([]byte(strings.Join(ids, "\n"))))
		}
	}
	encoded, err := json.Marshal(state)
	if err != nil {
		return panoramaMetricPlan{}, err
	}
	plan.projectViewState = recordQueryChecksum(encoded)
	return plan, nil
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
	types, err := queryRows(ctx, access.tx, scanType, projectTypesQuery+`
		AND ($3::text='' OR t.id=$3) AND ($4::boolean OR cardinality(t.read_group_ids)=0 OR `+
		activePermissionGroupSQL("t.tenant_id", "t.project_id", "$5", "t.read_group_ids")+`) ORDER BY t.position,t.id`,
		access.actor.TenantID, project.ID, typeID, access.admin, access.memberID())
	if err != nil {
		return nil, nil, err
	}
	if len(types) == 0 && typeID != "" {
		return nil, nil, conflict("metric_chart_unavailable", "视图的工作项类型已不可用")
	}
	sources := make([]panoramaQuerySource, 0, len(types))
	kinds, unavailable := make(map[string]string), make(map[string]bool)
	requested := panoramaMetricColumnIDs(input)
	for _, kind := range types {
		source := panoramaQuerySource{
			source: PanoramaViewSource{ProjectID: project.ID, TypeID: kind.ID}, access: access,
			project: project, spaceName: spaceName, typeName: kind.Name, configRevision: revision, isTask: kind.IsTask,
			overallSchedule: kind.OverallSchedule, teamWorkloadEnabled: kind.ActionPolicy != nil && kind.ActionPolicy.TeamWorkload != nil,
		}
		if input.Object == "" {
			for _, field := range kind.Fields {
				if !slices.Contains(requested, field.ID) {
					continue
				}
				allowed, err := access.allowsField(ctx, Record{}, recordFieldGrant{roles: field.ReadRoleIDs, groups: field.ReadGroupIDs}, false)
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
