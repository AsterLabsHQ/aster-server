package server_test

import (
	"net/http"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	planningbiz "github.com/AsterLabsHQ/aster-server/internal/biz/planning"
	planningmodel "github.com/AsterLabsHQ/aster-server/internal/biz/planning/model"
	viewsmodel "github.com/AsterLabsHQ/aster-server/internal/biz/views/model"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/metricsfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/planningfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestPanoramaPersonalWorkloadMetricsOnPostgres(t *testing.T) {
	ctx := t.Context()
	repo := projectfixture.New(openViewIntegrationDB(t, ctx))
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	first := testworld.Actor{TenantID: admin.TenantID, MemberID: "zhou"}
	second := testworld.Actor{TenantID: admin.TenantID, MemberID: "chen"}
	participant := testworld.Actor{TenantID: admin.TenantID, MemberID: "fang"}
	space, err := repo.Definition.CreateSpace(ctx, definitionActorForAPITest(t, admin), "个人负载时间窗口")
	must(t, err)
	config := projectfixture.NodeFlowDefinition()
	config.Roles[0].Multiple = true
	graph := config.Workflows[0].NodeFlow
	graph.Nodes[0].DefaultScheduleMode = planningmodel.NodeScheduleModePerPerson
	graph.Nodes[1].DefaultScheduleMode = planningmodel.NodeScheduleModeDynamic
	graph.Nodes[4].Restricted = true
	config.Types = append(config.Types, configmodel.ProjectWorkItemType{ID: "open-task", Key: "open-task", Name: "公开任务", IsTask: true},
		configmodel.ProjectWorkItemType{ID: "private-task", Key: "private-task", Name: "受限任务", IsTask: true, Visibility: "participants"})
	release := publishViewFixtureTemplate(t, repo, admin, space.ID, config)
	project, err := createViewFixtureProjectFromTemplate(ctx, repo, definitionActorForAPITest(t, admin), configmodel.CreateProjectInput{
		Name: "多种节点排期", SpaceID: space.ID}, release)
	must(t, err)
	for _, member := range []testworld.Actor{first, second, participant} {
		_, err := repo.Definition.SetSpaceMember(ctx, definitionActorForAPITest(t, admin), space.ID, member.MemberID, "member")
		must(t, err)
		role := "editor"
		if member.MemberID == participant.MemberID {
			role = "viewer"
		}
		_, err = repo.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, admin), project.ID, member.MemberID, role)
		must(t, err)
	}
	parent, err := createAPITestRecord(t, repo.WorkItems, ctx, admin, project.ID, workitemmodel.CreateWorkItemInput{
		Title: "交付负载", TypeID: "delivery", RoleAssignments: map[string][]string{
			"lead": {first.MemberID, second.MemberID}, "developer": {first.MemberID}, "qa": {first.MemberID, second.MemberID},
		},
	}, "")
	must(t, err)
	minutes := func(value int) *int { return &value }
	newSchedule := func(start, end string, estimate int) planningmodel.Schedule {
		return planningmodel.Schedule{StartDate: start, DueDate: end, EstimateMinutes: minutes(estimate)}
	}
	const monday, tuesday, thursday, friday = "2026-12-07", "2026-12-08", "2026-12-10", "2026-12-11"
	manual := planningfixture.Schedule{StartDate: monday, DueDate: friday, EstimateMinutes: minutes(180)}
	plan, err := repo.Planning.GetRecordNodePersonalPlan(ctx, planningActorForAPITest(t, first), project.ID, parent.ID, "intake")
	must(t, err)
	_, err = repo.Planning.UpdateRecordNodePersonalPlan(ctx, planningActorForAPITest(t, first), project.ID, parent.ID, "intake", planningfixture.UpdateRecordNodePersonalPlanInput{
		RecordRevision: plan.RecordRevision, Revision: plan.Revision, ScheduleSet: true, Schedule: &manual,
	})
	must(t, err)
	_, err = repo.Planning.UpdateRecordPlan(ctx, planningActorForAPITest(t, admin), project.ID, parent.ID, planningbiz.UpdateRecordPlanInput{
		RecordRevision: viewFixturePlanRootRevision(t, repo, admin, project.ID, parent.ID), SettingsRevision: viewFixturePlanSettingsRevision(t, repo, admin, project.ID, parent.ID), RecordPlanSettings: planningmodel.RecordPlanSettings{NodeSchedules: []planningmodel.RecordPlanNodeSchedule{
			{NodeID: "build", Schedule: newSchedule(monday, friday, 200)},
			{NodeID: "verify", Schedule: newSchedule(monday, tuesday, 101)},
		}},
	})
	must(t, err)
	createTask := func(node, kind string, schedule planningmodel.Schedule, members ...string) workitemmodel.Record {
		t.Helper()
		task, err := createAPITestRecord(t, repo.WorkItems, ctx, admin, project.ID, workitemmodel.CreateWorkItemInput{
			TypeID: kind, Title: "任务 " + node, OwnerID: parent.ID, OwnerNodeID: node, AssigneeIDs: members, Schedule: (*workitemmodel.Schedule)(&schedule),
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
	_, err = repo.WorkItems.SetRecordArchived(ctx, workItemActorForAPITest(t, admin), project.ID, archived.ID, lifecycleFixtureRevision(t, repo, admin, project.ID, archived.ID), true)
	must(t, err)
	createTask("", "open-task", newSchedule(tuesday, tuesday, 999), first.MemberID)
	view, err := repo.Views.CreatePanoramaView(ctx, viewFixtureActor(t, admin), viewsmodel.PanoramaViewInput{
		Name: "共享个人负载", Visibility: "shared", SpaceID: space.ID,
		Sources: []viewsmodel.PanoramaViewSource{{ProjectID: project.ID, TypeID: "delivery"}},
	})
	must(t, err)
	query := viewsmodel.PanoramaMetricQueryInput{
		Object: "node_personal_workload", DateRange: &viewsmodel.PanoramaMetricDateRange{StartDate: monday, EndDate: tuesday},
		Dimensions: []viewsmodel.PanoramaMetricDimension{{Kind: "column", ColumnID: "memberId"}},
		Measures: []viewsmodel.PanoramaMetricMeasure{{ID: "count", Operation: "count"},
			{ID: "raw", Operation: "sum", ColumnID: "estimatedMinutes"}, {ID: "window", Operation: "sum", ColumnID: "allocatedMinutes"}},
	}
	chart, err := repo.Views.CreatePanoramaMetricChart(ctx, viewFixtureActor(t, admin), view.ID, viewsmodel.MetricChartInput{Display: viewsmodel.MetricChartDisplay{Type: "table"}, Name: "按节点和任务日期分摊", Query: query})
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
	assertChart := func(actor testworld.Actor, count int64, total, window string) {
		t.Helper()
		result, err := repo.Metrics.QueryPanoramaMetricChart(ctx, viewFixtureMetricCaller(t, actor), view.ID, chart.ID)
		must(t, err)
		assertBucket(result, actor.MemberID, count, total, window)
	}
	assertChart(first, 3, "430", "196")
	assertChart(second, 3, "502", "51")
	assertChart(participant, 1, "20", "20")
	result, err := repo.Metrics.QueryPanoramaMetricChart(ctx, viewFixtureMetricCaller(t, admin), view.ID, chart.ID)
	must(t, err)
	if len(result.Buckets) != 0 {
		t.Fatalf("an unrelated administrator saw another member's workloads: %+v", result)
	}
	withoutWindow := query
	withoutWindow.DateRange = nil
	result, err = repo.Metrics.QueryPanoramaMetrics(ctx, viewFixtureMetricCaller(t, first), view.ID, withoutWindow)
	must(t, err)
	assertBucket(result, first.MemberID, 3, "430", "430")
	personalPlan := query
	personalPlan.Object = "node_personal_plan"
	result, err = repo.Metrics.QueryPanoramaMetrics(ctx, viewFixtureMetricCaller(t, first), view.ID, personalPlan)
	must(t, err)
	assertBucket(result, first.MemberID, 2, "380", "152")
	drill := metricsfixture.PanoramaMetricDrilldownInput{ViewRevision: readPanoramaChartRevision(t, repo, first, view.ID, chart.ID), ChartRevision: chart.Revision,
		Keys: []*string{&first.MemberID}, MeasureID: "window", Limit: 1}
	page, err := repo.Metrics.DrilldownPanoramaMetricChart(ctx, viewFixtureMetricCaller(t, first), view.ID, chart.ID, drill)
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
	updated, err := updateAPITestRecord(t, repo.WorkItems, ctx, admin, project.ID, buildTask.ID, workitemtx.UpdateRecordTxInput{Revision: buildTask.Revision, Schedule: (*workitemmodel.Schedule)(&moved)})
	must(t, err)
	assertChart(first, 3, "430", "196")
	_, err = repo.Metrics.DrilldownPanoramaMetricChart(ctx, viewFixtureMetricCaller(t, first), view.ID, chart.ID, drill)
	requireDomainError(t, err, http.StatusConflict, "stale_query_cursor")
	_, err = updateAPITestRecord(t, repo.WorkItems, ctx, admin, project.ID, buildTask.ID, workitemtx.UpdateRecordTxInput{
		Revision: updated.Revision, Schedule: &workitemmodel.Schedule{EstimateMinutes: minutes(80)},
	})
	must(t, err)
	assertChart(first, 3, "430", "68")
	drill.Cursor, drill.MeasureID, drill.Limit = "", "count", 10
	page, err = repo.Metrics.DrilldownPanoramaMetricChart(ctx, viewFixtureMetricCaller(t, first), view.ID, chart.ID, drill)
	must(t, err)
	if len(page.Items) != 3 || page.Items[0].Object == nil || page.Items[0].Object.ID != "build" || page.Items[0].Object.AllocatedMinutes != nil {
		t.Fatalf("missing task dates must keep the row and leave its allocated minutes empty: %+v", page)
	}
	plan, err = repo.Planning.GetRecordNodePersonalPlan(ctx, planningActorForAPITest(t, first), project.ID, parent.ID, "intake")
	must(t, err)
	lowerEstimate := planningfixture.Schedule{StartDate: monday, DueDate: friday, EstimateMinutes: minutes(100)}
	_, err = repo.Planning.UpdateRecordNodePersonalPlan(ctx, planningActorForAPITest(t, first), project.ID, parent.ID, "intake", planningfixture.UpdateRecordNodePersonalPlanInput{
		RecordRevision: plan.RecordRevision, Revision: plan.Revision, ScheduleSet: true, Schedule: &lowerEstimate,
	})
	must(t, err)
	assertChart(first, 3, "385", "50")
}
