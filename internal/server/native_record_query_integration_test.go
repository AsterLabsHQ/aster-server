package server_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	openplatformbiz "github.com/AsterLabsHQ/aster-server/internal/biz/openplatform"
	workitemquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/workitem"
	viewsmodel "github.com/AsterLabsHQ/aster-server/internal/biz/views/model"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	queryworkitem "github.com/AsterLabsHQ/aster-server/internal/data/query/workitem"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/openplatformfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestRecordQueryPaginationAndAuthorizationOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openViewIntegrationDB(t, ctx)
	repo := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID, RequestID: "integration"}
	space, err := repo.Definition.CreateSpace(ctx, definitionActorForAPITest(t, admin), "分页查询测试")
	must(t, err)
	draft := projectfixture.SampleDefinition()
	draft.Revision = 1
	draft.Types[0].FieldBindings[1].ReadRoleIDs = []string{"qa"}
	draft.Types[0].FieldBindings = append(draft.Types[0].FieldBindings, configmodel.ProjectFieldBinding{FieldID: "score"})
	draft.Fields = append(draft.Fields, configmodel.ProjectField{ID: "score", Key: "score", Name: "估分", Kind: "number"})
	draft.Types[1].Visibility = "participants"
	release := publishViewFixtureTemplate(t, repo, admin, space.ID, draft)
	project, err := createViewFixtureProjectFromTemplate(ctx, repo, definitionActorForAPITest(t, admin), configmodel.CreateProjectInput{Name: "分页查询", SpaceID: space.ID}, release)
	must(t, err)
	editor := testworld.Actor{TenantID: admin.TenantID, MemberID: "zhou"}
	viewer := testworld.Actor{TenantID: admin.TenantID, MemberID: "chen"}
	_, err = repo.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, admin), project.ID, editor.MemberID, "editor")
	must(t, err)
	_, err = repo.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, admin), project.ID, viewer.MemberID, "viewer")
	must(t, err)
	create := func(kind, title string, values map[string]json.RawMessage, qa bool) workitemmodel.Record {
		t.Helper()
		input := workitemmodel.CreateWorkItemInput{TypeID: kind, Title: title, Values: values}
		if qa {
			input.AssigneeIDs = []string{editor.MemberID}
			input.RoleAssignments = map[string][]string{"qa": {editor.MemberID}}
		}
		result, err := createAPITestRecord(t, repo.WorkItems, ctx, admin, project.ID, input, "")
		must(t, err)
		return result
	}
	assigned := create("bug", "Delta%", map[string]json.RawMessage{"evidence": json.RawMessage(`"visible%"`), "score": json.RawMessage(`9007199254740993`)}, true)
	sealed := create("bug", "Delta%", map[string]json.RawMessage{"evidence": json.RawMessage(`"sealed"`), "score": json.RawMessage(`9007199254740992`)}, false)
	empty := create("bug", "Echo", nil, true)
	private := create("requirement", "Delta%", nil, false)
	archived := create("bug", "Delta%", nil, false)
	_, err = repo.WorkItems.SetRecordArchived(ctx, workItemActorForAPITest(t, admin), project.ID, archived.ID, lifecycleFixtureRevision(t, repo, admin, project.ID, archived.ID), true)
	must(t, err)
	query := func(actor testworld.Actor, input workitemquery.RecordQueryInput) workitemquery.RecordQueryPage {
		t.Helper()
		page, err := repo.WorkItemQuery.QueryRecords(ctx, viewFixtureWorkItemCaller(t, actor), project.ID, input)
		must(t, err)
		return page
	}
	ids := func(page workitemquery.RecordQueryPage) []string {
		result := make([]string, 0, len(page.Items))
		for _, item := range page.Items {
			result = append(result, item.ID)
		}
		return result
	}
	visible := query(editor, workitemquery.RecordQueryInput{})
	if len(visible.Items) != 3 || slices.Contains(ids(visible), private.ID) || slices.Contains(ids(visible), archived.ID) {
		t.Fatalf("query returned hidden or archived rows: %+v", visible)
	}
	for _, item := range visible.Items {
		if !item.CanEdit || (item.ID == sealed.ID && item.Values["evidence"] != nil) {
			t.Fatalf("unexpected capability or field projection: %+v", item)
		}
	}
	if page := query(viewer, workitemquery.RecordQueryInput{}); len(page.Items) != 3 || slices.ContainsFunc(page.Items, func(item workitemquery.RecordQueryItem) bool { return item.CanEdit }) {
		t.Fatalf("viewer did not receive the expected read-only rows: %+v", page)
	}
	for _, test := range []struct {
		filter viewsmodel.RecordQueryFilter
		want   []string
	}{
		{viewsmodel.RecordQueryFilter{FieldID: "evidence", Operator: "eq", Value: json.RawMessage(`"sealed"`)}, nil},
		{viewsmodel.RecordQueryFilter{FieldID: "evidence", Operator: "ne", Value: json.RawMessage(`"other"`)}, []string{assigned.ID}},
		{viewsmodel.RecordQueryFilter{FieldID: "evidence", Operator: "is_empty"}, []string{empty.ID}},
		{viewsmodel.RecordQueryFilter{FieldID: "evidence", Operator: "contains", Value: json.RawMessage(`"%"`)}, []string{assigned.ID}},
		{viewsmodel.RecordQueryFilter{All: []viewsmodel.RecordQueryFilter{
			{FieldID: "priority", Operator: "eq", Value: json.RawMessage(`"urgent"`)},
			{Any: []viewsmodel.RecordQueryFilter{{FieldID: "score", Operator: "gt", Value: json.RawMessage(`9007199254740992`)},
				{FieldID: "evidence", Operator: "eq", Value: json.RawMessage(`"sealed"`)}}},
		}}, []string{assigned.ID}},
	} {
		actual := query(editor, workitemquery.RecordQueryInput{TypeIDs: []string{"bug"}, Filter: &test.filter})
		if !slices.Equal(ids(actual), test.want) {
			t.Fatalf("filter %+v returned %v, want %v", test.filter, ids(actual), test.want)
		}
	}
	if page := query(admin, workitemquery.RecordQueryInput{TypeIDs: []string{"bug"}, Filter: &viewsmodel.RecordQueryFilter{
		FieldID: "evidence", Operator: "eq", Value: json.RawMessage(`"sealed"`),
	}}); !slices.Equal(ids(page), []string{sealed.ID}) {
		t.Fatalf("project admin could not query the restricted field: %+v", page)
	}
	_, err = repo.WorkItemQuery.QueryRecords(ctx, viewFixtureWorkItemCaller(t, editor), project.ID, workitemquery.RecordQueryInput{
		Filter: &viewsmodel.RecordQueryFilter{FieldID: "evidence", Operator: "is_set"},
	})
	requireDomainError(t, err, http.StatusBadRequest, "record_filter_requires_type")

	projection := []string{}
	limited := workitemquery.RecordQueryInput{TypeIDs: []string{"bug"}, Search: "DELTA%", Sort: "title_asc", Limit: 1, FieldIDs: &projection}
	first := query(editor, limited)
	if len(first.Items) != 1 || first.NextCursor == "" || len(first.Items[0].Values) != 0 {
		t.Fatalf("query page did not project or paginate: %+v", first)
	}
	limited.Cursor = first.NextCursor
	second := query(editor, limited)
	want := []string{assigned.ID, sealed.ID}
	slices.Sort(want)
	if len(second.Items) != 1 || second.NextCursor != "" || !slices.Equal(append(ids(first), ids(second)...), want) {
		t.Fatalf("keyset pagination lost a row with the same title: %+v %+v", first, second)
	}
	_, err = repo.WorkItemQuery.QueryRecords(ctx, viewFixtureWorkItemCaller(t, viewer), project.ID, limited)
	requireDomainError(t, err, http.StatusBadRequest, "invalid_cursor")
	wrongQuery := limited
	wrongQuery.Search = "Echo"
	_, err = repo.WorkItemQuery.QueryRecords(ctx, viewFixtureWorkItemCaller(t, editor), project.ID, wrongQuery)
	requireDomainError(t, err, http.StatusBadRequest, "invalid_cursor")

	columns := []string{"priority"}
	viewInput := viewsmodel.ViewInput{Name: "共享缺陷", TypeID: "bug", Visibility: "shared", Mode: "list", Search: "delta", Columns: &columns}
	shared, err := repo.Views.CreateView(ctx, viewFixtureActor(t, admin), project.ID, viewInput)
	must(t, err)
	memberViewInput := viewInput
	memberViewInput.Visibility = "private"
	personal, err := repo.Views.CreateView(ctx, viewFixtureActor(t, editor), project.ID, memberViewInput)
	must(t, err)
	_, err = repo.WorkItemQuery.QueryRecords(ctx, viewFixtureWorkItemCaller(t, viewer), project.ID, workitemquery.RecordQueryInput{ViewID: personal.ID})
	requireViewStatus(t, err, http.StatusNotFound)
	viewQuery := workitemquery.RecordQueryInput{ViewID: shared.ID, StatusIDs: []string{"open"}, Limit: 1}
	viewPage := query(editor, viewQuery)
	if len(viewPage.Items) != 1 || !queryworkitem.ValidProjectViewReadRevision(viewPage.ViewRevision) || viewPage.NextCursor == "" ||
		len(viewPage.Items[0].Values) != 1 || viewPage.Items[0].Values["priority"] == nil {
		t.Fatalf("shared view settings did not apply: %+v", viewPage)
	}
	viewInput.Name = "新版视图"
	_, err = repo.Views.UpdateView(ctx, viewFixtureActor(t, admin), project.ID, shared.ID, viewsmodel.ProjectViewEditInput{ViewInput: viewInput, Revision: shared.SettingsRevision})
	must(t, err)
	viewQuery.Cursor = viewPage.NextCursor
	_, err = repo.WorkItemQuery.QueryRecords(ctx, viewFixtureWorkItemCaller(t, editor), project.ID, viewQuery)
	requireDomainError(t, err, http.StatusConflict, "stale_query_cursor")
	fieldSearch, err := repo.Views.CreateView(ctx, viewFixtureActor(t, admin), project.ID, viewsmodel.ViewInput{
		Name: "字段内容视图", TypeID: "bug", Visibility: "shared", Mode: "list", Search: "sealed",
	})
	must(t, err)
	if len(query(editor, workitemquery.RecordQueryInput{ViewID: fieldSearch.ID}).Items) != 0 ||
		!slices.Equal(ids(query(admin, workitemquery.RecordQueryInput{ViewID: fieldSearch.ID})), []string{sealed.ID}) {
		t.Fatal("saved view search did not respect readable field values")
	}

	must(t, repo.BootstrapTenantAdmin(ctx, admin.TenantID, admin.MemberID))
	scopes := []string{openplatformbiz.ApplicationScopeWorkItemsRead, openplatformbiz.ApplicationScopeWorkItemsWrite}
	app, err := repo.OpenPlatform.CreateApplication(ctx, identityTestSubject(t, admin), admin.RequestID, openplatformfixture.CreateApplicationInput{Name: "列表身份", Visibility: "private", Scopes: scopes})
	must(t, err)
	installation, err := repo.OpenPlatform.InstallApplication(ctx, identityTestSubject(t, admin), admin.RequestID, openplatformfixture.InstallApplicationInput{ApplicationID: app.ID, Scopes: scopes})
	must(t, err)
	_, err = repo.OpenPlatform.SetApplicationProjectGrant(ctx, identityTestSubject(t, admin), admin.RequestID, installation.Installation.ID, project.ID, "editor")
	must(t, err)
	appActor := issueViewFixtureApp(t, repo, installation, []string{openplatformbiz.ApplicationScopeWorkItemsRead})
	appPage := query(appActor, workitemquery.RecordQueryInput{Limit: 2})
	if len(appPage.Items) != 2 || appPage.NextCursor == "" || slices.ContainsFunc(appPage.Items, func(item workitemquery.RecordQueryItem) bool {
		return item.CanEdit || item.ID == private.ID || item.Values["evidence"] != nil
	}) {
		t.Fatalf("application query exceeded scope or permissions: %+v", appPage)
	}
	_, err = repo.WorkItemQuery.QueryRecords(ctx, viewFixtureWorkItemCaller(t, appActor), project.ID, workitemquery.RecordQueryInput{ViewID: shared.ID})
	requireViewStatus(t, err, http.StatusForbidden)
	must(t, repo.OpenPlatform.RemoveApplicationProjectGrant(ctx, identityTestSubject(t, admin), admin.RequestID, installation.Installation.ID, project.ID))
	_, err = repo.WorkItemQuery.QueryRecords(ctx, viewFixtureWorkItemCaller(t, appActor), project.ID, workitemquery.RecordQueryInput{Cursor: appPage.NextCursor})
	requireViewStatus(t, err, http.StatusNotFound)

	closed := "closed"
	_, err = updateAPITestRecord(t, repo.WorkItems, ctx, admin, project.ID, assigned.ID, workitemtx.UpdateRecordTxInput{Revision: assigned.Revision, Status: &closed})
	must(t, err)
	draft.Workflows[0].Statuses[1].Category = "in_progress"
	nextRelease := publishViewFixtureTemplate(t, repo, admin, space.ID, draft)
	_, err = publishViewFixtureTemplateToProject(t, ctx, repo, admin, project.ID, nextRelease)
	must(t, err)
	_, err = repo.WorkItemQuery.QueryRecords(ctx, viewFixtureWorkItemCaller(t, editor), project.ID, limited)
	requireDomainError(t, err, http.StatusConflict, "stale_query_cursor")
	current := create("bug", "新版工作项", nil, false)
	_, err = updateAPITestRecord(t, repo.WorkItems, ctx, admin, project.ID, current.ID, workitemtx.UpdateRecordTxInput{Revision: current.Revision, Status: &closed})
	must(t, err)
	closedView, err := repo.Views.CreateView(ctx, viewFixtureActor(t, admin), project.ID, viewsmodel.ViewInput{
		Name: "已完成", Visibility: "shared", Mode: "list", StatusID: "done",
	})
	must(t, err)
	if page := query(editor, workitemquery.RecordQueryInput{ViewID: closedView.ID}); !slices.Equal(ids(page), []string{assigned.ID}) {
		t.Fatalf("untyped view ignored an item’s pinned status category: %+v", page)
	}
}

func TestRecordQueryFilterOperatorsOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openViewIntegrationDB(t, ctx)
	repo := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID, RequestID: "integration"}
	editor := testworld.Actor{TenantID: admin.TenantID, MemberID: "zhou"}
	space, err := repo.Definition.CreateSpace(ctx, definitionActorForAPITest(t, admin), "筛选运算符")
	must(t, err)
	draft := projectfixture.SampleDefinition()
	draft.Revision = 1
	for _, field := range []configmodel.ProjectField{
		{ID: "owner", Key: "owner", Name: "负责人", Kind: "member"},
		{ID: "team", Key: "team", Name: "协作人", Kind: "multi_member"},
		{ID: "labels", Key: "labels", Name: "标签", Kind: "tags"},
		{ID: "due", Key: "due", Name: "截止日期", Kind: "date"},
	} {
		draft.Fields = append(draft.Fields, field)
		draft.Types[0].FieldBindings = append(draft.Types[0].FieldBindings, configmodel.ProjectFieldBinding{FieldID: field.ID})
	}
	release := publishViewFixtureTemplate(t, repo, admin, space.ID, draft)
	project, err := createViewFixtureProjectFromTemplate(ctx, repo, definitionActorForAPITest(t, admin), configmodel.CreateProjectInput{Name: "筛选运算符", SpaceID: space.ID}, release)
	must(t, err)
	_, err = repo.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, admin), project.ID, editor.MemberID, "editor")
	must(t, err)
	names := make(map[string]string)
	create := func(name string, values map[string]any) {
		t.Helper()
		input := workitemmodel.CreateWorkItemInput{TypeID: "bug", Title: name, Values: make(map[string]json.RawMessage)}
		for id, value := range values {
			raw, err := json.Marshal(value)
			must(t, err)
			input.Values[id] = raw
		}
		record, err := createAPITestRecord(t, repo.WorkItems, ctx, admin, project.ID, input, "")
		must(t, err)
		names[record.ID] = name
	}
	today := time.Now().UTC()
	create("a", map[string]any{
		"priority": "urgent", "evidence": "Release Notes", "owner": editor.MemberID, "team": []string{editor.MemberID, admin.MemberID},
		"labels": []string{"api", "beta"}, "due": today.Format(time.DateOnly),
	})
	create("b", map[string]any{
		"priority": "normal", "evidence": "plan", "owner": admin.MemberID, "team": []string{admin.MemberID},
		"labels": []string{"beta"}, "due": today.AddDate(0, 0, -40).Format(time.DateOnly),
	})
	create("c", nil)
	run := func(actor testworld.Actor, input workitemquery.RecordQueryInput) string {
		t.Helper()
		page, err := repo.WorkItemQuery.QueryRecords(ctx, viewFixtureWorkItemCaller(t, actor), project.ID, input)
		must(t, err)
		var result []string
		for _, item := range page.Items {
			result = append(result, names[item.ID])
		}
		slices.Sort(result)
		return strings.Join(result, "")
	}
	for raw, want := range map[string]string{
		`{"fieldId":"priority","operator":"any_of","value":["normal","urgent"]}`:                                                        "abc",
		`{"fieldId":"priority","operator":"any_of","value":["normal"]}`:                                                                 "b",
		`{"fieldId":"priority","operator":"none_of","value":["normal"]}`:                                                                "ac",
		`{"fieldId":"owner","operator":"any_of","value":["zhou"]}`:                                                                      "a",
		`{"fieldId":"owner","operator":"none_of","value":["zhou"]}`:                                                                     "bc",
		`{"fieldId":"owner","operator":"any_of","includeCurrentMember":true}`:                                                           "a",
		`{"fieldId":"team","operator":"none_of","includeCurrentMember":true}`:                                                           "bc",
		`{"fieldId":"labels","operator":"any_of","value":["api","gone"]}`:                                                               "a",
		`{"fieldId":"labels","operator":"all_of","value":["api","beta"]}`:                                                               "a",
		`{"fieldId":"labels","operator":"all_of","value":["beta"]}`:                                                                     "ab",
		`{"fieldId":"labels","operator":"none_of","value":["api"]}`:                                                                     "bc",
		`{"fieldId":"labels","operator":"not_contains","value":"api"}`:                                                                  "bc",
		`{"fieldId":"evidence","operator":"not_contains","value":"release"}`:                                                            "bc",
		`{"fieldId":"due","operator":"within","relativeDate":{"unit":"day","from":-1,"to":1}}`:                                          "a",
		`{"fieldId":"due","operator":"lt","relativeDate":{"unit":"day","from":-5,"to":0}}`:                                              "b",
		`{"fieldId":"due","operator":"gt","relativeDate":{"unit":"month","from":2,"to":2}}`:                                             "",
		`{"fieldId":"due","operator":"within","value":{"startDate":"2000-01-01","endDate":"2999-12-31"}}`:                               "ab",
		`{"any":[{"fieldId":"labels","operator":"all_of","value":["api"]},{"fieldId":"due","operator":"is_empty"}]}`:                    "ac",
		`{"all":[{"fieldId":"labels","operator":"any_of","value":["beta"]},{"fieldId":"owner","operator":"none_of","value":["zhou"]}]}`: "b",
	} {
		var filter viewsmodel.RecordQueryFilter
		must(t, json.Unmarshal([]byte(raw), &filter))
		if got := run(editor, workitemquery.RecordQueryInput{TypeIDs: []string{"bug"}, Filter: &filter}); got != want {
			t.Errorf("%s returned %q, want %q", raw, got, want)
		}
	}

	mine, err := repo.Views.CreateView(ctx, viewFixtureActor(t, admin), project.ID, viewsmodel.ViewInput{
		Name: "我负责的", TypeID: "bug", Visibility: "shared", Mode: "list",
		Filter: &viewsmodel.RecordQueryFilter{FieldID: "owner", Operator: "any_of", IncludeCurrentMember: true},
	})
	must(t, err)
	if !mine.Filter.IncludeCurrentMember || mine.Filter.Value != nil {
		t.Fatalf("saved view fixed its current member: %+v", mine.Filter)
	}
	for actor, want := range map[testworld.Actor]string{editor: "a", admin: "b"} {
		if got := run(actor, workitemquery.RecordQueryInput{ViewID: mine.ID}); got != want {
			t.Errorf("shared view returned %q to %s, want %q", got, actor.MemberID, want)
		}
	}
}
