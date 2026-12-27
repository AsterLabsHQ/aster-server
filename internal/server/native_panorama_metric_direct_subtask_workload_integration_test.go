package server_test

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	definitionmodel "github.com/AsterLabsHQ/aster-server/internal/biz/definition/model"
	identitybiz "github.com/AsterLabsHQ/aster-server/internal/biz/identity"
	viewsmodel "github.com/AsterLabsHQ/aster-server/internal/biz/views/model"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/metricsfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestPanoramaDirectSubtaskWorkloadOnPostgres(t *testing.T) {
	ctx := t.Context()
	repo := projectfixture.New(openViewIntegrationDB(t, ctx))
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	first := testworld.Actor{TenantID: admin.TenantID, MemberID: "zhou"}
	second := testworld.Actor{TenantID: admin.TenantID, MemberID: "chen"}
	analyst := testworld.Actor{TenantID: admin.TenantID, MemberID: "lin"}
	group, err := repo.Identity.CreateTenantPermissionGroup(ctx, identityTestSubject(t, admin), admin.RequestID, identitybiz.CreateTenantPermissionGroupInput{
		Name: "有权汇总普通任务", MemberIDs: []string{analyst.MemberID},
	})
	must(t, err)
	space, err := repo.Definition.CreateSpace(ctx, definitionActorForAPITest(t, admin), "从父项展开排期")
	must(t, err)
	for _, actor := range []testworld.Actor{first, second, analyst} {
		_, err = repo.Definition.SetSpaceMember(ctx, definitionActorForAPITest(t, admin), space.ID, actor.MemberID, "member")
		must(t, err)
	}
	config := projectfixture.NodeFlowDefinition()
	teamPolicy := &configmodel.WorkItemActionPolicy{TeamWorkload: &configmodel.WorkItemActionRule{GroupIDs: []string{group.ID}}}
	config.Types = append(config.Types,
		configmodel.ProjectWorkItemType{ID: "hidden-parent", Key: "hidden-parent", Name: "仅参与人可见的父项", Visibility: "participants"},
		configmodel.ProjectWorkItemType{ID: "visible-task", Key: "visible-task", Name: "可汇总的普通任务", IsTask: true, ActionPolicy: teamPolicy},
		configmodel.ProjectWorkItemType{ID: "hidden-task", Key: "hidden-task", Name: "保密任务", IsTask: true, Visibility: "participants", ActionPolicy: teamPolicy},
		configmodel.ProjectWorkItemType{ID: "assignee-task", Key: "assignee-task", Name: "执行者可汇总", IsTask: true,
			ActionPolicy: &configmodel.WorkItemActionPolicy{TeamWorkload: &configmodel.WorkItemActionRule{Assignees: true}}},
		configmodel.ProjectWorkItemType{ID: "editor-task", Key: "editor-task", Name: "编辑者可汇总", IsTask: true,
			ActionPolicy: &configmodel.WorkItemActionPolicy{TeamWorkload: &configmodel.WorkItemActionRule{ProjectEditors: true}}},
		configmodel.ProjectWorkItemType{ID: "creator-task", Key: "creator-task", Name: "创建者可汇总", IsTask: true,
			ActionPolicy: &configmodel.WorkItemActionPolicy{TeamWorkload: &configmodel.WorkItemActionRule{Creator: true}}},
		configmodel.ProjectWorkItemType{ID: "role-task", Key: "role-task", Name: "指定角色可汇总", IsTask: true, RoleIDs: []string{"lead"},
			ActionPolicy: &configmodel.WorkItemActionPolicy{TeamWorkload: &configmodel.WorkItemActionRule{RoleIDs: []string{"lead"}}}},
		configmodel.ProjectWorkItemType{ID: "own-task", Key: "own-task", Name: "仅个人排期的任务", IsTask: true})
	release := publishViewFixtureTemplate(t, repo, admin, space.ID, config)
	createProject := func(name string) definitionmodel.Project {
		t.Helper()
		project, err := createViewFixtureProjectFromTemplate(ctx, repo, definitionActorForAPITest(t, admin), configmodel.CreateProjectInput{Name: name, SpaceID: space.ID}, release)
		must(t, err)
		for _, actor := range []testworld.Actor{first, second, analyst} {
			role := "editor"
			if actor.MemberID == analyst.MemberID {
				role = "viewer"
			}
			_, err = repo.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, admin), project.ID, actor.MemberID, role)
			must(t, err)
		}
		return project
	}
	project, otherProject := createProject("第一来源项目"), createProject("另一来源项目")
	createParent := func(prj definitionmodel.Project, kind, title string, include bool) workitemmodel.Record {
		t.Helper()
		input := workitemmodel.CreateWorkItemInput{TypeID: kind, Title: title}
		if kind == "delivery" {
			value, err := json.Marshal(include)
			must(t, err)
			input.Values = map[string]json.RawMessage{"extended": value}
		}
		row, err := createAPITestRecord(t, repo.WorkItems, ctx, admin, prj.ID, input, "")
		must(t, err)
		return row
	}
	parent := createParent(project, "delivery", "首个根项", true)
	filtered := createParent(project, "delivery", "受来源条件过滤的根项", false)
	unselected := createParent(project, "delivery", "固定清单外的根项", true)
	hidden := createParent(project, "hidden-parent", "被隐藏的根项", false)
	other := createParent(otherProject, "delivery", "第二个根项", true)
	const monday, tuesday, friday = "2026-12-07", "2026-12-08", "2026-12-11"
	newTask := func(prj definitionmodel.Project, owner workitemmodel.Record, kind, node, title, start, end string, minutes int, members ...string) workitemmodel.Record {
		t.Helper()
		row, err := createAPITestRecord(t, repo.WorkItems, ctx, admin, prj.ID, workitemmodel.CreateWorkItemInput{TypeID: kind, Title: title, OwnerID: owner.ID,
			OwnerNodeID: node, AssigneeIDs: members, Schedule: &workitemmodel.Schedule{StartDate: start, DueDate: end, EstimateMinutes: &minutes}}, "")
		must(t, err)
		return row
	}
	expanded := newTask(project, parent, "visible-task", "", "仅通过父项进入", monday, friday, 80, first.MemberID, second.MemberID)
	direct := newTask(project, parent, "visible-task", "", "独立选入的任务", tuesday, tuesday, 45, first.MemberID, second.MemberID)
	newTask(project, parent, "own-task", "", "母项下的仅个人任务", tuesday, tuesday, 30, first.MemberID)
	newTask(project, parent, "hidden-task", "", "保密任务", tuesday, tuesday, 400, first.MemberID)
	newTask(project, parent, "assignee-task", "", "规则未授权给查看者", tuesday, tuesday, 90, first.MemberID)
	newTask(project, parent, "visible-task", "intake", "计入节点的任务", tuesday, tuesday, 999, first.MemberID)
	archived := newTask(project, parent, "visible-task", "", "已归档任务", tuesday, tuesday, 999, first.MemberID)
	_, err = repo.WorkItems.SetRecordArchived(ctx, workItemActorForAPITest(t, admin), project.ID, archived.ID, lifecycleFixtureRevision(t, repo, admin, project.ID, archived.ID), true)
	must(t, err)
	newTask(project, expanded, "visible-task", "", "孙级任务", tuesday, tuesday, 801, first.MemberID)
	newTask(project, filtered, "visible-task", "", "过滤根项的子任务", tuesday, tuesday, 802, first.MemberID)
	newTask(project, unselected, "visible-task", "", "清单外根项的子任务", tuesday, tuesday, 803, first.MemberID)
	newTask(project, hidden, "visible-task", "", "隐藏根项的可见子任务", tuesday, tuesday, 804, first.MemberID)
	newTask(otherProject, other, "visible-task", "", "跨项目普通任务", tuesday, tuesday, 35, first.MemberID)
	selection := []viewsmodel.PanoramaViewRecordRef{{ProjectID: project.ID, RecordID: parent.ID}, {ProjectID: project.ID, RecordID: filtered.ID},
		{ProjectID: project.ID, RecordID: hidden.ID}, {ProjectID: project.ID, RecordID: direct.ID}, {ProjectID: otherProject.ID, RecordID: other.ID}}
	view, err := repo.Views.CreatePanoramaView(ctx, viewFixtureActor(t, admin), viewsmodel.PanoramaViewInput{
		Name: "固定根项与普通任务", Visibility: "shared", SpaceID: space.ID, Scope: "fixed", Records: &selection,
		Sources: []viewsmodel.PanoramaViewSource{
			{ProjectID: project.ID, TypeID: "delivery", Filter: &viewsmodel.RecordQueryFilter{FieldID: "extended", Operator: "eq", Value: json.RawMessage(`true`)}},
			{ProjectID: project.ID, TypeID: "hidden-parent"}, {ProjectID: project.ID, TypeID: "visible-task"},
			{ProjectID: otherProject.ID, TypeID: "delivery"},
		},
	})
	must(t, err)
	input := viewsmodel.PanoramaMetricQueryInput{Object: "work_item_team_workload", IncludeDirectSubtasks: true,
		DateRange:  &viewsmodel.PanoramaMetricDateRange{StartDate: monday, EndDate: tuesday},
		Dimensions: []viewsmodel.PanoramaMetricDimension{{Kind: "project"}, {Kind: "column", ColumnID: "memberId"}},
		Measures: []viewsmodel.PanoramaMetricMeasure{{ID: "raw", Operation: "sum", ColumnID: "estimatedMinutes"},
			{ID: "window", Operation: "sum", ColumnID: "allocatedMinutes"}},
	}
	chart, err := repo.Views.CreatePanoramaMetricChart(ctx, viewFixtureActor(t, admin), view.ID, viewsmodel.MetricChartInput{Display: viewsmodel.MetricChartDisplay{Type: "table"}, Name: "展开普通任务", Query: input})
	must(t, err)
	assertBucket := func(result metricsfixture.PanoramaMetricResult, projectID, memberID string, count int64, raw, window string) {
		t.Helper()
		for _, bucket := range result.Buckets {
			if len(bucket.Keys) != 2 || bucket.Keys[0] == nil || bucket.Keys[1] == nil || *bucket.Keys[0] != projectID || *bucket.Keys[1] != memberID {
				continue
			}
			if bucket.RowCount != count || bucket.Values["raw"] == nil || bucket.Values["window"] == nil {
				t.Fatalf("incomplete workload for %s: %+v", memberID, bucket)
			}
			if *bucket.Values["raw"] != raw || *bucket.Values["window"] != window {
				t.Fatalf("%s raw/window = %s/%s, want %s/%s", memberID, *bucket.Values["raw"], *bucket.Values["window"], raw, window)
			}
			return
		}
		t.Fatalf("missing project %s member %s in %+v", projectID, memberID, result)
	}
	team, err := repo.Metrics.QueryPanoramaMetricChart(ctx, viewFixtureMetricCaller(t, analyst), view.ID, chart.ID)
	must(t, err)
	if len(team.Buckets) != 3 {
		t.Fatalf("wrong expanded team scope: %+v", team)
	}
	assertBucket(team, project.ID, first.MemberID, 2, "62", "38")
	assertBucket(team, project.ID, second.MemberID, 2, "63", "39")
	assertBucket(team, otherProject.ID, first.MemberID, 1, "35", "35")
	without := input
	without.IncludeDirectSubtasks = false
	directOnly, err := repo.Metrics.QueryPanoramaMetrics(ctx, viewFixtureMetricCaller(t, analyst), view.ID, without)
	must(t, err)
	if len(directOnly.Buckets) != 2 {
		t.Fatalf("omitting expansion changed direct-source behavior: %+v", directOnly)
	}
	assertBucket(directOnly, project.ID, first.MemberID, 1, "22", "22")
	personal := input
	personal.Object = "work_item_personal_workload"
	mine, err := repo.Metrics.QueryPanoramaMetrics(ctx, viewFixtureMetricCaller(t, first), view.ID, personal)
	must(t, err)
	if len(mine.Buckets) != 2 {
		t.Fatalf("personal scope exposed other people: %+v", mine)
	}
	assertBucket(mine, project.ID, first.MemberID, 5, "582", "558")
	drill := metricsfixture.PanoramaMetricDrilldownInput{ViewRevision: readPanoramaChartRevision(t, repo, analyst, view.ID, chart.ID), ChartRevision: chart.Revision,
		Keys: []*string{&project.ID, &first.MemberID}, MeasureID: "window", Limit: 1}
	page, err := repo.Metrics.DrilldownPanoramaMetricChart(ctx, viewFixtureMetricCaller(t, analyst), view.ID, chart.ID, drill)
	must(t, err)
	if len(page.Items) != 1 || page.NextCursor == "" {
		t.Fatalf("expected a paged expanded drilldown: %+v", page)
	}
	drill.Cursor = page.NextCursor
	last, err := repo.Metrics.DrilldownPanoramaMetricChart(ctx, viewFixtureMetricCaller(t, analyst), view.ID, chart.ID, drill)
	must(t, err)
	if len(last.Items) != 1 || last.NextCursor != "" {
		t.Fatalf("duplicate task or lost second page: %+v", last)
	}
	parentByChild := map[string]string{expanded.ID: parent.ID, direct.ID: direct.ID}
	for _, item := range append(page.Items, last.Items...) {
		if item.Object == nil || item.Object.MemberID != first.MemberID || item.Object.ID != item.Record.ID || item.Record.TypeID != "visible-task" ||
			item.Object.ParentRecordID != parentByChild[item.Record.ID] || len(item.Record.Values) != 0 {
			t.Fatalf("child or parent identity is wrong: %+v", item)
		}
	}
	search := input
	search.Search = parent.Title
	details, err := repo.Metrics.DrilldownPanoramaMetrics(ctx, viewFixtureMetricCaller(t, analyst), view.ID, metricsfixture.PanoramaMetricDrilldownInput{
		ViewRevision: readPanoramaQueryRevision(t, repo, analyst, view.ID, search), Query: metricsQueryInput(search), Keys: []*string{&project.ID, &first.MemberID}, MeasureID: "window",
	})
	must(t, err)
	if len(details.Items) != 2 {
		t.Fatalf("search must select parent before expansion: %+v", details)
	}
	for _, item := range details.Items {
		if item.Object == nil || item.Object.ParentRecordID != parent.ID {
			t.Fatalf("search returned incorrect expansion origin: %+v", item)
		}
	}
	_, err = repo.Identity.UpdateTenantPermissionGroup(ctx, identityTestSubject(t, admin), admin.RequestID, group.ID, identitybiz.UpdateTenantPermissionGroupInput{
		Name: group.Name, Revision: group.Revision, Active: true, MemberIDs: []string{},
	})
	must(t, err)
	team, err = repo.Metrics.QueryPanoramaMetricChart(ctx, viewFixtureMetricCaller(t, analyst), view.ID, chart.ID)
	must(t, err)
	if len(team.Buckets) != 0 {
		t.Fatalf("a child rule revocation did not take effect: %+v", team)
	}
	_, err = repo.Metrics.DrilldownPanoramaMetricChart(ctx, viewFixtureMetricCaller(t, analyst), view.ID, chart.ID, drill)
	requireDomainError(t, err, http.StatusConflict, "stale_query_cursor")
	newTask(project, parent, "editor-task", "", "编辑者授权的任务", tuesday, tuesday, 20, second.MemberID)
	createWithRule := func(actor testworld.Actor, kind string, minutes int, roles map[string][]string) {
		t.Helper()
		_, err := createAPITestRecord(t, repo.WorkItems, ctx, actor, project.ID, workitemmodel.CreateWorkItemInput{
			TypeID: kind, Title: "限定规则的任务", OwnerID: parent.ID, AssigneeIDs: []string{second.MemberID}, RoleAssignments: roles,
			Schedule: &workitemmodel.Schedule{StartDate: tuesday, DueDate: tuesday, EstimateMinutes: &minutes},
		}, "")
		must(t, err)
	}
	createWithRule(first, "creator-task", 30, nil)
	createWithRule(admin, "role-task", 40, map[string][]string{"lead": {first.MemberID}})
	team, err = repo.Metrics.QueryPanoramaMetricChart(ctx, viewFixtureMetricCaller(t, first), view.ID, chart.ID)
	must(t, err)
	if len(team.Buckets) != 2 {
		t.Fatalf("child grant selectors exposed a different scope: %+v", team)
	}
	assertBucket(team, project.ID, first.MemberID, 1, "90", "90")
	assertBucket(team, project.ID, second.MemberID, 3, "90", "90")
	denied, err := repo.Metrics.QueryPanoramaMetricChart(ctx, viewFixtureMetricCaller(t, analyst), view.ID, chart.ID)
	must(t, err)
	if len(denied.Buckets) != 0 {
		t.Fatalf("expanded rules widened to an unrelated viewer: %+v", denied)
	}
}
