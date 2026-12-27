package server_test

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	viewsmodel "github.com/AsterLabsHQ/aster-server/internal/biz/views/model"
	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/internal/data/workitem"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/metricsfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
)

func TestMetricSnapshotPublicObjectAndFormulaProofsOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	must(t, schema.SeedDemo(ctx, db))
	definitions := newDefinitionTestService(db, newIdentityTestService(db))
	workItems := newWorkItemTestService(db)
	views := newViewsTestService(db)
	metricQueries := metricsfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	definitionActor := definitionActorForAPITest(t, admin)
	workItemActor := workItemActorForAPITest(t, admin)
	viewsActor := viewsActorForAPITest(t, admin)
	caller := metricsfixture.MemberSubjectCaller(viewsActor.Subject)
	definition := metricSnapshotNodeFlow()
	definition.Workflows[0].NodeFlow.Nodes[1].Restricted = true
	flowID := definition.Workflows[0].ID
	alternate := definition.Workflows[0]
	alternate.ID, alternate.Key, alternate.Name = "snapshot-alt", "snapshot-alt", "备用流程"
	definition.Workflows = append(definition.Workflows, alternate)
	definition.Types[0].WorkflowIDs = append(definition.Types[0].WorkflowIDs, alternate.ID)
	role := []string{"lead"}
	definition.Types[0].FieldBindings = append(definition.Types[0].FieldBindings,
		configmodel.ProjectFieldBinding{FieldID: "public-formula"}, configmodel.ProjectFieldBinding{FieldID: "restricted-formula"},
		configmodel.ProjectFieldBinding{FieldID: "restricted-input", ReadRoleIDs: role})
	boolFormula := func(id, source string) configmodel.ProjectField {
		return configmodel.ProjectField{ID: id, Key: id, Name: id, Kind: "formula",
			Formula: &configmodel.FormulaDefinition{ResultKind: "boolean", Expression: configmodel.FormulaExpression{Op: "field", FieldID: source}}}
	}
	definition.Fields = append(definition.Fields,
		boolFormula("public-formula", "extended"), boolFormula("restricted-formula", "restricted-input"),
		configmodel.ProjectField{ID: "restricted-input", Key: "restricted-input", Name: "私有输入", Kind: "boolean"})
	definition.Types = append(definition.Types,
		configmodel.ProjectWorkItemType{ID: "snapshot-task", Key: "snapshot-task", Name: "公开任务", IsTask: true},
		configmodel.ProjectWorkItemType{ID: "sealed-task", Key: "sealed-task", Name: "参与者任务", IsTask: true, Visibility: "participants"})
	measure := viewsmodel.PanoramaMetricMeasure{ID: "count", Operation: "count"}
	viewCount := viewsmodel.PanoramaMetricQueryInput{Measures: []viewsmodel.PanoramaMetricMeasure{measure}}
	for _, name := range []string{"intake", "build"} {
		definition.Types[0].DetailMetricCharts = append(definition.Types[0].DetailMetricCharts, configmodel.ProjectDetailMetricChart{
			Key: name, Name: name, UpdateMode: "snapshot", Query: viewCount, Display: viewsmodel.MetricChartDisplay{Type: "table"},
			Source: configmodel.ProjectDetailMetricSource{Kind: "node_subtasks", WorkflowID: flowID, NodeID: name},
		})
	}
	space, err := definitions.CreateSpace(ctx, definitionActor, "公共度量对象验证")
	must(t, err)

	project, err := createDefinedProject(ctx, definitions, definitionActor, configmodel.CreateProjectInput{Name: "公共快照对象", SpaceID: space.ID}, definition)
	must(t, err)
	create := func(input workitemmodel.CreateWorkItemInput) workitemmodel.Record {
		t.Helper()
		record, err := workItems.CreateWorkItem(ctx, workItemActor, project.ID, input, "")
		must(t, err)
		return record
	}
	parent := func(title, eligible string) workitemmodel.Record {
		return create(workitemmodel.CreateWorkItemInput{TypeID: "delivery", Title: title,
			Values:          map[string]json.RawMessage{"extended": json.RawMessage(eligible), "restricted-input": json.RawMessage("true")},
			RoleAssignments: map[string][]string{"lead": {admin.MemberID}, "developer": {admin.MemberID}}})
	}
	root, other := parent("公共公式选中", "true"), parent("公共公式排除", "false")
	task := func(title, typeID, ownerID, nodeID string) workitemmodel.Record {
		return create(workitemmodel.CreateWorkItemInput{Title: title, TypeID: typeID, OwnerID: ownerID, OwnerNodeID: nodeID})
	}
	contributor := task("纳入统计的公开任务", "snapshot-task", root.ID, "intake")
	nonContributor := task("不匹配图表筛选的公开任务", "snapshot-task", root.ID, "intake")
	task("纳入统计但不可公开的任务", "sealed-task", root.ID, "intake")
	task("纳入统计但父项不匹配的任务", "snapshot-task", other.ID, "intake")
	task("受限节点里的公开工作项", "snapshot-task", root.ID, "build")
	makeView := func(fieldID string) viewsmodel.SavedView {
		t.Helper()
		input := viewsmodel.ViewInput{Name: fieldID, TypeID: "delivery", Visibility: "shared", Mode: "metrics",
			Filter: &viewsmodel.RecordQueryFilter{FieldID: fieldID, Operator: "eq", Value: json.RawMessage("true")}}
		if fieldID == "restricted-formula" {
			input.CriteriaAudience = "project_administrators"
		}
		view, err := views.CreateView(ctx, viewsActor, project.ID, input)
		must(t, err)
		return view
	}
	view, privateFormulaView := makeView("public-formula"), makeView("restricted-formula")
	createChart := func(view viewsmodel.SavedView, name string, query viewsmodel.PanoramaMetricQueryInput) (viewsmodel.MetricChartRef, int64) {
		t.Helper()
		chart, err := views.CreateProjectViewMetricChart(ctx, viewsActor, project.ID, view.ID, viewsmodel.MetricChartInput{UpdateMode: "snapshot",
			Name: name, Query: query, Display: viewsmodel.MetricChartDisplay{Type: "table"}})
		must(t, err)
		return viewsmodel.MetricChartRef{Kind: "project_view", ProjectID: project.ID, ViewID: view.ID, ChartID: chart.ID}, chart.Revision
	}
	refresh := func(ref viewsmodel.MetricChartRef, revision int64) viewsmodel.MetricChartSnapshot {
		t.Helper()
		snapshot, err := views.RefreshMetricChartSnapshot(ctx, viewsActor, viewsmodel.MetricChartSnapshotRefreshInput{Chart: ref, ChartRevision: revision})
		must(t, err)
		if !snapshot.Available || snapshot.Result == nil {
			t.Fatalf("public snapshot %s returned no result: %+v", ref.ChartID, snapshot)
		}
		return snapshot
	}
	checkCount := func(snapshot viewsmodel.MetricChartSnapshot, count int64) {
		t.Helper()
		if len(snapshot.Result.Buckets) != 1 || snapshot.Result.Buckets[0].RowCount != count {
			t.Fatalf("unexpected public candidate count, want %d: %+v", count, snapshot.Result.Buckets)
		}
	}
	lifecycleRevision := func(recordID string) workitemmodel.WorkItemRevision {
		t.Helper()
		current, err := workItems.Record(ctx, workItemActor, project.ID, recordID)
		if err == nil {
			return current.WorkItemRevision
		}
		page, err := workItems.ArchivedRecords(ctx, workItemActor, project.ID, workitembiz.RecordPageQuery{})
		must(t, err)
		for _, item := range page.Items {
			if item.ID == recordID {
				return item.WorkItemRevision
			}
		}
		t.Fatalf("no lifecycle revision for %s", recordID)
		return ""
	}
	checkAvailability := func(snapshot viewsmodel.MetricChartSnapshot, want bool) {
		t.Helper()
		read, err := metricQueries.MetricChartSnapshot(ctx, caller, snapshot.ID)
		must(t, err)
		if read.Available != want || (read.Result != nil) != want {
			t.Fatalf("snapshot %s availability = %+v, want %t", snapshot.ID, read, want)
		}
	}
	plain, plainRevision := createChart(view, "按公共公式统计", viewCount)
	formulaSnapshot := refresh(plain, plainRevision)
	checkCount(formulaSnapshot, 1)
	protected, protectedRevision := createChart(privateFormulaView, "按受限公式统计", viewCount)
	_, err = views.RefreshMetricChartSnapshot(ctx, viewsActor, viewsmodel.MetricChartSnapshotRefreshInput{Chart: protected, ChartRevision: protectedRevision})
	requireMetricSnapshotError(t, err, http.StatusBadRequest, "metric_snapshot_requires_public_query")
	nodeFilter := viewsmodel.PanoramaMetricQueryInput{Object: "node", Dimensions: []viewsmodel.PanoramaMetricDimension{{Kind: "column", ColumnID: "name"}},
		Measures: []viewsmodel.PanoramaMetricMeasure{measure}}
	nodeRef, nodeRevision := createChart(view, "公共节点", nodeFilter)
	nodeSnapshot := refresh(nodeRef, nodeRevision)
	if len(nodeSnapshot.Result.Buckets) != len(definition.Workflows[0].NodeFlow.Nodes)-1 {
		t.Fatalf("node snapshot disclosed restricted node or ignored the public formula: %+v", nodeSnapshot.Result.Buckets)
	}
	for _, bucket := range nodeSnapshot.Result.Buckets {
		if bucket.RowCount != 1 || len(bucket.Keys) != 1 || bucket.Keys[0] == nil || *bucket.Keys[0] == "实施" {
			t.Fatalf("node snapshot contains unexpected bucket: %+v", bucket)
		}
	}
	subtaskQuery := viewsmodel.PanoramaMetricQueryInput{Object: "subtask", Measures: []viewsmodel.PanoramaMetricMeasure{measure},
		Filter: &viewsmodel.RecordQueryFilter{FieldID: "name", Operator: "contains", Value: json.RawMessage(`"纳入统计"`)}}
	subtaskRef, subtaskRevision := createChart(view, "公共子任务", subtaskQuery)
	subtaskSnapshot := refresh(subtaskRef, subtaskRevision)
	checkCount(subtaskSnapshot, 1)
	contributors := viewCount
	contributors.Object = "node_contributor"
	actorRef, actorRevision := createChart(view, "拒绝贡献人范围", contributors)
	_, err = views.RefreshMetricChartSnapshot(ctx, viewsActor, viewsmodel.MetricChartSnapshotRefreshInput{Chart: actorRef, ChartRevision: actorRevision})
	requireMetricSnapshotError(t, err, http.StatusBadRequest, "metric_snapshot_requires_public_query")

	detailCharts, err := metricQueries.RecordDetailMetricCharts(ctx, caller, project.ID, root.ID)
	must(t, err)
	if len(detailCharts) != 2 {
		t.Fatalf("expected both detail chart definitions: %+v", detailCharts)
	}
	for _, chart := range detailCharts {
		ref := viewsmodel.MetricChartRef{Kind: "work_item_type_detail", ProjectID: project.ID, RecordID: root.ID, ChartID: chart.ID}
		if chart.Name == "intake" {
			captured := refresh(ref, chart.Revision)
			checkCount(captured, 2)
			result, err := metricQueries.QueryRecordDetailMetricChart(ctx, caller, project.ID, root.ID, chart.ID)
			must(t, err)
			current, err := workItems.Record(ctx, workItemActor, project.ID, root.ID)
			must(t, err)
			if result.Snapshot == nil || result.Snapshot.ID != captured.ID || !result.RecordRevision.Valid() ||
				string(result.RecordRevision) != string(current.WorkItemRevision) || chart.UpdateMode != "snapshot" {
				t.Fatalf("detail chart lost snapshot mode or anchor context: %+v, %+v", chart, result)
			}
			export, err := metricQueries.ExportMetricChartCSV(ctx, caller, ref)
			must(t, err)
			if export.Count != 1 || string(export.CSV) != "row_count,metric:count\n2,2\n" {
				t.Fatalf("detail CSV did not use the anchor's frozen result: %q", export.CSV)
			}
			otherRef := ref
			otherRef.RecordID = other.ID
			_, err = metricQueries.ExportMetricChartCSV(ctx, caller, otherRef)
			requireMetricSnapshotError(t, err, http.StatusConflict, "metric_chart_snapshot_missing")
			_, err = metricQueries.QueryRecordDetailMetricChart(ctx, caller, project.ID, other.ID, chart.ID)
			requireMetricSnapshotError(t, err, http.StatusConflict, "metric_chart_snapshot_missing")
			_, err = metricQueries.DrilldownRecordDetailMetricChart(ctx, caller, project.ID, root.ID, chart.ID, metricsfixture.RecordDetailMetricChartDrilldownInput{
				DefinitionRevision: result.DefinitionRevision, ChartRevision: result.ChartRevision, RecordRevision: result.RecordRevision,
				Keys: []*string{}, MeasureID: "count",
			})
			requireMetricSnapshotError(t, err, http.StatusConflict, "metric_chart_snapshot_drilldown_unsupported")
		} else {
			_, err = views.RefreshMetricChartSnapshot(ctx, viewsActor, viewsmodel.MetricChartSnapshotRefreshInput{Chart: ref, ChartRevision: chart.Revision})
			requireMetricSnapshotError(t, err, http.StatusBadRequest, "metric_snapshot_requires_public_query")
		}
	}
	_, err = workItems.SetRecordArchived(ctx, workItemActor, project.ID, nonContributor.ID, lifecycleRevision(nonContributor.ID), true)
	must(t, err)
	checkAvailability(subtaskSnapshot, true)
	archived, err := workItems.SetRecordArchived(ctx, workItemActor, project.ID, contributor.ID, lifecycleRevision(contributor.ID), true)
	must(t, err)
	checkAvailability(subtaskSnapshot, true)
	checkCount(refresh(subtaskRef, subtaskRevision), 0)
	checkAvailability(nodeSnapshot, true)
	restored, err := workItems.SetRecordArchived(ctx, workItemActor, project.ID, archived.ID, lifecycleRevision(archived.ID), false)
	must(t, err)
	must(t, workItems.DeleteRecord(ctx, workItemActor, project.ID, restored.ID, lifecycleRevision(restored.ID)))
	checkAvailability(subtaskSnapshot, false)

	config, err := definitions.Config(ctx, definitionActor, project.ID)
	must(t, err)
	for _, workflowID := range []string{alternate.ID, flowID} {
		current, err := workItems.Record(ctx, workItemActor, project.ID, root.ID)
		must(t, err)
		input := workitembiz.RecordWorkflowMigrationInput{ExpectedConfigRevision: config.Revision,
			Records: []workitem.RecordWorkflowMigrationRecordInput{{RecordID: current.ID, ExpectedRevision: current.WorkItemRevision, TargetWorkflowID: workflowID}}}
		preview, err := workItems.PreviewRecordWorkflowMigration(ctx, workItemActor, project.ID, input)
		must(t, err)
		_, err = workItems.ApplyRecordWorkflowMigration(ctx, workItemActor, project.ID, input, preview.PreviewHash)
		must(t, err)
		checkAvailability(nodeSnapshot, false)
	}
	checkAvailability(formulaSnapshot, true)
	_, err = db.ExecContext(ctx, `UPDATE field_defs SET read_role_ids=ARRAY['lead']
		WHERE (tenant_id,project_id,type_id,id)=($1,$2,'delivery','extended')`, admin.TenantID, project.ID)
	must(t, err)
	checkAvailability(formulaSnapshot, false)
}

