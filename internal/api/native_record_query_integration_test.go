package api_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"testing"

	queryworkitem "ones.local/backend/internal/app/query/workitem"
	"ones.local/backend/internal/contracts/viewscontract"
	"ones.local/backend/internal/contracts/workitemcontract"
	"ones.local/backend/internal/domain/openplatform"
	"ones.local/backend/internal/kernel/configmodel"
	"ones.local/backend/internal/platform/schema"
	"ones.local/backend/internal/tools/testworld"
	"ones.local/backend/internal/tools/testworld/openplatformfixture"
	"ones.local/backend/internal/tools/testworld/projectfixture"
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
	create := func(kind, title string, values map[string]json.RawMessage, qa bool) workitemcontract.Record {
		t.Helper()
		input := workitemcontract.CreateWorkItemInput{TypeID: kind, Title: title, Values: values}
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
	query := func(actor testworld.Actor, input queryworkitem.RecordQueryInput) queryworkitem.RecordQueryPage {
		t.Helper()
		page, err := repo.WorkItemQuery.QueryRecords(ctx, viewFixtureWorkItemCaller(t, actor), project.ID, input)
		must(t, err)
		return page
	}
	ids := func(page queryworkitem.RecordQueryPage) []string {
		result := make([]string, 0, len(page.Items))
		for _, item := range page.Items {
			result = append(result, item.ID)
		}
		return result
	}
	visible := query(editor, queryworkitem.RecordQueryInput{})
	if len(visible.Items) != 3 || slices.Contains(ids(visible), private.ID) || slices.Contains(ids(visible), archived.ID) {
		t.Fatalf("query returned hidden or archived rows: %+v", visible)
	}
	for _, item := range visible.Items {
		if !item.CanEdit || (item.ID == sealed.ID && item.Values["evidence"] != nil) {
			t.Fatalf("unexpected capability or field projection: %+v", item)
		}
	}
	if page := query(viewer, queryworkitem.RecordQueryInput{}); len(page.Items) != 3 || slices.ContainsFunc(page.Items, func(item queryworkitem.RecordQueryItem) bool { return item.CanEdit }) {
		t.Fatalf("viewer did not receive the expected read-only rows: %+v", page)
	}
	for _, test := range []struct {
		filter viewscontract.RecordQueryFilter
		want   []string
	}{
		{viewscontract.RecordQueryFilter{FieldID: "evidence", Operator: "eq", Value: json.RawMessage(`"sealed"`)}, nil},
		{viewscontract.RecordQueryFilter{FieldID: "evidence", Operator: "ne", Value: json.RawMessage(`"other"`)}, []string{assigned.ID}},
		{viewscontract.RecordQueryFilter{FieldID: "evidence", Operator: "is_empty"}, []string{empty.ID}},
		{viewscontract.RecordQueryFilter{FieldID: "evidence", Operator: "contains", Value: json.RawMessage(`"%"`)}, []string{assigned.ID}},
		{viewscontract.RecordQueryFilter{All: []viewscontract.RecordQueryFilter{
			{FieldID: "priority", Operator: "eq", Value: json.RawMessage(`"urgent"`)},
			{Any: []viewscontract.RecordQueryFilter{{FieldID: "score", Operator: "gt", Value: json.RawMessage(`9007199254740992`)},
				{FieldID: "evidence", Operator: "eq", Value: json.RawMessage(`"sealed"`)}}},
		}}, []string{assigned.ID}},
	} {
		actual := query(editor, queryworkitem.RecordQueryInput{TypeIDs: []string{"bug"}, Filter: &test.filter})
		if !slices.Equal(ids(actual), test.want) {
			t.Fatalf("filter %+v returned %v, want %v", test.filter, ids(actual), test.want)
		}
	}
	if page := query(admin, queryworkitem.RecordQueryInput{TypeIDs: []string{"bug"}, Filter: &viewscontract.RecordQueryFilter{
		FieldID: "evidence", Operator: "eq", Value: json.RawMessage(`"sealed"`),
	}}); !slices.Equal(ids(page), []string{sealed.ID}) {
		t.Fatalf("project admin could not query the restricted field: %+v", page)
	}
	_, err = repo.WorkItemQuery.QueryRecords(ctx, viewFixtureWorkItemCaller(t, editor), project.ID, queryworkitem.RecordQueryInput{
		Filter: &viewscontract.RecordQueryFilter{FieldID: "evidence", Operator: "is_set"},
	})
	requireDomainError(t, err, http.StatusBadRequest, "record_filter_requires_type")

	projection := []string{}
	limited := queryworkitem.RecordQueryInput{TypeIDs: []string{"bug"}, Search: "DELTA%", Sort: "title_asc", Limit: 1, FieldIDs: &projection}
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
	viewInput := viewscontract.ViewInput{Name: "共享缺陷", TypeID: "bug", Visibility: "shared", Mode: "list", Search: "delta", Columns: &columns}
	shared, err := repo.Views.CreateView(ctx, viewFixtureActor(t, admin), project.ID, viewInput)
	must(t, err)
	memberViewInput := viewInput
	memberViewInput.Visibility = "private"
	personal, err := repo.Views.CreateView(ctx, viewFixtureActor(t, editor), project.ID, memberViewInput)
	must(t, err)
	_, err = repo.WorkItemQuery.QueryRecords(ctx, viewFixtureWorkItemCaller(t, viewer), project.ID, queryworkitem.RecordQueryInput{ViewID: personal.ID})
	requireViewStatus(t, err, http.StatusNotFound)
	viewQuery := queryworkitem.RecordQueryInput{ViewID: shared.ID, StatusIDs: []string{"open"}, Limit: 1}
	viewPage := query(editor, viewQuery)
	if len(viewPage.Items) != 1 || !queryworkitem.ValidProjectViewReadRevision(viewPage.ViewRevision) || viewPage.NextCursor == "" ||
		len(viewPage.Items[0].Values) != 1 || viewPage.Items[0].Values["priority"] == nil {
		t.Fatalf("shared view settings did not apply: %+v", viewPage)
	}
	viewInput.Name = "新版视图"
	_, err = repo.Views.UpdateView(ctx, viewFixtureActor(t, admin), project.ID, shared.ID, viewscontract.ProjectViewEditInput{ViewInput: viewInput, Revision: shared.SettingsRevision})
	must(t, err)
	viewQuery.Cursor = viewPage.NextCursor
	_, err = repo.WorkItemQuery.QueryRecords(ctx, viewFixtureWorkItemCaller(t, editor), project.ID, viewQuery)
	requireDomainError(t, err, http.StatusConflict, "stale_query_cursor")
	fieldSearch, err := repo.Views.CreateView(ctx, viewFixtureActor(t, admin), project.ID, viewscontract.ViewInput{
		Name: "字段内容视图", TypeID: "bug", Visibility: "shared", Mode: "list", Search: "sealed",
	})
	must(t, err)
	if len(query(editor, queryworkitem.RecordQueryInput{ViewID: fieldSearch.ID}).Items) != 0 ||
		!slices.Equal(ids(query(admin, queryworkitem.RecordQueryInput{ViewID: fieldSearch.ID})), []string{sealed.ID}) {
		t.Fatal("saved view search did not respect readable field values")
	}

	must(t, repo.BootstrapTenantAdmin(ctx, admin.TenantID, admin.MemberID))
	scopes := []string{openplatform.ApplicationScopeWorkItemsRead, openplatform.ApplicationScopeWorkItemsWrite}
	app, err := repo.OpenPlatform.CreateApplication(ctx, identityTestSubject(t, admin), admin.RequestID, openplatformfixture.CreateApplicationInput{Name: "列表身份", Visibility: "private", Scopes: scopes})
	must(t, err)
	installation, err := repo.OpenPlatform.InstallApplication(ctx, identityTestSubject(t, admin), admin.RequestID, openplatformfixture.InstallApplicationInput{ApplicationID: app.ID, Scopes: scopes})
	must(t, err)
	_, err = repo.OpenPlatform.SetApplicationProjectGrant(ctx, identityTestSubject(t, admin), admin.RequestID, installation.Installation.ID, project.ID, "editor")
	must(t, err)
	appActor := issueViewFixtureApp(t, repo, installation, []string{openplatform.ApplicationScopeWorkItemsRead})
	appPage := query(appActor, queryworkitem.RecordQueryInput{Limit: 2})
	if len(appPage.Items) != 2 || appPage.NextCursor == "" || slices.ContainsFunc(appPage.Items, func(item queryworkitem.RecordQueryItem) bool {
		return item.CanEdit || item.ID == private.ID || item.Values["evidence"] != nil
	}) {
		t.Fatalf("application query exceeded scope or permissions: %+v", appPage)
	}
	_, err = repo.WorkItemQuery.QueryRecords(ctx, viewFixtureWorkItemCaller(t, appActor), project.ID, queryworkitem.RecordQueryInput{ViewID: shared.ID})
	requireViewStatus(t, err, http.StatusForbidden)
	must(t, repo.OpenPlatform.RemoveApplicationProjectGrant(ctx, identityTestSubject(t, admin), admin.RequestID, installation.Installation.ID, project.ID))
	_, err = repo.WorkItemQuery.QueryRecords(ctx, viewFixtureWorkItemCaller(t, appActor), project.ID, queryworkitem.RecordQueryInput{Cursor: appPage.NextCursor})
	requireViewStatus(t, err, http.StatusNotFound)

	closed := "closed"
	_, err = updateAPITestRecord(t, repo.WorkItems, ctx, admin, project.ID, assigned.ID, workitemcontract.UpdateRecordTxInput{Revision: assigned.Revision, Status: &closed})
	must(t, err)
	draft.Workflows[0].Statuses[1].Category = "in_progress"
	nextRelease := publishViewFixtureTemplate(t, repo, admin, space.ID, draft)
	_, err = publishViewFixtureTemplateToProject(t, ctx, repo, admin, project.ID, nextRelease)
	must(t, err)
	_, err = repo.WorkItemQuery.QueryRecords(ctx, viewFixtureWorkItemCaller(t, editor), project.ID, limited)
	requireDomainError(t, err, http.StatusConflict, "stale_query_cursor")
	current := create("bug", "新版工作项", nil, false)
	_, err = updateAPITestRecord(t, repo.WorkItems, ctx, admin, project.ID, current.ID, workitemcontract.UpdateRecordTxInput{Revision: current.Revision, Status: &closed})
	must(t, err)
	closedView, err := repo.Views.CreateView(ctx, viewFixtureActor(t, admin), project.ID, viewscontract.ViewInput{
		Name: "已完成", Visibility: "shared", Mode: "list", StatusID: "done",
	})
	must(t, err)
	if page := query(editor, queryworkitem.RecordQueryInput{ViewID: closedView.ID}); !slices.Equal(ids(page), []string{assigned.ID}) {
		t.Fatalf("untyped view ignored an item’s pinned status category: %+v", page)
	}
}
