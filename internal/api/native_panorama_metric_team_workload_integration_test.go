package api_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"

	"ones.local/backend/internal/contracts/definitioncontract"
	"ones.local/backend/internal/contracts/planningcontract"
	"ones.local/backend/internal/contracts/viewscontract"
	"ones.local/backend/internal/contracts/workitemcontract"
	"ones.local/backend/internal/domain/identity"
	"ones.local/backend/internal/domain/planning"
	"ones.local/backend/internal/kernel/configmodel"
	"ones.local/backend/internal/platform/schema"
	"ones.local/backend/internal/tools/testworld"
	"ones.local/backend/internal/tools/testworld/definitionfixture"
	"ones.local/backend/internal/tools/testworld/metricsfixture"
	"ones.local/backend/internal/tools/testworld/pgfixture"
	"ones.local/backend/internal/tools/testworld/planningfixture"
	"ones.local/backend/internal/tools/testworld/projectfixture"
)

func TestPanoramaTeamWorkloadMetricsOnPostgres(t *testing.T) {
	ctx := t.Context()
	tracer := &personalPlanProjectionTracer{}
	repo := projectfixture.New(pgfixture.OpenWithTracer(t, ctx, tracer))
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	member := func(id string) testworld.Actor { return testworld.Actor{TenantID: admin.TenantID, MemberID: id} }
	first, second, analyst, outsider := member("zhou"), member("chen"), member("lin"), member("fang")
	group, err := repo.Identity.CreateTenantPermissionGroup(ctx, identityTestSubject(t, admin), admin.RequestID, identity.CreateTenantPermissionGroupInput{
		Name: "跨项目排期分析", MemberIDs: []string{analyst.MemberID},
	})
	must(t, err)
	home, err := repo.Definition.CreateSpace(ctx, definitionActorForAPITest(t, admin), "共享人员排期")
	must(t, err)
	for _, actor := range []testworld.Actor{first, second, analyst, outsider} {
		_, err := repo.Definition.SetSpaceMember(ctx, definitionActorForAPITest(t, admin), home.ID, actor.MemberID, "member")
		must(t, err)
	}
	teamRule := &configmodel.WorkItemActionPolicy{TeamWorkload: &configmodel.WorkItemActionRule{GroupIDs: []string{group.ID}, RoleIDs: []string{"lead"}}}
	adminRule := &configmodel.WorkItemActionPolicy{TeamWorkload: &configmodel.WorkItemActionRule{}}
	newSource := func(name, visibility string, policy *configmodel.WorkItemActionPolicy, editablePlan bool) (definitioncontract.Space, definitioncontract.Project, workitemcontract.Record) {
		t.Helper()
		space, err := repo.Definition.CreateSpace(ctx, definitionActorForAPITest(t, admin), name)
		must(t, err)
		config := projectfixture.NodeFlowDefinition()
		config.Roles[0].Multiple = true
		config.Types[0].Visibility, config.Types[0].ActionPolicy = visibility, policy
		if editablePlan {
			graph := config.Workflows[0].NodeFlow
			graph.Nodes[0].DefaultScheduleMode = planningcontract.NodeScheduleModePerPerson
			graph.Nodes[1].DefaultScheduleMode = planningcontract.NodeScheduleModeDynamic
			graph.Nodes[4].Restricted = true
			config.Types = append(config.Types, configmodel.ProjectWorkItemType{ID: "open-task", Key: "open-task", Name: "公开任务", IsTask: true},
				configmodel.ProjectWorkItemType{ID: "private-task", Key: "private-task", Name: "内部任务", IsTask: true, Visibility: "participants"})
		}
		release := publishViewFixtureTemplate(t, repo, admin, space.ID, config)
		project, err := createViewFixtureProjectFromTemplate(ctx, repo, definitionActorForAPITest(t, admin), configmodel.CreateProjectInput{
			Name: name, SpaceID: space.ID}, release)
		must(t, err)
		for _, actor := range []testworld.Actor{first, second, analyst, outsider} {
			role := "viewer"
			if actor.MemberID == first.MemberID || actor.MemberID == second.MemberID {
				role = "editor"
			}
			_, err := repo.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, admin), project.ID, actor.MemberID, role)
			must(t, err)
		}
		item, err := createAPITestRecord(t, repo.WorkItems, ctx, admin, project.ID, workitemcontract.CreateWorkItemInput{
			TypeID: "delivery", Title: name,
			RoleAssignments: map[string][]string{"lead": {first.MemberID, second.MemberID}, "developer": {first.MemberID}},
		}, "")
		must(t, err)
		return space, project, item
	}
	allowedSpace, allowed, item := newSource("团队已授权", "", teamRule, true)
	_, disabled, disabledItem := newSource("团队未开启", "", nil, false)
	_, adminOnly, adminItem := newSource("仅允许管理员", "", adminRule, false)
	_, private, privateItem := newSource("仅参与人可见", "participants", teamRule, false)
	const monday, tuesday, thursday, friday = "2026-12-07", "2026-12-08", "2026-12-10", "2026-12-11"
	schedule := func(start, due string, minutes int) planningcontract.Schedule {
		return planningcontract.Schedule{StartDate: start, DueDate: due, EstimateMinutes: &minutes}
	}
	setManual := func(actor testworld.Actor, value planningcontract.Schedule) {
		t.Helper()
		plan, err := repo.Planning.GetRecordNodePersonalPlan(ctx, planningActorForAPITest(t, actor), allowed.ID, item.ID, "intake")
		must(t, err)
		_, err = repo.Planning.UpdateRecordNodePersonalPlan(ctx, planningActorForAPITest(t, actor), allowed.ID, item.ID, "intake", planningfixture.UpdateRecordNodePersonalPlanInput{
			RecordRevision: plan.RecordRevision, Revision: plan.Revision, ScheduleSet: true,
			Schedule: &planningfixture.Schedule{StartDate: value.StartDate, DueDate: value.DueDate, EstimateMinutes: value.EstimateMinutes},
		})
		must(t, err)
	}
	setManual(first, schedule(monday, tuesday, 100))
	setManual(second, schedule(thursday, friday, 200))
	setPublished := func(project definitioncontract.Project, parent workitemcontract.Record, nodes ...planningcontract.RecordPlanNodeSchedule) {
		t.Helper()
		_, err := repo.Planning.UpdateRecordPlan(ctx, planningActorForAPITest(t, admin), project.ID, parent.ID, planning.UpdateRecordPlanInput{
			RecordRevision: viewFixturePlanRootRevision(t, repo, admin, project.ID, parent.ID), SettingsRevision: viewFixturePlanSettingsRevision(t, repo, admin, project.ID, parent.ID), RecordPlanSettings: planningcontract.RecordPlanSettings{NodeSchedules: nodes},
		})
		must(t, err)
	}
	setPublished(allowed, item,
		planningcontract.RecordPlanNodeSchedule{NodeID: "build", Schedule: schedule(monday, friday, 200)},
		planningcontract.RecordPlanNodeSchedule{NodeID: "ship", Schedule: schedule(tuesday, tuesday, 120)})
	setPublished(disabled, disabledItem, planningcontract.RecordPlanNodeSchedule{NodeID: "intake", Schedule: schedule(monday, tuesday, 778)})
	setPublished(adminOnly, adminItem, planningcontract.RecordPlanNodeSchedule{NodeID: "intake", Schedule: schedule(monday, tuesday, 334)})
	setPublished(private, privateItem, planningcontract.RecordPlanNodeSchedule{NodeID: "intake", Schedule: schedule(monday, tuesday, 888)})
	createTask := func(kind, title, memberID string, value planningcontract.Schedule) {
		t.Helper()
		_, err := createAPITestRecord(t, repo.WorkItems, ctx, admin, allowed.ID, workitemcontract.CreateWorkItemInput{
			TypeID: kind, Title: title, OwnerID: item.ID, OwnerNodeID: "build", AssigneeIDs: []string{memberID}, Schedule: (*workitemcontract.Schedule)(&value),
		}, "")
		must(t, err)
	}
	createTask("open-task", "可计入团队的任务", second.MemberID, schedule(tuesday, tuesday, 60))
	const hiddenTaskTitle = "analyst-must-not-see-private-task"
	createTask("private-task", hiddenTaskTitle, admin.MemberID, schedule(monday, tuesday, 800))
	var sources []viewscontract.PanoramaViewSource
	for _, project := range []definitioncontract.Project{allowed, disabled, adminOnly, private} {
		sources = append(sources, viewscontract.PanoramaViewSource{ProjectID: project.ID, TypeID: "delivery"})
	}
	view, err := repo.Views.CreatePanoramaView(ctx, viewFixtureActor(t, admin), viewscontract.PanoramaViewInput{Name: "团队节点投入", Visibility: "shared", SpaceID: home.ID, Sources: sources})
	must(t, err)
	input := viewscontract.PanoramaMetricQueryInput{
		Object: "node_team_workload", DateRange: &viewscontract.PanoramaMetricDateRange{StartDate: monday, EndDate: tuesday},
		Dimensions: []viewscontract.PanoramaMetricDimension{{Kind: "project"}, {Kind: "column", ColumnID: "memberId"}},
		Measures: []viewscontract.PanoramaMetricMeasure{{ID: "raw", Operation: "sum", ColumnID: "estimatedMinutes"},
			{ID: "window", Operation: "sum", ColumnID: "allocatedMinutes"}},
	}
	chart, err := repo.Views.CreatePanoramaMetricChart(ctx, viewFixtureActor(t, admin), view.ID, viewscontract.MetricChartInput{Display: viewscontract.MetricChartDisplay{Type: "table"}, Name: "项目和人员负载", Query: input})
	must(t, err)
	metrics := func(actor testworld.Actor) metricsfixture.PanoramaMetricResult {
		t.Helper()
		result, err := repo.Metrics.QueryPanoramaMetricChart(ctx, viewFixtureMetricCaller(t, actor), view.ID, chart.ID)
		must(t, err)
		return result
	}
	assertBucket := func(result metricsfixture.PanoramaMetricResult, projectID, memberID string, rows int64, raw, window string) {
		t.Helper()
		for _, bucket := range result.Buckets {
			if len(bucket.Keys) != 2 || bucket.Keys[0] == nil || bucket.Keys[1] == nil || *bucket.Keys[0] != projectID || *bucket.Keys[1] != memberID {
				continue
			}
			if bucket.RowCount != rows || bucket.Values["raw"] == nil || bucket.Values["window"] == nil {
				t.Fatalf("unexpected workload bucket for %s: %+v", memberID, bucket)
			}
			if *bucket.Values["raw"] != raw || *bucket.Values["window"] != window {
				t.Fatalf("%s raw/window = %s/%s, want %s/%s", memberID, *bucket.Values["raw"], *bucket.Values["window"], raw, window)
			}
			return
		}
		t.Fatalf("missing workload bucket for project %s and member %s: %+v", projectID, memberID, result)
	}
	result := metrics(analyst)
	if len(result.Buckets) != 2 {
		t.Fatalf("group grant exposed restricted project rows or task assignees: %+v", result)
	}
	assertBucket(result, allowed.ID, first.MemberID, 2, "240", "156")
	assertBucket(result, allowed.ID, second.MemberID, 2, "260", "60")
	roleResult := metrics(first)
	assertBucket(roleResult, allowed.ID, first.MemberID, 3, "300", "216")
	assertBucket(roleResult, allowed.ID, second.MemberID, 3, "320", "120")
	assertBucket(roleResult, private.ID, second.MemberID, 1, "444", "444")
	adminResult := metrics(admin)
	assertBucket(adminResult, adminOnly.ID, first.MemberID, 1, "167", "167")
	assertBucket(adminResult, allowed.ID, admin.MemberID, 1, "800", "800")
	if slices.ContainsFunc(adminResult.Buckets, func(bucket metricsfixture.PanoramaMetricBucket) bool {
		return bucket.Keys[0] != nil && *bucket.Keys[0] == disabled.ID
	}) {
		t.Fatal("project admin bypassed the missing team rule")
	}
	if result := metrics(outsider); len(result.Buckets) != 0 {
		t.Fatalf("shared chart granted the viewer new permissions: %+v", result)
	}
	preview := func(actor testworld.Actor, project definitioncontract.Project, record workitemcontract.Record) definitionfixture.ProjectRecordPermissionPreview {
		t.Helper()
		decision, err := repo.Definition.PreviewProjectPermissions(ctx, definitionActorForAPITest(t, admin), project.ID, definitionfixture.ProjectPermissionPreviewInput{
			MemberID: actor.MemberID, TypeID: record.TypeID, RecordID: record.ID,
		})
		must(t, err)
		return *decision.Record
	}
	if decision := preview(analyst, allowed, item); !decision.TeamWorkload.Allowed || decision.TeamWorkTime.Allowed {
		t.Fatalf("planned and actual team permissions must be independent: %+v", decision)
	}
	if decision := preview(admin, disabled, disabledItem); !decision.Read.Allowed || decision.TeamWorkload.Reason != "team_workload_forbidden" {
		t.Fatalf("preview did not reflect the disabled team workload: %+v", decision)
	}
	usage, err := repo.Definition.SpacePermissionGroupUsage(ctx, definitionActorForAPITest(t, admin), allowedSpace.ID, group.ID, definitionfixture.PermissionGroupUsageQuery{SourceKind: "project"})
	must(t, err)
	if !slices.ContainsFunc(usage.Items, func(source definitionfixture.PermissionGroupUsageSource) bool {
		return source.ID == allowed.ID && slices.ContainsFunc(source.References, func(ref definitionfixture.PermissionGroupUsageReference) bool {
			return ref.TypeID == "delivery" && ref.Permission == "team_workload"
		})
	}) {
		t.Fatalf("the current team workload rule is missing from permission group usage: %+v", usage)
	}
	drill := metricsfixture.PanoramaMetricDrilldownInput{ViewRevision: readPanoramaChartRevision(t, repo, analyst, view.ID, chart.ID), ChartRevision: chart.Revision,
		Keys: []*string{&allowed.ID, &first.MemberID}, MeasureID: "window", Limit: 1}
	page, err := repo.Metrics.DrilldownPanoramaMetricChart(ctx, viewFixtureMetricCaller(t, analyst), view.ID, chart.ID, drill)
	must(t, err)
	if len(page.Items) != 1 || page.NextCursor == "" || page.Items[0].Object == nil {
		t.Fatalf("missing paginated team workload for another member: %+v", page)
	}
	row := page.Items[0]
	if row.Object.Kind != "node_team_workload" || row.Object.ID != "build" || row.Object.MemberID != first.MemberID || row.Contribution != "56" || len(row.Record.Values) != 0 {
		t.Fatalf("wrong team workload drilldown projection: %+v", row)
	}
	encoded, err := json.Marshal(page)
	must(t, err)
	if strings.Contains(string(encoded), hiddenTaskTitle) {
		t.Fatal("team workload drilldown exposed restricted task details")
	}
	empty, err := createAPITestRecord(t, repo.WorkItems, ctx, admin, allowed.ID, workitemcontract.CreateWorkItemInput{
		TypeID: "delivery", Title: "空排期查询", RoleAssignments: map[string][]string{"developer": {first.MemberID}},
	}, "")
	must(t, err)
	searchEmpty := input
	searchEmpty.Search = empty.Title
	if tracer.visibleTaskProjections.Swap(0) == 0 {
		t.Fatal("test needs to observe a full task scan for contributing nodes")
	}
	emptyResult, err := repo.Metrics.QueryPanoramaMetrics(ctx, viewFixtureMetricCaller(t, analyst), view.ID, searchEmpty)
	must(t, err)
	if len(emptyResult.Buckets) != 0 || tracer.visibleTaskProjections.Load() != 0 {
		t.Fatalf("empty workload projected tasks or produced rows: %+v", emptyResult)
	}
	setPublished(allowed, empty, planningcontract.RecordPlanNodeSchedule{NodeID: "build", Schedule: schedule(monday, friday, 300)})
	unassigned := schedule(tuesday, tuesday, 500)
	_, err = createAPITestRecord(t, repo.WorkItems, ctx, admin, allowed.ID, workitemcontract.CreateWorkItemInput{
		TypeID: "open-task", Title: "暂未分派的计划", OwnerID: empty.ID, OwnerNodeID: "build", Schedule: (*workitemcontract.Schedule)(&unassigned),
	}, "")
	must(t, err)
	reserved, err := repo.Metrics.QueryPanoramaMetrics(ctx, viewFixtureMetricCaller(t, analyst), view.ID, searchEmpty)
	must(t, err)
	if len(reserved.Buckets) != 1 {
		t.Fatalf("unassigned estimate generated a member bucket: %+v", reserved)
	}
	assertBucket(reserved, allowed.ID, first.MemberID, 1, "0", "0")
	drill.Cursor = page.NextCursor
	_, err = repo.Identity.UpdateTenantPermissionGroup(ctx, identityTestSubject(t, admin), admin.RequestID, group.ID, identity.UpdateTenantPermissionGroupInput{
		Name: group.Name, Revision: group.Revision, Active: true, MemberIDs: []string{},
	})
	must(t, err)
	if result := metrics(analyst); len(result.Buckets) != 0 {
		t.Fatalf("group revocation left cached team workload in a saved chart: %+v", result)
	}
	_, err = repo.Metrics.DrilldownPanoramaMetricChart(ctx, viewFixtureMetricCaller(t, analyst), view.ID, chart.ID, drill)
	requireDomainError(t, err, http.StatusConflict, "stale_query_cursor")
	_, err = repo.Identity.SetTenantMemberActive(ctx, identityTestSubject(t, admin), admin.RequestID, second.MemberID, false)
	must(t, err)
	if slices.ContainsFunc(metrics(first).Buckets, func(bucket metricsfixture.PanoramaMetricBucket) bool {
		return len(bucket.Keys) == 2 && bucket.Keys[0] != nil && *bucket.Keys[0] == allowed.ID && bucket.Keys[1] != nil && *bucket.Keys[1] == second.MemberID
	}) {
		t.Fatal("inactive member still appeared as an assigned workload subject")
	}
}
