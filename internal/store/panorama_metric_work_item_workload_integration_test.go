package store_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"testing"

	"ones.local/backend/internal/store"
	"ones.local/backend/internal/testworld/metricsfixture"
)

func TestPanoramaWorkItemWorkloadMetricsOnPostgres(t *testing.T) {
	ctx := t.Context()
	repo := newDefinitionTestStore(openProjectModelTestDB(t, ctx))
	admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	member := func(id string) store.Principal { return store.Principal{TenantID: admin.TenantID, MemberID: id} }
	first, second, analyst := member("zhou"), member("chen"), member("lin")
	group, err := identityServiceForTest(repo).CreateTenantPermissionGroup(ctx, identitySubjectForTest(admin), admin.RequestID, store.CreateTenantPermissionGroupInput{
		Name: "排期查看者", MemberIDs: []string{analyst.MemberID},
	})
	must(t, err)
	privateGroup, err := identityServiceForTest(repo).CreateTenantPermissionGroup(ctx, identitySubjectForTest(admin), admin.RequestID, store.CreateTenantPermissionGroupInput{
		Name: "保密预算查看者", MemberIDs: []string{first.MemberID},
	})
	must(t, err)
	space, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(admin), "工作项整体排期")
	must(t, err)
	for _, actor := range []store.Principal{first, second, analyst} {
		_, err = definitionServiceForTest(repo).SetSpaceMember(ctx, definitionActorForTest(admin), space.ID, actor.MemberID, "member")
		must(t, err)
	}
	config := nodeFlowConfiguration()
	config.Roles[0].Multiple = true
	const windowID, estimateID = "planning-window", "planning-minutes"
	config.Fields = append(config.Fields,
		store.ProjectField{ID: windowID, Key: windowID, Name: "交付区间", Kind: "date_range"},
		store.ProjectField{ID: estimateID, Key: estimateID, Name: "工作量分钟", Kind: "number"})
	statusFlow := store.ProjectWorkflow{ID: "release-status", Key: "release-status", Name: "状态流程", InitialStatusID: "todo",
		Statuses: []store.WorkflowStatus{{ID: "todo", Name: "待开始", Category: "todo"}}}
	mixedFlow := config.Workflows[0]
	mixedFlow.ID, mixedFlow.Key, mixedFlow.Name = "release-nodes", "release-nodes", "节点流程"
	graph := *mixedFlow.NodeFlow
	graph.Nodes = slices.Clone(graph.Nodes)
	for i := range graph.Nodes {
		graph.Nodes[i].FormID = ""
	}
	mixedFlow.NodeFlow = &graph
	config.Workflows = append(config.Workflows, statusFlow, mixedFlow)
	teamRule := &store.WorkItemActionPolicy{TeamWorkload: &store.WorkItemActionRule{GroupIDs: []string{group.ID}}}
	overall := &store.WorkItemOverallSchedule{DateRangeFieldID: windowID, EstimateFieldID: estimateID, RoleIDs: []string{"lead", "developer", "qa"}}
	statusType := store.ProjectWorkItemType{ID: "release", Key: "release", Name: "发布事项", ActionPolicy: teamRule, OverallSchedule: overall,
		FieldBindings: []store.ProjectFieldBinding{{FieldID: windowID}, {FieldID: estimateID}, {FieldID: "extended"}},
		RoleIDs:       []string{"lead", "developer", "qa"}, WorkflowIDs: []string{statusFlow.ID, mixedFlow.ID}, DefaultWorkflowID: statusFlow.ID}
	privateType := statusType
	privateType.ID, privateType.Key, privateType.Name = "private-release", "private-release", "保密发布"
	privateType.FieldBindings = slices.Clone(privateType.FieldBindings)
	privateType.FieldBindings[1].ReadGroupIDs = []string{privateGroup.ID}
	privateType.WorkflowIDs = []string{statusFlow.ID}
	config.Types = append(config.Types, statusType, privateType,
		store.ProjectWorkItemType{ID: "ordinary-task", Key: "ordinary-task", Name: "普通任务", IsTask: true, ActionPolicy: teamRule},
		store.ProjectWorkItemType{ID: "unshared-task", Key: "unshared-task", Name: "个人任务", IsTask: true})
	overall.EstimateFieldID = windowID
	_, err = saveDefinitionFixtureDraft(ctx, repo, admin, space.ID, config)
	requireDomainError(t, err, http.StatusBadRequest, "invalid_work_item_overall_schedule")
	overall.EstimateFieldID = estimateID
	statusTypeIndex := slices.IndexFunc(config.Types, func(kind store.ProjectWorkItemType) bool { return kind.ID == statusType.ID })
	config.Types[statusTypeIndex].IsTask = true
	_, err = saveDefinitionFixtureDraft(ctx, repo, admin, space.ID, config)
	requireDomainError(t, err, http.StatusBadRequest, "invalid_work_item_overall_schedule")
	config.Types[statusTypeIndex].IsTask = false
	release := publishDefinitionFixture(t, repo, admin, space.ID, config)
	template, err := createTemplateFromDefinition(ctx, repo, admin, store.CreateTemplateInput{Name: "带整体排期的项目模板", SpaceID: space.ID}, release.Revision)
	must(t, err)
	project, err := definitionServiceForTest(repo).CreateProject(ctx, definitionActorForTest(admin), store.CreateProjectInput{
		Name: "按模板创建", SpaceID: space.ID, TemplateID: template.ID, TemplateRevision: template.Revision,
	})
	must(t, err)
	preserved, err := definitionServiceForTest(repo).Config(ctx, definitionActorForTest(admin), project.ID)
	must(t, err)
	statusIndex := slices.IndexFunc(preserved.Types, func(kind store.Type) bool { return kind.ID == statusType.ID })
	if statusIndex < 0 || preserved.Types[statusIndex].OverallSchedule == nil {
		t.Fatal("the project did not receive the template's overall scheduling")
	}
	for _, actor := range []store.Principal{first, second, analyst} {
		role := "editor"
		if actor.MemberID == analyst.MemberID {
			role = "viewer"
		}
		_, err := definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), project.ID, actor.MemberID, role)
		must(t, err)
	}
	schema, err := readWorkItemProjectRecordSchema(repo, ctx, analyst, project.ID)
	must(t, err)
	for _, kind := range schema.Types {
		switch kind.ID {
		case statusType.ID:
			if kind.OverallSchedule == nil || kind.OverallSchedule.EstimateFieldID != estimateID || len(kind.OverallSchedule.RoleIDs) != 3 {
				t.Fatalf("published template lost scheduling metadata: %+v", kind)
			}
		case privateType.ID:
			if kind.OverallSchedule != nil {
				t.Fatalf("schema revealed a restricted scheduling field: %+v", kind)
			}
		}
	}
	const monday, tuesday, friday = "2026-12-07", "2026-12-08", "2026-12-11"
	createStatus := func(kind, name, workflow, amount string) store.Record {
		t.Helper()
		item, err := createRecordForTest(repo, ctx, admin, project.ID, store.CreateRecordInput{
			TypeID: kind, Title: name, WorkflowID: workflow,
			Values:          map[string]json.RawMessage{windowID: json.RawMessage(`{"startDate":"2026-12-07","endDate":"2026-12-11"}`), estimateID: json.RawMessage(amount)},
			RoleAssignments: map[string][]string{"lead": {first.MemberID, second.MemberID}, "developer": {second.MemberID}},
		}, "")
		must(t, err)
		return item
	}
	show := createStatus(statusType.ID, "计划发布", statusFlow.ID, "101")
	createStatus(privateType.ID, "权限遮蔽", statusFlow.ID, "500")
	createStatus(statusType.ID, "节点流程排期", mixedFlow.ID, "900")
	invalid := createStatus(statusType.ID, "只保留有效日期", statusFlow.ID, "0.25")
	parent, err := createRecordForTest(repo, ctx, admin, project.ID, store.CreateRecordInput{TypeID: "delivery", Title: "包含两类任务"}, "")
	must(t, err)
	createTask := func(kind, node string, estimate int, members ...string) store.Record {
		t.Helper()
		item, err := createRecordForTest(repo, ctx, admin, project.ID, store.CreateRecordInput{
			TypeID: kind, Title: "有排期的任务", OwnerID: parent.ID, OwnerNodeID: node, AssigneeIDs: members,
			Schedule: &store.Schedule{StartDate: monday, DueDate: tuesday, EstimateMinutes: &estimate},
		}, "")
		must(t, err)
		return item
	}
	task := createTask("ordinary-task", "", 75, first.MemberID, second.MemberID)
	createTask("ordinary-task", "intake", 999, first.MemberID, second.MemberID)
	createTask("unshared-task", "", 30, first.MemberID)
	archived := createTask("ordinary-task", "", 900, first.MemberID)
	_, err = setWorkItemArchived(repo, ctx, admin, project.ID, archived.ID, lifecycleFixtureRevision(t, repo, admin, project.ID, archived.ID), true)
	must(t, err)
	refs := []store.PanoramaViewRecordRef{{ProjectID: project.ID, RecordID: show.ID}, {ProjectID: project.ID, RecordID: task.ID},
		{ProjectID: project.ID, RecordID: invalid.ID}}
	var sources []store.PanoramaViewSource
	for _, kind := range []string{statusType.ID, privateType.ID, "ordinary-task", "unshared-task", "delivery"} {
		sources = append(sources, store.PanoramaViewSource{ProjectID: project.ID, TypeID: kind})
	}
	view, err := viewsServiceForTest(repo).CreatePanoramaView(ctx, viewsActorForTest(admin), store.PanoramaViewInput{Name: "跨类型的工作项排期", Visibility: "shared", SpaceID: space.ID, Sources: sources})
	must(t, err)
	input := store.PanoramaMetricQueryInput{Object: "work_item_team_workload",
		DateRange:  &store.PanoramaMetricDateRange{StartDate: monday, EndDate: tuesday},
		Dimensions: []store.PanoramaMetricDimension{{Kind: "column", ColumnID: "memberId"}},
		Measures:   []store.PanoramaMetricMeasure{{ID: "raw", Operation: "sum", ColumnID: "estimatedMinutes"}, {ID: "window", Operation: "sum", ColumnID: "allocatedMinutes"}},
	}
	chart, err := viewsServiceForTest(repo).CreatePanoramaMetricChart(ctx, viewsActorForTest(admin), view.ID, store.MetricChartInput{Display: store.MetricChartDisplay{Type: "table"}, Name: "按人员统计状态项与普通任务", Query: input})
	must(t, err)
	assertBucket := func(result metricsfixture.PanoramaMetricResult, memberID string, rows int64, raw, window string) {
		t.Helper()
		for _, bucket := range result.Buckets {
			if len(bucket.Keys) != 1 || bucket.Keys[0] == nil || *bucket.Keys[0] != memberID {
				continue
			}
			if bucket.RowCount != rows || bucket.Values["raw"] == nil || bucket.Values["window"] == nil {
				t.Fatalf("unexpected workload bucket: %+v", bucket)
			}
			if *bucket.Values["raw"] != raw || *bucket.Values["window"] != window {
				t.Fatalf("%s raw/window = %s/%s, want %s/%s", memberID, *bucket.Values["raw"], *bucket.Values["window"], raw, window)
			}
			return
		}
		t.Fatalf("member %s missing in %+v", memberID, result)
	}
	result, err := queryPanoramaMetricChart(repo, ctx, analyst, view.ID, chart.ID)
	must(t, err)
	if len(result.Buckets) != 2 {
		t.Fatalf("unexpected team workload scope: %+v", result)
	}
	assertBucket(result, first.MemberID, 3, "62", "47")
	assertBucket(result, second.MemberID, 3, "114", "68.4")
	result, err = queryPanoramaMetricChart(repo, ctx, first, view.ID, chart.ID)
	must(t, err)
	if len(result.Buckets) != 0 {
		t.Fatalf("project membership alone granted team workload: %+v", result)
	}
	personal := input
	personal.Object = "work_item_personal_workload"
	result, err = queryPanoramaMetrics(repo, ctx, first, view.ID, personal)
	must(t, err)
	assertBucket(result, first.MemberID, 5, "217", "127")
	if len(result.Buckets) != 1 {
		t.Fatalf("personal query showed another member: %+v", result)
	}
	fixed, err := viewsServiceForTest(repo).CreatePanoramaView(ctx, viewsActorForTest(admin), store.PanoramaViewInput{
		Name: "只读取清单中的工作项", Visibility: "shared", SpaceID: space.ID, Sources: sources, Scope: "fixed", Records: &refs,
	})
	must(t, err)
	fixedResult, err := queryPanoramaMetrics(repo, ctx, analyst, fixed.ID, input)
	must(t, err)
	assertBucket(fixedResult, second.MemberID, 3, "114", "68.4")
	page, err := drilldownPanoramaMetricChart(repo, ctx, analyst, view.ID, chart.ID, metricsfixture.PanoramaMetricDrilldownInput{
		ViewRevision: readPanoramaChartRevision(t, repo, analyst, view.ID, chart.ID), ChartRevision: chart.Revision, Keys: []*string{&second.MemberID}, MeasureID: "window",
	})
	must(t, err)
	if len(page.Items) != 2 {
		t.Fatalf("unexpected drilldown of planned work: %+v", page)
	}
	for _, row := range page.Items {
		if row.Object == nil || row.Object.Kind != input.Object || row.Object.ID != row.Record.ID ||
			row.Object.ParentRecordID != row.Record.ID || row.Object.MemberID != second.MemberID || len(row.Record.Values) != 0 {
			t.Fatalf("identity or field projection changed: %+v", row)
		}
		switch row.Object.ID {
		case show.ID:
			if row.Contribution != "30.4" || row.Object.PlannedDueDate != friday {
				t.Fatalf("wrong whole-item scheduled share: %+v", row)
			}
		case task.ID:
			if row.Contribution != "38" || row.Object.PlannedDueDate != tuesday {
				t.Fatalf("wrong ordinary-task scheduled share: %+v", row)
			}
		default:
			t.Fatalf("unexpected object in drilldown: %+v", row)
		}
	}
}
