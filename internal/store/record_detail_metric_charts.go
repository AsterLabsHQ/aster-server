package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"

	"ones.local/backend/internal/authzsql"
)

type RecordDetailMetricChartResult struct {
	Snapshot           *MetricChartSnapshotSummary `json:"snapshot,omitempty"`
	DefinitionRevision int64                       `json:"definitionRevision"`
	RecordRevision     WorkItemRevision            `json:"recordRevision"`
	ChartRevision      int64                       `json:"chartRevision"`
	Buckets            []PanoramaMetricBucket      `json:"buckets"`
	Pivot              *MetricChartPivotResult     `json:"pivot,omitempty"`
	PermissionFiltered bool                        `json:"permissionFiltered,omitempty"`
}

type RecordDetailMetricChartDrilldownInput struct {
	Keys               []*string        `json:"keys"`
	MeasureID          string           `json:"measureId"`
	DefinitionRevision int64            `json:"definitionRevision"`
	RecordRevision     WorkItemRevision `json:"recordRevision"`
	ChartRevision      int64            `json:"chartRevision"`
	Limit              int              `json:"limit,omitempty"`
	Cursor             string           `json:"cursor,omitempty"`
}

type RecordDetailMetricChartDrilldownPage struct {
	Items              []PanoramaMetricDrilldownItem `json:"items"`
	DefinitionRevision int64                         `json:"definitionRevision"`
	RecordRevision     WorkItemRevision              `json:"recordRevision"`
	ChartRevision      int64                         `json:"chartRevision"`
	NextCursor         string                        `json:"nextCursor,omitempty"`
	PermissionFiltered bool                          `json:"permissionFiltered,omitempty"`
}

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

func (s *Store) RecordDetailMetricCharts(ctx context.Context, actor Principal, projectID, recordID string) ([]MetricChart, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	detail, err := loadRecordDetailMetricContext(ctx, tx, s.regionalHolidays, actor, projectID, recordID)
	if err != nil {
		return nil, err
	}
	charts := make([]MetricChart, 0, len(detail.kind.DetailMetricCharts))
	for _, definition := range detail.kind.DetailMetricCharts {
		id := detail.chartIDs[definition.Key]
		if id == "" {
			return nil, fmt.Errorf("published detail metric chart %q has no assigned ID", definition.Key)
		}
		chart := MetricChart{ID: id, Name: definition.Name, Owner: MetricChartOwner{
			Kind: metricChartDetailOwner, ID: detail.record.TypeID, ProjectID: projectID,
		}, Revision: detail.definitionRevision, UpdateMode: definition.UpdateMode}
		_, display, err := detail.prepareChart(ctx, definition)
		if err != nil {
			var domain *Error
			if !errors.As(err, &domain) || domain.Code != "metric_chart_unavailable" {
				return nil, err
			}
		} else {
			chart.Available, chart.Display = true, &display
		}
		charts = append(charts, chart)
	}
	return charts, tx.Commit()
}

func (s *Store) QueryRecordDetailMetricChart(ctx context.Context, actor Principal, projectID, recordID, chartID string) (RecordDetailMetricChartResult, error) {
	if !ValidMetricChartID(chartID) {
		return RecordDetailMetricChartResult{}, invalid("invalid_metric_chart", "请选择有效的指标图表")
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return RecordDetailMetricChartResult{}, err
	}
	defer tx.Rollback()
	detail, err := loadRecordDetailMetricContext(ctx, tx, s.regionalHolidays, actor, projectID, recordID)
	if err != nil {
		return RecordDetailMetricChartResult{}, err
	}
	chart, err := detail.findChart(chartID)
	if err != nil {
		return RecordDetailMetricChartResult{}, err
	}
	result, err := detail.evaluateChart(ctx, chartID, chart)
	if err != nil {
		return RecordDetailMetricChartResult{}, err
	}
	return result, tx.Commit()
}

func (detail recordDetailMetricContext) evaluateChart(ctx context.Context, chartID string, chart ProjectDetailMetricChart) (RecordDetailMetricChartResult, error) {
	revision, err := detail.access.workItemRevision(ctx, detail.record.ID, authzsql.Active)
	if err != nil {
		return RecordDetailMetricChartResult{}, err
	}
	if chart.UpdateMode == metricChartSnapshotMode {
		snapshot, err := queryLatestMetricSnapshot(ctx, detail.access.tx, detail.access.actor,
			MetricChartRef{Kind: metricChartDetailOwner, ProjectID: detail.project.ID, RecordID: detail.record.ID, ChartID: chartID})
		if err != nil {
			return RecordDetailMetricChartResult{}, err
		}
		return RecordDetailMetricChartResult{DefinitionRevision: detail.definitionRevision, RecordRevision: revision,
			ChartRevision: detail.definitionRevision, Buckets: snapshot.Result.Buckets, Pivot: snapshot.Result.Pivot,
			Snapshot: &snapshot.MetricChartSnapshotSummary, PermissionFiltered: true}, nil
	}
	plan, display, err := detail.prepareChart(ctx, chart)
	if err != nil {
		return RecordDetailMetricChartResult{}, err
	}
	metric, err := queryPreparedPanoramaMetrics(ctx, detail.access.tx, detail.access.actor, detail.definitionRevision, plan)
	if err != nil {
		return RecordDetailMetricChartResult{}, recordDetailMetricChartQueryError(err)
	}
	if err := applyMetricChartDisplay(display, &metric); err != nil {
		return RecordDetailMetricChartResult{}, recordDetailMetricChartQueryError(err)
	}
	return RecordDetailMetricChartResult{DefinitionRevision: detail.definitionRevision, RecordRevision: revision,
		ChartRevision: detail.definitionRevision, Buckets: metric.Buckets, Pivot: metric.Pivot, PermissionFiltered: metric.PermissionFiltered}, nil
}

