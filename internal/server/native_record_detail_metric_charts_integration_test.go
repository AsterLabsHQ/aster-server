package server_test

import (
	"encoding/json"
	"net/http"
	"reflect"
	"slices"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	openplatformbiz "github.com/AsterLabsHQ/aster-server/internal/biz/openplatform"
	viewsmodel "github.com/AsterLabsHQ/aster-server/internal/biz/views/model"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/metricsfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestRecordDetailMetricScopesOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openViewIntegrationDB(t, ctx)
	repo := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	owner := testworld.Actor{TenantID: admin.TenantID, MemberID: "zhou"}
	reader := testworld.Actor{TenantID: admin.TenantID, MemberID: "fang"}
	definition := projectfixture.NodeFlowDefinition()
	definition.Workflows[0].NodeFlow.Nodes[1].Restricted = true
	workflowID := definition.Workflows[0].ID
	alternate := definition.Workflows[0]
	alternate.ID, alternate.Key, alternate.Name = "other-node-flow", "other-node-flow", "另一节点流程"
	definition.Workflows = append(definition.Workflows, alternate)
	definition.Types[0].WorkflowIDs = append(definition.Types[0].WorkflowIDs, alternate.ID)
	count := viewsmodel.PanoramaMetricMeasure{ID: "count", Operation: "count"}
	chart := func(key string, source configmodel.ProjectDetailMetricSource) configmodel.ProjectDetailMetricChart {
		return configmodel.ProjectDetailMetricChart{Key: key, Name: key, Source: source, Display: viewsmodel.MetricChartDisplay{Type: "table"},
			Query: viewsmodel.PanoramaMetricQueryInput{Measures: []viewsmodel.PanoramaMetricMeasure{count}}}
	}
	children := configmodel.ProjectDetailMetricSource{Kind: "hierarchy_children"}
	publicNode := configmodel.ProjectDetailMetricSource{Kind: "node_subtasks", WorkflowID: workflowID, NodeID: "intake"}
	restrictedNode := publicNode
	restrictedNode.NodeID = "build"
	definition.Types[0].DetailMetricCharts = []configmodel.ProjectDetailMetricChart{
		chart("children", children),
		chart("linked", configmodel.ProjectDetailMetricSource{Kind: "relation", RelationID: "points-to", Direction: "forward"}),
		chart("reverse", configmodel.ProjectDetailMetricSource{Kind: "relation", RelationID: "points-back", Direction: "reverse"}),
		chart("guarded", configmodel.ProjectDetailMetricSource{Kind: "relation", RelationID: "guarded-link", Direction: "forward"}),
		chart("intake", publicNode), chart("build", restrictedNode),
	}
	fieldChart := chart("restricted-field", configmodel.ProjectDetailMetricSource{Kind: "hierarchy_children", TypeID: "open-task"})
	fieldChart.Query.Measures = append(fieldChart.Query.Measures, viewsmodel.PanoramaMetricMeasure{ID: "total", Operation: "sum", ColumnID: "private-amount"})
	definition.Types[0].DetailMetricCharts = append(definition.Types[0].DetailMetricCharts, fieldChart)
	definition.Types = append(definition.Types,
		configmodel.ProjectWorkItemType{ID: "open-task", Key: "open-task", Name: "公开子任务", IsTask: true, RoleIDs: []string{"qa"},
			FieldBindings: []configmodel.ProjectFieldBinding{{FieldID: "selector"}, {FieldID: "private-amount", ReadRoleIDs: []string{"qa"}}}},
		configmodel.ProjectWorkItemType{ID: "sealed-task", Key: "sealed-task", Name: "参与者子任务", IsTask: true, Visibility: "participants"},
	)
	definition.Fields = append(definition.Fields,
		configmodel.ProjectField{ID: "selector", Key: "selector", Name: "指向条件", Kind: "select", Options: []configmodel.Option{{ID: "selected", Label: "匹配"}}},
		configmodel.ProjectField{ID: "private-amount", Key: "private-amount", Name: "受限金额", Kind: "number"},
	)
	definition.Relations = append(definition.Relations,
		configmodel.Relation{ID: "children-open", Name: "子项", ReverseName: "父项", SourceTypeID: "delivery", TargetTypeID: "open-task", Hierarchy: true},
		configmodel.Relation{ID: "children-sealed", Name: "保密子项", ReverseName: "保密父项", SourceTypeID: "delivery", TargetTypeID: "sealed-task", Hierarchy: true},
		configmodel.Relation{ID: "deeper-child", Name: "次级子项", ReverseName: "次级父项", SourceTypeID: "open-task", TargetTypeID: "open-task", Hierarchy: true},
		configmodel.Relation{ID: "points-to", Name: "指向", ReverseName: "被指向", SourceTypeID: "delivery", TargetTypeID: "open-task"},
		configmodel.Relation{ID: "points-back", Name: "回指", ReverseName: "被回指", SourceTypeID: "open-task", TargetTypeID: "delivery"},
		configmodel.Relation{ID: "guarded-link", Name: "受限指向", ReverseName: "受限回指", SourceTypeID: "delivery", TargetTypeID: "open-task",
			TargetFieldID: "selector", TargetOptionID: "selected"},
	)
	space, err := repo.Definition.CreateSpace(ctx, definitionActorForAPITest(t, admin), "详情图表范围空间")
	must(t, err)
	release := publishViewFixtureTemplate(t, repo, admin, space.ID, definition)
	project, err := createViewFixtureProjectFromTemplate(ctx, repo, definitionActorForAPITest(t, admin), configmodel.CreateProjectInput{Name: "详情图表范围项目", SpaceID: space.ID}, release)
	must(t, err)
	_, err = repo.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, admin), project.ID, owner.MemberID, "editor")
	must(t, err)
	_, err = repo.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, admin), project.ID, reader.MemberID, "viewer")
	must(t, err)
	create := func(input workitemmodel.CreateWorkItemInput) workitemmodel.Record {
		t.Helper()
		record, err := createAPITestRecord(t, repo.WorkItems, ctx, admin, project.ID, input, "")
		must(t, err)
		return record
	}
	anchorInput := workitemmodel.CreateWorkItemInput{TypeID: "delivery", Title: "图表所在工作项", RoleAssignments: map[string][]string{
		"lead": {owner.MemberID}, "developer": {owner.MemberID},
	}}
	anchor := create(anchorInput)
	anchorInput.Title = "同类型另一工作项"
	otherAnchor := create(anchorInput)
	newTask := func(title, kind, parent, node string) workitemmodel.Record {
		return create(workitemmodel.CreateWorkItemInput{TypeID: kind, Title: title, OwnerID: parent, OwnerNodeID: node})
	}
	childOne := newTask("第一直接子项", "open-task", "", "")
	childTwo := newTask("第二直接子项", "open-task", "", "")
	grandchild := newTask("非直接孙项", "open-task", "", "")
	hiddenChild := newTask("非参与者不可见子项", "sealed-task", "", "")
	linked := newTask("单向关联目标", "open-task", "", "")
	reversed := newTask("反向关联来源", "open-task", "", "")
	guarded := create(workitemmodel.CreateWorkItemInput{TypeID: "open-task", Title: "目标选择字段受限",
		RoleAssignments: map[string][]string{"qa": {owner.MemberID}}, Values: map[string]json.RawMessage{"selector": json.RawMessage(`"selected"`)}})
	intakeOne := newTask("公开节点任务甲", "open-task", anchor.ID, "intake")
	intakeTwo := newTask("公开节点任务乙", "open-task", anchor.ID, "intake")
	hiddenIntake := newTask("参与者节点任务", "sealed-task", anchor.ID, "intake")
	build := newTask("受限节点内的公开任务", "open-task", anchor.ID, "build")
	newTask("绑定另一工作项", "open-task", otherAnchor.ID, "intake")
	newTask("父项直属但未绑定节点", "open-task", anchor.ID, "")
	for _, link := range []workitemmodel.Link{
		{RelationID: "children-open", SourceID: anchor.ID, TargetID: childOne.ID},
		{RelationID: "children-open", SourceID: anchor.ID, TargetID: childTwo.ID},
		{RelationID: "deeper-child", SourceID: childOne.ID, TargetID: grandchild.ID},
		{RelationID: "points-to", SourceID: anchor.ID, TargetID: linked.ID},
		{RelationID: "points-back", SourceID: reversed.ID, TargetID: anchor.ID},
		{RelationID: "guarded-link", SourceID: anchor.ID, TargetID: guarded.ID},
	} {
		_, err := repo.WorkItems.CreateLink(ctx, workItemActorForAPITest(t, admin), project.ID, link)
		must(t, err)
	}
	// Publication requires a public classifier. Verify the live selector ACL
	// still controls existing edges if the runtime field becomes restricted.
	_, err = db.ExecContext(ctx, `UPDATE field_defs SET read_role_ids=ARRAY['qa']
		WHERE (tenant_id,project_id,type_id,id)=($1,$2,'open-task','selector')`, admin.TenantID, project.ID)
	must(t, err)
	scopes := []string{openplatformbiz.ApplicationScopeWorkItemsRead}
	credential := installViewFixtureApp(t, repo, admin, project, "详情图表只读应用", "viewer", scopes)
	app := issueViewFixtureApp(t, repo, credential, scopes)
	list := func(actor testworld.Actor) map[string]metricsfixture.MetricChart {
		t.Helper()
		items, err := repo.Metrics.RecordDetailMetricCharts(ctx, viewFixtureMetricCaller(t, actor), project.ID, anchor.ID)
		must(t, err)
		result := make(map[string]metricsfixture.MetricChart, len(items))
		for _, item := range items {
			if !viewsmodel.ValidMetricChartID(item.ID) || item.Owner != (metricsfixture.MetricChartOwner{Kind: "work_item_type_detail", ID: "delivery", ProjectID: project.ID}) ||
				item.Query != nil || (item.Display != nil) != item.Available {
				t.Fatalf("detail chart metadata is not scoped: %+v", item)
			}
			result[item.Name] = item
		}
		if len(result) != len(definition.Types[0].DetailMetricCharts) {
			t.Fatalf("missing detail chart definitions: %+v", result)
		}
		return result
	}
	adminCharts := list(admin)
	for _, actor := range []testworld.Actor{reader, app} {
		metadata := list(actor)
		if metadata["build"].Available || metadata["restricted-field"].Available || !metadata["intake"].Available {
			t.Fatalf("detail chart source authorization was bypassed: %+v", metadata)
		}
		for _, unavailable := range []string{"build", "restricted-field"} {
			_, err = repo.Metrics.QueryRecordDetailMetricChart(ctx, viewFixtureMetricCaller(t, actor), project.ID, anchor.ID, metadata[unavailable].ID)
			requireDomainError(t, err, http.StatusConflict, "metric_chart_unavailable")
		}
		_, err = repo.Metrics.RecordDetailMetricCharts(ctx, viewFixtureMetricCaller(t, actor), project.ID, hiddenChild.ID)
		requireDomainError(t, err, http.StatusNotFound, "record_not_found")
	}
	verify := func(actor testworld.Actor, name string, ids ...string) metricsfixture.RecordDetailMetricChartDrilldownInput {
		t.Helper()
		chart := adminCharts[name]
		result, err := repo.Metrics.QueryRecordDetailMetricChart(ctx, viewFixtureMetricCaller(t, actor), project.ID, anchor.ID, chart.ID)
		if err != nil {
			t.Fatalf("query detail metric %s: %v", name, err)
		}
		if !result.RecordRevision.Valid() || len(result.Buckets) != 1 || result.Buckets[0].RowCount != int64(len(ids)) || result.PermissionFiltered != (actor != admin) {
			t.Fatalf("detail aggregate %s mismatch: %+v, candidates %v", name, result, ids)
		}
		input := metricsfixture.RecordDetailMetricChartDrilldownInput{Keys: []*string{}, MeasureID: count.ID, DefinitionRevision: result.DefinitionRevision,
			RecordRevision: result.RecordRevision, ChartRevision: result.ChartRevision, Limit: 1}
		var found []string
		var continuation metricsfixture.RecordDetailMetricChartDrilldownInput
		for i := range len(ids) + 1 {
			page, err := repo.Metrics.DrilldownRecordDetailMetricChart(ctx, viewFixtureMetricCaller(t, actor), project.ID, anchor.ID, chart.ID, input)
			if err != nil {
				t.Fatalf("drill down detail metric %s at page %d: %v", name, i+1, err)
			}
			if page.DefinitionRevision != result.DefinitionRevision || page.RecordRevision != result.RecordRevision ||
				page.ChartRevision != result.ChartRevision || page.PermissionFiltered != result.PermissionFiltered {
				t.Fatalf("detail drilldown did not retain revision and permission scope: %+v", page)
			}
			for _, record := range page.Items {
				if !record.Record.Revision.Valid() {
					t.Fatalf("detail drilldown returned an invalid work item revision: %+v", record.Record)
				}
				found = append(found, record.Record.ID)
			}
			input.Cursor = page.NextCursor
			if i == 0 {
				continuation = input
			}
			if input.Cursor == "" {
				break
			}
		}
		slices.Sort(found)
		slices.Sort(ids)
		if !slices.Equal(found, ids) || input.Cursor != "" || (len(ids) > 1) != (continuation.Cursor != "") {
			t.Fatalf("detail drilldown %s candidates mismatch: %v want %v", name, found, ids)
		}
		return continuation
	}
	childrenPage := verify(reader, "children", childOne.ID, childTwo.ID)
	beforeHiddenChild, err := repo.Metrics.QueryRecordDetailMetricChart(ctx, viewFixtureMetricCaller(t, reader), project.ID, anchor.ID, adminCharts["children"].ID)
	must(t, err)
	_, err = repo.WorkItems.CreateLink(ctx, workItemActorForAPITest(t, admin), project.ID, workitemmodel.Link{RelationID: "children-sealed", SourceID: anchor.ID, TargetID: hiddenChild.ID})
	must(t, err)
	afterHiddenChild, err := repo.Metrics.QueryRecordDetailMetricChart(ctx, viewFixtureMetricCaller(t, reader), project.ID, anchor.ID, adminCharts["children"].ID)
	must(t, err)
	if !reflect.DeepEqual(beforeHiddenChild, afterHiddenChild) {
		t.Fatalf("an unreadable child changed the detail metric: before %+v, after %+v", beforeHiddenChild, afterHiddenChild)
	}
	if after := verify(reader, "children", childOne.ID, childTwo.ID); !reflect.DeepEqual(childrenPage, after) {
		t.Fatal("an unreadable child changed the detail metric continuation")
	}
	verify(admin, "children", childOne.ID, childTwo.ID, hiddenChild.ID)
	appChildrenPage := verify(app, "children", childOne.ID, childTwo.ID)
	verify(app, "linked", linked.ID)
	verify(reader, "reverse", reversed.ID)
	verify(owner, "guarded", guarded.ID)
	verify(app, "guarded")
	verify(reader, "guarded")
	verify(owner, "build", build.ID)
	intakePage := verify(app, "intake", intakeOne.ID, intakeTwo.ID)
	verify(admin, "intake", intakeOne.ID, intakeTwo.ID, hiddenIntake.ID)
	appChildrenPage.Cursor = childrenPage.Cursor
	_, err = repo.Metrics.DrilldownRecordDetailMetricChart(ctx, viewFixtureMetricCaller(t, app), project.ID, anchor.ID, adminCharts["children"].ID, appChildrenPage)
	requireDomainError(t, err, http.StatusBadRequest, "invalid_cursor")
	otherResult, err := repo.Metrics.QueryRecordDetailMetricChart(ctx, viewFixtureMetricCaller(t, reader), project.ID, otherAnchor.ID, adminCharts["children"].ID)
	must(t, err)
	otherPage := childrenPage
	otherPage.RecordRevision = otherResult.RecordRevision
	_, err = repo.Metrics.DrilldownRecordDetailMetricChart(ctx, viewFixtureMetricCaller(t, reader), project.ID, otherAnchor.ID, adminCharts["children"].ID, otherPage)
	requireDomainError(t, err, http.StatusBadRequest, "invalid_cursor")
	_, err = repo.Metrics.QueryRecordDetailMetricChart(ctx, viewFixtureMetricCaller(t, app), project.ID, childOne.ID, adminCharts["children"].ID)
	requireDomainError(t, err, http.StatusNotFound, "metric_chart_not_found")
	stale := childrenPage
	stale.DefinitionRevision++
	_, err = repo.Metrics.DrilldownRecordDetailMetricChart(ctx, viewFixtureMetricCaller(t, reader), project.ID, anchor.ID, adminCharts["children"].ID, stale)
	requireDomainError(t, err, http.StatusConflict, "stale_definition_revision")
	stale = childrenPage
	stale.ChartRevision++
	_, err = repo.Metrics.DrilldownRecordDetailMetricChart(ctx, viewFixtureMetricCaller(t, reader), project.ID, anchor.ID, adminCharts["children"].ID, stale)
	requireDomainError(t, err, http.StatusConflict, "stale_metric_chart_revision")
	_, err = db.ExecContext(ctx, `UPDATE field_defs SET read_role_ids='{}'::text[]
		WHERE (tenant_id,project_id,type_id,id)=($1,$2,'open-task','selector')`, admin.TenantID, project.ID)
	must(t, err)
	currentConfig, err := repo.Definition.Config(ctx, definitionActorForAPITest(t, admin), project.ID)
	must(t, err)
	updatedConfig, err := repo.Definition.PublishConfig(ctx, definitionActorForAPITest(t, admin), project.ID, configmodel.ProjectContentInput{Revision: currentConfig.Revision,
		Modules: []configmodel.Module{{ID: "delivery-module", TypeID: "delivery", Name: "交付模块"}}})
	must(t, err)
	if updatedConfig.Revision <= currentConfig.Revision {
		t.Fatalf("module-only update did not advance configuration revision: %+v", updatedConfig)
	}
	stable, err := repo.Metrics.DrilldownRecordDetailMetricChart(ctx, viewFixtureMetricCaller(t, reader), project.ID, anchor.ID, adminCharts["children"].ID, childrenPage)
	must(t, err)
	if stable.DefinitionRevision != childrenPage.DefinitionRevision || stable.ChartRevision != childrenPage.ChartRevision || len(stable.Items) != 1 {
		t.Fatalf("module-only update invalidated detail chart revisions: %+v", stable)
	}

	for _, destination := range []string{alternate.ID, workflowID} {
		parent, err := repo.WorkItems.Record(ctx, workItemActorForAPITest(t, admin), project.ID, anchor.ID)
		must(t, err)
		migration := workitemmodel.RecordWorkflowMigrationInput{ExpectedConfigRevision: updatedConfig.Revision,
			Records: []workitemmodel.RecordWorkflowMigrationRecordInput{{RecordID: anchor.ID, ExpectedRevision: parent.WorkItemRevision, TargetWorkflowID: destination}}}
		preview, err := repo.WorkItems.PreviewRecordWorkflowMigration(ctx, workItemActorForAPITest(t, admin), project.ID, migration)
		must(t, err)
		_, err = repo.WorkItems.ApplyRecordWorkflowMigration(ctx, workItemActorForAPITest(t, admin), project.ID, migration, preview.PreviewHash)
		must(t, err)
		if destination == alternate.ID {
			_, err = repo.Metrics.QueryRecordDetailMetricChart(ctx, viewFixtureMetricCaller(t, app), project.ID, anchor.ID, adminCharts["intake"].ID)
			requireDomainError(t, err, http.StatusConflict, "metric_chart_unavailable")
		}
	}
	_, err = repo.Metrics.DrilldownRecordDetailMetricChart(ctx, viewFixtureMetricCaller(t, app), project.ID, anchor.ID, adminCharts["intake"].ID, intakePage)
	requireDomainError(t, err, http.StatusConflict, "stale_revision")
	verify(app, "intake")
	verify(admin, "intake")

	anchorInput.Title = "已归档的工作项"
	archived := create(anchorInput)
	_, err = repo.WorkItems.SetRecordArchived(ctx, workItemActorForAPITest(t, admin), project.ID, archived.ID, lifecycleFixtureRevision(t, repo, admin, project.ID, archived.ID), true)
	must(t, err)
	_, err = repo.Metrics.RecordDetailMetricCharts(ctx, viewFixtureMetricCaller(t, admin), project.ID, archived.ID)
	requireDomainError(t, err, http.StatusNotFound, "record_not_found")
}
