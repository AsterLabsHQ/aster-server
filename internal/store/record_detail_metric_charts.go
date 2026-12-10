package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"

	"ones.local/backend/internal/definitionkit/configengine"
	"ones.local/backend/internal/platform/validate"
)

type recordDetailMetricContext struct {
	access             recordAccess
	holidays           RegionalHolidayReader
	project            Project
	spaceName          string
	record             Record
	definition         ProjectDefinition
	definitionRevision int64
	kind               ProjectWorkItemType
	chartIDs           map[string]string
}

type recordDetailMetricScope struct {
	ProjectID, RecordID, TypeID string
	Source                      ProjectDetailMetricSource
	FlowRevision, WorkflowEpoch int64
}

func loadRecordDetailMetricContext(ctx context.Context, tx *sql.Tx, holidays RegionalHolidayReader, actor Principal, projectID, recordID string) (recordDetailMetricContext, error) {
	configRevision, admin, err := projectRecordReadAccess(ctx, tx, actor, projectID)
	if err != nil {
		return recordDetailMetricContext{}, err
	}
	access := newRecordAccess(tx, actor, projectID)
	access.admin = admin
	if err := access.requireRecordVisibility(ctx, recordID, true); err != nil {
		return recordDetailMetricContext{}, err
	}
	record, err := findRecord(ctx, tx, actor.TenantID, projectID, recordID)
	if err != nil {
		return recordDetailMetricContext{}, err
	}
	revision, err := currentProjectDefinitionRevision(ctx, tx, actor.TenantID, projectID, configRevision)
	if err != nil {
		return recordDetailMetricContext{}, err
	}
	definition, err := loadProjectDefinition(ctx, tx, actor.TenantID, projectID, revision)
	if err != nil {
		return recordDetailMetricContext{}, err
	}
	// Old records can outlive a disabled type, so do not use creation gates.
	kind, err := configuredProjectType(definition, record.TypeID)
	if err != nil {
		return recordDetailMetricContext{}, metricChartNotFound()
	}
	project, spaceName, editor, err := projectViewMetricProject(ctx, access)
	if err != nil {
		return recordDetailMetricContext{}, err
	}
	access.projectEditor = editor
	ids, err := loadProjectDetailMetricChartIDs(ctx, tx, actor.TenantID, projectID, kind.ID)
	if err != nil {
		return recordDetailMetricContext{}, err
	}
	return recordDetailMetricContext{access: access, holidays: holidays, project: project, spaceName: spaceName,
		record: record, definition: definition, definitionRevision: revision, kind: kind, chartIDs: ids}, nil
}

func (detail recordDetailMetricContext) findChart(chartID string) (ProjectDetailMetricChart, error) {
	for _, chart := range detail.kind.DetailMetricCharts {
		if detail.chartIDs[chart.Key] == chartID {
			return chart, nil
		}
	}
	return ProjectDetailMetricChart{}, metricChartNotFound()
}

func (detail recordDetailMetricContext) prepareChart(ctx context.Context, chart ProjectDetailMetricChart) (panoramaMetricPlan, MetricChartDisplay, error) {
	plan, err := newPanoramaMetricPlan(chart.Query)
	if err != nil {
		return panoramaMetricPlan{}, MetricChartDisplay{}, recordDetailMetricChartQueryError(err)
	}
	plan.holidays = detail.holidays
	if plan.input.Object != "" {
		return panoramaMetricPlan{}, MetricChartDisplay{}, recordDetailMetricUnavailable()
	}
	allowedTypes, err := configengine.ProjectDetailMetricSourceTypeIDs(detail.definition, detail.kind, chart.Source)
	if err != nil {
		return panoramaMetricPlan{}, MetricChartDisplay{}, recordDetailMetricUnavailable()
	}
	scope, err := detail.sourceScope(ctx, chart.Source)
	if err != nil {
		return panoramaMetricPlan{}, MetricChartDisplay{}, err
	}
	sources, kinds, err := loadProjectMetricSources(ctx, detail.access, detail.project, detail.spaceName, validate.SliceOrEmpty(allowedTypes), detail.definitionRevision, plan.input)
	if err != nil {
		return panoramaMetricPlan{}, MetricChartDisplay{}, err
	}
	if len(sources) == 0 && (chart.Source.TypeID != "" || chart.Source.Kind == projectDetailMetricRelation) {
		return panoramaMetricPlan{}, MetricChartDisplay{}, recordDetailMetricUnavailable()
	}
	for i := range sources {
		sources[i].detailMetricScope = &scope
	}
	if err := plan.resolveSources(ctx, detail.access.tx, detail.access.actor, detail.project.SpaceID, sources, kinds); err != nil {
		return panoramaMetricPlan{}, MetricChartDisplay{}, recordDetailMetricChartQueryError(err)
	}
	display, err := configengine.NormalizeMetricChartDisplay(chart.Display, plan.input)
	if err != nil {
		return panoramaMetricPlan{}, MetricChartDisplay{}, recordDetailMetricChartQueryError(err)
	}
	encoded, err := json.Marshal(scope)
	if err != nil {
		return panoramaMetricPlan{}, MetricChartDisplay{}, err
	}
	plan.detailMetricScope, plan.sourceState = &scope, recordQueryChecksum(encoded)
	plan.permissionFiltered = !detail.access.admin
	return plan, display, nil
}

