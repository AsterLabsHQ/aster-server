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
		{ID: "span", Key: "span", Name: "周期", Kind: "date_range"},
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
		"span": map[string]string{"startDate": "2026-03-10", "endDate": "2026-04-20"},
	})
	create("b", map[string]any{
		"priority": "normal", "evidence": "plan", "owner": admin.MemberID, "team": []string{admin.MemberID},
		"labels": []string{"beta"}, "due": today.AddDate(0, 0, -40).Format(time.DateOnly),
		"span": map[string]string{"startDate": "2026-04-20", "endDate": "2026-05-02"},
	})
	create("c", nil)
	ids := make(map[string]string)
	for id, name := range names {
		ids[name] = id
	}
	_, err = db.ExecContext(ctx, `UPDATE spaces SET base_time_zone='Asia/Shanghai' WHERE (tenant_id,id)=($1,$2)`, admin.TenantID, space.ID)
	must(t, err)
	// The first moment of February in the time zone of the space.
	_, err = db.ExecContext(ctx, `UPDATE records SET status=CASE id WHEN $3 THEN 'closed' ELSE status END,
		planned_start_date=CASE id WHEN $3 THEN date '2026-03-10' END, planned_due_date=CASE id WHEN $3 THEN date '2026-03-12' WHEN $4 THEN date '2026-04-01' END,
		estimate_minutes=CASE id WHEN $3 THEN 120 END, created_at=CASE id WHEN $3 THEN timestamptz '2026-01-31 16:00:00Z' ELSE '2026-01-31 15:59:59Z' END
		WHERE (tenant_id,project_id)=($1,$2)`, admin.TenantID, project.ID, ids["a"], ids["b"])
	must(t, err)
	_, err = db.ExecContext(ctx, `DELETE FROM record_assignees WHERE (tenant_id,project_id)=($1,$2)`, admin.TenantID, project.ID)
	must(t, err)
	_, err = db.ExecContext(ctx, `INSERT INTO record_assignees (tenant_id,project_id,record_id,member_id) VALUES ($1,$2,$3,$4),($1,$2,$3,$5),($1,$2,$6,$5)`,
		admin.TenantID, project.ID, ids["a"], admin.MemberID, editor.MemberID, ids["b"])
	must(t, err)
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
		`{"fieldId":"span","operator":"within","value":{"startDate":"2026-04-01","endDate":"2026-04-19"}}`:                              "a",
		`{"fieldId":"span","operator":"within","value":{"startDate":"2026-04-20","endDate":"2026-04-20"}}`:                              "ab",
		`{"fieldId":"span","operator":"within","value":{"startDate":"2026-05-02","endDate":"2026-12-31"}}`:                              "b",
		`{"fieldId":"span","operator":"within","value":{"startDate":"2026-01-01","endDate":"2026-03-09"}}`:                              "",
		`{"any":[{"fieldId":"labels","operator":"all_of","value":["api"]},{"fieldId":"due","operator":"is_empty"}]}`:                    "ac",
		`{"all":[{"fieldId":"labels","operator":"any_of","value":["beta"]},{"fieldId":"owner","operator":"none_of","value":["zhou"]}]}`: "b",
		`{"fieldId":"span","part":"start","operator":"gte","value":"2026-04-20"}`:                                                       "b",
		`{"fieldId":"span","part":"end","operator":"lt","value":"2026-05-01"}`:                                                          "a",
		`{"fieldId":"span","part":"end","operator":"eq","value":"2026-05-02"}`:                                                          "b",
		`{"fieldId":"span","part":"start","operator":"is_empty"}`:                                                                       "c",
		`{"fieldId":"span","part":"end","operator":"within","value":{"startDate":"2026-04-20","endDate":"2026-04-20"}}`:                 "a",
		`{"any":[{"property":"status","operator":"eq","value":"closed"},{"fieldId":"labels","operator":"is_empty"}]}`:                   "ac",
		`{"all":[{"property":"status","operator":"ne","value":"closed"},{"fieldId":"labels","operator":"is_set"}]}`:                     "b",
	} {
		var filter viewsmodel.RecordQueryFilter
		must(t, json.Unmarshal([]byte(raw), &filter))
		for _, actor := range []testworld.Actor{editor, admin} {
			if strings.Contains(raw, "includeCurrentMember") && actor == admin {
				continue
			}
			if got := run(actor, workitemquery.RecordQueryInput{TypeIDs: []string{"bug"}, Filter: &filter}); got != want {
				t.Errorf("%s returned %q to %s, want %q", raw, got, actor.MemberID, want)
			}
		}
	}
	// Built-in properties need no work item type.
	for raw, want := range map[string]string{
		`{"property":"title","operator":"not_contains","value":"B"}`:                                            "ac",
		`{"property":"title","operator":"contains","value":"A"}`:                                                "a",
		`{"property":"status","operator":"none_of","value":["closed","gone"]}`:                                  "bc",
		`{"property":"type","operator":"any_of","value":["bug","gone"]}`:                                        "abc",
		`{"property":"type","operator":"ne","value":"bug"}`:                                                     "",
		`{"property":"assignee","operator":"any_of","includeCurrentMember":true}`:                               "ab",
		`{"property":"assignee","operator":"all_of","value":["zhou","` + admin.MemberID + `"]}`:                 "a",
		`{"property":"assignee","operator":"contains","value":"zhou"}`:                                          "ab",
		`{"property":"assignee","operator":"none_of","value":["` + admin.MemberID + `"]}`:                       "bc",
		`{"property":"assignee","operator":"is_empty"}`:                                                         "c",
		`{"property":"assignee","operator":"is_set"}`:                                                           "ab",
		`{"property":"start_date","operator":"is_set"}`:                                                         "a",
		`{"property":"due_date","operator":"lt","value":"2026-04-01"}`:                                          "a",
		`{"property":"due_date","operator":"within","value":{"startDate":"2026-03-12","endDate":"2026-04-01"}}`: "ab",
		`{"property":"due_date","operator":"lt","relativeDate":{"unit":"day","from":0,"to":0}}`:                 "ab",
		`{"property":"estimate_minutes","operator":"gte","value":120}`:                                          "a",
		`{"property":"estimate_minutes","operator":"is_empty"}`:                                                 "bc",
		`{"property":"created_at","operator":"eq","value":"2026-02-01"}`:                                        "a",
		`{"property":"created_at","operator":"lt","value":"2026-02-01"}`:                                        "bc",
		`{"property":"updated_at","operator":"within","relativeDate":{"unit":"day","from":-1,"to":1}}`:          "abc",
		`{"any":[{"property":"due_date","operator":"is_empty"},{"all":[{"property":"status","operator":"eq","value":"closed"},{"property":"number","operator":"is_empty"}]}]}`: "ac",
	} {
		var filter viewsmodel.RecordQueryFilter
		must(t, json.Unmarshal([]byte(raw), &filter))
		if got := run(editor, workitemquery.RecordQueryInput{Filter: &filter}); got != want {
			t.Errorf("%s returned %q, want %q", raw, got, want)
		}
	}
	for _, raw := range []string{
		`{"property":"title","fieldId":"span","operator":"is_set"}`, `{"property":"priority","operator":"is_set"}`, `{"property":"start_date","part":"start","operator":"is_set"}`,
		`{"property":"assignee","operator":"eq","value":["zhou"]}`, `{"property":"estimate_minutes","operator":"eq","value":"1"}`, `{"property":"status","operator":"lt","value":"closed"}`,
		`{"property":"title","operator":"any_of","includeCurrentMember":true}`, `{"fieldId":"due","part":"start","operator":"is_set"}`, `{"fieldId":"span","part":"middle","operator":"is_set"}`,
	} {
		var filter viewsmodel.RecordQueryFilter
		must(t, json.Unmarshal([]byte(raw), &filter))
		_, err := repo.WorkItemQuery.QueryRecords(ctx, viewFixtureWorkItemCaller(t, editor), project.ID, workitemquery.RecordQueryInput{TypeIDs: []string{"bug"}, Filter: &filter})
		requireDomainError(t, err, http.StatusBadRequest, "invalid_record_filter")
	}
	page, err := repo.WorkItemQuery.QueryRecords(ctx, viewFixtureWorkItemCaller(t, editor), project.ID, workitemquery.RecordQueryInput{FieldIDs: &[]string{}})
	must(t, err)
	for _, item := range page.Items {
		planned := item.Schedule != nil && item.Schedule.StartDate == "2026-03-10" && item.Schedule.DueDate == "2026-03-12" && *item.Schedule.EstimateMinutes == 120
		if name := names[item.ID]; item.StatusName == "" || (item.StatusCategory == "done") != (name == "a") || planned != (name == "a") || (item.Schedule == nil) != (name == "c") {
			t.Errorf("the row %s has the status %q %q and the schedule %+v", name, item.StatusName, item.StatusCategory, item.Schedule)
		}
	}
	unfinished, err := repo.Views.CreateView(ctx, viewFixtureActor(t, admin), project.ID, viewsmodel.ViewInput{
		Name: "未完成的全部类型", Visibility: "shared", Mode: "list",
		Filter: &viewsmodel.RecordQueryFilter{Property: "status", Operator: "none_of", Value: json.RawMessage(`["closed"]`)},
	})
	must(t, err)
	if got := run(editor, workitemquery.RecordQueryInput{ViewID: unfinished.ID}); got != "bc" || unfinished.Filter.Property != "status" {
		t.Errorf("the saved view returned %q with %+v", got, unfinished.Filter)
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

func TestRecordFieldSortsOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openViewIntegrationDB(t, ctx)
	repo := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID, RequestID: "integration"}
	editor := testworld.Actor{TenantID: admin.TenantID, MemberID: "zhou"}
	space, err := repo.Definition.CreateSpace(ctx, definitionActorForAPITest(t, admin), "字段排序")
	must(t, err)
	draft := projectfixture.SampleDefinition()
	draft.Revision = 1
	for _, field := range []configmodel.ProjectField{
		{ID: "owner", Key: "owner", Name: "负责人", Kind: "member"},
		{ID: "due", Key: "due", Name: "截止日期", Kind: "date"},
		{ID: "span", Key: "span", Name: "周期", Kind: "date_range"},
		{ID: "score", Key: "score", Name: "估分", Kind: "number"},
		{ID: "ready", Key: "ready", Name: "就绪", Kind: "boolean"},
		{ID: "secret", Key: "secret", Name: "受限内容", Kind: "text"},
		{ID: "doubled", Key: "doubled", Name: "公式估分", Kind: "formula",
			Formula: &configmodel.FormulaDefinition{ResultKind: "number", Expression: configmodel.FormulaExpression{Op: "field", FieldID: "score"}}},
	} {
		draft.Fields = append(draft.Fields, field)
		binding := configmodel.ProjectFieldBinding{FieldID: field.ID}
		if field.ID == "secret" {
			binding.ReadRoleIDs = []string{"qa"}
		}
		draft.Types[0].FieldBindings = append(draft.Types[0].FieldBindings, binding)
	}
	release := publishViewFixtureTemplate(t, repo, admin, space.ID, draft)
	project, err := createViewFixtureProjectFromTemplate(ctx, repo, definitionActorForAPITest(t, admin), configmodel.CreateProjectInput{Name: "字段排序", SpaceID: space.ID}, release)
	must(t, err)
	_, err = repo.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, admin), project.ID, editor.MemberID, "editor")
	must(t, err)
	names, ids := make(map[string]string), make(map[string]string)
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
		names[record.ID], ids[name] = name, record.ID
	}
	create("a", map[string]any{"priority": "urgent", "evidence": "Beta", "owner": editor.MemberID, "due": "2026-01-05",
		"span": map[string]string{"startDate": "2026-01-01", "endDate": "2026-01-10"}, "score": 2, "ready": true, "secret": "1"})
	create("b", map[string]any{"priority": "normal", "evidence": "alpha", "owner": admin.MemberID, "due": "2026-01-03",
		"span": map[string]string{"startDate": "2026-01-01", "endDate": "2026-01-05"}, "score": 10, "ready": false, "secret": "2"})
	create("c", map[string]any{"priority": "normal"})
	create("d", map[string]any{"priority": "urgent", "evidence": "beta", "owner": editor.MemberID, "due": "2026-01-05", "score": -1.5, "ready": true})
	_, err = db.ExecContext(ctx, `UPDATE records SET status='closed' WHERE (tenant_id,project_id,id)=($1,$2,$3)`, admin.TenantID, project.ID, ids["a"])
	must(t, err)
	_, err = db.ExecContext(ctx, `UPDATE records SET planned_due_date='2026-02-01' WHERE (tenant_id,project_id,id)=($1,$2,$3)`, admin.TenantID, project.ID, ids["b"])
	must(t, err)

	query := func(actor testworld.Actor, input workitemquery.RecordQueryInput) (string, workitemquery.RecordQueryPage) {
		t.Helper()
		page, err := repo.WorkItemQuery.QueryRecords(ctx, viewFixtureWorkItemCaller(t, actor), project.ID, input)
		must(t, err)
		var order strings.Builder
		for _, item := range page.Items {
			order.WriteString(names[item.ID])
		}
		return order.String(), page
	}
	// A key is a field or property name with an optional minus for descending.
	sorts := func(keys ...string) []workitemquery.RecordFieldSort {
		var result []workitemquery.RecordFieldSort
		for _, key := range keys {
			name, descending := strings.CutPrefix(key, "-")
			sort := workitemquery.RecordFieldSort{FieldID: name, Direction: "asc"}
			if property, ok := strings.CutPrefix(name, "@"); ok {
				sort.FieldID, sort.Property = "", property
			}
			if descending {
				sort.Direction = "desc"
			}
			result = append(result, sort)
		}
		return result
	}
	// Records without a value come last in both directions, equal ones newest first.
	for _, test := range []struct {
		actor testworld.Actor
		keys  []string
		want  string
	}{
		{editor, []string{"priority"}, "dacb"}, {editor, []string{"-priority"}, "cbda"},
		{editor, []string{"evidence"}, "bdac"}, {editor, []string{"-evidence"}, "dabc"},
		{editor, []string{"due"}, "bdac"}, {editor, []string{"-due"}, "dabc"},
		{editor, []string{"span"}, "badc"}, {editor, []string{"-span"}, "abdc"},
		{editor, []string{"score"}, "dabc"}, {editor, []string{"-score"}, "badc"},
		{editor, []string{"ready"}, "bdac"}, {editor, []string{"-ready"}, "dabc"},
		{editor, []string{"@title"}, "abcd"}, {editor, []string{"-@title"}, "dcba"},
		{editor, []string{"@created_at"}, "abcd"}, {editor, []string{"-@created_at"}, "dcba"},
		{editor, []string{"@status"}, "dcba"}, {editor, []string{"-@status"}, "adcb"},
		{editor, []string{"@due_date"}, "bdca"}, {editor, []string{"-@due_date"}, "bdca"}, {editor, []string{"@start_date"}, "dcba"},
		{editor, []string{"due", "score"}, "bdac"}, {editor, []string{"due", "-score"}, "badc"},
		{editor, []string{"-priority", "@title"}, "bcad"}, {editor, []string{"@status", "priority", "-score"}, "dbca"},
		{admin, []string{"secret"}, "abdc"}, {admin, []string{"-secret"}, "badc"}, {editor, []string{"secret"}, "dcba"},
	} {
		input := workitemquery.RecordQueryInput{TypeIDs: []string{"bug"}, FieldSorts: sorts(test.keys...)}
		if got, _ := query(test.actor, input); got != test.want {
			t.Errorf("%v returned %q, want %q", test.keys, got, test.want)
			continue
		}
		var walked string
		input.Limit = 1
		for range len(names) {
			part, page := query(test.actor, input)
			walked += part
			if input.Cursor = page.NextCursor; input.Cursor == "" {
				break
			}
		}
		if walked != test.want || input.Cursor != "" {
			t.Errorf("%v paged through %q, want %q", test.keys, walked, test.want)
		}
	}
	ascending, _ := query(editor, workitemquery.RecordQueryInput{TypeIDs: []string{"bug"}, FieldSorts: sorts("owner")})
	descending, _ := query(editor, workitemquery.RecordQueryInput{TypeIDs: []string{"bug"}, FieldSorts: sorts("-owner")})
	if !(ascending == "dabc" && descending == "bdac") && !(ascending == "bdac" && descending == "dabc") {
		t.Errorf("member names sorted as %q and %q", ascending, descending)
	}
	numbered, _ := query(editor, workitemquery.RecordQueryInput{FieldSorts: sorts("@number", "@updated_at")})
	if len(numbered) != len(names) {
		t.Errorf("all types sorted by properties returned %q", numbered)
	}

	total := func(input workitemquery.RecordQueryInput) int64 {
		t.Helper()
		input.IncludeTotal, input.Limit = true, 1
		_, page := query(editor, input)
		if page.Total == nil {
			t.Fatal("query omitted the requested total")
		}
		input.IncludeTotal, input.Cursor = false, page.NextCursor
		if _, next := query(editor, input); next.Total != nil {
			t.Fatal("query returned a total that was not requested")
		}
		return *page.Total
	}
	bugs := []string{"bug"}
	normal := &viewsmodel.RecordQueryFilter{FieldID: "priority", Operator: "eq", Value: json.RawMessage(`"normal"`)}
	either := &viewsmodel.RecordQueryFilter{Any: []viewsmodel.RecordQueryFilter{*normal, {FieldID: "ready", Operator: "eq", Value: json.RawMessage("true")}}}
	large := &viewsmodel.RecordQueryFilter{FieldID: "doubled", Operator: "gte", Value: json.RawMessage("0")}
	for name, test := range map[string]struct {
		input workitemquery.RecordQueryInput
		want  int64
	}{
		"all":           {workitemquery.RecordQueryInput{}, 4},
		"sorted":        {workitemquery.RecordQueryInput{TypeIDs: bugs, FieldSorts: sorts("due")}, 4},
		"one condition": {workitemquery.RecordQueryInput{TypeIDs: bugs, Filter: normal}, 2},
		"nested":        {workitemquery.RecordQueryInput{TypeIDs: bugs, Filter: either}, 4},
		"formula":       {workitemquery.RecordQueryInput{TypeIDs: bugs, Filter: large}, 2},
		"title":         {workitemquery.RecordQueryInput{Search: "a"}, 1},
		"status":        {workitemquery.RecordQueryInput{StatusIDs: []string{"open"}}, 3},
	} {
		if got := total(test.input); got != test.want {
			t.Errorf("%s counted %d records, want %d", name, got, test.want)
		}
	}
	if got, _ := query(editor, workitemquery.RecordQueryInput{TypeIDs: bugs, Filter: either, FieldSorts: sorts("-score")}); got != "badc" {
		t.Errorf("filtered sort returned %q", got)
	}
	if got, _ := query(editor, workitemquery.RecordQueryInput{TypeIDs: bugs, Filter: large, FieldSorts: sorts("-score")}); got != "ba" {
		t.Errorf("sort after a formula filter returned %q", got)
	}

	view, err := repo.Views.CreateView(ctx, viewFixtureActor(t, admin), project.ID, viewsmodel.ViewInput{
		Name: "按优先级", TypeID: "bug", Visibility: "shared", Mode: "list", FieldSorts: sorts("-priority", "@title"),
	})
	must(t, err)
	if got, _ := query(editor, workitemquery.RecordQueryInput{ViewID: view.ID}); got != "bcad" {
		t.Errorf("saved sort returned %q", got)
	}
	if got, _ := query(editor, workitemquery.RecordQueryInput{ViewID: view.ID, FieldSorts: sorts("@title")}); got != "abcd" {
		t.Errorf("explicit sort over a saved one returned %q", got)
	}
	exported, err := repo.WorkItemQuery.ExportRecords(ctx, viewFixtureWorkItemCaller(t, editor), project.ID, workitemquery.RecordExportInput{
		Query: &workitemquery.RecordQueryInput{ViewID: view.ID}, Columns: []string{"__title"},
	})
	must(t, err)
	if lines := strings.Fields(string(exported.CSV)); exported.Count != 4 || strings.Join(lines[len(lines)-4:], "") != "bcad" {
		t.Errorf("export returned %q", exported.CSV)
	}

	for want, input := range map[string]workitemquery.RecordQueryInput{
		"record_field_sort_requires_type": {FieldSorts: sorts("due")},
		"invalid_record_field_sort":       {TypeIDs: bugs, FieldSorts: sorts("doubled")},
	} {
		_, err := repo.WorkItemQuery.QueryRecords(ctx, viewFixtureWorkItemCaller(t, editor), project.ID, input)
		requireDomainError(t, err, http.StatusBadRequest, want)
	}
}
