package server_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	definitionmodel "github.com/AsterLabsHQ/aster-server/internal/biz/definition/model"
	planningbiz "github.com/AsterLabsHQ/aster-server/internal/biz/planning"
	planningmodel "github.com/AsterLabsHQ/aster-server/internal/biz/planning/model"
	viewsmodel "github.com/AsterLabsHQ/aster-server/internal/biz/views/model"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/metricsfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/planningfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestPanoramaMetricObjectsOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openViewIntegrationDB(t, ctx)
	repo := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	reader := testworld.Actor{TenantID: admin.TenantID, MemberID: "lin"}
	assignee := testworld.Actor{TenantID: admin.TenantID, MemberID: "zhou"}
	home, err := repo.Definition.CreateSpace(ctx, definitionActorForAPITest(t, admin), "节点和任务度量")
	must(t, err)
	for _, actor := range []testworld.Actor{reader, assignee} {
		_, err = repo.Definition.SetSpaceMember(ctx, definitionActorForAPITest(t, admin), home.ID, actor.MemberID, "member")
		must(t, err)
	}
	newProject := func(name string) definitionmodel.Project {
		t.Helper()
		space, err := repo.Definition.CreateSpace(ctx, definitionActorForAPITest(t, admin), name+"空间")
		must(t, err)
		config := projectfixture.NodeFlowDefinition()
		config.Workflows[0].NodeFlow.Nodes[1].Restricted = true
		config.Types = append(config.Types, configmodel.ProjectWorkItemType{ID: "open-task", Key: "open-task", Name: "公开任务", IsTask: true},
			configmodel.ProjectWorkItemType{ID: "private-task", Key: "private-task", Name: "内部任务", IsTask: true, Visibility: "participants"})
		release := publishViewFixtureTemplate(t, repo, admin, space.ID, config)
		project, err := createViewFixtureProjectFromTemplate(ctx, repo, definitionActorForAPITest(t, admin), configmodel.CreateProjectInput{Name: name, SpaceID: space.ID}, release)
		must(t, err)
		_, err = repo.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, admin), project.ID, reader.MemberID, "viewer")
		must(t, err)
		_, err = repo.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, admin), project.ID, assignee.MemberID, "editor")
		must(t, err)
		return project
	}
	first, second := newProject("第一来源"), newProject("第二来源")
	createParent := func(project definitionmodel.Project, title string, extended bool) workitemmodel.Record {
		t.Helper()
		flag, err := json.Marshal(extended)
		must(t, err)
		parent, err := createAPITestRecord(t, repo.WorkItems, ctx, admin, project.ID, workitemmodel.CreateWorkItemInput{TypeID: "delivery", Title: title,
			RoleAssignments: map[string][]string{"lead": {admin.MemberID}, "developer": {assignee.MemberID}, "qa": {assignee.MemberID}},
			Values:          map[string]json.RawMessage{"extended": flag, "evidence": json.RawMessage(`"原始字段不进入对象投影"`)},
		}, "")
		must(t, err)
		return parent
	}
	firstParent := createParent(first, "出货验收 A", true)
	secondParent := createParent(second, "出货验收 B", true)
	filteredParent := createParent(second, "来源条件排除的父项", false)
	unselectedParent := createParent(first, "固定清单外的父项", true)
	minutes := func(value int) *int { return &value }
	setPlan := func(project definitionmodel.Project, record workitemmodel.Record, values ...planningmodel.RecordPlanNodeSchedule) {
		t.Helper()
		_, err := repo.Planning.UpdateRecordPlan(ctx, planningActorForAPITest(t, admin), project.ID, record.ID, planningbiz.UpdateRecordPlanInput{
			RecordRevision: viewFixturePlanRootRevision(t, repo, admin, project.ID, record.ID), SettingsRevision: viewFixturePlanSettingsRevision(t, repo, admin, project.ID, record.ID), RecordPlanSettings: planningmodel.RecordPlanSettings{NodeSchedules: values},
		})
		must(t, err)
	}
	setPlan(first, firstParent, planningmodel.RecordPlanNodeSchedule{NodeID: "intake", Schedule: planningmodel.Schedule{
		StartDate: "2026-12-07", DueDate: "2026-12-11", EstimateMinutes: minutes(120),
	}},
		planningmodel.RecordPlanNodeSchedule{NodeID: "build", Schedule: planningmodel.Schedule{EstimateMinutes: minutes(999)}})
	setPlan(second, secondParent, planningmodel.RecordPlanNodeSchedule{NodeID: "intake", Schedule: planningmodel.Schedule{
		StartDate: "2026-12-07", DueDate: "2026-12-08", EstimateMinutes: minutes(45),
	}})
	estimateOnly := func(value int) *planningmodel.Schedule {
		return &planningmodel.Schedule{EstimateMinutes: minutes(value)}
	}
	createTask := func(project definitionmodel.Project, parent workitemmodel.Record, kind, title, node string, schedule *planningmodel.Schedule) workitemmodel.Record {
		t.Helper()
		input := workitemmodel.CreateWorkItemInput{TypeID: kind, Title: title, OwnerID: parent.ID, OwnerNodeID: node, Schedule: (*workitemmodel.Schedule)(schedule)}
		task, err := createAPITestRecord(t, repo.WorkItems, ctx, admin, project.ID, input, "")
		must(t, err)
		return task
	}
	ordinary := createTask(first, firstParent, "open-task", "公开子任务", "", &planningmodel.Schedule{
		StartDate: "2026-12-12", DueDate: "2026-12-13", EstimateMinutes: minutes(30),
	})
	noEstimate := createTask(first, firstParent, "open-task", "暂未估算", "", &planningmodel.Schedule{
		StartDate: "2026-12-12", DueDate: "2026-12-13",
	})
	linked := createTask(first, firstParent, "open-task", "关联到受限节点的公开任务", "build", &planningmodel.Schedule{
		StartDate: "2026-12-01", DueDate: "2026-12-03", EstimateMinutes: minutes(45),
	})
	createTask(first, firstParent, "private-task", "另一成员的内部任务", "", estimateOnly(900))
	archived := createTask(first, firstParent, "open-task", "已归档任务", "", estimateOnly(88))
	_, err = repo.WorkItems.SetRecordArchived(ctx, workItemActorForAPITest(t, admin), first.ID, archived.ID, lifecycleFixtureRevision(t, repo, admin, first.ID, archived.ID), true)
	must(t, err)
	createTask(first, ordinary, "open-task", "非直接的后代任务", "", estimateOnly(777))
	secondTask := createTask(second, secondParent, "open-task", "另一来源的公开任务", "", estimateOnly(10))
	createTask(second, filteredParent, "open-task", "不满足来源条件的父项下面的任务", "", estimateOnly(222))
	createTask(first, unselectedParent, "open-task", "不属于固定范围的父项下面的任务", "", estimateOnly(333))
	selection := []viewsmodel.PanoramaViewRecordRef{{ProjectID: first.ID, RecordID: firstParent.ID}, {ProjectID: second.ID, RecordID: secondParent.ID},
		{ProjectID: second.ID, RecordID: filteredParent.ID}}
	view, err := repo.Views.CreatePanoramaView(ctx, viewFixtureActor(t, admin), viewsmodel.PanoramaViewInput{
		Name: "按对象度量固定父项", Visibility: "shared", SpaceID: home.ID, Scope: "fixed", Records: &selection,
		Sources: []viewsmodel.PanoramaViewSource{{ProjectID: first.ID, TypeID: "delivery"},
			{ProjectID: second.ID, TypeID: "delivery", Filter: &viewsmodel.RecordQueryFilter{FieldID: "extended", Operator: "eq", Value: json.RawMessage("true")}},
		},
	})
	must(t, err)
	measureInputs := []viewsmodel.PanoramaMetricMeasure{
		{ID: "count", Operation: "count"}, {ID: "minutes", Operation: "sum", ColumnID: "estimatedMinutes"},
		{ID: "estimated", Operation: "count", Filter: &viewsmodel.RecordQueryFilter{FieldID: "estimatedMinutes", Operator: "is_set"}},
	}
	query := func(actor testworld.Actor, input viewsmodel.PanoramaMetricQueryInput) metricsfixture.PanoramaMetricResult {
		t.Helper()
		result, err := repo.Metrics.QueryPanoramaMetrics(ctx, viewFixtureMetricCaller(t, actor), view.ID, input)
		must(t, err)
		return result
	}
	assertTotal := func(result metricsfixture.PanoramaMetricResult, rows int64, estimate, estimated string) {
		t.Helper()
		if len(result.Buckets) != 1 || result.Buckets[0].RowCount != rows || result.Buckets[0].Values["minutes"] == nil ||
			*result.Buckets[0].Values["minutes"] != estimate || result.Buckets[0].Values["estimated"] == nil || *result.Buckets[0].Values["estimated"] != estimated {
			t.Fatalf("unexpected object metrics: %+v", result)
		}
	}
	nodes := viewsmodel.PanoramaMetricQueryInput{Object: "node", Measures: measureInputs}
	assertTotal(query(reader, nodes), 8, "165", "2")
	assertTotal(query(assignee, nodes), 10, "1164", "3")
	assertTotal(query(admin, nodes), 10, "1164", "3")
	intakeOnly := nodes
	intakeOnly.Filter = &viewsmodel.RecordQueryFilter{FieldID: "name", Operator: "eq", Value: json.RawMessage(`"受理"`)}
	intakeOnly.Search = "出货验收 A"
	assertTotal(query(reader, intakeOnly), 1, "120", "1")
	workItems := query(reader, viewsmodel.PanoramaMetricQueryInput{Object: "work_item", Measures: []viewsmodel.PanoramaMetricMeasure{{ID: "count", Operation: "count"}}})
	if len(workItems.Buckets) != 1 || workItems.Buckets[0].RowCount != 2 {
		t.Fatalf("work item query expanded a work item: %+v", workItems)
	}
	_, err = repo.Metrics.QueryPanoramaMetrics(ctx, viewFixtureMetricCaller(t, reader), view.ID, viewsmodel.PanoramaMetricQueryInput{Object: "node",
		Measures: []viewsmodel.PanoramaMetricMeasure{{ID: "wrong", Operation: "sum", ColumnID: "evidence"}},
	})
	requireDomainError(t, err, http.StatusBadRequest, "invalid_panorama_view_column")
	grouped := nodes
	grouped.Dimensions = []viewsmodel.PanoramaMetricDimension{{Kind: "column", ColumnID: "name"}}
	groups := query(reader, grouped)
	if len(groups.Buckets) != 4 || slices.ContainsFunc(groups.Buckets, func(bucket metricsfixture.PanoramaMetricBucket) bool {
		return len(bucket.Keys) == 1 && bucket.Keys[0] != nil && *bucket.Keys[0] == "实施"
	}) {
		t.Fatalf("restricted node exposed a metric group: %+v", groups)
	}
	chart, err := repo.Views.CreatePanoramaMetricChart(ctx, viewFixtureActor(t, admin), view.ID, viewsmodel.MetricChartInput{Display: viewsmodel.MetricChartDisplay{Type: "table"}, Name: "节点工时", Query: grouped})
	must(t, err)
	stored, err := repo.Views.PanoramaMetricChart(ctx, viewFixtureActor(t, reader), view.ID, chart.ID)
	must(t, err)
	if !stored.Available || stored.Query != nil {
		t.Fatalf("node data catalog did not apply to saved chart availability: %+v", stored)
	}
	aggregate, err := repo.Metrics.QueryPanoramaMetricChart(ctx, viewFixtureMetricCaller(t, reader), view.ID, chart.ID)
	must(t, err)
	name := "受理"
	nodeDrill := metricsfixture.PanoramaMetricDrilldownInput{ViewRevision: aggregate.ViewRevision, ChartRevision: aggregate.ChartRevision,
		Keys: []*string{&name}, MeasureID: "minutes", Limit: 1}
	firstPage, err := repo.Metrics.DrilldownPanoramaMetricChart(ctx, viewFixtureMetricCaller(t, reader), view.ID, chart.ID, nodeDrill)
	must(t, err)
	if len(firstPage.Items) != 1 || firstPage.NextCursor == "" {
		t.Fatalf("node drilldown did not page repeated definitions across parents: %+v", firstPage)
	}
	nodeDrill.Cursor = firstPage.NextCursor
	secondPage, err := repo.Metrics.DrilldownPanoramaMetricChart(ctx, viewFixtureMetricCaller(t, reader), view.ID, chart.ID, nodeDrill)
	must(t, err)
	if len(secondPage.Items) != 1 || secondPage.NextCursor != "" {
		t.Fatalf("incorrect last node page: %+v", secondPage)
	}
	seenNodes := map[string]string{}
	for _, item := range append(firstPage.Items, secondPage.Items...) {
		if item.Object == nil || item.Object.Kind != "node" || item.Object.ID != "intake" || item.Record.ID != item.Object.ParentRecordID ||
			item.Object.Status != "active" || item.Object.EstimatedMinutes == nil || len(item.Record.Values) != 0 || item.Record.CanEdit {
			t.Fatalf("node drilldown exposed non-object details or lost node identity: %+v", item)
		}
		seenNodes[item.Record.ID] = item.Contribution
	}
	if seenNodes[firstParent.ID] != "120" || seenNodes[secondParent.ID] != "45" {
		t.Fatalf("published estimates did not reconcile with the nodes: %+v", seenNodes)
	}
	must(t, repo.Definition.RemoveProjectMember(ctx, definitionActorForAPITest(t, admin), second.ID, reader.MemberID))
	_, err = repo.Metrics.DrilldownPanoramaMetricChart(ctx, viewFixtureMetricCaller(t, reader), view.ID, chart.ID, nodeDrill)
	requireDomainError(t, err, http.StatusConflict, "stale_panorama_view_revision")
	assertTotal(query(reader, nodes), 4, "120", "1")
	_, err = repo.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, admin), second.ID, reader.MemberID, "viewer")
	must(t, err)
	flow, err := repo.Nodes.RecordNodeFlow(ctx, workItemActorForAPITest(t, admin), first.ID, firstParent.ID)
	must(t, err)
	_, err = repo.Nodes.ActOnRecordNode(ctx, workItemActorForAPITest(t, admin), first.ID, firstParent.ID, "intake", workitemmodel.RecordNodeActionInput{
		Revision: requireNodeState(t, flow, "intake", "active").ActionRevision, Attempt: 1, Action: "confirm", Values: map[string]json.RawMessage{"extended": json.RawMessage("true")},
	})
	must(t, err)
	completed := nodes
	completed.Filter = &viewsmodel.RecordQueryFilter{FieldID: "status", Operator: "eq", Value: json.RawMessage(`"completed"`)}
	assertTotal(query(reader, completed), 1, "120", "1")
	completedPage, err := repo.Metrics.DrilldownPanoramaMetrics(ctx, viewFixtureMetricCaller(t, reader), view.ID, metricsfixture.PanoramaMetricDrilldownInput{
		Query: metricsQueryInput(completed), Keys: []*string{}, MeasureID: "minutes", ViewRevision: query(reader, completed).ViewRevision,
	})
	must(t, err)
	if len(completedPage.Items) != 1 || completedPage.Items[0].Object == nil || completedPage.Items[0].Object.Status != "completed" ||
		completedPage.Items[0].Record.ID != firstParent.ID || completedPage.Items[0].Contribution != "120" {
		t.Fatalf("object metric used stale node state: %+v", completedPage)
	}

	tasks := viewsmodel.PanoramaMetricQueryInput{Object: "subtask", Measures: measureInputs}
	assertTotal(query(reader, tasks), 4, "85", "3")
	assertTotal(query(admin, tasks), 5, "985", "4")
	page, err := repo.Metrics.DrilldownPanoramaMetrics(ctx, viewFixtureMetricCaller(t, reader), view.ID, metricsfixture.PanoramaMetricDrilldownInput{
		Query: metricsQueryInput(tasks), Keys: []*string{}, MeasureID: "count", ViewRevision: query(reader, tasks).ViewRevision,
	})
	must(t, err)
	wantedParents := map[string]string{ordinary.ID: firstParent.ID, noEstimate.ID: firstParent.ID, linked.ID: firstParent.ID, secondTask.ID: secondParent.ID}
	for _, item := range page.Items {
		if item.Object == nil || item.Object.Kind != "subtask" || item.Object.ID != item.Record.ID ||
			wantedParents[item.Record.ID] == "" || wantedParents[item.Record.ID] != item.Object.ParentRecordID ||
			item.Contribution != "1" || len(item.Record.Values) != 0 || item.Record.CanEdit {
			t.Fatalf("subtask drilldown exposed an incorrect child or parent: %+v", item)
		}
		delete(wantedParents, item.Record.ID)
	}
	if len(wantedParents) != 0 || page.NextCursor != "" {
		t.Fatalf("subtask drilldown lost authorized children: %+v", wantedParents)
	}
	tasks.Measures = append(slices.Clone(tasks.Measures), viewsmodel.PanoramaMetricMeasure{
		ID: "mean-per-task", Operation: "formula", Formula: &viewsmodel.PanoramaMetricFormula{
			Operator: "divide", Left: viewsmodel.PanoramaMetricFormulaOperand{MeasureID: "minutes"},
			Right: viewsmodel.PanoramaMetricFormulaOperand{MeasureID: "count"},
		},
	})
	combined := query(reader, tasks)
	if value := combined.Buckets[0].Values["mean-per-task"]; value == nil || *value != "21.25" {
		t.Fatalf("object formula did not use authorized task totals: %+v", combined)
	}
	page, err = repo.Metrics.DrilldownPanoramaMetrics(ctx, viewFixtureMetricCaller(t, reader), view.ID, metricsfixture.PanoramaMetricDrilldownInput{
		Query: metricsQueryInput(tasks), Keys: []*string{}, MeasureID: "mean-per-task", ViewRevision: query(reader, tasks).ViewRevision,
	})
	must(t, err)
	if len(page.Items) != 4 {
		t.Fatalf("task formula did not reconcile with its base measure contributions: %+v", page)
	}
	for _, item := range page.Items {
		if item.Contribution != "" || item.Contributions["count"] != "1" ||
			(item.Contributions["minutes"] == "") != (item.Record.ID == noEstimate.ID) {
			t.Fatalf("object formula did not project the authorized numeric and count contribution: %+v", item)
		}
	}

	allocationMeasures := []viewsmodel.PanoramaMetricMeasure{
		{ID: "allocated", Operation: "sum", ColumnID: "allocatedMinutes"},
		{ID: "count", Operation: "count"},
		{ID: "scheduled", Operation: "count", Filter: &viewsmodel.RecordQueryFilter{FieldID: "allocatedMinutes", Operator: "is_set"}},
	}
	assertAllocated := func(result metricsfixture.PanoramaMetricResult, sum, count, scheduled string) {
		t.Helper()
		if len(result.Buckets) != 1 {
			t.Fatalf("expected one allocation bucket: %+v", result)
		}
		for id, want := range map[string]string{"allocated": sum, "count": count, "scheduled": scheduled} {
			if got := result.Buckets[0].Values[id]; got == nil || *got != want {
				t.Fatalf("unexpected allocation value for %s, want %s, got %v", id, want, got)
			}
		}
	}
	window := viewsmodel.PanoramaMetricQueryInput{Object: "node", Measures: allocationMeasures,
		DateRange: &viewsmodel.PanoramaMetricDateRange{StartDate: "2026-12-07", EndDate: "2026-12-09"}}
	allocationChart, err := repo.Views.CreatePanoramaMetricChart(ctx, viewFixtureActor(t, admin), view.ID, viewsmodel.MetricChartInput{Display: viewsmodel.MetricChartDisplay{Type: "table"}, Name: "节点区间计划投入", Query: window})
	must(t, err)
	assertAllocated(query(reader, window), "117", "8", "2")
	allocationDrill := metricsfixture.PanoramaMetricDrilldownInput{ViewRevision: readPanoramaChartRevision(t, repo, reader, view.ID, allocationChart.ID), ChartRevision: allocationChart.Revision,
		Keys: []*string{}, MeasureID: "allocated", Limit: 1}
	baselinePage, err := repo.Metrics.DrilldownPanoramaMetricChart(ctx, viewFixtureMetricCaller(t, reader), view.ID, allocationChart.ID, allocationDrill)
	must(t, err)
	if len(baselinePage.Items) != 1 || baselinePage.NextCursor == "" {
		t.Fatalf("expected a paginated allocation drilldown: %+v", baselinePage)
	}
	calendar, err := repo.Planning.UpdateTenantWorkCalendar(ctx, identityTestSubject(t, admin), admin.RequestID, planningfixture.TenantWorkCalendar{
		StandardDailyMinutes: 480,
		WorkingWeekdays:      []int{1, 2, 3, 4, 5}, Rules: []planningfixture.WorkCalendarRule{{Date: "2026-12-16", Working: false}},
	})
	must(t, err)
	assertAllocated(query(reader, window), "117", "8", "2")
	allocationDrill.Cursor = baselinePage.NextCursor
	_, err = repo.Metrics.DrilldownPanoramaMetricChart(ctx, viewFixtureMetricCaller(t, reader), view.ID, allocationChart.ID, allocationDrill)
	requireDomainError(t, err, http.StatusConflict, "stale_panorama_view_revision")
	calendar.Rules = append(calendar.Rules, planningfixture.WorkCalendarRule{Date: "2026-12-09", Working: false})
	_, err = repo.Planning.UpdateTenantWorkCalendar(ctx, identityTestSubject(t, admin), admin.RequestID, calendar)
	must(t, err)
	allocatedChart, err := repo.Metrics.QueryPanoramaMetricChart(ctx, viewFixtureMetricCaller(t, reader), view.ID, allocationChart.ID)
	must(t, err)
	assertAllocated(allocatedChart, "105", "8", "2")
	assertAllocated(query(admin, window), "105", "10", "2")
	allocationDrill.ViewRevision = allocatedChart.ViewRevision
	allocationDrill.Cursor = ""
	allocationDrill.Limit = 5
	allocatedPage, err := repo.Metrics.DrilldownPanoramaMetricChart(ctx, viewFixtureMetricCaller(t, reader), view.ID, allocationChart.ID, allocationDrill)
	must(t, err)
	allocations := map[string]string{firstParent.ID: "60", secondParent.ID: "45"}
	for _, item := range allocatedPage.Items {
		if want := allocations[item.Record.ID]; want == "" || item.Object == nil || item.Object.AllocatedMinutes == nil ||
			*item.Object.AllocatedMinutes != want || item.Contribution != want || item.Object.PlannedStartDate != "2026-12-07" {
			t.Fatalf("node allocation does not reconcile with its contribution: %+v", item)
		}
		delete(allocations, item.Record.ID)
	}
	if len(allocations) != 0 {
		t.Fatalf("allocation buckets lost scheduled nodes: %+v", allocations)
	}
	fractionalWindow := window
	fractionalWindow.DateRange = &viewsmodel.PanoramaMetricDateRange{StartDate: "2026-12-07", EndDate: "2026-12-07"}
	assertAllocated(query(reader, fractionalWindow), "52.5", "8", "2")
	fractionalWindow.Filter = &viewsmodel.RecordQueryFilter{FieldID: "allocatedMinutes", Operator: "lte", Value: json.RawMessage("22.5")}
	assertAllocated(query(reader, fractionalWindow), "22.5", "1", "1")

	subtaskWindow := viewsmodel.PanoramaMetricQueryInput{Object: "subtask", Measures: allocationMeasures}
	assertAllocated(query(reader, subtaskWindow), "85", "4", "3")
	subtaskWindow.DateRange = &viewsmodel.PanoramaMetricDateRange{StartDate: "2026-12-12", EndDate: "2026-12-12"}
	assertAllocated(query(reader, subtaskWindow), "15", "4", "2")
	weekendPage, err := repo.Metrics.DrilldownPanoramaMetrics(ctx, viewFixtureMetricCaller(t, reader), view.ID, metricsfixture.PanoramaMetricDrilldownInput{
		Query: metricsQueryInput(subtaskWindow), Keys: []*string{}, MeasureID: "count", ViewRevision: query(reader, subtaskWindow).ViewRevision,
	})
	must(t, err)
	allocations = map[string]string{ordinary.ID: "15", linked.ID: "0", noEstimate.ID: "", secondTask.ID: ""}
	for _, item := range weekendPage.Items {
		want, exists := allocations[item.Record.ID]
		if !exists || item.Object == nil || (item.Object.AllocatedMinutes == nil) != (want == "") ||
			(item.Object.AllocatedMinutes != nil && *item.Object.AllocatedMinutes != want) {
			t.Fatalf("incorrect weekend, disjoint or incomplete subtask allocation: %+v", item)
		}
		delete(allocations, item.Record.ID)
	}
	if len(allocations) != 0 {
		t.Fatalf("subtask count omitted objects without a useful allocation: %+v", allocations)
	}
	filteredWindow := subtaskWindow
	filteredWindow.Filter = &viewsmodel.RecordQueryFilter{FieldID: "allocatedMinutes", Operator: "gt", Value: json.RawMessage("0")}
	assertAllocated(query(reader, filteredWindow), "15", "1", "1")
	invalidWindow := subtaskWindow
	invalidWindow.Object = "work_item"
	_, err = repo.Metrics.QueryPanoramaMetrics(ctx, viewFixtureMetricCaller(t, reader), view.ID, invalidWindow)
	requireDomainError(t, err, http.StatusBadRequest, "invalid_panorama_metric_date_range")
}