func (detail recordDetailMetricContext) sourceScope(ctx context.Context, source ProjectDetailMetricSource) (recordDetailMetricScope, error) {
	scope := recordDetailMetricScope{ProjectID: detail.project.ID, RecordID: detail.record.ID,
		TypeID: detail.kind.ID, Source: source}
	if source.Kind != projectDetailMetricNodeSubtasks {
		return scope, nil
	}
	var pinnedFlow string
	err := detail.access.tx.QueryRowContext(ctx, `SELECT r.flow_key,r.flow_config_revision,`+recordWorkflowEpochForRecordSQL+`
		FROM records r WHERE (r.tenant_id,r.project_id,r.id)=($1,$2,$3)`, detail.access.actor.TenantID, scope.ProjectID, scope.RecordID).
		Scan(&pinnedFlow, &scope.FlowRevision, &scope.WorkflowEpoch)
	if err != nil {
		return recordDetailMetricScope{}, err
	}
	if pinnedFlow != source.WorkflowID {
		return recordDetailMetricScope{}, recordDetailMetricUnavailable()
	}
	if err := validateRecordTaskOwnerNode(ctx, detail.access, detail.record, source.NodeID, false); err != nil {
		var domain *Error
		if errors.As(err, &domain) && domain.Code == "record_node_task_not_found" {
			return recordDetailMetricScope{}, recordDetailMetricUnavailable()
		}
		return recordDetailMetricScope{}, err
	}
	return scope, nil
}

func (scope recordDetailMetricScope) addRecordCriteria(query *recordQueryStatement) {
	switch scope.Source.Kind {
	case projectDetailMetricHierarchyChildren:
		query.predicates = append(query.predicates, `EXISTS (SELECT 1 FROM record_links child
			WHERE (child.tenant_id,child.project_id,child.source_id,child.target_id)=(r.tenant_id,r.project_id,`+query.bind(scope.RecordID)+`,r.id)
			AND child.hierarchy)`)
	case projectDetailMetricRelation:
		sourceAlias, targetAlias, anchorColumn := "anchor", "r", "source_id"
		if scope.Source.Direction == "reverse" {
			sourceAlias, targetAlias, anchorColumn = "r", "anchor", "target_id"
		}
		links := parameterizedRecordLinkReadFrom(sourceAlias, targetAlias, anchorColumn, recordLinkReadParameters{
			tenant: query.tenantParam, project: query.projectParam, member: query.memberExpr(), admin: query.adminParam, anchor: query.bind(scope.RecordID),
		})
		query.predicates = append(query.predicates, `r.id IN (SELECT r.id`+links+` AND l.relation_id COLLATE "C"=`+query.bind(scope.Source.RelationID)+`)`)
	case projectDetailMetricNodeSubtasks:
		tasks := parameterizedVisibleRecordNodeTasksSQL(query.tenantParam, query.projectParam, query.bind(scope.RecordID),
			query.bind(scope.Source.NodeID), query.memberExpr(), query.adminParam)
		query.predicates = append(query.predicates, `r.id IN (SELECT task.id `+tasks+`)`)
	}
}

func recordDetailMetricUnavailable() error {
	return conflict("metric_chart_unavailable", "工作项详情图表的部分查询配置已不可用")
}

func recordDetailMetricChartQueryError(err error) error {
	err = panoramaMetricChartQueryError(err)
	var domain *Error
	if errors.As(err, &domain) && domain.Code == "metric_chart_unavailable" {
		return recordDetailMetricUnavailable()
	}
	return err
}
