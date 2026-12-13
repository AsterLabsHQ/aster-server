package server_test

import (
	"context"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	definitionmodel "github.com/AsterLabsHQ/aster-server/internal/biz/definition/model"
	planningbiz "github.com/AsterLabsHQ/aster-server/internal/biz/planning"
	planningmodel "github.com/AsterLabsHQ/aster-server/internal/biz/planning/model"
	viewsmodel "github.com/AsterLabsHQ/aster-server/internal/biz/views/model"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/metricsfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/planningfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestPanoramaPersonalPlanMetricsOnPostgres(t *testing.T) {
	ctx := t.Context()
	tracer := &personalPlanProjectionTracer{}
	db := pgfixture.OpenWithTracer(t, ctx, tracer)
	repo := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	first := testworld.Actor{TenantID: admin.TenantID, MemberID: "zhou"}
	second := testworld.Actor{TenantID: admin.TenantID, MemberID: "chen"}
	participant := testworld.Actor{TenantID: admin.TenantID, MemberID: "fang"}
	home, err := repo.Definition.CreateSpace(ctx, definitionActorForAPITest(t, admin), "个人投入度量")
	must(t, err)
	for _, member := range []testworld.Actor{first, second, participant} {
		_, err := repo.Definition.SetSpaceMember(ctx, definitionActorForAPITest(t, admin), home.ID, member.MemberID, "member")
		must(t, err)
	}
	createSource := func(name, mode string, restricted bool) (definitionmodel.Project, workitemmodel.Record) {
		t.Helper()
		space, err := repo.Definition.CreateSpace(ctx, definitionActorForAPITest(t, admin), name)
		must(t, err)
		config := projectfixture.NodeFlowDefinition()
		config.Roles[0].Multiple = true
		config.Workflows[0].NodeFlow.Nodes[0].DefaultScheduleMode = mode
		config.Workflows[0].NodeFlow.Nodes[0].Restricted = restricted
		if restricted {
			config.Workflows[0].NodeFlow.Nodes[1].DefaultScheduleMode = planningmodel.NodeScheduleModeDynamic
			config.Workflows[0].NodeFlow.Nodes[1].Restricted = true
		}
		config.Types = append(config.Types, configmodel.ProjectWorkItemType{ID: "open-task", Key: "open-task", Name: "公开任务", IsTask: true},
			configmodel.ProjectWorkItemType{ID: "private-task", Key: "private-task", Name: "内部任务", IsTask: true, Visibility: "participants"})
		release := publishViewFixtureTemplate(t, repo, admin, space.ID, config)
		project, err := createViewFixtureProjectFromTemplate(ctx, repo, definitionActorForAPITest(t, admin), configmodel.CreateProjectInput{
			Name: name, SpaceID: space.ID}, release)
		must(t, err)
		for _, member := range []testworld.Actor{first, second, participant} {
			role := "editor"
			if member.MemberID == participant.MemberID {
				role = "viewer"
			}
			_, err := repo.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, admin), project.ID, member.MemberID, role)
			must(t, err)
		}
		item, err := createAPITestRecord(t, repo.WorkItems, ctx, admin, project.ID, workitemmodel.CreateWorkItemInput{Title: "实施", TypeID: "delivery",
			RoleAssignments: map[string][]string{"lead": {first.MemberID, second.MemberID}}}, "")
		must(t, err)
		return project, item
	}
	manual, manualItem := createSource("手动排期", planningmodel.NodeScheduleModePerPerson, true)
	dynamic, dynamicItem := createSource("动态排期", planningmodel.NodeScheduleModeDynamic, false)
	minutes := func(value int) *int { return &value }
	readPlan := func(actor testworld.Actor, project definitionmodel.Project, item workitemmodel.Record) planningfixture.RecordNodePersonalPlan {
		t.Helper()
		plan, err := repo.Planning.GetRecordNodePersonalPlan(ctx, planningActorForAPITest(t, actor), project.ID, item.ID, "intake")
		must(t, err)
		return plan
	}
	writeManual := func(actor testworld.Actor, item workitemmodel.Record, estimate int, start, due string) {
		t.Helper()
		plan := readPlan(actor, manual, item)
		_, err := repo.Planning.UpdateRecordNodePersonalPlan(ctx, planningActorForAPITest(t, actor), manual.ID, item.ID, "intake", planningfixture.UpdateRecordNodePersonalPlanInput{
			RecordRevision: plan.RecordRevision, Revision: plan.Revision, ScheduleSet: true,
			Schedule: &planningfixture.Schedule{StartDate: start, DueDate: due, EstimateMinutes: minutes(estimate)},
		})
		must(t, err)
	}
	writeManual(first, manualItem, 120, "2026-12-07", "2026-12-08")
	writeManual(second, manualItem, 200, "2026-12-07", "2026-12-11")
	unselected, err := createAPITestRecord(t, repo.WorkItems, ctx, admin, manual.ID, workitemmodel.CreateWorkItemInput{Title: "清单外", TypeID: "delivery",
		RoleAssignments: map[string][]string{"lead": {first.MemberID}}}, "")
	must(t, err)
	writeManual(first, unselected, 999, "2026-12-07", "2026-12-08")
	_, err = repo.Planning.UpdateRecordPlan(ctx, planningActorForAPITest(t, admin), dynamic.ID, dynamicItem.ID, planningbiz.UpdateRecordPlanInput{
		RecordRevision: viewFixturePlanRootRevision(t, repo, admin, dynamic.ID, dynamicItem.ID), SettingsRevision: viewFixturePlanSettingsRevision(t, repo, admin, dynamic.ID, dynamicItem.ID), RecordPlanSettings: planningmodel.RecordPlanSettings{NodeSchedules: []planningmodel.RecordPlanNodeSchedule{
			{NodeID: "intake", Schedule: planningmodel.Schedule{StartDate: "2026-12-07", DueDate: "2026-12-11", EstimateMinutes: minutes(240)}},
			{NodeID: "build", Schedule: planningmodel.Schedule{StartDate: "2026-12-07", DueDate: "2026-12-08", EstimateMinutes: minutes(999)}},
		}},
	})
	must(t, err)
	createTask := func(project definitionmodel.Project, item workitemmodel.Record, nodeID, kind, memberID string, estimate int) workitemmodel.Record {
		t.Helper()
		task, err := createAPITestRecord(t, repo.WorkItems, ctx, admin, project.ID, workitemmodel.CreateWorkItemInput{
			Title: kind, TypeID: kind, OwnerID: item.ID, OwnerNodeID: nodeID, AssigneeIDs: []string{memberID},
			Schedule: &workitemmodel.Schedule{StartDate: "2026-12-07", DueDate: "2026-12-08", EstimateMinutes: minutes(estimate)},
		}, "")
		must(t, err)
		return task
	}
	participantTask := createTask(dynamic, dynamicItem, "intake", "open-task", participant.MemberID, 60)
	createTask(dynamic, dynamicItem, "intake", "private-task", second.MemberID, 800)
	createTask(manual, manualItem, "build", "open-task", participant.MemberID, 500)
	_, err = repo.Planning.GetRecordNodePersonalPlan(ctx, planningActorForAPITest(t, participant), manual.ID, manualItem.ID, "build")
	requireDomainError(t, err, http.StatusNotFound, "node_personal_plan_not_found")
	refs := []viewsmodel.PanoramaViewRecordRef{{ProjectID: manual.ID, RecordID: manualItem.ID}, {ProjectID: dynamic.ID, RecordID: dynamicItem.ID}}
	view, err := repo.Views.CreatePanoramaView(ctx, viewFixtureActor(t, admin), viewsmodel.PanoramaViewInput{
		Name: "固定范围的个人计划", Visibility: "shared", SpaceID: home.ID, Scope: "fixed", Records: &refs,
		Sources: []viewsmodel.PanoramaViewSource{{ProjectID: manual.ID, TypeID: "delivery"}, {ProjectID: dynamic.ID, TypeID: "delivery"}},
	})
	must(t, err)
	query := viewsmodel.PanoramaMetricQueryInput{Object: "node_personal_plan",
		Dimensions: []viewsmodel.PanoramaMetricDimension{{Kind: "column", ColumnID: "memberId"}},
		Measures: []viewsmodel.PanoramaMetricMeasure{{ID: "raw", Operation: "sum", ColumnID: "estimatedMinutes"},
			{ID: "window", Operation: "sum", ColumnID: "allocatedMinutes"}},
		DateRange: &viewsmodel.PanoramaMetricDateRange{StartDate: "2026-12-07", EndDate: "2026-12-08"},
	}
	chart, err := repo.Views.CreatePanoramaMetricChart(ctx, viewFixtureActor(t, admin), view.ID, viewsmodel.MetricChartInput{Display: viewsmodel.MetricChartDisplay{Type: "table"}, Name: "本人节点投入", Query: query})
	must(t, err)
	assertChart := func(actor testworld.Actor, rows int64, raw, window string) {
		t.Helper()
		result, err := repo.Metrics.QueryPanoramaMetricChart(ctx, viewFixtureMetricCaller(t, actor), view.ID, chart.ID)
		must(t, err)
		if rows == 0 {
			if len(result.Buckets) != 0 {
				t.Fatalf("%s saw another member's plan: %+v", actor.MemberID, result)
			}
			return
		}
		if len(result.Buckets) != 1 {
			t.Fatalf("%s expected one member bucket: %+v", actor.MemberID, result)
		}
		bucket := result.Buckets[0]
		if bucket.RowCount != rows || len(bucket.Keys) != 1 || bucket.Keys[0] == nil || *bucket.Keys[0] != actor.MemberID ||
			bucket.Values["raw"] == nil || bucket.Values["window"] == nil {
			t.Fatalf("unexpected metrics for %s: %+v", actor.MemberID, bucket)
		}
		if *bucket.Values["raw"] != raw || *bucket.Values["window"] != window {
			t.Fatalf("%s raw/window minutes = %s/%s, want %s/%s", actor.MemberID, *bucket.Values["raw"], *bucket.Values["window"], raw, window)
		}
	}
	assertChart(first, 2, "210", "156")
	assertChart(second, 2, "1000", "400")
	assertChart(participant, 1, "60", "60")
	if tracer.visibleTaskProjections.Swap(0) == 0 {
		t.Fatal("test needs to observe a dynamic plan projection for a contributor")
	}
	assertChart(admin, 0, "", "")
	if queries := tracer.visibleTaskProjections.Load(); queries != 0 {
		t.Fatalf("ran %d dynamic task projections for a member with no candidate plans", queries)
	}
	drill := metricsfixture.PanoramaMetricDrilldownInput{ViewRevision: readPanoramaChartRevision(t, repo, first, view.ID, chart.ID), ChartRevision: chart.Revision,
		Keys: []*string{&first.MemberID}, MeasureID: "window", Limit: 1}
	page, err := repo.Metrics.DrilldownPanoramaMetricChart(ctx, viewFixtureMetricCaller(t, first), view.ID, chart.ID, drill)
	must(t, err)
	if len(page.Items) != 1 || page.NextCursor == "" {
		t.Fatalf("first page must include a cursor for another current plan: %+v", page)
	}
	drill.Cursor = page.NextCursor
	last, err := repo.Metrics.DrilldownPanoramaMetricChart(ctx, viewFixtureMetricCaller(t, first), view.ID, chart.ID, drill)
	must(t, err)
	if len(last.Items) != 1 || last.NextCursor != "" {
		t.Fatalf("last page must include only the other plan: %+v", last)
	}
	byProject := map[string]string{}
	for _, row := range append(page.Items, last.Items...) {
		if row.Object == nil || row.Object.Kind != "node_personal_plan" || row.Object.ID != "intake" ||
			row.Object.MemberID != first.MemberID || row.Object.ParentRecordID != row.Record.ID || row.Object.EstimatedMinutes == nil ||
			row.Object.PlannedStartDate != "2026-12-07" || row.Object.AllocatedMinutes == nil || *row.Object.AllocatedMinutes != row.Contribution ||
			row.Object.ActualMinutes != nil || row.Object.EntryCount != nil || len(row.Record.Values) != 0 {
			t.Fatalf("unexpected personal plan drilldown row: %+v", row)
		}
		byProject[row.Project.ID] = row.Contribution
	}
	if byProject[manual.ID] != "120" || byProject[dynamic.ID] != "36" {
		t.Fatalf("wrong plan contributions: %+v", byProject)
	}
	otherDrill := drill
	otherDrill.ViewRevision = readPanoramaChartRevision(t, repo, second, view.ID, chart.ID)
	_, err = repo.Metrics.DrilldownPanoramaMetricChart(ctx, viewFixtureMetricCaller(t, second), view.ID, chart.ID, otherDrill)
	requireDomainError(t, err, http.StatusBadRequest, "invalid_cursor")
	writeManual(second, manualItem, 205, "2026-12-07", "2026-12-11")
	_, err = repo.Metrics.DrilldownPanoramaMetricChart(ctx, viewFixtureMetricCaller(t, first), view.ID, chart.ID, drill)
	must(t, err)
	assertChart(first, 2, "210", "156")
	plan := readPlan(admin, manual, manualItem)
	_, err = repo.Planning.UpdateRecordNodePersonalPlan(ctx, planningActorForAPITest(t, admin), manual.ID, manualItem.ID, "intake", planningfixture.UpdateRecordNodePersonalPlanInput{
		RecordRevision: plan.RecordRevision, Revision: plan.Revision, Mode: planningmodel.NodeScheduleModeNodeTotal,
	})
	must(t, err)
	assertChart(first, 1, "90", "36")
	assertChart(second, 1, "800", "320")
	must(t, repo.Definition.RemoveProjectMember(ctx, definitionActorForAPITest(t, admin), dynamic.ID, first.MemberID))
	assertChart(first, 0, "", "")
	_, err = repo.Metrics.DrilldownPanoramaMetricChart(ctx, viewFixtureMetricCaller(t, first), view.ID, chart.ID, drill)
	requireDomainError(t, err, http.StatusConflict, "stale_panorama_view_revision")
	_, err = updateAPITestRecord(t, repo.WorkItems, ctx, admin, dynamic.ID, participantTask.ID, workitemtx.UpdateRecordTxInput{
		Revision: participantTask.Revision, Schedule: &workitemmodel.Schedule{StartDate: "2026-12-07", DueDate: "2026-12-08"},
	})
	must(t, err)
	dateOnly, err := repo.Metrics.QueryPanoramaMetricChart(ctx, viewFixtureMetricCaller(t, participant), view.ID, chart.ID)
	must(t, err)
	if len(dateOnly.Buckets) != 1 || dateOnly.Buckets[0].RowCount != 1 || dateOnly.Buckets[0].Values["raw"] != nil || dateOnly.Buckets[0].Values["window"] != nil {
		t.Fatalf("the participant's date-only schedule must retain its row and empty estimates: %+v", dateOnly)
	}
}

type personalPlanProjectionTracer struct {
	visibleTaskProjections atomic.Int64
}

func (tracer *personalPlanProjectionTracer) TraceQueryStart(ctx context.Context, _ *pgx.Conn, query pgx.TraceQueryStartData) context.Context {
	if strings.Contains(query.SQL, "to_char(task.planned_start_date") && strings.Contains(query.SQL, "jsonb_agg(a.member_id") {
		tracer.visibleTaskProjections.Add(1)
	}
	return ctx
}

func (*personalPlanProjectionTracer) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {
}
