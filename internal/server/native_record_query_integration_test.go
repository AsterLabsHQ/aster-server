package server_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	automationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/automation/model"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	importexportbiz "github.com/AsterLabsHQ/aster-server/internal/biz/importexport"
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
	_, err = repo.OpenPlatform.PutApplicationProjectGrant(ctx, identityTestSubject(t, admin), admin.RequestID, installation.Installation.ID, project.ID, openplatformbiz.SetApplicationProjectGrantInput{Role: "editor", AutomationAssign: false})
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

func TestSprintsEndToEndOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openViewIntegrationDB(t, ctx)
	world := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID, RequestID: "sprint-integration"}
	editor := testworld.Actor{TenantID: admin.TenantID, MemberID: "zhou", RequestID: "sprint-editor"}
	adminWI := workItemActorForAPITest(t, admin)
	editorWI := workItemActorForAPITest(t, editor)
	adminDef := definitionActorForAPITest(t, admin)

	space, err := world.Definition.CreateSpace(ctx, adminDef, "迭代集成测试")
	must(t, err)

	one := 1
	sprintDef := configmodel.ProjectDefinition{
		Revision: 1,
		Roles: []configmodel.ProjectRoleDefinition{
			{ID: "developer", Key: "developer", Name: "开发", Multiple: true},
		},
		Workflows: []configmodel.ProjectWorkflow{
			{
				ID: "iter-flow", Key: "iter-flow", Name: "迭代流程", InitialStatusID: "planned",
				Statuses: []configmodel.WorkflowStatus{
					{ID: "planned", Name: "未开始", Category: "todo"},
					{ID: "active", Name: "进行中", Category: "in_progress"},
					{ID: "done", Name: "已完成", Category: "done"},
				},
				Transitions: []configmodel.ProjectWorkflowTransition{
					{From: "planned", To: "active"},
					{From: "active", To: "done"},
					{From: "done", To: "active"},
					{From: "active", To: "planned"},
				},
			},
			{
				ID: "item-flow", Key: "item-flow", Name: "工作项流程", InitialStatusID: "todo",
				Statuses: []configmodel.WorkflowStatus{
					{ID: "todo", Name: "待处理", Category: "todo"},
					{ID: "doing", Name: "进行中", Category: "in_progress"},
					{ID: "done", Name: "已完成", Category: "done"},
				},
				Transitions: []configmodel.ProjectWorkflowTransition{
					{From: "todo", To: "doing"},
					{From: "doing", To: "done"},
					{From: "todo", To: "done"},
					{From: "done", To: "todo"},
				},
			},
		},
		Types: []configmodel.ProjectWorkItemType{
			{
				ID: "iteration", Key: "iteration", Name: "迭代",
				RoleIDs: []string{"developer"}, WorkflowIDs: []string{"iter-flow"}, DefaultWorkflowID: "iter-flow",
				Sprint: &configmodel.SprintSettings{ItemRelationIDs: []string{"iter_req", "iter_secret", "iter_locked"}},
			},
			{
				ID: "private-iteration", Key: "private-iteration", Name: "受限迭代",
				Visibility: "participants", RoleIDs: []string{"developer"},
				WorkflowIDs: []string{"iter-flow"}, DefaultWorkflowID: "iter-flow",
				Sprint: &configmodel.SprintSettings{ItemRelationIDs: []string{"piter_bug"}},
			},
			{
				ID: "requirement", Key: "requirement", Name: "需求",
				RoleIDs: []string{"developer"}, WorkflowIDs: []string{"item-flow"}, DefaultWorkflowID: "item-flow",
				TerminationReasons: []configmodel.TerminationReason{{ID: "dropped", Name: "取消"}},
			},
			{
				ID: "bug", Key: "bug", Name: "缺陷",
				RoleIDs: []string{"developer"}, WorkflowIDs: []string{"item-flow"}, DefaultWorkflowID: "item-flow",
			},
			{
				ID: "secret-story", Key: "secret-story", Name: "私密需求",
				Visibility: "participants", RoleIDs: []string{"developer"},
				WorkflowIDs: []string{"item-flow"}, DefaultWorkflowID: "item-flow",
			},
			{
				ID: "locked-story", Key: "locked-story", Name: "仅管理员修改",
				RoleIDs: []string{"developer"}, WorkflowIDs: []string{"item-flow"}, DefaultWorkflowID: "item-flow",
				ActionPolicy: &configmodel.WorkItemActionPolicy{
					Update: &configmodel.WorkItemActionRule{RoleIDs: []string{"developer"}},
				},
			},
			{
				ID: "note", Key: "note", Name: "普通记录",
				WorkflowIDs: []string{"item-flow"}, DefaultWorkflowID: "item-flow",
			},
		},
		Relations: []configmodel.Relation{
			{ID: "iter_req", Name: "迭代需求", ReverseName: "所属迭代", SourceTypeID: "iteration", TargetTypeID: "requirement", TargetMax: &one},
			{ID: "iter_secret", Name: "迭代私密需求", ReverseName: "所属迭代", SourceTypeID: "iteration", TargetTypeID: "secret-story", TargetMax: &one},
			{ID: "iter_locked", Name: "迭代受控需求", ReverseName: "所属迭代", SourceTypeID: "iteration", TargetTypeID: "locked-story", TargetMax: &one},
			{ID: "piter_bug", Name: "受限迭代缺陷", ReverseName: "所属受限迭代", SourceTypeID: "private-iteration", TargetTypeID: "bug", TargetMax: &one},
		},
	}

	release := publishViewFixtureTemplate(t, world, admin, space.ID, sprintDef)
	project, err := createViewFixtureProjectFromTemplate(ctx, world, adminDef, configmodel.CreateProjectInput{Name: "迭代主项目", SpaceID: space.ID}, release)
	must(t, err)
	_, err = world.Definition.SetProjectMember(ctx, adminDef, project.ID, editor.MemberID, "editor")
	must(t, err)

	// 1. Validate draft rejection of broken sprint settings.
	draft, err := world.Definition.ProjectDefinitionDraft(ctx, adminDef, project.ID)
	must(t, err)
	broken := draft.Configuration
	broken.Relations = slices.Clone(draft.Configuration.Relations)
	broken.Relations[0].TargetMax = nil
	savedBroken, err := world.Definition.SaveProjectDefinitionDraft(ctx, adminDef, project.ID, configmodel.SaveProjectDefinitionDraftInput{
		Revision: draft.Revision, BaseProjectRevision: draft.BaseProjectRevision, Configuration: broken,
	})
	must(t, err)
	_, err = world.Definition.PublishProjectDefinitionDraft(ctx, adminDef, project.ID, configmodel.PublishProjectDefinitionDraftInput{
		Revision: savedBroken.Revision, BaseProjectRevision: savedBroken.BaseProjectRevision,
	})
	requireDomainError(t, err, http.StatusBadRequest, "invalid_sprint_settings")
	// Restore clean draft so project stays valid.
	_, err = world.Definition.SaveProjectDefinitionDraft(ctx, adminDef, project.ID, configmodel.SaveProjectDefinitionDraftInput{
		Revision: savedBroken.Revision, BaseProjectRevision: savedBroken.BaseProjectRevision, Configuration: draft.Configuration,
	})
	must(t, err)

	// 2. Template capture & copy preserves sprint settings; definition without sprint stays free of "sprint".
	captured, err := projectfixture.CaptureTemplate(ctx, world.Definition, adminDef, configmodel.CreateTemplateInput{ProjectID: project.ID, Name: "迭代模板拷贝"})
	must(t, err)
	copiedProject, err := createViewFixtureProjectFromTemplate(ctx, world, adminDef, configmodel.CreateProjectInput{Name: "迭代拷贝项目", SpaceID: space.ID}, captured)
	must(t, err)
	copiedSchema, err := world.WorkItems.ProjectRecordSchema(ctx, adminWI, copiedProject.ID)
	must(t, err)
	iterIdx := slices.IndexFunc(copiedSchema.Types, func(kind workitemmodel.RecordSchemaType) bool { return kind.ID == "iteration" })
	if iterIdx < 0 || copiedSchema.Types[iterIdx].Sprint == nil || !slices.Equal(copiedSchema.Types[iterIdx].Sprint.ItemRelationIDs, []string{"iter_req", "iter_secret", "iter_locked"}) {
		t.Fatalf("copied project lost sprint settings: %+v", copiedSchema.Types)
	}
	plainDef := projectfixture.SampleDefinition()
	plainRaw, err := json.Marshal(plainDef)
	must(t, err)
	if strings.Contains(string(plainRaw), `"sprint"`) {
		t.Fatalf("plain definition unexpectedly contained sprint: %s", plainRaw)
	}

	intPtr := func(v int) *int { return &v }
	strPtr := func(v string) *string { return &v }
	createItem := func(typeID, title string, startDate string, est *int, roles map[string][]string) workitemmodel.Record {
		t.Helper()
		var sched *workitemmodel.Schedule
		if startDate != "" || est != nil {
			sched = &workitemmodel.Schedule{StartDate: startDate, EstimateMinutes: est}
		}
		rec, err := createAPITestRecord(t, world.WorkItems, ctx, admin, project.ID, workitemmodel.CreateWorkItemInput{
			TypeID: typeID, Title: title, Schedule: sched, RoleAssignments: roles,
		}, "")
		must(t, err)
		return rec
	}
	transition := func(id, status string) workitemmodel.Record {
		t.Helper()
		current, err := world.WorkItems.Record(ctx, adminWI, project.ID, id)
		must(t, err)
		updated, err := world.WorkItems.UpdateWorkItem(ctx, adminWI, project.ID, id, workitemmodel.UpdateWorkItemInput{
			Revision: current.WorkItemRevision, Status: strPtr(status),
		})
		must(t, err)
		return updated
	}
	linkItem := func(relID, sprintID, itemID string) {
		t.Helper()
		_, err := world.WorkItems.CreateLink(ctx, adminWI, project.ID, workitemmodel.CreateLinkInput{
			RelationID: relID, SourceID: sprintID, TargetID: itemID,
		})
		must(t, err)
	}
	unlinkItem := func(relID, sprintID, itemID string) {
		t.Helper()
		must(t, world.WorkItems.DeleteLink(ctx, adminWI, project.ID, workitemmodel.Link{
			RelationID: relID, SourceID: sprintID, TargetID: itemID,
		}))
	}

	// 3. Scope lifecycle: plan -> start -> add -> remove -> complete -> reopen -> restart.
	s1 := createItem("iteration", "Sprint 1", "2026-06-01", nil, nil)
	req1 := createItem("requirement", "Req 1", "", intPtr(120), nil)
	req2 := createItem("requirement", "Req 2", "", intPtr(60), nil)
	req3 := createItem("requirement", "Req 3", "", intPtr(30), nil)
	req4 := createItem("requirement", "Req 4", "", intPtr(45), nil)
	linkItem("iter_req", s1.ID, req1.ID)
	linkItem("iter_req", s1.ID, req2.ID)

	trendQuery := workitemquery.SprintReportQuery{IncludeDailyTrend: true}
	plannedReport, err := world.WorkItemProjects.GetSprintReport(ctx, adminWI, project.ID, s1.ID, trendQuery)
	must(t, err)
	if plannedReport.Sprint.State != "planned" || plannedReport.Committed.ItemCount != 2 || plannedReport.Committed.EstimateMinutes != 180 ||
		plannedReport.SprintTrend == nil || plannedReport.DailyTrend == nil || len(plannedReport.DailyTrend) != 0 || plannedReport.CurrentThrough != nil {
		t.Fatalf("unexpected planned sprint report: %+v", plannedReport)
	}
	// Start sprint1.
	transition(s1.ID, "active")
	// Add req3, remove req2 while active.
	linkItem("iter_req", s1.ID, req3.ID)
	unlinkItem("iter_req", s1.ID, req2.ID)
	// Complete req1, then complete sprint1.
	transition(req1.ID, "done")
	transition(s1.ID, "done")

	// Changing req1 back to todo or archiving req3 AFTER sprint completion must NOT change completed report snapshot.
	transition(req1.ID, "todo")
	_, err = world.WorkItems.SetRecordArchived(ctx, adminWI, project.ID, req3.ID, lifecycleFixtureRevision(t, world, admin, project.ID, req3.ID), true)
	must(t, err)
	doneReport, err := world.WorkItemProjects.GetSprintReport(ctx, adminWI, project.ID, s1.ID, trendQuery)
	must(t, err)
	if doneReport.Sprint.State != "completed" ||
		doneReport.Committed.ItemCount != 2 || doneReport.Committed.EstimateMinutes != 180 ||
		doneReport.Added.ItemCount != 1 || doneReport.Added.EstimateMinutes != 30 ||
		doneReport.Removed.ItemCount != 1 || doneReport.Removed.EstimateMinutes != 60 ||
		doneReport.Completed.ItemCount != 1 || doneReport.Completed.EstimateMinutes != 120 ||
		doneReport.Incomplete.ItemCount != 1 || doneReport.Incomplete.EstimateMinutes != 30 {
		t.Fatalf("unexpected completed sprint report: %+v", doneReport)
	}
	if doneReport.SprintTrend == nil || len(doneReport.DailyTrend) == 0 {
		t.Fatal("missing completed sprint trend")
	}
	final := doneReport.DailyTrend[len(doneReport.DailyTrend)-1]
	if final.InScope != 2 || final.Done == nil || *final.Done != 1 || final.Remaining == nil || *final.Remaining != 1 {
		t.Fatalf("closing day did not keep the frozen categories: %+v", final)
	}
	_, err = world.WorkItems.SetRecordArchived(ctx, adminWI, project.ID, req3.ID, lifecycleFixtureRevision(t, world, admin, project.ID, req3.ID), false)
	must(t, err)
	// Change links while completed: add req4, remove req3; then reopen sprint1.
	linkItem("iter_req", s1.ID, req4.ID)
	unlinkItem("iter_req", s1.ID, req3.ID)
	transition(s1.ID, "active")
	reopenedReport, err := world.WorkItemProjects.GetSprintReport(ctx, adminWI, project.ID, s1.ID, trendQuery)
	must(t, err)
	if reopenedReport.Sprint.State != "active" || reopenedReport.Sprint.ItemCount != 2 ||
		reopenedReport.Added.ItemCount != 2 || reopenedReport.Removed.ItemCount != 2 ||
		reopenedReport.Completed.ItemCount != 0 || reopenedReport.Incomplete.ItemCount != 2 {
		t.Fatalf("unexpected reopened sprint report: %+v", reopenedReport)
	}
	// Restart: active -> planned -> active replaces scope rows with current links (req1, req4) as initial.
	transition(s1.ID, "planned")
	transition(s1.ID, "active")
	restartedReport, err := world.WorkItemProjects.GetSprintReport(ctx, adminWI, project.ID, s1.ID, trendQuery)
	must(t, err)
	if restartedReport.Committed.ItemCount != 2 || restartedReport.Committed.EstimateMinutes != 165 ||
		restartedReport.Added.ItemCount != 0 || restartedReport.Removed.ItemCount != 0 {
		t.Fatalf("unexpected restarted sprint report: %+v", restartedReport)
	}

	// 4. Every status/link change path: archive/restore, delete/restore, replace link, type change, batch transition, automation.
	// Archive & restore closes and reopens scope row.
	_, err = world.WorkItems.SetRecordArchived(ctx, adminWI, project.ID, req4.ID, lifecycleFixtureRevision(t, world, admin, project.ID, req4.ID), true)
	must(t, err)
	afterArchive, err := world.WorkItemProjects.GetSprintReport(ctx, adminWI, project.ID, s1.ID, workitemquery.SprintReportQuery{})
	must(t, err)
	if afterArchive.Sprint.ItemCount != 1 {
		t.Fatalf("archived item should leave active sprint count, got %+v", afterArchive.Sprint)
	}
	_, err = world.WorkItems.SetRecordArchived(ctx, adminWI, project.ID, req4.ID, lifecycleFixtureRevision(t, world, admin, project.ID, req4.ID), false)
	must(t, err)
	afterUnarchive, err := world.WorkItemProjects.GetSprintReport(ctx, adminWI, project.ID, s1.ID, workitemquery.SprintReportQuery{})
	must(t, err)
	if afterUnarchive.Sprint.ItemCount != 2 {
		t.Fatalf("unarchived item should rejoin active sprint count, got %+v", afterUnarchive.Sprint)
	}

	// Delete & restore from recycle bin.
	must(t, world.WorkItems.DeleteRecord(ctx, adminWI, project.ID, req4.ID, lifecycleFixtureRevision(t, world, admin, project.ID, req4.ID)))
	afterDelete, err := world.WorkItemProjects.GetSprintReport(ctx, adminWI, project.ID, s1.ID, workitemquery.SprintReportQuery{})
	must(t, err)
	if afterDelete.Sprint.ItemCount != 1 {
		t.Fatalf("deleted item should leave active sprint count, got %+v", afterDelete.Sprint)
	}
	_, err = world.WorkItems.RestoreRecordFromRecycleBin(ctx, adminWI, project.ID, req4.ID, recycleFixtureRevision(t, world, admin, project.ID, req4.ID))
	must(t, err)
	afterRecover, err := world.WorkItemProjects.GetSprintReport(ctx, adminWI, project.ID, s1.ID, workitemquery.SprintReportQuery{})
	must(t, err)
	if afterRecover.Sprint.ItemCount != 2 {
		t.Fatalf("recovered item should rejoin active sprint count, got %+v", afterRecover.Sprint)
	}

	// ReplaceLink moves req4 from s1 to sBatch.
	sBatch := createItem("iteration", "Sprint Batch", "2026-06-15", nil, nil)
	_, err = world.WorkItems.ReplaceLink(ctx, adminWI, project.ID, "iter_req", workitemmodel.ReplaceLinkInput{
		Direction: "inbound", AnchorID: req4.ID, PreviousID: s1.ID, ReplacementID: sBatch.ID, ExpectedConfigRevision: 1,
	}, "replace-sprint-link-1")
	must(t, err)
	afterReplace, err := world.WorkItemProjects.GetSprintReport(ctx, adminWI, project.ID, s1.ID, workitemquery.SprintReportQuery{})
	must(t, err)
	if afterReplace.Sprint.ItemCount != 1 {
		t.Fatalf("ReplaceLink did not update s1 scope count: %+v", afterReplace.Sprint)
	}

	// Batch transition starts sBatch and records scope row for req4.
	sBatchCurrent, err := world.WorkItems.Record(ctx, adminWI, project.ID, sBatch.ID)
	must(t, err)
	batchIn := workitemmodel.RecordBatchTransitionInput{
		ExpectedConfigRevision: 1,
		Items:                  []workitemmodel.RecordBatchTransitionItem{{ID: sBatch.ID, Revision: sBatchCurrent.WorkItemRevision, Status: "active"}},
	}
	batchPreview, err := world.WorkItems.PreviewRecordBatchTransition(ctx, adminWI, project.ID, batchIn)
	must(t, err)
	batchIn.PreviewHash = batchPreview.PreviewHash
	batchIn.IdempotencyKey = "sprint-batch-start"
	_, err = world.WorkItems.ApplyRecordBatchTransition(ctx, adminWI, project.ID, batchIn)
	must(t, err)
	sBatchReport, err := world.WorkItemProjects.GetSprintReport(ctx, adminWI, project.ID, sBatch.ID, workitemquery.SprintReportQuery{})
	must(t, err)
	if sBatchReport.Sprint.State != "active" || sBatchReport.Committed.ItemCount != 1 {
		t.Fatalf("batch transition did not start sBatch scope: %+v", sBatchReport)
	}

	// Type change on req4 from requirement -> note drops iter_req link and closes open scope row in sBatch.
	req4Loaded, err := world.WorkItems.Record(ctx, adminWI, project.ID, req4.ID)
	must(t, err)
	typeChangeIn := workitemmodel.RecordTypeChangeInput{
		TargetTypeID: "note", TargetWorkflowID: "item-flow", TargetStatusID: "todo", ExpectedRevision: req4Loaded.WorkItemRevision,
	}
	tcPreview, err := world.WorkItems.PreviewRecordTypeChange(ctx, adminWI, project.ID, req4.ID, typeChangeIn)
	must(t, err)
	_, err = world.WorkItems.ChangeRecordType(ctx, adminWI, project.ID, req4.ID, typeChangeIn, tcPreview.PreviewHash)
	must(t, err)
	sBatchAfterTC, err := world.WorkItemProjects.GetSprintReport(ctx, adminWI, project.ID, sBatch.ID, workitemquery.SprintReportQuery{})
	must(t, err)
	if sBatchAfterTC.Sprint.ItemCount != 0 || sBatchAfterTC.Removed.ItemCount != 1 {
		t.Fatalf("type change did not close scope row in sBatch: %+v", sBatchAfterTC)
	}
	// Complete sBatch so it stays in completed state for list ordering tests below.
	transition(sBatch.ID, "done")

	// Automation status transition starts sAuto and records scope row.
	cred := installStatusAutomationApp(t, world, admin, project)
	autoRule, err := world.Automation.PutAutomationRule(ctx, automationActorForAPITest(t, admin), project.ID, "auto-start-sprint", automationmodel.AutomationRuleInput{
		Name: "自动开始迭代", InstallationID: cred.Installation.ID, Enabled: true,
		Trigger: automationmodel.AutomationTrigger{EventType: "work_item.updated", TypeID: "iteration"},
		Actions: []automationmodel.AutomationAction{{Kind: "transition_status", WorkflowID: "iter-flow", FromStatusID: "planned", ToStatusID: "active"}},
	})
	must(t, err)
	sAuto := createItem("iteration", "Sprint Auto", "2026-07-01", nil, nil)
	autoReq := createItem("requirement", "Auto Req", "", intPtr(50), nil)
	linkItem("iter_req", sAuto.ID, autoReq.ID)
	sAutoLoaded, err := world.WorkItems.Record(ctx, adminWI, project.ID, sAuto.ID)
	must(t, err)
	_, err = world.WorkItems.UpdateWorkItem(ctx, adminWI, project.ID, sAuto.ID, workitemmodel.UpdateWorkItemInput{
		Revision: sAutoLoaded.WorkItemRevision, Title: strPtr("Sprint Auto Triggered"),
	})
	must(t, err)
	drainAutomation(t, ctx, world)
	sAutoReport, err := world.WorkItemProjects.GetSprintReport(ctx, adminWI, project.ID, sAuto.ID, workitemquery.SprintReportQuery{})
	must(t, err)
	if sAutoReport.Sprint.State != "active" || sAutoReport.Committed.ItemCount != 1 || sAutoReport.Committed.EstimateMinutes != 50 {
		t.Fatalf("automation transition did not record sprint scope: %+v", sAutoReport)
	}
	// Disable automation rule so later sprint updates do not trigger it.
	_, err = world.Automation.PutAutomationRule(ctx, automationActorForAPITest(t, admin), project.ID, "auto-start-sprint", automationmodel.AutomationRuleInput{
		ExpectedRevision: autoRule.Revision,
		Name:             "自动开始迭代", InstallationID: cred.Installation.ID, Enabled: false,
		Trigger: automationmodel.AutomationTrigger{EventType: "work_item.updated", TypeID: "iteration"},
		Actions: []automationmodel.AutomationAction{{Kind: "transition_status", WorkflowID: "iter-flow", FromStatusID: "planned", ToStatusID: "active"}},
	})
	must(t, err)

	// 5. Report with hidden items, 404 on hidden sprint, 409 on non-sprint.
	visibleSecret := createItem("secret-story", "Visible Secret", "", intPtr(20), map[string][]string{"developer": {editor.MemberID}})
	hiddenSecret := createItem("secret-story", "Hidden Secret", "", intPtr(90), nil)
	linkItem("iter_secret", s1.ID, visibleSecret.ID)
	linkItem("iter_secret", s1.ID, hiddenSecret.ID)

	editorReport, err := world.WorkItemProjects.GetSprintReport(ctx, editorWI, project.ID, s1.ID, trendQuery)
	must(t, err)
	if editorReport.Sprint.ItemCount != 2 || editorReport.Sprint.EstimateMinutes != 140 ||
		editorReport.SprintTrend == nil || len(editorReport.DailyTrend) == 0 || editorReport.DailyTrend[len(editorReport.DailyTrend)-1].InScope != 2 {
		t.Fatalf("editor sprint report leaked hidden item: %+v", editorReport.Sprint)
	}
	reportJSON, err := json.Marshal(editorReport)
	must(t, err)
	if strings.Contains(string(reportJSON), "hiddenItemCount") || strings.Contains(string(reportJSON), hiddenSecret.ID) {
		t.Fatalf("editor sprint report JSON leaked hidden item: %s", reportJSON)
	}
	privateSprint := createItem("private-iteration", "Hidden Sprint", "2026-08-01", nil, nil)
	privateBug := createItem("bug", "Bug In Hidden Sprint", "", nil, nil)
	linkItem("piter_bug", privateSprint.ID, privateBug.ID)
	_, err = world.WorkItemProjects.GetSprintReport(ctx, editorWI, project.ID, privateSprint.ID, trendQuery)
	requireDomainError(t, err, http.StatusNotFound, "record_not_found")
	_, err = world.WorkItemProjects.GetSprintReport(ctx, adminWI, project.ID, req1.ID, workitemquery.SprintReportQuery{})
	requireDomainError(t, err, http.StatusConflict, "record_is_not_sprint")

	// 6. MoveSprintItems: completed sprint -> planned next sprint, frozen/hidden/forbidden/repeated, out of sprints.
	sCompleted := createItem("iteration", "Sprint Completed", "2026-05-01", nil, nil)
	sNext := createItem("iteration", "Sprint Next", "2026-09-01", nil, nil)
	mOpen := createItem("requirement", "Move Open", "", intPtr(15), nil)
	mDone := createItem("requirement", "Move Done", "", intPtr(15), nil)
	mTerm := createItem("requirement", "Move Terminated", "", intPtr(15), nil)
	mFrozen := createItem("requirement", "Move Frozen", "", intPtr(15), nil)
	mHidden := createItem("secret-story", "Move Hidden", "", intPtr(15), nil)
	mLocked := createItem("locked-story", "Move Locked", "", intPtr(15), nil)
	linkItem("iter_req", sCompleted.ID, mOpen.ID)
	linkItem("iter_req", sCompleted.ID, mDone.ID)
	linkItem("iter_req", sCompleted.ID, mTerm.ID)
	linkItem("iter_req", sCompleted.ID, mFrozen.ID)
	linkItem("iter_secret", sCompleted.ID, mHidden.ID)
	linkItem("iter_locked", sCompleted.ID, mLocked.ID)
	transition(mDone.ID, "done")
	_, err = world.WorkItems.TerminateRecord(ctx, adminWI, project.ID, mTerm.ID, workitemmodel.TerminateRecordInput{
		Revision: lifecycleFixtureRevision(t, world, admin, project.ID, mTerm.ID), ReasonID: "dropped",
	})
	must(t, err)
	_, err = world.WorkItems.FreezeRecord(ctx, adminWI, project.ID, mFrozen.ID, workitemmodel.FreezeRecordInput{
		Revision: lifecycleFixtureRevision(t, world, admin, project.ID, mFrozen.ID), Note: "hold",
	})
	must(t, err)
	transition(sCompleted.ID, "active")
	transition(sCompleted.ID, "done")

	// Omitting recordIds as editor moves mOpen, skips mFrozen & mLocked, ignores mDone/mTerm/mHidden (hidden not mentioned!).
	scEditor, err := world.WorkItems.Record(ctx, editorWI, project.ID, sCompleted.ID)
	must(t, err)
	moveAuto, err := world.WorkItems.MoveSprintItems(ctx, editorWI, project.ID, sCompleted.ID, workitemmodel.MoveSprintItemsInput{
		Revision: scEditor.WorkItemRevision, TargetSprintID: sNext.ID,
	})
	must(t, err)
	if !slices.Equal(moveAuto.Moved, []string{mOpen.ID}) {
		t.Fatalf("expected only mOpen moved, got %+v", moveAuto)
	}
	skippedCodes := make(map[string]string, len(moveAuto.Skipped))
	for _, sk := range moveAuto.Skipped {
		skippedCodes[sk.ID] = sk.Code
	}
	if skippedCodes[mFrozen.ID] != "record_frozen" || skippedCodes[mLocked.ID] != "record_action_forbidden" {
		t.Fatalf("unexpected skipped items: %+v", moveAuto.Skipped)
	}
	if _, leaked := skippedCodes[mHidden.ID]; leaked {
		t.Fatalf("omitted recordIds leaked hidden item in skipped: %+v", moveAuto.Skipped)
	}
	// Explicitly naming mHidden as editor returns record_not_found in skipped.
	namedHidden := []string{mHidden.ID}
	moveNamed, err := world.WorkItems.MoveSprintItems(ctx, editorWI, project.ID, sCompleted.ID, workitemmodel.MoveSprintItemsInput{
		Revision: moveAuto.Revision, TargetSprintID: sNext.ID, RecordIDs: &namedHidden,
	})
	must(t, err)
	if len(moveNamed.Moved) != 0 || len(moveNamed.Skipped) != 1 || moveNamed.Skipped[0].Code != "record_not_found" {
		t.Fatalf("expected record_not_found for explicitly named hidden item, got %+v", moveNamed)
	}
	// Repeating move of mOpen is harmless.
	namedOpen := []string{mOpen.ID}
	moveRepeat, err := world.WorkItems.MoveSprintItems(ctx, editorWI, project.ID, sCompleted.ID, workitemmodel.MoveSprintItemsInput{
		Revision: moveNamed.Revision, TargetSprintID: sNext.ID, RecordIDs: &namedOpen,
	})
	must(t, err)
	if len(moveRepeat.Moved) != 0 || len(moveRepeat.Skipped) != 0 {
		t.Fatalf("expected harmless repeat move, got %+v", moveRepeat)
	}
	// Move mOpen out of sprints (targetSprintId omitted).
	sNextLoaded, err := world.WorkItems.Record(ctx, adminWI, project.ID, sNext.ID)
	must(t, err)
	moveOut, err := world.WorkItems.MoveSprintItems(ctx, adminWI, project.ID, sNext.ID, workitemmodel.MoveSprintItemsInput{
		Revision: sNextLoaded.WorkItemRevision, RecordIDs: &namedOpen,
	})
	must(t, err)
	if !slices.Equal(moveOut.Moved, []string{mOpen.ID}) {
		t.Fatalf("expected mOpen moved out of sprint, got %+v", moveOut)
	}

	// 7. ListProjectSprints: state ordering (active -> planned -> completed), state filter, cursor pagination.
	var allSprints []workitemquery.SprintSummary
	cursor := ""
	for {
		page, err := world.WorkItemProjects.ListProjectSprints(ctx, editorWI, project.ID, workitemquery.ProjectSprintQuery{
			TypeID: "iteration", Limit: 2, Cursor: cursor,
		})
		must(t, err)
		allSprints = append(allSprints, page.Items...)
		if page.NextCursor == "" {
			break
		}
		cursor = page.NextCursor
	}
	gotStates := make([]string, len(allSprints))
	for i, sp := range allSprints {
		gotStates[i] = sp.State
	}
	// Active (s1, sAuto), then planned (sNext), then completed (sCompleted, sBatch).
	wantStates := []string{"active", "active", "planned", "completed", "completed"}
	if !slices.Equal(gotStates, wantStates) {
		t.Fatalf("unexpected sprint list order: got %v want %v (%+v)", gotStates, wantStates, allSprints)
	}
	activeOnly, err := world.WorkItemProjects.ListProjectSprints(ctx, editorWI, project.ID, workitemquery.ProjectSprintQuery{
		TypeID: "iteration", State: "active",
	})
	must(t, err)
	if len(activeOnly.Items) != 2 || activeOnly.Items[0].ID != s1.ID || activeOnly.Items[1].ID != sAuto.ID {
		t.Fatalf("unexpected active sprints list: %+v", activeOnly.Items)
	}

	// 8. Filter property "sprint" (ID, "active", is_empty, saved view) + sprintId projection on list rows & item details.
	queryIDs := func(actor testworld.Actor, input workitemquery.RecordQueryInput) ([]string, map[string]string) {
		t.Helper()
		page, err := world.WorkItemQuery.QueryRecords(ctx, viewFixtureWorkItemCaller(t, actor), project.ID, input)
		must(t, err)
		ids := make([]string, 0, len(page.Items))
		sprintByItem := make(map[string]string, len(page.Items))
		for _, item := range page.Items {
			ids = append(ids, item.ID)
			sprintByItem[item.ID] = item.SprintID
		}
		return ids, sprintByItem
	}
	byID, sprintMap := queryIDs(editor, workitemquery.RecordQueryInput{
		TypeIDs: []string{"requirement"},
		Filter:  &viewsmodel.RecordQueryFilter{Property: "sprint", Operator: "any_of", Value: json.RawMessage(`["` + s1.ID + `"]`)},
	})
	if !slices.Equal(byID, []string{req1.ID}) || sprintMap[req1.ID] != s1.ID {
		t.Fatalf("sprint filter by ID failed: ids=%v sprintMap=%v", byID, sprintMap)
	}
	byActive, _ := queryIDs(editor, workitemquery.RecordQueryInput{
		TypeIDs: []string{"requirement"},
		Filter:  &viewsmodel.RecordQueryFilter{Property: "sprint", Operator: "any_of", Value: json.RawMessage(`["active"]`)},
	})
	if len(byActive) != 2 || !slices.Contains(byActive, req1.ID) || !slices.Contains(byActive, autoReq.ID) {
		t.Fatalf("sprint filter by active failed: %v", byActive)
	}
	emptySprint, _ := queryIDs(editor, workitemquery.RecordQueryInput{
		TypeIDs: []string{"requirement"},
		Filter:  &viewsmodel.RecordQueryFilter{Property: "sprint", Operator: "is_empty"},
	})
	if !slices.Contains(emptySprint, req2.ID) || !slices.Contains(emptySprint, mOpen.ID) || slices.Contains(emptySprint, req1.ID) {
		t.Fatalf("sprint is_empty filter failed: %v", emptySprint)
	}
	// Saved view with "active" sprint filter.
	savedSprintView, err := world.Views.CreateView(ctx, viewFixtureActor(t, admin), project.ID, viewsmodel.ViewInput{
		Name: "当前迭代需求", TypeID: "requirement", Visibility: "shared", Mode: "list",
		Filter: &viewsmodel.RecordQueryFilter{Property: "sprint", Operator: "any_of", Value: json.RawMessage(`["active"]`)},
	})
	must(t, err)
	fromView, _ := queryIDs(editor, workitemquery.RecordQueryInput{ViewID: savedSprintView.ID})
	if len(fromView) != 2 || !slices.Contains(fromView, req1.ID) || !slices.Contains(fromView, autoReq.ID) {
		t.Fatalf("saved view with active sprint filter failed: %v", fromView)
	}
	// Item detail returns sprintId for visible sprint, and omits sprintId for hidden sprint.
	req1Detail, err := world.WorkItems.Record(ctx, editorWI, project.ID, req1.ID)
	must(t, err)
	if req1Detail.SprintID != s1.ID {
		t.Fatalf("item detail missing sprintId: got %q want %q", req1Detail.SprintID, s1.ID)
	}
	bugDetailEditor, err := world.WorkItems.Record(ctx, editorWI, project.ID, privateBug.ID)
	must(t, err)
	if bugDetailEditor.SprintID != "" {
		t.Fatalf("item detail leaked hidden sprintId: %q", bugDetailEditor.SprintID)
	}
	bugDetailAdmin, err := world.WorkItems.Record(ctx, adminWI, project.ID, privateBug.ID)
	must(t, err)
	if bugDetailAdmin.SprintID != privateSprint.ID {
		t.Fatalf("admin item detail missing sprintId: got %q want %q", bugDetailAdmin.SprintID, privateSprint.ID)
	}
	_, bugListEditor := queryIDs(editor, workitemquery.RecordQueryInput{TypeIDs: []string{"bug"}})
	if bugListEditor[privateBug.ID] != "" {
		t.Fatalf("list row leaked hidden sprintId: %q", bugListEditor[privateBug.ID])
	}
	// Hidden sprint must appear empty to editor under is_empty.
	bugEmptyEditor, _ := queryIDs(editor, workitemquery.RecordQueryInput{
		TypeIDs: []string{"bug"},
		Filter:  &viewsmodel.RecordQueryFilter{Property: "sprint", Operator: "is_empty"},
	})
	if !slices.Contains(bugEmptyEditor, privateBug.ID) {
		t.Fatalf("hidden sprint should count as is_empty for non-reader: %v", bugEmptyEditor)
	}

	// 9. Concurrency: two simultaneous requests linking the same item to two different sprints.
	raceItem := createItem("requirement", "Concurrent Req", "", nil, nil)
	startGate := make(chan struct{})
	var wg sync.WaitGroup
	errsCh := make(chan error, 2)
	for _, targetSprintID := range []string{s1.ID, sNext.ID} {
		wg.Add(1)
		go func(sprintID string) {
			defer wg.Done()
			<-startGate
			_, linkErr := world.WorkItems.CreateLink(ctx, adminWI, project.ID, workitemmodel.CreateLinkInput{
				RelationID: "iter_req", SourceID: sprintID, TargetID: raceItem.ID,
			})
			errsCh <- linkErr
		}(targetSprintID)
	}
	close(startGate)
	wg.Wait()
	close(errsCh)
	var okCount, limitCount int
	for linkErr := range errsCh {
		if linkErr == nil {
			okCount++
		} else {
			requireDomainError(t, linkErr, http.StatusConflict, "relation_limit")
			limitCount++
		}
	}
	if okCount != 1 || limitCount != 1 {
		t.Fatalf("expected 1 success and 1 relation_limit in concurrent link race, got ok=%d limit=%d", okCount, limitCount)
	}

	// 10. Terminating an active sprint makes it non-active (completed snapshot), and resuming restores active tracking.
	_, err = world.WorkItems.TerminateRecord(ctx, adminWI, project.ID, sAuto.ID, workitemmodel.TerminateRecordInput{
		Revision: lifecycleFixtureRevision(t, world, admin, project.ID, sAuto.ID),
	})
	must(t, err)
	sAutoTermReport, err := world.WorkItemProjects.GetSprintReport(ctx, adminWI, project.ID, sAuto.ID, trendQuery)
	must(t, err)
	if sAutoTermReport.Sprint.State != "completed" || sAutoTermReport.Incomplete.ItemCount != 1 || sAutoTermReport.Incomplete.EstimateMinutes != 50 {
		t.Fatalf("terminated active sprint report unexpected: %+v", sAutoTermReport)
	}
	byActiveAfterTerm, _ := queryIDs(editor, workitemquery.RecordQueryInput{
		TypeIDs: []string{"requirement"},
		Filter:  &viewsmodel.RecordQueryFilter{Property: "sprint", Operator: "any_of", Value: json.RawMessage(`["active"]`)},
	})
	if slices.Contains(byActiveAfterTerm, autoReq.ID) {
		t.Fatalf("terminated sprint still matched active filter: %v", byActiveAfterTerm)
	}
	_, err = world.WorkItems.MoveSprintItems(ctx, adminWI, project.ID, sAuto.ID, workitemmodel.MoveSprintItemsInput{
		Revision: lifecycleFixtureRevision(t, world, admin, project.ID, sAuto.ID), TargetSprintID: sNext.ID,
	})
	requireDomainError(t, err, http.StatusConflict, "record_terminated")
	_, err = world.WorkItems.MoveSprintItems(ctx, adminWI, project.ID, s1.ID, workitemmodel.MoveSprintItemsInput{
		Revision: lifecycleFixtureRevision(t, world, admin, project.ID, s1.ID), TargetSprintID: sAuto.ID,
	})
	requireDomainError(t, err, http.StatusConflict, "sprint_target_unavailable")
	_, err = world.WorkItems.ResumeRecord(ctx, adminWI, project.ID, sAuto.ID, workitemmodel.ResumeRecordInput{
		Revision: lifecycleFixtureRevision(t, world, admin, project.ID, sAuto.ID),
	})
	must(t, err)
	sAutoResumedReport, err := world.WorkItemProjects.GetSprintReport(ctx, adminWI, project.ID, sAuto.ID, workitemquery.SprintReportQuery{})
	must(t, err)
	if sAutoResumedReport.Sprint.State != "active" {
		t.Fatalf("resumed sprint did not return to active state: %+v", sAutoResumedReport.Sprint)
	}
}

