package store_test

import (
	"net/http"
	"testing"

	"ones.local/backend/internal/store"
	"ones.local/backend/internal/testworld/metricsfixture"
	"ones.local/backend/internal/testworld/planningfixture"
)

func TestPanoramaPersonalWorkloadMetricsOnPostgres(t *testing.T) {
	ctx := t.Context()
	repo := newDefinitionTestStore(openProjectModelTestDB(t, ctx))
	admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	first := store.Principal{TenantID: admin.TenantID, MemberID: "zhou"}
	second := store.Principal{TenantID: admin.TenantID, MemberID: "chen"}
	participant := store.Principal{TenantID: admin.TenantID, MemberID: "fang"}
	space, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(admin), "个人负载时间窗口")
	must(t, err)
	config := nodeFlowConfiguration()
	config.Roles[0].Multiple = true
	graph := config.Workflows[0].NodeFlow
	graph.Nodes[0].DefaultScheduleMode = store.NodeScheduleModePerPerson
	graph.Nodes[1].DefaultScheduleMode = store.NodeScheduleModeDynamic
	graph.Nodes[4].Restricted = true
	config.Types = append(config.Types, store.ProjectWorkItemType{ID: "open-task", Key: "open-task", Name: "公开任务", IsTask: true},
		store.ProjectWorkItemType{ID: "private-task", Key: "private-task", Name: "受限任务", IsTask: true, Visibility: "participants"})
	release := publishDefinitionFixture(t, repo, admin, space.ID, config)
	project, err := createProjectFromDefinition(ctx, repo, admin, store.CreateProjectInput{
		Name: "多种节点排期", SpaceID: space.ID}, release.Revision)
	must(t, err)
	for _, member := range []store.Principal{first, second, participant} {
		_, err := definitionServiceForTest(repo).SetSpaceMember(ctx, definitionActorForTest(admin), space.ID, member.MemberID, "member")
		must(t, err)
		role := "editor"
		if member.MemberID == participant.MemberID {
			role = "viewer"
		}
		_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), project.ID, member.MemberID, role)
		must(t, err)
	}
	parent, err := createRecordForTest(repo, ctx, admin, project.ID, store.CreateRecordInput{
		Title: "交付负载", TypeID: "delivery", RoleAssignments: map[string][]string{
			"lead": {first.MemberID, second.MemberID}, "developer": {first.MemberID}, "qa": {first.MemberID, second.MemberID},
		},
	}, "")
	must(t, err)
	minutes := func(value int) *int { return &value }
	newSchedule := func(start, end string, estimate int) store.Schedule {
		return store.Schedule{StartDate: start, DueDate: end, EstimateMinutes: minutes(estimate)}
	}
	const monday, tuesday, thursday, friday = "2026-12-07", "2026-12-08", "2026-12-10", "2026-12-11"
	planning := store.PlanningForTest(repo)
	manual := planningfixture.Schedule{StartDate: monday, DueDate: friday, EstimateMinutes: minutes(180)}
	plan, err := planning.GetRecordNodePersonalPlan(ctx, first, project.ID, parent.ID, "intake")
	must(t, err)
	_, err = planning.UpdateRecordNodePersonalPlan(ctx, first, project.ID, parent.ID, "intake", planningfixture.UpdateRecordNodePersonalPlanInput{
		RecordRevision: plan.RecordRevision, Revision: plan.Revision, ScheduleSet: true, Schedule: &manual,
	})
	must(t, err)
	_, err = store.PlanningForTest(repo).UpdateRecordPlan(ctx, admin, project.ID, parent.ID, store.UpdateRecordPlanInput{
		RecordRevision: planRootRevisionFixture(t, repo, admin, project.ID, parent.ID), SettingsRevision: planSettingsRevisionFixture(t, repo, admin, project.ID, parent.ID), RecordPlanSettings: store.RecordPlanSettings{NodeSchedules: []store.RecordPlanNodeSchedule{
			{NodeID: "build", Schedule: newSchedule(monday, friday, 200)},
			{NodeID: "verify", Schedule: newSchedule(monday, tuesday, 101)},
		}},
	})
	must(t, err)
	createTask := func(node, kind string, schedule store.Schedule, members ...string) store.Record {
		t.Helper()
		task, err := createRecordForTest(repo, ctx, admin, project.ID, store.CreateRecordInput{
			TypeID: kind, Title: "任务 " + node, OwnerID: parent.ID, OwnerNodeID: node, AssigneeIDs: members, Schedule: &schedule,
		}, "")
		must(t, err)
		return task
	}
	createTask("intake", "open-task", newSchedule(thursday, friday, 101), first.MemberID, second.MemberID)
	createTask("intake", "open-task", newSchedule(thursday, friday, 85), first.MemberID)
	createTask("intake", "open-task", newSchedule(tuesday, tuesday, 20), participant.MemberID)
	buildTask := createTask("build", "open-task", newSchedule(tuesday, tuesday, 80), first.MemberID)
	createTask("build", "private-task", newSchedule(thursday, friday, 400), second.MemberID)
	createTask("ship", "open-task", newSchedule(tuesday, tuesday, 250), participant.MemberID)
	archived := createTask("build", "open-task", newSchedule(tuesday, tuesday, 999), first.MemberID)
	_, err = setWorkItemArchived(repo, ctx, admin, project.ID, archived.ID, lifecycleFixtureRevision(t, repo, admin, project.ID, archived.ID), true)
	must(t, err)
	createTask("", "open-task", newSchedule(tuesday, tuesday, 999), first.MemberID)
	view, err := viewsServiceForTest(repo).CreatePanoramaView(ctx, viewsActorForTest(admin), store.PanoramaViewInput{
		Name: "共享个人负载", Visibility: "shared", SpaceID: space.ID,
		Sources: []store.PanoramaViewSource{{ProjectID: project.ID, TypeID: "delivery"}},
	})
	must(t, err)
	query := store.PanoramaMetricQueryInput{
		Object: "node_personal_workload", DateRange: &store.PanoramaMetricDateRange{StartDate: monday, EndDate: tuesday},
		Dimensions: []store.PanoramaMetricDimension{{Kind: "column", ColumnID: "memberId"}},
		Measures: []store.PanoramaMetricMeasure{{ID: "count", Operation: "count"},
			{ID: "raw", Operation: "sum", ColumnID: "estimatedMinutes"}, {ID: "window", Operation: "sum", ColumnID: "allocatedMinutes"}},
	}
	chart, err := viewsServiceForTest(repo).CreatePanoramaMetricChart(ctx, viewsActorForTest(admin), view.ID, store.MetricChartInput{Display: store.MetricChartDisplay{Type: "table"}, Name: "按节点和任务日期分摊", Query: query})
	must(t, err)
	assertBucket := func(result metricsfixture.PanoramaMetricResult, memberID string, count int64, total, window string) {
		t.Helper()
		if len(result.Buckets) != 1 || result.Buckets[0].RowCount != count || len(result.Buckets[0].Keys) != 1 ||
			result.Buckets[0].Keys[0] == nil || *result.Buckets[0].Keys[0] != memberID {
			t.Fatalf("unexpected personal workload scope for %s: %+v", memberID, result)
		}
		values := result.Buckets[0].Values
		if values["raw"] == nil || values["window"] == nil {
			t.Fatalf("missing workload values for %s: %+v", memberID, values)
		}
		if *values["raw"] != total || *values["window"] != window {
			t.Fatalf("%s workload raw/window = %s/%s, want %s/%s", memberID, *values["raw"], *values["window"], total, window)
		}
	}
	assertChart := func(actor store.Principal, count int64, total, window string) {
		t.Helper()
		result, err := queryPanoramaMetricChart(repo, ctx, actor, view.ID, chart.ID)
		must(t, err)
		assertBucket(result, actor.MemberID, count, total, window)
	}
	assertChart(first, 3, "430", "196")
	assertChart(second, 3, "502", "51")
	assertChart(participant, 1, "20", "20")
	result, err := queryPanoramaMetricChart(repo, ctx, admin, view.ID, chart.ID)
	must(t, err)
	if len(result.Buckets) != 0 {
		t.Fatalf("an unrelated administrator saw another member's workloads: %+v", result)
	}
	withoutWindow := query
	withoutWindow.DateRange = nil
	result, err = queryPanoramaMetrics(repo, ctx, first, view.ID, withoutWindow)
	must(t, err)
	assertBucket(result, first.MemberID, 3, "430", "430")
	legacy := query
	legacy.Object = "node_personal_plan"
	result, err = queryPanoramaMetrics(repo, ctx, first, view.ID, legacy)
	must(t, err)
	assertBucket(result, first.MemberID, 2, "380", "152")
	drill := metricsfixture.PanoramaMetricDrilldownInput{ViewRevision: readPanoramaChartRevision(t, repo, first, view.ID, chart.ID), ChartRevision: chart.Revision,
		Keys: []*string{&first.MemberID}, MeasureID: "window", Limit: 1}
	page, err := drilldownPanoramaMetricChart(repo, ctx, first, view.ID, chart.ID, drill)
	must(t, err)
	if len(page.Items) != 1 || page.NextCursor == "" {
		t.Fatalf("missing workload drilldown or pagination: %+v", page)
	}
	item := page.Items[0]
	if item.Object == nil || item.Object.Kind != "node_personal_workload" || item.Object.ID != "build" ||
		item.Object.MemberID != first.MemberID || item.Object.ParentRecordID != parent.ID ||
		item.Object.EstimatedMinutes == nil || *item.Object.EstimatedMinutes != 200 || item.Contribution != "128" ||
		item.Object.PlannedStartDate != monday || item.Object.PlannedDueDate != friday || len(item.Record.Values) != 0 {
		t.Fatalf("unexpected workload drilldown: %+v", item)
	}
	drill.Cursor = page.NextCursor
	moved := newSchedule(monday, monday, 80)
	updated, err := updateRecordForTest(repo, ctx, admin, project.ID, buildTask.ID, store.UpdateRecordInput{Revision: buildTask.Revision, Schedule: &moved})
	must(t, err)
	assertChart(first, 3, "430", "196")
	_, err = drilldownPanoramaMetricChart(repo, ctx, first, view.ID, chart.ID, drill)
	requireDomainError(t, err, http.StatusConflict, "stale_query_cursor")
	_, err = updateRecordForTest(repo, ctx, admin, project.ID, buildTask.ID, store.UpdateRecordInput{
		Revision: updated.Revision, Schedule: &store.Schedule{EstimateMinutes: minutes(80)},
	})
	must(t, err)
	assertChart(first, 3, "430", "68")
	drill.Cursor, drill.MeasureID, drill.Limit = "", "count", 10
	page, err = drilldownPanoramaMetricChart(repo, ctx, first, view.ID, chart.ID, drill)
	must(t, err)
	if len(page.Items) != 3 || page.Items[0].Object == nil || page.Items[0].Object.ID != "build" || page.Items[0].Object.AllocatedMinutes != nil {
		t.Fatalf("missing task dates must keep the row and leave its allocated minutes empty: %+v", page)
	}
	plan, err = planning.GetRecordNodePersonalPlan(ctx, first, project.ID, parent.ID, "intake")
	must(t, err)
	lowerEstimate := planningfixture.Schedule{StartDate: monday, DueDate: friday, EstimateMinutes: minutes(100)}
	_, err = planning.UpdateRecordNodePersonalPlan(ctx, first, project.ID, parent.ID, "intake", planningfixture.UpdateRecordNodePersonalPlanInput{
		RecordRevision: plan.RecordRevision, Revision: plan.Revision, ScheduleSet: true, Schedule: &lowerEstimate,
	})
	must(t, err)
	assertChart(first, 3, "385", "50")
}
