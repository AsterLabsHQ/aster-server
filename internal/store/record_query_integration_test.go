package store_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"testing"

	"ones.local/backend/internal/store"
	"ones.local/backend/internal/testworld/openplatformfixture"
)

func exerciseRecordQuery(t *testing.T, repo *store.Store, admin store.Principal) {
	t.Helper()
	ctx := t.Context()
	space, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(admin), "分页查询测试")
	must(t, err)
	draft := sampleProjectDefinition()
	draft.Revision = 1
	draft.Types[0].FieldBindings[1].ReadRoleIDs = []string{"qa"}
	draft.Types[0].FieldBindings = append(draft.Types[0].FieldBindings, store.ProjectFieldBinding{FieldID: "score"})
	draft.Fields = append(draft.Fields, store.ProjectField{ID: "score", Key: "score", Name: "估分", Kind: "number"})
	draft.Types[1].Visibility = "participants"
	draft, err = saveDefinitionFixtureDraft(ctx, repo, admin, space.ID, draft)
	must(t, err)
	release, err := publishDefinitionFixtureDraft(ctx, repo, admin, space.ID, draft.Revision)
	must(t, err)
	project, err := createProjectFromDefinition(ctx, repo, admin, store.CreateProjectInput{Name: "分页查询", SpaceID: space.ID}, release.Revision)
	must(t, err)
	editor := store.Principal{TenantID: admin.TenantID, MemberID: "zhou"}
	viewer := store.Principal{TenantID: admin.TenantID, MemberID: "chen"}
	_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), project.ID, editor.MemberID, "editor")
	must(t, err)
	_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), project.ID, viewer.MemberID, "viewer")
	must(t, err)
	create := func(kind, title string, values map[string]json.RawMessage, qa bool) store.Record {
		t.Helper()
		input := store.CreateRecordInput{TypeID: kind, Title: title, Values: values}
		if qa {
			input.AssigneeIDs = []string{editor.MemberID}
			input.RoleAssignments = map[string][]string{"qa": {editor.MemberID}}
		}
		result, err := createRecordForTest(repo, ctx, admin, project.ID, input, "")
		must(t, err)
		return result
	}
	assigned := create("bug", "Delta%", map[string]json.RawMessage{"evidence": json.RawMessage(`"visible%"`), "score": json.RawMessage(`9007199254740993`)}, true)
	sealed := create("bug", "Delta%", map[string]json.RawMessage{"evidence": json.RawMessage(`"sealed"`), "score": json.RawMessage(`9007199254740992`)}, false)
	empty := create("bug", "Echo", nil, true)
	private := create("requirement", "Delta%", nil, false)
	archived := create("bug", "Delta%", nil, false)
	_, err = setWorkItemArchived(repo, ctx, admin, project.ID, archived.ID, lifecycleFixtureRevision(t, repo, admin, project.ID, archived.ID), true)
	must(t, err)
	query := func(actor store.Principal, input store.RecordQueryInput) store.RecordQueryPage {
		t.Helper()
		page, err := queryRecords(repo, ctx, actor, project.ID, input)
		must(t, err)
		return page
	}
	ids := func(page store.RecordQueryPage) []string {
		result := make([]string, 0, len(page.Items))
		for _, item := range page.Items {
			result = append(result, item.ID)
		}
		return result
	}
	visible := query(editor, store.RecordQueryInput{})
	if len(visible.Items) != 3 || slices.Contains(ids(visible), private.ID) || slices.Contains(ids(visible), archived.ID) {
		t.Fatalf("query returned hidden or archived rows: %+v", visible)
	}
	for _, item := range visible.Items {
		if !item.CanEdit || (item.ID == sealed.ID && item.Values["evidence"] != nil) {
			t.Fatalf("unexpected capability or field projection: %+v", item)
		}
	}
	if page := query(viewer, store.RecordQueryInput{}); len(page.Items) != 3 || slices.ContainsFunc(page.Items, func(item store.RecordQueryItem) bool { return item.CanEdit }) {
		t.Fatalf("viewer did not receive the expected read-only rows: %+v", page)
	}
	for _, test := range []struct {
		filter store.RecordQueryFilter
		want   []string
	}{
		{store.RecordQueryFilter{FieldID: "evidence", Operator: "eq", Value: json.RawMessage(`"sealed"`)}, nil},
		{store.RecordQueryFilter{FieldID: "evidence", Operator: "ne", Value: json.RawMessage(`"other"`)}, []string{assigned.ID}},
		{store.RecordQueryFilter{FieldID: "evidence", Operator: "is_empty"}, []string{empty.ID}},
		{store.RecordQueryFilter{FieldID: "evidence", Operator: "contains", Value: json.RawMessage(`"%"`)}, []string{assigned.ID}},
		{store.RecordQueryFilter{All: []store.RecordQueryFilter{
			{FieldID: "priority", Operator: "eq", Value: json.RawMessage(`"urgent"`)},
			{Any: []store.RecordQueryFilter{{FieldID: "score", Operator: "gt", Value: json.RawMessage(`9007199254740992`)},
				{FieldID: "evidence", Operator: "eq", Value: json.RawMessage(`"sealed"`)}}},
		}}, []string{assigned.ID}},
	} {
		actual := query(editor, store.RecordQueryInput{TypeIDs: []string{"bug"}, Filter: &test.filter})
		if !slices.Equal(ids(actual), test.want) {
			t.Fatalf("filter %+v returned %v, want %v", test.filter, ids(actual), test.want)
		}
	}
	if page := query(admin, store.RecordQueryInput{TypeIDs: []string{"bug"}, Filter: &store.RecordQueryFilter{
		FieldID: "evidence", Operator: "eq", Value: json.RawMessage(`"sealed"`),
	}}); !slices.Equal(ids(page), []string{sealed.ID}) {
		t.Fatalf("project admin could not query the restricted field: %+v", page)
	}
	_, err = queryRecords(repo, ctx, editor, project.ID, store.RecordQueryInput{
		Filter: &store.RecordQueryFilter{FieldID: "evidence", Operator: "is_set"},
	})
	requireDomainError(t, err, http.StatusBadRequest, "record_filter_requires_type")

	projection := []string{}
	limited := store.RecordQueryInput{TypeIDs: []string{"bug"}, Search: "DELTA%", Sort: "title_asc", Limit: 1, FieldIDs: &projection}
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
	_, err = queryRecords(repo, ctx, viewer, project.ID, limited)
	requireDomainError(t, err, http.StatusBadRequest, "invalid_cursor")
	wrongQuery := limited
	wrongQuery.Search = "Echo"
	_, err = queryRecords(repo, ctx, editor, project.ID, wrongQuery)
	requireDomainError(t, err, http.StatusBadRequest, "invalid_cursor")

	columns := []string{"priority"}
	viewInput := store.ViewInput{Name: "共享缺陷", TypeID: "bug", Visibility: "shared", Mode: "list", Search: "delta", Columns: &columns}
	shared, err := viewsServiceForTest(repo).CreateView(ctx, viewsActorForTest(admin), project.ID, viewInput)
	must(t, err)
	memberViewInput := viewInput
	memberViewInput.Visibility = "private"
	personal, err := viewsServiceForTest(repo).CreateView(ctx, viewsActorForTest(editor), project.ID, memberViewInput)
	must(t, err)
	_, err = queryRecords(repo, ctx, viewer, project.ID, store.RecordQueryInput{ViewID: personal.ID})
	requireStatus(t, err, http.StatusNotFound)
	viewQuery := store.RecordQueryInput{ViewID: shared.ID, StatusIDs: []string{"open"}, Limit: 1}
	viewPage := query(editor, viewQuery)
	if len(viewPage.Items) != 1 || !store.ValidProjectViewReadRevision(viewPage.ViewRevision) || viewPage.NextCursor == "" ||
		len(viewPage.Items[0].Values) != 1 || viewPage.Items[0].Values["priority"] == nil {
		t.Fatalf("shared view settings did not apply: %+v", viewPage)
	}
	viewInput.Name = "新版视图"
	_, err = viewsServiceForTest(repo).UpdateView(ctx, viewsActorForTest(admin), project.ID, shared.ID, store.ProjectViewEditInput{ViewInput: viewInput, Revision: shared.SettingsRevision})
	must(t, err)
	viewQuery.Cursor = viewPage.NextCursor
	_, err = queryRecords(repo, ctx, editor, project.ID, viewQuery)
	requireDomainError(t, err, http.StatusConflict, "stale_query_cursor")
	fieldSearch, err := viewsServiceForTest(repo).CreateView(ctx, viewsActorForTest(admin), project.ID, store.ViewInput{
		Name: "字段内容视图", TypeID: "bug", Visibility: "shared", Mode: "list", Search: "sealed",
	})
	must(t, err)
	if len(query(editor, store.RecordQueryInput{ViewID: fieldSearch.ID}).Items) != 0 ||
		!slices.Equal(ids(query(admin, store.RecordQueryInput{ViewID: fieldSearch.ID})), []string{sealed.ID}) {
		t.Fatal("saved view search did not respect readable field values")
	}

	must(t, identityServiceForTest(repo).GrantTenantAdmin(ctx, admin.TenantID, admin.MemberID))
	scopes := []string{store.ApplicationScopeWorkItemsRead, store.ApplicationScopeWorkItemsWrite}
	app, err := openPlatformTestService(repo).CreateApplication(ctx, openPlatformSubject(admin), admin.RequestID, openplatformfixture.CreateApplicationInput{Name: "列表身份", Visibility: "private", Scopes: scopes})
	must(t, err)
	installation, err := openPlatformTestService(repo).InstallApplication(ctx, openPlatformSubject(admin), admin.RequestID, openplatformfixture.InstallApplicationInput{ApplicationID: app.ID, Scopes: scopes})
	must(t, err)
	_, err = openPlatformTestService(repo).SetApplicationProjectGrant(ctx, openPlatformSubject(admin), admin.RequestID, installation.Installation.ID, project.ID, "editor")
	must(t, err)
	appActor := issueEventTestPrincipal(t, repo, installation, []string{store.ApplicationScopeWorkItemsRead})
	appPage := query(appActor, store.RecordQueryInput{Limit: 2})
	if len(appPage.Items) != 2 || appPage.NextCursor == "" || slices.ContainsFunc(appPage.Items, func(item store.RecordQueryItem) bool {
		return item.CanEdit || item.ID == private.ID || item.Values["evidence"] != nil
	}) {
		t.Fatalf("application query exceeded scope or permissions: %+v", appPage)
	}
	_, err = queryRecords(repo, ctx, appActor, project.ID, store.RecordQueryInput{ViewID: shared.ID})
	requireStatus(t, err, http.StatusForbidden)
	must(t, openPlatformTestService(repo).RemoveApplicationProjectGrant(ctx, openPlatformSubject(admin), admin.RequestID, installation.Installation.ID, project.ID))
	_, err = queryRecords(repo, ctx, appActor, project.ID, store.RecordQueryInput{Cursor: appPage.NextCursor})
	requireStatus(t, err, http.StatusNotFound)

	closed := "closed"
	_, err = updateRecordForTest(repo, ctx, admin, project.ID, assigned.ID, store.UpdateRecordInput{Revision: assigned.Revision, Status: &closed})
	must(t, err)
	draft.Workflows[0].Statuses[1].Category = "in_progress"
	draft, err = saveDefinitionFixtureDraft(ctx, repo, admin, space.ID, draft)
	must(t, err)
	nextRelease, err := publishDefinitionFixtureDraft(ctx, repo, admin, space.ID, draft.Revision)
	must(t, err)
	_, err = publishDefinitionFixtureToProject(ctx, repo, admin, project.ID, visible.ConfigRevision, nextRelease.Revision)
	must(t, err)
	_, err = queryRecords(repo, ctx, editor, project.ID, limited)
	requireDomainError(t, err, http.StatusConflict, "stale_query_cursor")
	current := create("bug", "新版工作项", nil, false)
	_, err = updateRecordForTest(repo, ctx, admin, project.ID, current.ID, store.UpdateRecordInput{Revision: current.Revision, Status: &closed})
	must(t, err)
	closedView, err := viewsServiceForTest(repo).CreateView(ctx, viewsActorForTest(admin), project.ID, store.ViewInput{
		Name: "已完成", Visibility: "shared", Mode: "list", StatusID: "done",
	})
	must(t, err)
	if page := query(editor, store.RecordQueryInput{ViewID: closedView.ID}); !slices.Equal(ids(page), []string{assigned.ID}) {
		t.Fatalf("untyped view ignored an item’s pinned status category: %+v", page)
	}
}
