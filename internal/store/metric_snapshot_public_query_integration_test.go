package store_test

import (
	"encoding/json"
	"net/http"
	"testing"

	"ones.local/backend/internal/store"
	"ones.local/backend/internal/testworld/metricsfixture"
)

func TestMetricSnapshotPublicObjectAndFormulaProofsOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := newDefinitionTestStore(db)
	admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	definition := nodeFlowConfiguration()
	definition.Workflows[0].NodeFlow.Nodes[1].Restricted = true
	flowID := definition.Workflows[0].ID
	alternate := definition.Workflows[0]
	alternate.ID, alternate.Key, alternate.Name = "snapshot-alt", "snapshot-alt", "备用流程"
	definition.Workflows = append(definition.Workflows, alternate)
	definition.Types[0].WorkflowIDs = append(definition.Types[0].WorkflowIDs, alternate.ID)
	role := []string{"lead"}
	definition.Types[0].FieldBindings = append(definition.Types[0].FieldBindings,
		store.ProjectFieldBinding{FieldID: "public-formula"}, store.ProjectFieldBinding{FieldID: "restricted-formula"},
		store.ProjectFieldBinding{FieldID: "restricted-input", ReadRoleIDs: role})
	boolFormula := func(id, source string) store.ProjectField {
		return store.ProjectField{ID: id, Key: id, Name: id, Kind: "formula",
			Formula: &store.FormulaDefinition{ResultKind: "boolean", Expression: store.FormulaExpression{Op: "field", FieldID: source}}}
	}
	definition.Fields = append(definition.Fields,
		boolFormula("public-formula", "extended"), boolFormula("restricted-formula", "restricted-input"),
		store.ProjectField{ID: "restricted-input", Key: "restricted-input", Name: "私有输入", Kind: "boolean"})
	definition.Types = append(definition.Types,
		store.ProjectWorkItemType{ID: "snapshot-task", Key: "snapshot-task", Name: "公开任务", IsTask: true},
		store.ProjectWorkItemType{ID: "sealed-task", Key: "sealed-task", Name: "参与者任务", IsTask: true, Visibility: "participants"})
	measure := store.PanoramaMetricMeasure{ID: "count", Operation: "count"}
	viewCount := store.PanoramaMetricQueryInput{Measures: []store.PanoramaMetricMeasure{measure}}
	for _, name := range []string{"intake", "build"} {
		definition.Types[0].DetailMetricCharts = append(definition.Types[0].DetailMetricCharts, store.ProjectDetailMetricChart{
			Key: name, Name: name, UpdateMode: "snapshot", Query: viewCount, Display: store.MetricChartDisplay{Type: "table"},
			Source: store.ProjectDetailMetricSource{Kind: "node_subtasks", WorkflowID: flowID, NodeID: name},
		})
	}
	space, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(admin), "公共度量对象验证")
	must(t, err)
	release := publishDefinitionFixture(t, repo, admin, space.ID, definition)
	project, err := createProjectFromDefinition(ctx, repo, admin, store.CreateProjectInput{Name: "公共快照对象", SpaceID: space.ID}, release.Revision)
	must(t, err)
	create := func(input store.CreateRecordInput) store.Record {
		t.Helper()
		record, err := createRecordForTest(repo, ctx, admin, project.ID, input, "")
		must(t, err)
		return record
	}
	parent := func(title, eligible string) store.Record {
		return create(store.CreateRecordInput{TypeID: "delivery", Title: title,
			Values:          map[string]json.RawMessage{"extended": json.RawMessage(eligible), "restricted-input": json.RawMessage("true")},
			RoleAssignments: map[string][]string{"lead": {admin.MemberID}, "developer": {admin.MemberID}}})
	}
	root, other := parent("公共公式选中", "true"), parent("公共公式排除", "false")
	task := func(title, typeID, ownerID, nodeID string) store.Record {
		return create(store.CreateRecordInput{Title: title, TypeID: typeID, OwnerID: ownerID, OwnerNodeID: nodeID})
	}
	contributor := task("纳入统计的公开任务", "snapshot-task", root.ID, "intake")
	nonContributor := task("不匹配图表筛选的公开任务", "snapshot-task", root.ID, "intake")
	task("纳入统计但不可公开的任务", "sealed-task", root.ID, "intake")
	task("纳入统计但父项不匹配的任务", "snapshot-task", other.ID, "intake")
	task("受限节点里的公开工作项", "snapshot-task", root.ID, "build")
	makeView := func(fieldID string) store.SavedView {
		t.Helper()
		input := store.ViewInput{Name: fieldID, TypeID: "delivery", Visibility: "shared", Mode: "metrics",
			Filter: &store.RecordQueryFilter{FieldID: fieldID, Operator: "eq", Value: json.RawMessage("true")}}
		if fieldID == "restricted-formula" {
			input.CriteriaAudience = "project_administrators"
		}
		view, err := viewsServiceForTest(repo).CreateView(ctx, viewsActorForTest(admin), project.ID, input)
		must(t, err)
		return view
	}
	view, privateFormulaView := makeView("public-formula"), makeView("restricted-formula")
	createChart := func(view store.SavedView, name string, query store.PanoramaMetricQueryInput) (store.MetricChartRef, int64) {
		t.Helper()
		chart, err := viewsServiceForTest(repo).CreateProjectViewMetricChart(ctx, viewsActorForTest(admin), project.ID, view.ID, store.MetricChartInput{UpdateMode: "snapshot",
			Name: name, Query: query, Display: store.MetricChartDisplay{Type: "table"}})
		must(t, err)
		return store.MetricChartRef{Kind: "project_view", ProjectID: project.ID, ViewID: view.ID, ChartID: chart.ID}, chart.Revision
	}
	refresh := func(ref store.MetricChartRef, revision int64) store.MetricChartSnapshot {
		t.Helper()
		snapshot, err := viewsServiceForTest(repo).RefreshMetricChartSnapshot(ctx, viewsActorForTest(admin), store.MetricChartSnapshotRefreshInput{Chart: ref, ChartRevision: revision})
		must(t, err)
		if !snapshot.Available || snapshot.Result == nil {
			t.Fatalf("public snapshot %s returned no result: %+v", ref.ChartID, snapshot)
		}
		return snapshot
	}
	checkCount := func(snapshot store.MetricChartSnapshot, count int64) {
		t.Helper()
		if len(snapshot.Result.Buckets) != 1 || snapshot.Result.Buckets[0].RowCount != count {
			t.Fatalf("unexpected public candidate count, want %d: %+v", count, snapshot.Result.Buckets)
		}
	}
	checkAvailability := func(snapshot store.MetricChartSnapshot, want bool) {
		t.Helper()
		read, err := metricChartSnapshot(repo, ctx, admin, snapshot.ID)
		must(t, err)
		if read.Available != want || (read.Result != nil) != want {
			t.Fatalf("snapshot %s availability = %+v, want %t", snapshot.ID, read, want)
		}
	}
	plain, plainRevision := createChart(view, "按公共公式统计", viewCount)
	formulaSnapshot := refresh(plain, plainRevision)
	checkCount(formulaSnapshot, 1)
	protected, protectedRevision := createChart(privateFormulaView, "按受限公式统计", viewCount)
	_, err = viewsServiceForTest(repo).RefreshMetricChartSnapshot(ctx, viewsActorForTest(admin), store.MetricChartSnapshotRefreshInput{Chart: protected, ChartRevision: protectedRevision})
	requireDomainError(t, err, http.StatusBadRequest, "metric_snapshot_requires_public_query")
	nodeFilter := store.PanoramaMetricQueryInput{Object: "node", Dimensions: []store.PanoramaMetricDimension{{Kind: "column", ColumnID: "name"}},
		Measures: []store.PanoramaMetricMeasure{measure}}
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
	subtaskQuery := store.PanoramaMetricQueryInput{Object: "subtask", Measures: []store.PanoramaMetricMeasure{measure},
		Filter: &store.RecordQueryFilter{FieldID: "name", Operator: "contains", Value: json.RawMessage(`"纳入统计"`)}}
	subtaskRef, subtaskRevision := createChart(view, "公共子任务", subtaskQuery)
	subtaskSnapshot := refresh(subtaskRef, subtaskRevision)
	checkCount(subtaskSnapshot, 1)
	contributors := viewCount
	contributors.Object = "node_contributor"
	actorRef, actorRevision := createChart(view, "拒绝贡献人范围", contributors)
	_, err = viewsServiceForTest(repo).RefreshMetricChartSnapshot(ctx, viewsActorForTest(admin), store.MetricChartSnapshotRefreshInput{Chart: actorRef, ChartRevision: actorRevision})
	requireDomainError(t, err, http.StatusBadRequest, "metric_snapshot_requires_public_query")

	detailCharts, err := recordDetailMetricCharts(repo, ctx, admin, project.ID, root.ID)
	must(t, err)
	if len(detailCharts) != 2 {
		t.Fatalf("expected both detail chart definitions: %+v", detailCharts)
	}
	for _, chart := range detailCharts {
		ref := store.MetricChartRef{Kind: "work_item_type_detail", ProjectID: project.ID, RecordID: root.ID, ChartID: chart.ID}
		if chart.Name == "intake" {
			captured := refresh(ref, chart.Revision)
			checkCount(captured, 2)
			result, err := queryRecordDetailMetricChart(repo, ctx, admin, project.ID, root.ID, chart.ID)
			must(t, err)
			current, err := readWorkItemRecord(repo, ctx, admin, project.ID, root.ID)
			must(t, err)
			if result.Snapshot == nil || result.Snapshot.ID != captured.ID || !result.RecordRevision.Valid() ||
				string(result.RecordRevision) != string(current.WorkItemRevision) || chart.UpdateMode != "snapshot" {
				t.Fatalf("detail chart lost snapshot mode or anchor context: %+v, %+v", chart, result)
			}
			export, err := exportMetricChartCSV(repo, ctx, admin, ref)
			must(t, err)
			if export.Count != 1 || string(export.CSV) != "row_count,metric:count\n2,2\n" {
				t.Fatalf("detail CSV did not use the anchor's frozen result: %q", export.CSV)
			}
			otherRef := ref
			otherRef.RecordID = other.ID
			_, err = exportMetricChartCSV(repo, ctx, admin, otherRef)
			requireDomainError(t, err, http.StatusConflict, "metric_chart_snapshot_missing")
			_, err = queryRecordDetailMetricChart(repo, ctx, admin, project.ID, other.ID, chart.ID)
			requireDomainError(t, err, http.StatusConflict, "metric_chart_snapshot_missing")
			_, err = drilldownRecordDetailMetricChart(repo, ctx, admin, project.ID, root.ID, chart.ID, metricsfixture.RecordDetailMetricChartDrilldownInput{
				DefinitionRevision: result.DefinitionRevision, ChartRevision: result.ChartRevision, RecordRevision: result.RecordRevision,
				Keys: []*string{}, MeasureID: "count",
			})
			requireDomainError(t, err, http.StatusConflict, "metric_chart_snapshot_drilldown_unsupported")
		} else {
			_, err = viewsServiceForTest(repo).RefreshMetricChartSnapshot(ctx, viewsActorForTest(admin), store.MetricChartSnapshotRefreshInput{Chart: ref, ChartRevision: chart.Revision})
			requireDomainError(t, err, http.StatusBadRequest, "metric_snapshot_requires_public_query")
		}
	}
	_, err = setWorkItemArchived(repo, ctx, admin, project.ID, nonContributor.ID, lifecycleFixtureRevision(t, repo, admin, project.ID, nonContributor.ID), true)
	must(t, err)
	checkAvailability(subtaskSnapshot, true)
	archived, err := setWorkItemArchived(repo, ctx, admin, project.ID, contributor.ID, lifecycleFixtureRevision(t, repo, admin, project.ID, contributor.ID), true)
	must(t, err)
	checkAvailability(subtaskSnapshot, true)
	checkCount(refresh(subtaskRef, subtaskRevision), 0)
	checkAvailability(nodeSnapshot, true)
	restored, err := setWorkItemArchived(repo, ctx, admin, project.ID, archived.ID, lifecycleFixtureRevision(t, repo, admin, project.ID, archived.ID), false)
	must(t, err)
	must(t, deleteWorkItemRecord(repo, ctx, admin, project.ID, restored.ID, lifecycleFixtureRevision(t, repo, admin, project.ID, restored.ID)))
	checkAvailability(subtaskSnapshot, false)

	config, err := definitionServiceForTest(repo).Config(ctx, definitionActorForTest(admin), project.ID)
	must(t, err)
	for _, workflowID := range []string{alternate.ID, flowID} {
		current, err := readWorkItemRecord(repo, ctx, admin, project.ID, root.ID)
		must(t, err)
		input := store.RecordWorkflowMigrationInput{ExpectedConfigRevision: config.Revision,
			Records: []store.RecordWorkflowMigrationRecordInput{{RecordID: current.ID, ExpectedRevision: currentWorkItemRevision(t, repo, admin, project.ID, current.ID), TargetWorkflowID: workflowID}}}
		preview, err := previewWorkItemWorkflowMigration(repo, ctx, admin, project.ID, input)
		must(t, err)
		_, err = applyWorkItemWorkflowMigration(repo, ctx, admin, project.ID, input, preview.PreviewHash)
		must(t, err)
		checkAvailability(nodeSnapshot, false)
	}
	checkAvailability(formulaSnapshot, true)
	_, err = db.ExecContext(ctx, `UPDATE field_defs SET read_role_ids=ARRAY['lead']
		WHERE (tenant_id,project_id,type_id,id)=($1,$2,'delivery','extended')`, admin.TenantID, project.ID)
	must(t, err)
	checkAvailability(formulaSnapshot, false)
}
