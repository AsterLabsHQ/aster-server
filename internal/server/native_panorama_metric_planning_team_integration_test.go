package server_test

import (
	"net/http"
	"slices"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	definitionmodel "github.com/AsterLabsHQ/aster-server/internal/biz/definition/model"
	identitybiz "github.com/AsterLabsHQ/aster-server/internal/biz/identity"
	planningbiz "github.com/AsterLabsHQ/aster-server/internal/biz/planning"
	planningmodel "github.com/AsterLabsHQ/aster-server/internal/biz/planning/model"
	viewsmodel "github.com/AsterLabsHQ/aster-server/internal/biz/views/model"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/identityfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/metricsfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/planningfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestPanoramaPlanningTeamsOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openViewIntegrationDB(t, ctx)
	repo := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	member := func(id string) testworld.Actor { return testworld.Actor{TenantID: admin.TenantID, MemberID: id} }
	first, second, analyst, outsider := member("zhou"), member("chen"), member("lin"), member("fang")
	permissionGroup, err := repo.Identity.CreateTenantPermissionGroup(ctx, identityTestSubject(t, admin), admin.RequestID, identitybiz.CreateTenantPermissionGroupInput{
		Name: "团队排期读取权限", MemberIDs: []string{analyst.MemberID},
	})
	must(t, err)
	deptInput := identityfixture.OrganizationDirectoryInput{Departments: []identityfixture.OrganizationDepartmentInput{
		{Key: "engineering", Name: "工程部", Active: true, MemberIDs: []string{}},
		{Key: "feature", Name: "功能组", Active: true, ParentKey: "engineering", MemberIDs: []string{first.MemberID}},
	}}
	directory, err := repo.Identity.ReplaceOrganizationDirectory(ctx, identityTestSubject(t, admin), admin.RequestID, deptInput)
	must(t, err)
	dept := slices.IndexFunc(directory.Departments, func(department identityfixture.OrganizationDepartment) bool { return department.Key == "engineering" })
	if dept < 0 {
		t.Fatal("engineering department not found")
	}
	departmentID := directory.Departments[dept].ID
	config := projectfixture.NodeFlowDefinition()
	config.Roles[0].Multiple = true
	policy := &configmodel.WorkItemActionPolicy{TeamWorkload: &configmodel.WorkItemActionRule{GroupIDs: []string{permissionGroup.ID}}}
	config.Types[0].ActionPolicy = policy
	config.Types = append(config.Types, configmodel.ProjectWorkItemType{ID: "planning-task", Key: "planning-task", Name: "排期任务", IsTask: true, ActionPolicy: policy})
	createSource := func(name string, admitAnalyst bool) (definitionmodel.Space, definitionmodel.Project) {
		t.Helper()
		space, err := repo.Definition.CreateSpace(ctx, definitionActorForAPITest(t, admin), name)
		must(t, err)
		for _, actor := range []testworld.Actor{first, second, analyst, outsider} {
			if actor.MemberID == analyst.MemberID && !admitAnalyst {
				continue
			}
			_, err = repo.Definition.SetSpaceMember(ctx, definitionActorForAPITest(t, admin), space.ID, actor.MemberID, "member")
			must(t, err)
		}
		release := publishViewFixtureTemplate(t, repo, admin, space.ID, config)
		project, err := createViewFixtureProjectFromTemplate(ctx, repo, definitionActorForAPITest(t, admin), configmodel.CreateProjectInput{Name: name, SpaceID: space.ID}, release)
		must(t, err)
		for _, actor := range []testworld.Actor{first, second, analyst, outsider} {
			role := "viewer"
			if actor.MemberID == first.MemberID || actor.MemberID == second.MemberID {
				role = "editor"
			}
			_, err = repo.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, admin), project.ID, actor.MemberID, role)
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
	team, err := repo.Planning.CreatePlanningTeam(ctx, identityTestSubject(t, admin), admin.RequestID, teamInput)
	must(t, err)
	if team.Revision != 1 || !team.Active || team.CreatedAt.IsZero() || team.UpdatedAt.IsZero() || len(team.DepartmentIDs) != 1 {
		t.Fatalf("invalid new planning team metadata: %+v", team)
	}
	privateTeam, err := repo.Planning.CreatePlanningTeam(ctx, identityTestSubject(t, admin), admin.RequestID, planningfixture.CreatePlanningTeamInput{
		Name: "成员内部团队", Visibility: "members", MemberIDs: []string{first.MemberID}, DepartmentIDs: []string{}, SpaceIDs: []string{home.ID},
	})
	must(t, err)
	otherTeam, err := repo.Planning.CreatePlanningTeam(ctx, identityTestSubject(t, admin), admin.RequestID, planningfixture.CreatePlanningTeamInput{
		Name: "另一个公开团队", Visibility: "spaces", MemberIDs: []string{second.MemberID}, DepartmentIDs: []string{}, SpaceIDs: []string{home.ID},
	})
	must(t, err)
	_, err = repo.Planning.CreatePlanningTeam(ctx, identityTestSubject(t, analyst), analyst.RequestID, teamInput)
	requireViewStatus(t, err, http.StatusForbidden)
	_, err = repo.Planning.PlanningTeam(ctx, identityTestSubject(t, analyst), team.ID)
	requireViewStatus(t, err, http.StatusForbidden)
	listed, err := repo.Planning.PlanningTeams(ctx, identityTestSubject(t, analyst), home.ID)
	must(t, err)
	if len(listed) != 2 || slices.ContainsFunc(listed, func(item planningfixture.PlanningTeamSummary) bool { return item.ID == privateTeam.ID }) {
		t.Fatalf("team option exposed a restricted team: %+v", listed)
	}
	listed, err = repo.Planning.PlanningTeams(ctx, identityTestSubject(t, first), home.ID)
	must(t, err)
	if len(listed) != 3 {
		t.Fatalf("member could not discover their private team: %+v", listed)
	}
	_, err = repo.Planning.PlanningTeams(ctx, identityTestSubject(t, analyst), projectOnlySpace.ID)
	requireViewStatus(t, err, http.StatusNotFound)
	_, err = repo.Identity.ReplaceOrganizationDirectory(ctx, identityTestSubject(t, admin), admin.RequestID, identityfixture.OrganizationDirectoryInput{
		Revision: directory.Revision, Departments: []identityfixture.OrganizationDepartmentInput{},
	})
	requireDomainError(t, err, http.StatusConflict, "organization_department_in_use")
	const workDate = "2026-12-07"
	createRecord := func(project definitionmodel.Project, title string, minutes int) workitemmodel.Record {
		t.Helper()
		parent, err := createAPITestRecord(t, repo.WorkItems, ctx, admin, project.ID, workitemmodel.CreateWorkItemInput{TypeID: "delivery", Title: title,
			RoleAssignments: map[string][]string{"lead": {first.MemberID, second.MemberID}}}, "")
		must(t, err)
		_, err = createAPITestRecord(t, repo.WorkItems, ctx, admin, project.ID, workitemmodel.CreateWorkItemInput{TypeID: "planning-task", Title: "普通任务",
			OwnerID: parent.ID, AssigneeIDs: []string{first.MemberID, second.MemberID},
			Schedule: &workitemmodel.Schedule{StartDate: workDate, DueDate: workDate, EstimateMinutes: &minutes}}, "")
		must(t, err)
		return parent
	}
	parent := createRecord(local, "本地任务一", 100)
	createRecord(local, "本地任务二", 80)
	createRecord(linked, "允许的跨空间任务", 70)
	createRecord(external, "团队范围外的任务", 800)
	createRecord(projectOnly, "未取得所在空间访问权的任务", 900)
	nodeEstimate := 120
	_, err = repo.Planning.UpdateRecordPlan(ctx, planningActorForAPITest(t, admin), local.ID, parent.ID, planningbiz.UpdateRecordPlanInput{RecordRevision: viewFixturePlanRootRevision(t, repo, admin, local.ID, parent.ID), SettingsRevision: viewFixturePlanSettingsRevision(t, repo, admin, local.ID, parent.ID),
		RecordPlanSettings: planningmodel.RecordPlanSettings{NodeSchedules: []planningmodel.RecordPlanNodeSchedule{{NodeID: "intake",
			Schedule: planningmodel.Schedule{StartDate: workDate, DueDate: workDate, EstimateMinutes: &nodeEstimate}}}},
	})
	must(t, err)
	sources := []viewsmodel.PanoramaViewSource{{ProjectID: local.ID, TypeID: "delivery"}, {ProjectID: linked.ID, TypeID: "delivery"},
		{ProjectID: external.ID, TypeID: "delivery"}, {ProjectID: projectOnly.ID, TypeID: "delivery"}}
	view, err := repo.Views.CreatePanoramaView(ctx, viewFixtureActor(t, admin), viewsmodel.PanoramaViewInput{Name: "人员排期团队筛选", Visibility: "shared", SpaceID: home.ID, Sources: sources})
	must(t, err)
	query := viewsmodel.PanoramaMetricQueryInput{Object: "work_item_team_workload", IncludeDirectSubtasks: true, TeamIDs: []string{team.ID},
		Dimensions: []viewsmodel.PanoramaMetricDimension{{Kind: "project"}, {Kind: "column", ColumnID: "memberId"}},
		Measures:   []viewsmodel.PanoramaMetricMeasure{{ID: "planned", Operation: "sum", ColumnID: "allocatedMinutes"}},
	}
	chart, err := repo.Views.CreatePanoramaMetricChart(ctx, viewFixtureActor(t, admin), view.ID, viewsmodel.MetricChartInput{Display: viewsmodel.MetricChartDisplay{Type: "table"}, Name: "团队实时计划", Query: query})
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
	queryChart := func(actor testworld.Actor) metricsfixture.PanoramaMetricResult {
		t.Helper()
		value, err := repo.Metrics.QueryPanoramaMetricChart(ctx, viewFixtureMetricCaller(t, actor), view.ID, chart.ID)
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
	nodeResult, err := repo.Metrics.QueryPanoramaMetrics(ctx, viewFixtureMetricCaller(t, analyst), view.ID, nodes)
	must(t, err)
	if len(nodeResult.Buckets) != 1 {
		t.Fatalf("node result did not honor team scope: %+v", nodeResult)
	}
	assertBucket(nodeResult, local.ID, first.MemberID, 1, "60")
	union := query
	union.TeamIDs = []string{otherTeam.ID, team.ID}
	result, err = repo.Metrics.QueryPanoramaMetrics(ctx, viewFixtureMetricCaller(t, analyst), view.ID, union)
	must(t, err)
	if len(result.Buckets) != 3 {
		t.Fatalf("team union should use each team's own space scope: %+v", result)
	}
	assertBucket(result, local.ID, second.MemberID, 2, "90")
	private := query
	private.TeamIDs = []string{privateTeam.ID}
	_, err = repo.Metrics.QueryPanoramaMetrics(ctx, viewFixtureMetricCaller(t, analyst), view.ID, private)
	requireDomainError(t, err, http.StatusNotFound, "planning_team_unavailable")
	privateChart, err := repo.Views.CreatePanoramaMetricChart(ctx, viewFixtureActor(t, admin), view.ID, viewsmodel.MetricChartInput{Display: viewsmodel.MetricChartDisplay{Type: "table"}, Name: "私有团队图表", Query: private})
	must(t, err)
	projected, err := repo.Views.PanoramaMetricChart(ctx, viewFixtureActor(t, analyst), view.ID, privateChart.ID)
	must(t, err)
	if projected.Available || projected.Query != nil {
		t.Fatalf("shared chart exposed an unavailable team definition: %+v", projected)
	}
	_, err = repo.Metrics.QueryPanoramaMetricChart(ctx, viewFixtureMetricCaller(t, analyst), view.ID, privateChart.ID)
	requireDomainError(t, err, http.StatusNotFound, "planning_team_unavailable")
	drill := metricsfixture.PanoramaMetricDrilldownInput{ViewRevision: readPanoramaChartRevision(t, repo, analyst, view.ID, chart.ID), ChartRevision: chart.Revision,
		Keys: []*string{&local.ID, &first.MemberID}, MeasureID: "planned", Limit: 1}
	page, err := repo.Metrics.DrilldownPanoramaMetricChart(ctx, viewFixtureMetricCaller(t, analyst), view.ID, chart.ID, drill)
	must(t, err)
	if len(page.Items) != 1 || page.NextCursor == "" {
		t.Fatalf("team chart missing its first drilldown cursor: %+v", page)
	}
	deptInput.Revision = directory.Revision
	deptInput.Departments[1].MemberIDs = []string{first.MemberID, second.MemberID}
	_, err = repo.Identity.ReplaceOrganizationDirectory(ctx, identityTestSubject(t, admin), admin.RequestID, deptInput)
	must(t, err)
	result = queryChart(analyst)
	if len(result.Buckets) != 4 {
		t.Fatalf("a saved chart did not pick up the new department member: %+v", result)
	}
	assertBucket(result, local.ID, first.MemberID, 2, "90")
	assertBucket(result, linked.ID, second.MemberID, 1, "35")
	drill.Cursor = page.NextCursor
	_, err = repo.Metrics.DrilldownPanoramaMetricChart(ctx, viewFixtureMetricCaller(t, analyst), view.ID, chart.ID, drill)
	requireDomainError(t, err, http.StatusConflict, "stale_query_cursor")
	detail, err := repo.Planning.PlanningTeam(ctx, identityTestSubject(t, admin), team.ID)
	must(t, err)
	if detail.Revision != team.Revision {
		t.Fatalf("live department membership unexpectedly rewrote the team definition: %+v", detail)
	}
	update := planningfixture.UpdatePlanningTeamInput{
		Name: team.Name, Visibility: team.Visibility, MemberIDs: team.MemberIDs, DepartmentIDs: team.DepartmentIDs,
		SpaceIDs: team.SpaceIDs, Revision: team.Revision, Active: false,
	}
	stopped, err := repo.Planning.UpdatePlanningTeam(ctx, identityTestSubject(t, admin), admin.RequestID, team.ID, update)
	must(t, err)
	if stopped.Active || stopped.Revision != team.Revision+1 {
		t.Fatalf("team deactivation did not advance the revision: %+v", stopped)
	}
	_, err = repo.Planning.UpdatePlanningTeam(ctx, identityTestSubject(t, admin), admin.RequestID, team.ID, update)
	requireDomainError(t, err, http.StatusConflict, "stale_planning_team_revision")
	_, err = repo.Metrics.QueryPanoramaMetricChart(ctx, viewFixtureMetricCaller(t, analyst), view.ID, chart.ID)
	requireDomainError(t, err, http.StatusNotFound, "planning_team_unavailable")
	var historyEvents int
	err = db.QueryRowContext(ctx, `SELECT count(*) FROM tenant_planning_team_events WHERE tenant_id=$1 AND team_id=$2::text::uuid`, admin.TenantID, team.ID).Scan(&historyEvents)
	must(t, err)
	if historyEvents != 2 {
		t.Fatalf("create and disable must write exactly two authored team events, got %d", historyEvents)
	}
}