func metricSnapshotNodeFlow() configmodel.ProjectDefinition {
	return configmodel.ProjectDefinition{
		Revision: 1,
		Types: []configmodel.ProjectWorkItemType{{ID: "delivery", Key: "delivery", Name: "交付事项",
			FieldBindings: []configmodel.ProjectFieldBinding{{FieldID: "extended"}, {FieldID: "evidence"}},
			RoleIDs:       []string{"lead", "developer", "qa"}, WorkflowIDs: []string{"delivery-flow"}, DefaultWorkflowID: "delivery-flow"}},
		Fields: []configmodel.ProjectField{
			{ID: "extended", Key: "extended", Name: "需要完整验证", Kind: "boolean"},
			{ID: "evidence", Key: "evidence", Name: "验证记录", Kind: "text"},
			{ID: "unbound", Key: "unbound", Name: "未绑定字段", Kind: "boolean"},
		},
		Roles: []configmodel.ProjectRoleDefinition{
			{ID: "lead", Key: "lead", Name: "负责人"}, {ID: "developer", Key: "developer", Name: "实施人"},
			{ID: "qa", Key: "qa", Name: "验证人", Multiple: true}, {ID: "unbound-role", Key: "unbound-role", Name: "外部角色"},
		},
		Workflows: []configmodel.ProjectWorkflow{{ID: "delivery-flow", Key: "delivery-flow", Name: "分支交付", InitialStatusID: "draft", Statuses: []configmodel.WorkflowStatus{
			{ID: "draft", Name: "待开始", Category: "todo"}, {ID: "building", Name: "处理中", Category: "in_progress"}, {ID: "released", Name: "已交付", Category: "done"},
		}, NodeFlow: &configmodel.ProjectNodeFlow{
			StartNodeID: "intake", InProgressStatusID: "building", CompletedStatusID: "released",
			Nodes: []configmodel.ProjectWorkflowNode{
				{ID: "intake", Name: "受理", Completion: "any", RoleIDs: []string{"lead"}, FormID: "routing-form"},
				{ID: "build", Name: "实施", Completion: "any", RoleIDs: []string{"developer"}},
				{ID: "verify", Name: "完整验证", Completion: "all", RoleIDs: []string{"qa"}, FormID: "verification-form"},
				{ID: "quick", Name: "快速检查", Completion: "any", RoleIDs: []string{"qa"}},
				{ID: "ship", Name: "交付", Completion: "any", RoleIDs: []string{"lead"}, ReturnToNodeIDs: []string{"intake", "quick"}},
			},
			Edges: []configmodel.ProjectNodeEdge{
				{From: "intake", To: "build"},
				{From: "intake", To: "verify", Condition: &configmodel.ProjectNodeCondition{FieldID: "extended", Equals: json.RawMessage("true")}},
				{From: "intake", To: "quick", Otherwise: true},
				{From: "build", To: "ship"}, {From: "verify", To: "ship"}, {From: "quick", To: "ship"},
			},
		}}},
		Forms: []configmodel.ProjectForm{
			{ID: "routing-form", Key: "routing-form", Name: "选择验证路径", TypeID: "delivery", Context: "transition", Fields: []configmodel.ProjectFormField{{FieldID: "extended", Required: true}}},
			{ID: "verification-form", Key: "verification-form", Name: "提交验证记录", TypeID: "delivery", Context: "transition", Fields: []configmodel.ProjectFormField{{FieldID: "evidence", Required: true}}},
		},
	}
}

func requireMetricSnapshotError(t *testing.T, err error, status int, code string) {
	t.Helper()
	if issue, ok := errs.As(err); !ok || issue.Code != code || issue.Status != status {
		t.Fatalf("expected %d %s, got %v", status, code, err)
	}
}
