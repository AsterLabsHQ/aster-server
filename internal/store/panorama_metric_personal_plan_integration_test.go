package store_test

import (
	"context"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"

	"ones.local/backend/internal/store"
	"ones.local/backend/internal/testworld/metricsfixture"
	"ones.local/backend/internal/testworld/planningfixture"
)

func TestPanoramaPersonalPlanMetricsOnPostgres(t *testing.T) {
	ctx := t.Context()
	tracer := &personalPlanProjectionTracer{}
	db := openProjectModelTestDBWithTracer(t, ctx, tracer)
	repo := newDefinitionTestStore(db)
	admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	first := store.Principal{TenantID: admin.TenantID, MemberID: "zhou"}
	second := store.Principal{TenantID: admin.TenantID, MemberID: "chen"}
	participant := store.Principal{TenantID: admin.TenantID, MemberID: "fang"}
	home, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(admin), "个人投入度量")
	must(t, err)
	for _, member := range []store.Principal{first, second, participant} {
		_, err := definitionServiceForTest(repo).SetSpaceMember(ctx, definitionActorForTest(admin), home.ID, member.MemberID, "member")
		must(t, err)
	}
	createSource := func(name, mode string, restricted bool) (store.Project, store.Record) {
		t.Helper()
		space, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(admin), name)
		must(t, err)
		config := nodeFlowConfiguration()
		config.Roles[0].Multiple = true
		config.Workflows[0].NodeFlow.Nodes[0].DefaultScheduleMode = mode
		config.Workflows[0].NodeFlow.Nodes[0].Restricted = restricted
		if restricted {
			config.Workflows[0].NodeFlow.Nodes[1].DefaultScheduleMode = store.NodeScheduleModeDynamic
			config.Workflows[0].NodeFlow.Nodes[1].Restricted = true
		}
		config.Types = append(config.Types, store.ProjectWorkItemType{ID: "open-task", Key: "open-task", Name: "公开任务", IsTask: true},
			store.ProjectWorkItemType{ID: "private-task", Key: "private-task", Name: "内部任务", IsTask: true, Visibility: "participants"})
		release := publishDefinitionFixture(t, repo, admin, space.ID, config)
		project, err := createProjectFromDefinition(ctx, repo, admin, store.CreateProjectInput{
			Name: name, SpaceID: space.ID}, release.Revision)
		must(t, err)
		for _, member := range []store.Principal{first, second, participant} {
			role := "editor"
			if member.MemberID == participant.MemberID {
				role = "viewer"
			}
			_, err := definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), project.ID, member.MemberID, role)
			must(t, err)
		}
		item, err := createRecordForTest(repo, ctx, admin, project.ID, store.CreateRecordInput{Title: "实施", TypeID: "delivery",
			RoleAssignments: map[string][]string{"lead": {first.MemberID, second.MemberID}}}, "")
		must(t, err)
		return project, item
	}
	manual, manualItem := createSource("手动排期", store.NodeScheduleModePerPerson, true)
	dynamic, dynamicItem := createSource("动态排期", store.NodeScheduleModeDynamic, false)
	minutes := func(value int) *int { return &value }
	planning := store.PlanningForTest(repo)
	readPlan := func(actor store.Principal, project store.Project, item store.Record) planningfixture.RecordNodePersonalPlan {
		t.Helper()
		plan, err := planning.GetRecordNodePersonalPlan(ctx, actor, project.ID, item.ID, "intake")
		must(t, err)
		return plan
	}
	writeManual := func(actor store.Principal, item store.Record, estimate int, start, due string) {
		t.Helper()
		plan := readPlan(actor, manual, item)
		_, err := planning.UpdateRecordNodePersonalPlan(ctx, actor, manual.ID, item.ID, "intake", planningfixture.UpdateRecordNodePersonalPlanInput{
			RecordRevision: plan.RecordRevision, Revision: plan.Revision, ScheduleSet: true,
			Schedule: &planningfixture.Schedule{StartDate: start, DueDate: due, EstimateMinutes: minutes(estimate)},
		})
		must(t, err)
	}
	writeManual(first, manualItem, 120, "2026-12-07", "2026-12-08")
	writeManual(second, manualItem, 200, "2026-12-07", "2026-12-11")
	unselected, err := createRecordForTest(repo, ctx, admin, manual.ID, store.CreateRecordInput{Title: "清单外", TypeID: "delivery",
		RoleAssignments: map[string][]string{"lead": {first.MemberID}}}, "")
	must(t, err)
	writeManual(first, unselected, 999, "2026-12-07", "2026-12-08")
	_, err = store.PlanningForTest(repo).UpdateRecordPlan(ctx, admin, dynamic.ID, dynamicItem.ID, store.UpdateRecordPlanInput{
		RecordRevision: planRootRevisionFixture(t, repo, admin, dynamic.ID, dynamicItem.ID), SettingsRevision: planSettingsRevisionFixture(t, repo, admin, dynamic.ID, dynamicItem.ID), RecordPlanSettings: store.RecordPlanSettings{NodeSchedules: []store.RecordPlanNodeSchedule{
			{NodeID: "intake", Schedule: store.Schedule{StartDate: "2026-12-07", DueDate: "2026-12-11", EstimateMinutes: minutes(240)}},
			{NodeID: "build", Schedule: store.Schedule{StartDate: "2026-12-07", DueDate: "2026-12-08", EstimateMinutes: minutes(999)}},
		}},
	})
	must(t, err)
	createTask := func(project store.Project, item store.Record, nodeID, kind, memberID string, estimate int) store.Record {
		t.Helper()
		task, err := createRecordForTest(repo, ctx, admin, project.ID, store.CreateRecordInput{
			Title: kind, TypeID: kind, OwnerID: item.ID, OwnerNodeID: nodeID, AssigneeIDs: []string{memberID},
			Schedule: &store.Schedule{StartDate: "2026-12-07", DueDate: "2026-12-08", EstimateMinutes: minutes(estimate)},
		}, "")
		must(t, err)
		return task
	}
	participantTask := createTask(dynamic, dynamicItem, "intake", "open-task", participant.MemberID, 60)
	createTask(dynamic, dynamicItem, "intake", "private-task", second.MemberID, 800)
	createTask(manual, manualItem, "build", "open-task", participant.MemberID, 500)
	_, err = planning.GetRecordNodePersonalPlan(ctx, participant, manual.ID, manualItem.ID, "build")
	requireDomainError(t, err, http.StatusNotFound, "node_personal_plan_not_found")
	refs := []store.PanoramaViewRecordRef{{ProjectID: manual.ID, RecordID: manualItem.ID}, {ProjectID: dynamic.ID, RecordID: dynamicItem.ID}}
	view, err := viewsServiceForTest(repo).CreatePanoramaView(ctx, viewsActorForTest(admin), store.PanoramaViewInput{
		Name: "固定范围的个人计划", Visibility: "shared", SpaceID: home.ID, Scope: "fixed", Records: &refs,
		Sources: []store.PanoramaViewSource{{ProjectID: manual.ID, TypeID: "delivery"}, {ProjectID: dynamic.ID, TypeID: "delivery"}},
	})
	must(t, err)
	query := store.PanoramaMetricQueryInput{Object: "node_personal_plan",
		Dimensions: []store.PanoramaMetricDimension{{Kind: "column", ColumnID: "memberId"}},
		Measures: []store.PanoramaMetricMeasure{{ID: "raw", Operation: "sum", ColumnID: "estimatedMinutes"},
			{ID: "window", Operation: "sum", ColumnID: "allocatedMinutes"}},
		DateRange: &store.PanoramaMetricDateRange{StartDate: "2026-12-07", EndDate: "2026-12-08"},
	}
	chart, err := viewsServiceForTest(repo).CreatePanoramaMetricChart(ctx, viewsActorForTest(admin), view.ID, store.MetricChartInput{Display: store.MetricChartDisplay{Type: "table"}, Name: "本人节点投入", Query: query})
	must(t, err)
	assertChart := func(actor store.Principal, rows int64, raw, window string) {
		t.Helper()
		result, err := queryPanoramaMetricChart(repo, ctx, actor, view.ID, chart.ID)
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
	page, err := drilldownPanoramaMetricChart(repo, ctx, first, view.ID, chart.ID, drill)
	must(t, err)
	if len(page.Items) != 1 || page.NextCursor == "" {
		t.Fatalf("first page must include a cursor for another current plan: %+v", page)
	}
	drill.Cursor = page.NextCursor
	last, err := drilldownPanoramaMetricChart(repo, ctx, first, view.ID, chart.ID, drill)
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
	_, err = drilldownPanoramaMetricChart(repo, ctx, second, view.ID, chart.ID, otherDrill)
	requireDomainError(t, err, http.StatusBadRequest, "invalid_cursor")
	writeManual(second, manualItem, 205, "2026-12-07", "2026-12-11")
	_, err = drilldownPanoramaMetricChart(repo, ctx, first, view.ID, chart.ID, drill)
	must(t, err)
	assertChart(first, 2, "210", "156")
	plan := readPlan(admin, manual, manualItem)
	_, err = planning.UpdateRecordNodePersonalPlan(ctx, admin, manual.ID, manualItem.ID, "intake", planningfixture.UpdateRecordNodePersonalPlanInput{
		RecordRevision: plan.RecordRevision, Revision: plan.Revision, Mode: store.NodeScheduleModeNodeTotal,
	})
	must(t, err)
	assertChart(first, 1, "90", "36")
	assertChart(second, 1, "800", "320")
	must(t, definitionServiceForTest(repo).RemoveProjectMember(ctx, definitionActorForTest(admin), dynamic.ID, first.MemberID))
	assertChart(first, 0, "", "")
	_, err = drilldownPanoramaMetricChart(repo, ctx, first, view.ID, chart.ID, drill)
	requireDomainError(t, err, http.StatusConflict, "stale_panorama_view_revision")
	_, err = updateRecordForTest(repo, ctx, admin, dynamic.ID, participantTask.ID, store.UpdateRecordInput{
		Revision: participantTask.Revision, Schedule: &store.Schedule{StartDate: "2026-12-07", DueDate: "2026-12-08"},
	})
	must(t, err)
	dateOnly, err := queryPanoramaMetricChart(repo, ctx, participant, view.ID, chart.ID)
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
