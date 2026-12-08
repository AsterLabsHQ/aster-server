package store_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"

	"ones.local/backend/internal/store"
	"ones.local/backend/internal/testworld/definitionfixture"
	"ones.local/backend/internal/testworld/metricsfixture"
)

func TestProjectViewMetricsCombineOwnerFiltersAndReaderScopeOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := newDefinitionTestStore(db)
	admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	reader := store.Principal{TenantID: admin.TenantID, MemberID: "lin"}
	finance := store.Principal{TenantID: admin.TenantID, MemberID: "zhou"}
	const assignee = "chen"

	space, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(admin), "项目视图度量范围")
	must(t, err)
	group, err := identityServiceForTest(repo).CreateTenantPermissionGroup(ctx, identitySubjectForTest(admin), admin.RequestID, store.CreateTenantPermissionGroupInput{
		Name: "度量金额组", MemberIDs: []string{finance.MemberID},
	})
	must(t, err)
	_, err = definitionServiceForTest(repo).ReplaceSpaceBusinessLines(ctx, definitionActorForTest(admin), space.ID, definitionfixture.ReplaceBusinessLineDirectoryInput{
		Items: []store.BusinessLineDefinition{
			{ID: "delivery", Name: "交付业务", Active: true},
			{ID: "other", Name: "其他业务", Active: true},
		},
	})
	must(t, err)
	release := publishDefinitionFixture(t, repo, admin, space.ID, store.ProjectDefinition{
		Revision: 1,
		Types: []store.ProjectWorkItemType{
			{ID: "issue", Key: "issue", Name: "事项", WorkflowIDs: []string{"issue-flow"}, DefaultWorkflowID: "issue-flow",
				FieldBindings: []store.ProjectFieldBinding{
					{FieldID: "amount"}, {FieldID: "eligible"}, {FieldID: "formula-eligible"}, {FieldID: "sealed"},
					{FieldID: "secret", ReadGroupIDs: []string{group.ID}},
				},
				VisibilityRules: []store.WorkItemVisibilityRule{
					{ID: "sealed-participants", Name: "保密事项只对参与者可见", Match: "all", Participants: true,
						Conditions: []store.WorkItemVisibilityCondition{{FieldID: "sealed", Operator: "equals", Value: json.RawMessage("true")}}},
				}},
		},
		Fields: []store.ProjectField{
			{ID: "amount", Key: "amount", Name: "金额", Kind: "number"},
			{ID: "eligible", Key: "eligible", Name: "可纳入", Kind: "boolean"},
			{ID: "formula-eligible", Key: "formula-eligible", Name: "公式纳入", Kind: "formula",
				Formula: &store.FormulaDefinition{ResultKind: "boolean", Expression: store.FormulaExpression{Op: "field", FieldID: "eligible"}}},
			{ID: "sealed", Key: "sealed", Name: "保密", Kind: "boolean"},
			{ID: "secret", Key: "secret", Name: "受限金额", Kind: "number"},
		},
		Workflows: []store.ProjectWorkflow{
			{ID: "issue-flow", Key: "issue-flow", Name: "事项流程", InitialStatusID: "open",
				Statuses: []store.WorkflowStatus{
					{ID: "open", Name: "待处理", Category: "todo"},
					{ID: "closed", Name: "已完成", Category: "done"},
				},
				Transitions: []store.ProjectWorkflowTransition{{From: "open", To: "closed"}}},
		},
	})
	project, err := createProjectFromDefinition(ctx, repo, admin, store.CreateProjectInput{
		Name: "视图与图表条件取交集", SpaceID: space.ID,
	}, release.Revision)
	must(t, err)
	for _, id := range []string{reader.MemberID, finance.MemberID, assignee} {
		_, err := definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), project.ID, id, "viewer")
		must(t, err)
	}
	makeIssue := func(title, line string, owners []string, amount, eligible, sealed string) store.Record {
		t.Helper()
		item, err := createRecordForTest(repo, ctx, admin, project.ID, store.CreateRecordInput{
			TypeID: "issue", Title: title, BusinessLineID: line, AssigneeIDs: owners,
			Values: map[string]json.RawMessage{
				"amount": json.RawMessage(amount), "eligible": json.RawMessage(eligible),
				"sealed": json.RawMessage(sealed), "secret": json.RawMessage("7"),
			},
		}, "")
		must(t, err)
		return item
	}
	owners := []string{assignee}
	first := makeIssue("release delivery alpha", "delivery", owners, "20", "true", "false")
	second := makeIssue("release delivery beta", "delivery", owners, "30", "true", "false")
	hidden := makeIssue("release delivery confidential", "delivery", owners, "40", "true", "true")
	makeIssue("release delivery not pinned", "delivery", owners, "100", "true", "false")
	wrongSavedSearch := makeIssue("other delivery scope", "delivery", owners, "100", "true", "false")
	wrongChartSearch := makeIssue("release other scope", "delivery", owners, "100", "true", "false")
	wrongLine := makeIssue("release delivery wrong line", "other", owners, "100", "true", "false")
	wrongAssignee := makeIssue("release delivery wrong assignee", "delivery", []string{reader.MemberID}, "100", "true", "false")
	wrongField := makeIssue("release delivery wrong chart filter", "delivery", owners, "5", "true", "false")
	wrongFormula := makeIssue("release delivery wrong view formula", "delivery", owners, "100", "false", "false")
	wrongStatus := makeIssue("release delivery closed", "delivery", owners, "100", "true", "false")
	closed := "closed"
	_, err = updateRecordForTest(repo, ctx, admin, project.ID, wrongStatus.ID, store.UpdateRecordInput{Revision: wrongStatus.Revision, Status: &closed})
	must(t, err)
	pinned := []string{first.ID, second.ID, hidden.ID, wrongSavedSearch.ID, wrongChartSearch.ID,
		wrongLine.ID, wrongAssignee.ID, wrongField.ID, wrongFormula.ID, wrongStatus.ID}
	view, err := viewsServiceForTest(repo).CreateView(ctx, viewsActorForTest(admin), project.ID, store.ViewInput{
		Name: "交付发布度量", Visibility: "shared", Mode: "metrics", TypeID: "issue", Scope: "fixed", RecordIDs: &pinned,
		Search: "release", StatusID: "open", AssigneeID: assignee,
		BusinessLineFilter: &store.BusinessLineFilter{LineIDs: []string{"delivery"}},
		Filter:             &store.RecordQueryFilter{FieldID: "formula-eligible", Operator: "eq", Value: json.RawMessage("true")},
	})
	must(t, err)
	reloaded, err := newTestViewsReader(t, db, repo).View(ctx, reader, project.ID, view.ID)
	must(t, err)
	if reloaded.Mode != "metrics" || !store.ValidProjectViewSettingsRevision(reloaded.SettingsRevision) {
		t.Fatalf("metrics mode did not persist: %+v", reloaded)
	}
	input := store.MetricChartInput{Name: "交付金额", Display: store.MetricChartDisplay{Type: "table"},
		Query: store.PanoramaMetricQueryInput{Search: "delivery",
			Filter: &store.RecordQueryFilter{FieldID: "amount", Operator: "gte", Value: json.RawMessage("10")},
			Measures: []store.PanoramaMetricMeasure{
				{ID: "count", Operation: "count"}, {ID: "total", Operation: "sum", ColumnID: "amount"},
			},
		},
	}
	chart, err := viewsServiceForTest(repo).CreateProjectViewMetricChart(ctx, viewsActorForTest(admin), project.ID, view.ID, input)
	must(t, err)
	scopes := []string{store.ApplicationScopeWorkItemsRead}
	credential := installLinkTestApplication(t, repo, admin, project, "视图度量读取", "viewer", scopes)
	app := issueEventTestPrincipal(t, repo, credential, scopes)

	check := func(actor store.Principal, filtered bool, total string, ids ...string) {
		t.Helper()
		result, err := queryProjectViewMetricChart(repo, ctx, actor, project.ID, view.ID, chart.ID)
		must(t, err)
		if len(result.Buckets) != 1 || result.PermissionFiltered != filtered || result.Buckets[0].RowCount != int64(len(ids)) ||
			result.Buckets[0].Values["total"] == nil || *result.Buckets[0].Values["total"] != total {
			t.Fatalf("metrics query did not match visible intersection: %+v, expected %v total=%s", result, ids, total)
		}
		drill := metricsfixture.ProjectViewMetricDrilldownInput{ViewRevision: result.ViewRevision, ChartRevision: result.ChartRevision,
			Keys: []*string{}, MeasureID: "count", Limit: 1}
		var found []string
		for range len(ids) + 1 {
			page, err := drilldownProjectViewMetricChart(repo, ctx, actor, project.ID, view.ID, chart.ID, drill)
			must(t, err)
			if page.PermissionFiltered != filtered {
				t.Fatalf("drilldown permission annotation differs: %+v", page)
			}
			for _, item := range page.Items {
				if actor.IsApplication() {
					if item.Project != nil || item.ProjectID != project.ID || item.SpaceName != "" {
						t.Fatalf("application drilldown exposed project metadata: %+v", item)
					}
				} else if item.Project == nil || item.Project.ID != project.ID || item.ProjectID != "" {
					t.Fatalf("member drilldown lost its project context: %+v", item)
				}
				found = append(found, item.Record.ID)
			}
			drill.Cursor = page.NextCursor
			if drill.Cursor == "" {
				break
			}
		}
		slices.Sort(found)
		slices.Sort(ids)
		if !slices.Equal(found, ids) || drill.Cursor != "" {
			t.Fatalf("drilldown candidates = %v, want %v", found, ids)
		}
	}
	check(admin, false, "90", first.ID, second.ID, hidden.ID)
	check(reader, true, "50", first.ID, second.ID)
	check(app, true, "50", first.ID, second.ID)

	input.Name = "受限字段汇总"
	input.Query.Measures = []store.PanoramaMetricMeasure{{ID: "private", Operation: "sum", ColumnID: "secret"}}
	restricted, err := viewsServiceForTest(repo).CreateProjectViewMetricChart(ctx, viewsActorForTest(admin), project.ID, view.ID, input)
	must(t, err)
	groupResult, err := queryProjectViewMetricChart(repo, ctx, finance, project.ID, view.ID, restricted.ID)
	must(t, err)
	if len(groupResult.Buckets) != 1 || groupResult.Buckets[0].Values["private"] == nil || *groupResult.Buckets[0].Values["private"] != "14" {
		t.Fatalf("current group could not read chart values: %+v", groupResult)
	}
	for _, actor := range []store.Principal{reader, app} {
		metadata, err := viewsServiceForTest(repo).ProjectViewMetricChart(ctx, viewsActorForTest(actor), project.ID, view.ID, restricted.ID)
		must(t, err)
		if metadata.Available || metadata.Query != nil || metadata.Display != nil {
			t.Fatalf("restricted metric was projected without the field grant: %+v", metadata)
		}
		_, err = queryProjectViewMetricChart(repo, ctx, actor, project.ID, view.ID, restricted.ID)
		requireDomainError(t, err, http.StatusConflict, "metric_chart_unavailable")
	}
	actualMeasure := store.PanoramaMetricMeasure{ID: "actual", Operation: "sum", ColumnID: "actualMinutes"}
	countMeasure := store.PanoramaMetricMeasure{ID: "count", Operation: "count"}
	var memberOnlyCharts []store.MetricChart
	for _, test := range []struct {
		object  string
		measure store.PanoramaMetricMeasure
	}{
		{"node", actualMeasure}, {"subtask", actualMeasure},
		{"node_contributor", countMeasure}, {"subtask_contributor", countMeasure},
	} {
		saved, err := viewsServiceForTest(repo).CreateProjectViewMetricChart(ctx, viewsActorForTest(admin), project.ID, view.ID, store.MetricChartInput{
			Name: test.object, Display: store.MetricChartDisplay{Type: "table"},
			Query: store.PanoramaMetricQueryInput{Object: test.object, Measures: []store.PanoramaMetricMeasure{test.measure}},
		})
		must(t, err)
		memberOnlyCharts = append(memberOnlyCharts, saved)
		memberDetails, err := viewsServiceForTest(repo).ProjectViewMetricChart(ctx, viewsActorForTest(admin), project.ID, view.ID, saved.ID)
		must(t, err)
		if !memberDetails.Available || memberDetails.Query == nil || memberDetails.Display == nil {
			t.Fatalf("member chart lost its definition: %+v", memberDetails)
		}
		appDetails, err := viewsServiceForTest(repo).ProjectViewMetricChart(ctx, viewsActorForTest(app), project.ID, view.ID, saved.ID)
		must(t, err)
		if appDetails.Available || appDetails.Query != nil || appDetails.Display != nil {
			t.Fatalf("application received member-only chart details: %+v", appDetails)
		}
		_, err = queryProjectViewMetricChart(repo, ctx, app, project.ID, view.ID, saved.ID)
		requireDomainError(t, err, http.StatusForbidden, "application_operation_forbidden")
		_, err = drilldownProjectViewMetricChart(repo, ctx, app, project.ID, view.ID, saved.ID, metricsfixture.ProjectViewMetricDrilldownInput{
			ViewRevision: metricsfixture.ProjectViewReadRevision(strings.Repeat("7", 64)), ChartRevision: saved.Revision, Keys: []*string{}, MeasureID: test.measure.ID,
		})
		requireDomainError(t, err, http.StatusForbidden, "application_operation_forbidden")
	}
	publicNodes, err := viewsServiceForTest(repo).CreateProjectViewMetricChart(ctx, viewsActorForTest(admin), project.ID, view.ID, store.MetricChartInput{
		Name: "节点数量", Display: store.MetricChartDisplay{Type: "table"},
		Query: store.PanoramaMetricQueryInput{Object: "node", Measures: []store.PanoramaMetricMeasure{countMeasure}},
	})
	must(t, err)
	appList, err := viewsServiceForTest(repo).ProjectViewMetricCharts(ctx, viewsActorForTest(app), project.ID, view.ID)
	must(t, err)
	for _, saved := range memberOnlyCharts {
		index := slices.IndexFunc(appList, func(item store.MetricChart) bool { return item.ID == saved.ID })
		if index < 0 || appList[index].Available || appList[index].Query != nil || appList[index].Display != nil {
			t.Fatalf("application list exposed member-only chart %s: %+v", saved.ID, appList)
		}
	}
	index := slices.IndexFunc(appList, func(item store.MetricChart) bool { return item.ID == publicNodes.ID })
	if index < 0 || !appList[index].Available || appList[index].Query != nil || appList[index].Display == nil {
		t.Fatalf("application list did not project allowed node chart: %+v", appList)
	}
	_, err = queryProjectViewMetricChart(repo, ctx, app, project.ID, view.ID, publicNodes.ID)
	must(t, err)
	must(t, openPlatformTestService(repo).RemoveApplicationProjectGrant(ctx, openPlatformSubject(admin), admin.RequestID, credential.Installation.ID, project.ID))
	_, err = queryProjectViewMetricChart(repo, ctx, app, project.ID, view.ID, chart.ID)
	requireStatus(t, err, http.StatusNotFound)
}