func (s *Store) DrilldownRecordDetailMetricChart(ctx context.Context, actor Principal, projectID, recordID, chartID string,
	input RecordDetailMetricChartDrilldownInput,
) (RecordDetailMetricChartDrilldownPage, error) {
	if !ValidMetricChartID(chartID) || !input.RecordRevision.Valid() {
		return RecordDetailMetricChartDrilldownPage{}, invalidPanoramaMetricDrilldown("请选择有效的图表和工作项修订号")
	}
	query := metricDrilldownInput[int64]{Keys: input.Keys, MeasureID: input.MeasureID, ViewRevision: input.DefinitionRevision,
		ChartRevision: input.ChartRevision, Limit: input.Limit, Cursor: input.Cursor}
	if err := normalizeNumericMetricDrilldown(&query, recordID, true); err != nil {
		return RecordDetailMetricChartDrilldownPage{}, err
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return RecordDetailMetricChartDrilldownPage{}, err
	}
	defer tx.Rollback()
	detail, err := loadRecordDetailMetricContext(ctx, tx, s.regionalHolidays, actor, projectID, recordID)
	if err != nil {
		return RecordDetailMetricChartDrilldownPage{}, err
	}
	chart, err := detail.findChart(chartID)
	if err != nil {
		return RecordDetailMetricChartDrilldownPage{}, err
	}
	if input.DefinitionRevision != detail.definitionRevision {
		return RecordDetailMetricChartDrilldownPage{}, conflict("stale_definition_revision", "项目定义已更新，请重新查询图表")
	}
	revision, err := detail.access.workItemRevision(ctx, detail.record.ID, authzsql.Active)
	if err != nil {
		return RecordDetailMetricChartDrilldownPage{}, err
	}
	if input.RecordRevision != revision {
		return RecordDetailMetricChartDrilldownPage{}, conflict("stale_revision", "工作项已更新，请重新查询图表")
	}
	if input.ChartRevision != detail.definitionRevision {
		return RecordDetailMetricChartDrilldownPage{}, staleMetricChartRevision()
	}
	if chart.UpdateMode == metricChartSnapshotMode {
		return RecordDetailMetricChartDrilldownPage{}, metricChartSnapshotDrilldownUnsupported()
	}
	plan, _, err := detail.prepareChart(ctx, chart)
	if err != nil {
		return RecordDetailMetricChartDrilldownPage{}, err
	}
	plan.sourceState = recordQueryChecksum([]byte(plan.sourceState + ":" + string(revision)))
	owner := numericMetricDrilldownHost{ID: detail.record.ID, Revision: detail.definitionRevision, Sort: recordQueryCreatedDesc}
	page, err := queryNumericMetricDrilldown(ctx, tx, actor, owner, chartID, plan, query)
	if err != nil {
		return RecordDetailMetricChartDrilldownPage{}, recordDetailMetricChartQueryError(err)
	}
	return RecordDetailMetricChartDrilldownPage{Items: page.Items, DefinitionRevision: detail.definitionRevision, RecordRevision: revision,
		ChartRevision: detail.definitionRevision, NextCursor: page.NextCursor, PermissionFiltered: page.PermissionFiltered}, tx.Commit()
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
	allowedTypes, err := projectDetailMetricSourceTypeIDs(detail.definition, detail.kind, chart.Source)
	if err != nil {
		return panoramaMetricPlan{}, MetricChartDisplay{}, recordDetailMetricUnavailable()
	}
	scope, err := detail.sourceScope(ctx, chart.Source)
	if err != nil {
		return panoramaMetricPlan{}, MetricChartDisplay{}, err
	}
	sources, kinds, err := loadProjectMetricSources(ctx, detail.access, detail.project, detail.spaceName, sliceOrEmpty(allowedTypes), detail.definitionRevision, plan.input)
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
	display, err := normalizeMetricChartDisplay(chart.Display, plan.input)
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
