package store_test

import (
	"net/http"
	"slices"
	"testing"

	"ones.local/backend/internal/store"
	"ones.local/backend/internal/testworld/identityfixture"
	"ones.local/backend/internal/testworld/metricsfixture"
	"ones.local/backend/internal/testworld/planningfixture"
)

func TestPanoramaPlanningTeamsOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := newDefinitionTestStore(db)
	admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	member := func(id string) store.Principal { return store.Principal{TenantID: admin.TenantID, MemberID: id} }
	first, second, analyst, outsider := member("zhou"), member("chen"), member("lin"), member("fang")
	permissionGroup, err := identityServiceForTest(repo).CreateTenantPermissionGroup(ctx, identitySubjectForTest(admin), admin.RequestID, store.CreateTenantPermissionGroupInput{
		Name: "团队排期读取权限", MemberIDs: []string{analyst.MemberID},
	})
	must(t, err)
	deptInput := identityfixture.OrganizationDirectoryInput{Departments: []identityfixture.OrganizationDepartmentInput{
		{Key: "engineering", Name: "工程部", Active: true, MemberIDs: []string{}},
		{Key: "feature", Name: "功能组", Active: true, ParentKey: "engineering", MemberIDs: []string{first.MemberID}},
	}}
	directory, err := identityServiceForTest(repo).ReplaceOrganizationDirectory(ctx, identitySubjectForTest(admin), admin.RequestID, deptInput)
	must(t, err)
	dept := slices.IndexFunc(directory.Departments, func(department identityfixture.OrganizationDepartment) bool { return department.Key == "engineering" })
	if dept < 0 {
		t.Fatal("engineering department not found")
	}
	departmentID := directory.Departments[dept].ID
	config := nodeFlowConfiguration()
	config.Roles[0].Multiple = true
	policy := &store.WorkItemActionPolicy{TeamWorkload: &store.WorkItemActionRule{GroupIDs: []string{permissionGroup.ID}}}
	config.Types[0].ActionPolicy = policy
	config.Types = append(config.Types, store.ProjectWorkItemType{ID: "planning-task", Key: "planning-task", Name: "排期任务", IsTask: true, ActionPolicy: policy})
	createSource := func(name string, admitAnalyst bool) (store.Space, store.Project) {
		t.Helper()
		space, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(admin), name)
		must(t, err)
		for _, actor := range []store.Principal{first, second, analyst, outsider} {
			if actor.MemberID == analyst.MemberID && !admitAnalyst {
				continue
			}
			_, err = definitionServiceForTest(repo).SetSpaceMember(ctx, definitionActorForTest(admin), space.ID, actor.MemberID, "member")
			must(t, err)
		}
		release := publishDefinitionFixture(t, repo, admin, space.ID, config)
		project, err := createProjectFromDefinition(ctx, repo, admin, store.CreateProjectInput{Name: name, SpaceID: space.ID}, release.Revision)
		must(t, err)
		for _, actor := range []store.Principal{first, second, analyst, outsider} {
			role := "viewer"
			if actor.MemberID == first.MemberID || actor.MemberID == second.MemberID {
				role = "editor"
			}
			_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), project.ID, actor.MemberID, role)
			must(t, err)
		}
		return space, project
	}
	home, local := createSource("全景所属空间", true)
	linkedSpace, linked := createSource("已列入团队的空间", true)
	_, external := createSource("团队范围以外的空间", true)
	projectOnlySpace, projectOnly := createSource("只有项目访问的空间", false)
	teamInput := planningfixture.CreatePlanningTeamInput{Name: "功能排期", Visibility: "spaces", MemberIDs: []string{},
		DepartmentIDs: []string{departmentID}, SpaceIDs: []string{home.ID, linkedSpace.ID, projectOnlySpace.ID}}
	team, err := store.PlanningForTest(repo).CreatePlanningTeam(ctx, admin, teamInput)
	must(t, err)
	if team.Revision != 1 || !team.Active || team.CreatedAt.IsZero() || team.UpdatedAt.IsZero() || len(team.DepartmentIDs) != 1 {
		t.Fatalf("invalid new planning team metadata: %+v", team)
	}
	privateTeam, err := store.PlanningForTest(repo).CreatePlanningTeam(ctx, admin, planningfixture.CreatePlanningTeamInput{
		Name: "成员内部团队", Visibility: "members", MemberIDs: []string{first.MemberID}, DepartmentIDs: []string{}, SpaceIDs: []string{home.ID},
	})
	must(t, err)
	otherTeam, err := store.PlanningForTest(repo).CreatePlanningTeam(ctx, admin, planningfixture.CreatePlanningTeamInput{
		Name: "另一个公开团队", Visibility: "spaces", MemberIDs: []string{second.MemberID}, DepartmentIDs: []string{}, SpaceIDs: []string{home.ID},
	})
	must(t, err)
	_, err = store.PlanningForTest(repo).CreatePlanningTeam(ctx, analyst, teamInput)
	requireStatus(t, err, http.StatusForbidden)
	_, err = store.PlanningForTest(repo).PlanningTeam(ctx, analyst, team.ID)
	requireStatus(t, err, http.StatusForbidden)
	listed, err := store.PlanningForTest(repo).PlanningTeams(ctx, analyst, home.ID)
	must(t, err)
	if len(listed) != 2 || slices.ContainsFunc(listed, func(item planningfixture.PlanningTeamSummary) bool { return item.ID == privateTeam.ID }) {
		t.Fatalf("team option exposed a restricted team: %+v", listed)
	}
	listed, err = store.PlanningForTest(repo).PlanningTeams(ctx, first, home.ID)
	must(t, err)
	if len(listed) != 3 {
		t.Fatalf("member could not discover their private team: %+v", listed)
	}
	_, err = store.PlanningForTest(repo).PlanningTeams(ctx, analyst, projectOnlySpace.ID)
	requireStatus(t, err, http.StatusNotFound)
	_, err = identityServiceForTest(repo).ReplaceOrganizationDirectory(ctx, identitySubjectForTest(admin), admin.RequestID, identityfixture.OrganizationDirectoryInput{
		Revision: directory.Revision, Departments: []identityfixture.OrganizationDepartmentInput{},
	})
	requireDomainError(t, err, http.StatusConflict, "organization_department_in_use")
	const workDate = "2026-12-07"
	createRecord := func(project store.Project, title string, minutes int) store.Record {
		t.Helper()
		parent, err := createRecordForTest(repo, ctx, admin, project.ID, store.CreateRecordInput{TypeID: "delivery", Title: title,
			RoleAssignments: map[string][]string{"lead": {first.MemberID, second.MemberID}}}, "")
		must(t, err)
		_, err = createRecordForTest(repo, ctx, admin, project.ID, store.CreateRecordInput{TypeID: "planning-task", Title: "普通任务",
			OwnerID: parent.ID, AssigneeIDs: []string{first.MemberID, second.MemberID},
			Schedule: &store.Schedule{StartDate: workDate, DueDate: workDate, EstimateMinutes: &minutes}}, "")
		must(t, err)
		return parent
	}
	parent := createRecord(local, "本地任务一", 100)
	createRecord(local, "本地任务二", 80)
	createRecord(linked, "允许的跨空间任务", 70)
	createRecord(external, "团队范围外的任务", 800)
	createRecord(projectOnly, "未取得所在空间访问权的任务", 900)
	nodeEstimate := 120
	_, err = store.PlanningForTest(repo).UpdateRecordPlan(ctx, admin, local.ID, parent.ID, store.UpdateRecordPlanInput{RecordRevision: planRootRevisionFixture(t, repo, admin, local.ID, parent.ID), SettingsRevision: planSettingsRevisionFixture(t, repo, admin, local.ID, parent.ID),
		RecordPlanSettings: store.RecordPlanSettings{NodeSchedules: []store.RecordPlanNodeSchedule{{NodeID: "intake",
			Schedule: store.Schedule{StartDate: workDate, DueDate: workDate, EstimateMinutes: &nodeEstimate}}}},
	})
	must(t, err)
	sources := []store.PanoramaViewSource{{ProjectID: local.ID, TypeID: "delivery"}, {ProjectID: linked.ID, TypeID: "delivery"},
		{ProjectID: external.ID, TypeID: "delivery"}, {ProjectID: projectOnly.ID, TypeID: "delivery"}}
	view, err := viewsServiceForTest(repo).CreatePanoramaView(ctx, viewsActorForTest(admin), store.PanoramaViewInput{Name: "人员排期团队筛选", Visibility: "shared", SpaceID: home.ID, Sources: sources})
	must(t, err)
	query := store.PanoramaMetricQueryInput{Object: "work_item_team_workload", IncludeDirectSubtasks: true, TeamIDs: []string{team.ID},
		Dimensions: []store.PanoramaMetricDimension{{Kind: "project"}, {Kind: "column", ColumnID: "memberId"}},
		Measures:   []store.PanoramaMetricMeasure{{ID: "planned", Operation: "sum", ColumnID: "allocatedMinutes"}},
	}
	chart, err := viewsServiceForTest(repo).CreatePanoramaMetricChart(ctx, viewsActorForTest(admin), view.ID, store.MetricChartInput{Display: store.MetricChartDisplay{Type: "table"}, Name: "团队实时计划", Query: query})
	must(t, err)
	assertBucket := func(result metricsfixture.PanoramaMetricResult, projectID, memberID string, rows int64, total string) {
		t.Helper()
		for _, bucket := range result.Buckets {
			if len(bucket.Keys) == 2 && bucket.Keys[0] != nil && bucket.Keys[1] != nil && *bucket.Keys[0] == projectID && *bucket.Keys[1] == memberID {
				if bucket.RowCount != rows || bucket.Values["planned"] == nil || *bucket.Values["planned"] != total {
					t.Fatalf("wrong team share for %s: %+v", memberID, bucket)
				}
				return
			}
		}
		t.Fatalf("missing team bucket for %s/%s: %+v", projectID, memberID, result)
	}
	queryChart := func(actor store.Principal) metricsfixture.PanoramaMetricResult {
		t.Helper()
		value, err := queryPanoramaMetricChart(repo, ctx, actor, view.ID, chart.ID)
		must(t, err)
		return value
	}
	result := queryChart(analyst)
	if len(result.Buckets) != 2 {
		t.Fatalf("team scope leaked a member or space: %+v", result)
	}
	assertBucket(result, local.ID, first.MemberID, 2, "90")
	assertBucket(result, linked.ID, first.MemberID, 1, "35")
	if value := queryChart(outsider); len(value.Buckets) != 0 {
		t.Fatalf("discovering the team granted new work item scope: %+v", value)
	}
	nodes := query
	nodes.Object, nodes.IncludeDirectSubtasks = "node_team_workload", false
	nodeResult, err := queryPanoramaMetrics(repo, ctx, analyst, view.ID, nodes)
	must(t, err)
	if len(nodeResult.Buckets) != 1 {
		t.Fatalf("node result did not honor team scope: %+v", nodeResult)
	}
	assertBucket(nodeResult, local.ID, first.MemberID, 1, "60")
	union := query
	union.TeamIDs = []string{otherTeam.ID, team.ID}
	result, err = queryPanoramaMetrics(repo, ctx, analyst, view.ID, union)
	must(t, err)
	if len(result.Buckets) != 3 {
		t.Fatalf("team union should use each team's own space scope: %+v", result)
	}
	assertBucket(result, local.ID, second.MemberID, 2, "90")
	private := query
	private.TeamIDs = []string{privateTeam.ID}
	_, err = queryPanoramaMetrics(repo, ctx, analyst, view.ID, private)
	requireDomainError(t, err, http.StatusNotFound, "planning_team_unavailable")
	privateChart, err := viewsServiceForTest(repo).CreatePanoramaMetricChart(ctx, viewsActorForTest(admin), view.ID, store.MetricChartInput{Display: store.MetricChartDisplay{Type: "table"}, Name: "私有团队图表", Query: private})
	must(t, err)
	projected, err := viewsServiceForTest(repo).PanoramaMetricChart(ctx, viewsActorForTest(analyst), view.ID, privateChart.ID)
	must(t, err)
	if projected.Available || projected.Query != nil {
		t.Fatalf("shared chart exposed an unavailable team definition: %+v", projected)
	}
	_, err = queryPanoramaMetricChart(repo, ctx, analyst, view.ID, privateChart.ID)
	requireDomainError(t, err, http.StatusNotFound, "planning_team_unavailable")
	drill := metricsfixture.PanoramaMetricDrilldownInput{ViewRevision: readPanoramaChartRevision(t, repo, analyst, view.ID, chart.ID), ChartRevision: chart.Revision,
		Keys: []*string{&local.ID, &first.MemberID}, MeasureID: "planned", Limit: 1}
	page, err := drilldownPanoramaMetricChart(repo, ctx, analyst, view.ID, chart.ID, drill)
	must(t, err)
	if len(page.Items) != 1 || page.NextCursor == "" {
		t.Fatalf("team chart missing its first drilldown cursor: %+v", page)
	}
	deptInput.Revision = directory.Revision
	deptInput.Departments[1].MemberIDs = []string{first.MemberID, second.MemberID}
	_, err = identityServiceForTest(repo).ReplaceOrganizationDirectory(ctx, identitySubjectForTest(admin), admin.RequestID, deptInput)
	must(t, err)
	result = queryChart(analyst)
	if len(result.Buckets) != 4 {
		t.Fatalf("a saved chart did not pick up the new department member: %+v", result)
	}
	assertBucket(result, local.ID, first.MemberID, 2, "90")
	assertBucket(result, linked.ID, second.MemberID, 1, "35")
	drill.Cursor = page.NextCursor
	_, err = drilldownPanoramaMetricChart(repo, ctx, analyst, view.ID, chart.ID, drill)
	requireDomainError(t, err, http.StatusConflict, "stale_query_cursor")
	detail, err := store.PlanningForTest(repo).PlanningTeam(ctx, admin, team.ID)
	must(t, err)
	if detail.Revision != team.Revision {
		t.Fatalf("live department membership unexpectedly rewrote the team definition: %+v", detail)
	}
	update := planningfixture.UpdatePlanningTeamInput{
		Name: team.Name, Visibility: team.Visibility, MemberIDs: team.MemberIDs, DepartmentIDs: team.DepartmentIDs,
		SpaceIDs: team.SpaceIDs, Revision: team.Revision, Active: false,
	}
	stopped, err := store.PlanningForTest(repo).UpdatePlanningTeam(ctx, admin, team.ID, update)
	must(t, err)
	if stopped.Active || stopped.Revision != team.Revision+1 {
		t.Fatalf("team deactivation did not advance the revision: %+v", stopped)
	}
	_, err = store.PlanningForTest(repo).UpdatePlanningTeam(ctx, admin, team.ID, update)
	requireDomainError(t, err, http.StatusConflict, "stale_planning_team_revision")
	_, err = queryPanoramaMetricChart(repo, ctx, analyst, view.ID, chart.ID)
	requireDomainError(t, err, http.StatusNotFound, "planning_team_unavailable")
	var historyEvents int
	err = db.QueryRowContext(ctx, `SELECT count(*) FROM tenant_planning_team_events WHERE tenant_id=$1 AND team_id=$2::text::uuid`, admin.TenantID, team.ID).Scan(&historyEvents)
	must(t, err)
	if historyEvents != 2 {
		t.Fatalf("create and disable must write exactly two authored team events, got %d", historyEvents)
	}
}