func TestFieldOptionsCascadingFiltersAndWritingPathsOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openViewIntegrationDB(t, ctx)
	world := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID, RequestID: "field-options"}
	viewer := testworld.Actor{TenantID: admin.TenantID, MemberID: "fang"}
	adminWI := workItemActorForAPITest(t, admin)
	adminDef := definitionActorForAPITest(t, admin)

	space, err := world.Definition.CreateSpace(ctx, adminDef, "选项与节点提示验证")
	must(t, err)

	two := 2
	zero := 0
	options := []configmodel.Option{
		{ID: "root", Label: "硬件"},
		{ID: "sub", Label: "芯片", ParentID: "root"},
		{ID: "leaf_a", Label: "叶子A", ParentID: "sub"},
		{ID: "leaf_b", Label: "叶子B", ParentID: "sub"},
		{ID: "branch_off", Label: "停用分支"},
		{ID: "leaf_c", Label: "分支叶子", ParentID: "branch_off"},
	}
	def := configmodel.ProjectDefinition{
		Revision: 1,
		Roles:    []configmodel.ProjectRoleDefinition{{ID: "lead", Key: "lead", Name: "负责人"}},
		Fields: []configmodel.ProjectField{
			{ID: "category", Key: "category", Name: "主分类", Kind: "select", Options: options},
			{ID: "multi_cat", Key: "multi_cat", Name: "多选分类", Kind: "multi_select", Options: slices.Clone(options)},
			{ID: "note", Key: "note", Name: "备注", Kind: "text"},
			{ID: "cost", Key: "cost", Name: "预算", Kind: "number", NumberFormat: &configmodel.NumberFormat{Decimals: &two, Grouping: true, Style: "plain", Unit: "元"}},
			{
				ID: "items", Key: "items", Name: "明细", Kind: "compound",
				Children: []configmodel.CompoundFieldChild{
					{ID: "sub_cat", Name: "子分类", Kind: "select", Options: slices.Clone(options)},
					{ID: "qty", Name: "数量", Kind: "number", NumberFormat: &configmodel.NumberFormat{Decimals: &zero, Unit: "件"}},
				},
			},
		},
		Workflows: []configmodel.ProjectWorkflow{
			{
				ID: "delivery-flow", Key: "delivery-flow", Name: "交付节点流", InitialStatusID: "todo",
				Statuses: []configmodel.WorkflowStatus{
					{ID: "todo", Name: "待开始", Category: "todo"},
					{ID: "doing", Name: "进行中", Category: "in_progress"},
					{ID: "done", Name: "已完成", Category: "done"},
				},
				NodeFlow: &configmodel.ProjectNodeFlow{
					StartNodeID: "review", InProgressStatusID: "doing", CompletedStatusID: "done",
					Nodes: []configmodel.ProjectWorkflowNode{{
						ID: "review", Name: "复核", Completion: "any", RoleIDs: []string{"lead"},
						CompletionTips: "旧版本完成提示",
					}},
				},
			},
			{
				ID: "story-flow", Key: "story-flow", Name: "需求状态流", InitialStatusID: "todo",
				Statuses: []configmodel.WorkflowStatus{
					{ID: "todo", Name: "待开始", Category: "todo"},
					{ID: "done", Name: "已完成", Category: "done"},
				},
				Transitions: []configmodel.ProjectWorkflowTransition{{From: "todo", To: "done"}},
			},
		},
		Types: []configmodel.ProjectWorkItemType{
			{
				ID: "bug", Key: "bug", Name: "缺陷",
				RoleIDs: []string{"lead"}, WorkflowIDs: []string{"delivery-flow"}, DefaultWorkflowID: "delivery-flow",
				FieldBindings: []configmodel.ProjectFieldBinding{
					{FieldID: "category"}, {FieldID: "multi_cat"}, {FieldID: "note"}, {FieldID: "cost"}, {FieldID: "items"},
				},
			},
			{
				ID: "story", Key: "story", Name: "需求",
				RoleIDs: []string{"lead"}, WorkflowIDs: []string{"story-flow"}, DefaultWorkflowID: "story-flow",
				FieldBindings: []configmodel.ProjectFieldBinding{
					{FieldID: "category"}, {FieldID: "multi_cat"}, {FieldID: "note"},
				},
			},
		},
	}

	release := publishViewFixtureTemplate(t, world, admin, space.ID, def)
	project, err := createViewFixtureProjectFromTemplate(ctx, world, adminDef, configmodel.CreateProjectInput{Name: "选项与节点提示项目", SpaceID: space.ID}, release)
	must(t, err)
	_, err = world.Definition.SetProjectMember(ctx, adminDef, project.ID, viewer.MemberID, "viewer")
	must(t, err)

	// 1. Choosing a parent option on create fails with 400 field_option_has_children.
	_, err = world.WorkItems.CreateWorkItem(ctx, adminWI, project.ID, workitemmodel.CreateWorkItemInput{
		TypeID: "bug", Title: "父级不可选",
		Values: map[string]json.RawMessage{"category": json.RawMessage(`"sub"`)},
	}, "")
	requireDomainError(t, err, http.StatusBadRequest, "field_option_has_children")

	// Create records with grandchildren leaf_a, leaf_b, and branch_off -> leaf_c.
	createBug := func(title string, values map[string]json.RawMessage) workitemmodel.Record {
		t.Helper()
		item, err := createAPITestRecord(t, world.WorkItems, ctx, admin, project.ID, workitemmodel.CreateWorkItemInput{
			TypeID: "bug", Title: title, Values: values,
			RoleAssignments: map[string][]string{"lead": {admin.MemberID}},
		}, "")
		must(t, err)
		return item
	}
	recA := createBug("记录A", map[string]json.RawMessage{
		"category":  json.RawMessage(`"leaf_a"`),
		"multi_cat": json.RawMessage(`["leaf_a"]`),
		"cost":      json.RawMessage(`12.5`),
	})
	recB := createBug("记录B", map[string]json.RawMessage{
		"category":  json.RawMessage(`"leaf_b"`),
		"multi_cat": json.RawMessage(`["leaf_a","leaf_b"]`),
		"items":     json.RawMessage(`[{"sub_cat":"leaf_b","qty":3}]`),
	})
	recC := createBug("记录C", map[string]json.RawMessage{
		"category": json.RawMessage(`"leaf_c"`),
	})

	// 2. Saved view and metric chart with parent filter match grandchildren, while grouping stays by stored option.
	parentFilter := &viewsmodel.RecordQueryFilter{
		FieldID: "category", Operator: "eq", Value: json.RawMessage(`"root"`),
	}
	savedView, err := world.Views.CreateView(ctx, viewFixtureActor(t, admin), project.ID, viewsmodel.ViewInput{
		Name: "根分类视图", TypeID: "bug", Mode: "list", Visibility: "shared", Filter: parentFilter,
	})
	must(t, err)
	viewPage, err := world.WorkItemQuery.QueryRecords(ctx, viewFixtureWorkItemCaller(t, admin), project.ID, workitemquery.RecordQueryInput{
		ViewID: savedView.ID,
	})
	must(t, err)
	gotViewIDs := make([]string, 0, len(viewPage.Items))
	for _, item := range viewPage.Items {
		gotViewIDs = append(gotViewIDs, item.ID)
	}
	if len(gotViewIDs) != 2 || !slices.Contains(gotViewIDs, recA.ID) || !slices.Contains(gotViewIDs, recB.ID) || slices.Contains(gotViewIDs, recC.ID) {
		t.Fatalf("saved view parent filter = %v, want [%s %s]", gotViewIDs, recA.ID, recB.ID)
	}
	chart, err := world.Views.CreateProjectViewMetricChart(ctx, viewFixtureActor(t, admin), project.ID, savedView.ID, viewsmodel.MetricChartInput{
		Name:    "按叶子统计",
		Display: viewsmodel.MetricChartDisplay{Type: "table"},
		Query: viewsmodel.PanoramaMetricQueryInput{
			Filter:     &viewsmodel.RecordQueryFilter{FieldID: "category", Operator: "eq", Value: json.RawMessage(`"硬件"`)},
			Dimensions: []viewsmodel.PanoramaMetricDimension{{Kind: "column", ColumnID: "category"}},
			Measures:   []viewsmodel.PanoramaMetricMeasure{{ID: "cnt", Operation: "count"}},
		},
	})
	must(t, err)
	metricResult, err := world.Metrics.QueryProjectViewMetricChart(ctx, viewFixtureMetricCaller(t, admin), project.ID, savedView.ID, chart.ID)
	must(t, err)
	bucketCounts := make(map[string]int64, len(metricResult.Buckets))
	for _, b := range metricResult.Buckets {
		if len(b.Keys) != 1 || b.Keys[0] == nil {
			t.Fatalf("expected one category key per bucket: %+v", b)
		}
		bucketCounts[*b.Keys[0]] = b.RowCount
	}
	if len(bucketCounts) != 2 || bucketCounts["叶子A"] != 1 || bucketCounts["叶子B"] != 1 {
		t.Fatalf("metric buckets by stored option under parent filter = %+v, want 叶子A=1 叶子B=1", bucketCounts)
	}

	// 3. Disable in-use options (leaf_b and branch_off) without migrating items, and update completionTips to v2.
	cfgV2, err := editViewFixtureDefinition(t, ctx, world, admin, project.ID, func(next *configmodel.ProjectDefinition) {
		for i := range next.Fields {
			if next.Fields[i].ID == "category" || next.Fields[i].ID == "multi_cat" {
				for j := range next.Fields[i].Options {
					if next.Fields[i].Options[j].ID == "leaf_b" || next.Fields[i].Options[j].ID == "branch_off" {
						next.Fields[i].Options[j].Disabled = true
					}
				}
			}
			if next.Fields[i].ID == "items" {
				for j := range next.Fields[i].Children[0].Options {
					if next.Fields[i].Children[0].Options[j].ID == "leaf_b" {
						next.Fields[i].Children[0].Options[j].Disabled = true
					}
				}
			}
		}
		for i := range next.Workflows {
			if next.Workflows[i].ID == "delivery-flow" {
				next.Workflows[i].NodeFlow.Nodes[0].CompletionTips = "新版本完成提示"
			}
		}
	})
	must(t, err)

	// 4. Completion tips in RecordNodeFlow reflect the flow version pinned to each item for every reader.
	newerItem := createBug("新版流程记录", map[string]json.RawMessage{"category": json.RawMessage(`"leaf_a"`)})
	olderFlow, err := world.Nodes.RecordNodeFlow(ctx, workItemActorForAPITest(t, viewer), project.ID, recA.ID)
	must(t, err)
	newerFlow, err := world.Nodes.RecordNodeFlow(ctx, workItemActorForAPITest(t, viewer), project.ID, newerItem.ID)
	must(t, err)
	if len(olderFlow.NodeFlow.Nodes) != 1 || olderFlow.NodeFlow.Nodes[0].CompletionTips != "旧版本完成提示" {
		t.Fatalf("older flow completionTips = %+v, want 旧版本完成提示", olderFlow.NodeFlow.Nodes)
	}
	if len(newerFlow.NodeFlow.Nodes) != 1 || newerFlow.NodeFlow.Nodes[0].CompletionTips != "新版本完成提示" {
		t.Fatalf("newer flow completionTips = %+v, want 新版本完成提示", newerFlow.NodeFlow.Nodes)
	}

	// 5. Update writing path: kept disabled option succeeds; newly adding disabled/ancestor-disabled/parent fails.
	_, err = world.WorkItems.UpdateWorkItem(ctx, adminWI, project.ID, recB.ID, workitemmodel.UpdateWorkItemInput{
		Revision: currentWorkItemRevision(t, world, admin, project.ID, recB.ID),
		Values:   map[string]json.RawMessage{"note": json.RawMessage(`"保留旧停用选项"`)},
	})
	must(t, err)
	_, err = world.WorkItems.UpdateWorkItem(ctx, adminWI, project.ID, recA.ID, workitemmodel.UpdateWorkItemInput{
		Revision: currentWorkItemRevision(t, world, admin, project.ID, recA.ID),
		Values:   map[string]json.RawMessage{"category": json.RawMessage(`"leaf_b"`)},
	})
	requireDomainError(t, err, http.StatusBadRequest, "field_option_disabled")
	_, err = world.WorkItems.UpdateWorkItem(ctx, adminWI, project.ID, recA.ID, workitemmodel.UpdateWorkItemInput{
		Revision: currentWorkItemRevision(t, world, admin, project.ID, recA.ID),
		Values:   map[string]json.RawMessage{"category": json.RawMessage(`"leaf_c"`)},
	})
	requireDomainError(t, err, http.StatusBadRequest, "field_option_disabled")
	_, err = world.WorkItems.UpdateWorkItem(ctx, adminWI, project.ID, recA.ID, workitemmodel.UpdateWorkItemInput{
		Revision: currentWorkItemRevision(t, world, admin, project.ID, recA.ID),
		Values:   map[string]json.RawMessage{"category": json.RawMessage(`"sub"`)},
	})
	requireDomainError(t, err, http.StatusBadRequest, "field_option_has_children")

	// 6. Batch update writing path: preview blocks newly adding disabled or parent option.
	batchDisabled, err := world.WorkItems.PreviewRecordBatchUpdate(ctx, adminWI, project.ID, workitemmodel.RecordBatchUpdateInput{
		ExpectedConfigRevision: cfgV2.Revision,
		Items:                  []workitemmodel.RecordBatchUpdateItem{{ID: recA.ID, Revision: currentWorkItemRevision(t, world, admin, project.ID, recA.ID)}},
		Values:                 map[string]workitemmodel.RecordBatchFieldChange{"category": {Set: json.RawMessage(`"leaf_b"`)}},
	})
	must(t, err)
	if batchDisabled.CanApply || len(batchDisabled.Items) != 1 || batchDisabled.Items[0].Allowed || batchDisabled.Items[0].Code != "field_option_disabled" {
		t.Fatalf("batch disabled preview = %+v, want field_option_disabled", batchDisabled)
	}
	batchParent, err := world.WorkItems.PreviewRecordBatchUpdate(ctx, adminWI, project.ID, workitemmodel.RecordBatchUpdateInput{
		ExpectedConfigRevision: cfgV2.Revision,
		Items:                  []workitemmodel.RecordBatchUpdateItem{{ID: recA.ID, Revision: currentWorkItemRevision(t, world, admin, project.ID, recA.ID)}},
		Values:                 map[string]workitemmodel.RecordBatchFieldChange{"category": {Set: json.RawMessage(`"root"`)}},
	})
	must(t, err)
	if batchParent.CanApply || len(batchParent.Items) != 1 || batchParent.Items[0].Allowed || batchParent.Items[0].Code != "field_option_has_children" {
		t.Fatalf("batch parent preview = %+v, want field_option_has_children", batchParent)
	}

	// 7. Copy writing path: drops disabled single/multi/compound options and reports them.
	copied, err := world.WorkItems.CopyWorkItem(ctx, adminWI, project.ID, recB.ID, workitemmodel.CopyWorkItemInput{}, "")
	must(t, err)
	var copiedMulti []string
	if copied.Values["category"] != nil || json.Unmarshal(copied.Values["multi_cat"], &copiedMulti) != nil || !slices.Equal(copiedMulti, []string{"leaf_a"}) ||
		!slices.Contains(copied.DroppedFieldIDs, "category") || !slices.Contains(copied.DroppedFieldIDs, "multi_cat") ||
		!slices.Contains(copied.DroppedFieldIDs, "items") {
		t.Fatalf("copy did not drop and report disabled options: values=%+v dropped=%v", copied.Values, copied.DroppedFieldIDs)
	}

	// 8. Type change writing path: drops disabled option on target and rejects caller-supplied disabled option.
	tcBadInput := workitemmodel.RecordTypeChangeInput{
		TargetTypeID:     "story",
		ExpectedRevision: currentWorkItemRevision(t, world, admin, project.ID, recB.ID),
		Values:           map[string]json.RawMessage{"category": json.RawMessage(`"leaf_b"`)},
	}
	_, err = world.WorkItems.PreviewRecordTypeChange(ctx, adminWI, project.ID, recB.ID, tcBadInput)
	requireDomainError(t, err, http.StatusBadRequest, "field_option_disabled")

	tcInput := workitemmodel.RecordTypeChangeInput{
		TargetTypeID:     "story",
		ExpectedRevision: currentWorkItemRevision(t, world, admin, project.ID, recB.ID),
	}
	tcPreview, err := world.WorkItems.PreviewRecordTypeChange(ctx, adminWI, project.ID, recB.ID, tcInput)
	must(t, err)
	catDroppedInPreview := slices.ContainsFunc(tcPreview.Fields, func(f workitemmodel.RecordTypeChangeFieldMappingPreview) bool {
		return f.SourceFieldID == "category" && f.TargetFieldID == nil
	})
	if tcPreview.Action != "change" || !catDroppedInPreview {
		t.Fatalf("type change preview did not report dropped disabled category: %+v", tcPreview)
	}
	tcChanged, err := world.WorkItems.ChangeRecordType(ctx, adminWI, project.ID, recB.ID, tcInput, tcPreview.PreviewHash)
	must(t, err)
	var changedMulti []string
	if tcChanged.Values["category"] != nil || json.Unmarshal(tcChanged.Values["multi_cat"], &changedMulti) != nil || !slices.Equal(changedMulti, []string{"leaf_a"}) {
		t.Fatalf("type change did not omit disabled options: %+v", tcChanged.Values)
	}

	// 9. Automation writing path: parent condition matches grandchild; disabled action rejected; disabling option used by published rule blocks draft.
	cred := installAutomationApp(t, world, admin, project, "级联自动化应用", "editor", automationmodel.ExecutorScopes())
	_, err = world.Automation.PutAutomationRule(ctx, automationActorForAPITest(t, admin), project.ID, "disabled-target", automationmodel.AutomationRuleInput{
		Name: "写入停用选项", InstallationID: cred.Installation.ID, Enabled: true,
		Trigger: automationmodel.AutomationTrigger{EventType: "work_item.created", TypeID: "bug"},
		Actions: []automationmodel.AutomationAction{{Kind: "set_fields", Values: map[string]json.RawMessage{"category": json.RawMessage(`"leaf_b"`)}}},
	})
	requireDomainError(t, err, http.StatusBadRequest, "field_option_disabled")

	_, err = world.Automation.PutAutomationRule(ctx, automationActorForAPITest(t, admin), project.ID, "parent-cond", automationmodel.AutomationRuleInput{
		Name: "父级条件匹配后代", InstallationID: cred.Installation.ID, Enabled: true,
		Trigger:    automationmodel.AutomationTrigger{EventType: "work_item.created", TypeID: "bug"},
		Conditions: []automationmodel.AutomationCondition{{FieldID: "category", Operator: "eq", Value: json.RawMessage(`"root"`)}},
		Actions:    []automationmodel.AutomationAction{{Kind: "set_fields", Values: map[string]json.RawMessage{"note": json.RawMessage(`"自动化命中"`), "category": json.RawMessage(`"leaf_a"`)}}},
	})
	must(t, err)
	autoTarget := createBug("触发级联条件", map[string]json.RawMessage{"category": json.RawMessage(`"leaf_a"`)})
	for range 5 {
		ran, runErr := world.Automation.RunNextAutomation(ctx)
		must(t, runErr)
		if !ran {
			break
		}
	}
	afterAuto, err := world.WorkItemQuery.QueryRecords(ctx, viewFixtureWorkItemCaller(t, admin), project.ID, workitemquery.RecordQueryInput{
		TypeIDs: []string{"bug"},
		Filter:  &viewsmodel.RecordQueryFilter{FieldID: "note", Operator: "eq", Value: json.RawMessage(`"自动化命中"`)},
	})
	must(t, err)
	if len(afterAuto.Items) != 1 || afterAuto.Items[0].ID != autoTarget.ID {
		t.Fatalf("automation with parent condition did not match grandchild item %s: %+v", autoTarget.ID, afterAuto.Items)
	}

	// Disabling leaf_a in a subsequent draft is refused because published rule parent-cond writes leaf_a.
	draft, err := world.Definition.ProjectDefinitionDraft(ctx, adminDef, project.ID)
	must(t, err)
	for i := range draft.Configuration.Fields {
		if draft.Configuration.Fields[i].ID == "category" {
			for j := range draft.Configuration.Fields[i].Options {
				if draft.Configuration.Fields[i].Options[j].ID == "leaf_a" {
					draft.Configuration.Fields[i].Options[j].Disabled = true
				}
			}
		}
	}
	draft, err = world.Definition.SaveProjectDefinitionDraft(ctx, adminDef, project.ID, configmodel.SaveProjectDefinitionDraftInput{
		Revision: draft.Revision, BaseProjectRevision: draft.BaseProjectRevision, Configuration: draft.Configuration,
	})
	must(t, err)
	draftPreview, err := world.Definition.PreviewProjectDefinitionDraft(ctx, adminDef, project.ID, configmodel.PreviewProjectDefinitionDraftInput{
		Revision: draft.Revision, BaseProjectRevision: draft.BaseProjectRevision,
	})
	must(t, err)
	hasAutoRuleBlocker := slices.ContainsFunc(draftPreview.Issues, func(issue configmodel.ProjectDefinitionPublishIssue) bool {
		return issue.Location != nil && issue.Location.Section == "automationRules" && issue.Code == "field_option_disabled"
	})
	if draftPreview.CanPublish || !hasAutoRuleBlocker {
		t.Fatalf("disabling option used by published automation rule was not blocked: %+v", draftPreview.Issues)
	}

	// 10. Import writing path: accepts cascading path, rejects disabled and parent options.
	importActor := importexportbiz.Actor{Subject: identityTestSubject(t, admin), RequestID: "import-field-options"}
	csvBody := "__title,category\n合法路径行,硬件 / 芯片 / 叶子A\n停用选项行,硬件 / 芯片 / 叶子B\n父级选项行,硬件 / 芯片\n"
	session, err := world.ImportExport.CreateRecordImport(ctx, importActor, project.ID, importexportbiz.CreateRecordImportInput{
		TypeID: "bug", FileName: "options.csv", Content: strings.NewReader(csvBody),
	})
	must(t, err)
	importPreview, err := world.ImportExport.PreviewRecordImport(ctx, importActor, project.ID, session.ID)
	must(t, err)
	if importPreview.CreatableRows != 1 || importPreview.ErrorRows != 2 {
		t.Fatalf("import preview counts = creatable:%d error:%d errors:%+v", importPreview.CreatableRows, importPreview.ErrorRows, importPreview.RowErrors)
	}
	gotImportCodes := make(map[int]string, len(importPreview.RowErrors))
	for _, re := range importPreview.RowErrors {
		gotImportCodes[re.RowNumber] = re.Code
	}
	if gotImportCodes[3] != "field_option_disabled" || gotImportCodes[4] != "field_option_has_children" {
		t.Fatalf("import row errors = %+v, want row 3 field_option_disabled and row 4 field_option_has_children", importPreview.RowErrors)
	}
}
