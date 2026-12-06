package store_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"

	"ones.local/backend/internal/store"
)

func TestCrossProjectRecordSharedCriteriaOnPostgres(t *testing.T) {
	ctx := t.Context()
	repo := store.New(openProjectModelTestDB(t, ctx))
	admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	member := store.Principal{TenantID: admin.TenantID, MemberID: "zhou"}
	const analyst = "analyst"
	must(t, identityServiceForTest(repo).GrantTenantAdmin(ctx, admin.TenantID, admin.MemberID))
	makeProject := func(suffix, flagKind, role string) store.Project {
		t.Helper()
		space, err := repo.CreateSpace(ctx, admin, "共享查询 "+suffix)
		must(t, err)
		config := store.ProjectDefinition{Revision: 1,
			Types: []store.ProjectWorkItemType{
				{ID: "ticket-" + suffix, Key: "ticket", Name: "发布任务", RoleIDs: []string{analyst},
					FieldBindings: []store.ProjectFieldBinding{{FieldID: "state-" + suffix}, {FieldID: "points-" + suffix}, {FieldID: "score-" + suffix}, {FieldID: "private"},
						{FieldID: "flag-" + suffix}},
					VisibilityRules: []store.WorkItemVisibilityRule{{ID: "private-participants", Name: "仅参与人", Match: "all", Participants: true,
						Conditions: []store.WorkItemVisibilityCondition{{FieldID: "private", Operator: "equals", Value: json.RawMessage(`true`)}},
					}},
				},
				{ID: "note-" + suffix, Key: "note", Name: "发布备注", FieldBindings: []store.ProjectFieldBinding{{FieldID: "state-" + suffix}}},
			},
			Roles: []store.ProjectRoleDefinition{{ID: analyst, Key: analyst, Name: "分析员"}},
			Fields: []store.ProjectField{
				{ID: "state-" + suffix, Key: "stage", Name: "发布状态", Kind: "select", Options: []store.Option{
					{ID: "ready-" + suffix, Label: "发布就绪"}, {ID: "later-" + suffix, Label: "延期发布"},
				}},
				{ID: "points-" + suffix, Key: "points", Name: "点数", Kind: "number"},
				{ID: "score-" + suffix, Key: "score", Name: "公式点数", Kind: "formula", Formula: &store.FormulaDefinition{
					ResultKind: "number", Expression: store.FormulaExpression{Op: "field", FieldID: "points-" + suffix},
				}},
				{ID: "private", Key: "private", Name: "私密事项", Kind: "boolean"},
				{ID: "flag-" + suffix, Key: "flag", Name: "评审参考", Kind: flagKind},
			},
		}
		if flagKind == "text" {
			config.Types[0].FieldBindings[4].ReadRoleIDs = []string{analyst}
		}
		release := publishDefinitionFixture(t, repo, admin, space.ID, config)
		project, err := createProjectFromDefinition(ctx, repo, admin, store.CreateProjectInput{Name: "共享查询项目 " + suffix, SpaceID: space.ID}, release.Revision)
		must(t, err)
		_, err = repo.SetProjectMember(ctx, admin, project.ID, member.MemberID, role)
		must(t, err)
		return project
	}
	first, second := makeProject("eng", "text", "editor"), makeProject("ops", "number", "viewer")
	create := func(project store.Project, suffix, kind, title, stage string, extra map[string]json.RawMessage, readable bool) store.Record {
		t.Helper()
		values := map[string]json.RawMessage{"state-" + suffix: json.RawMessage(`"` + stage + `-` + suffix + `"`)}
		for id, value := range extra {
			values[id] = value
		}
		input := store.CreateRecordInput{TypeID: kind + "-" + suffix, Title: title, Values: values}
		if readable {
			input.RoleAssignments = map[string][]string{analyst: {member.MemberID}}
		}
		row, err := repo.CreateRecord(ctx, admin, project.ID, input, "")
		must(t, err)
		return row
	}
	scored := func(points string) map[string]json.RawMessage {
		return map[string]json.RawMessage{"points-eng": json.RawMessage(points)}
	}
	a := create(first, "eng", "ticket", "Ship frontend", "ready", scored("8"), false)
	create(first, "eng", "ticket", "Ship frontend low score", "ready", scored("2"), false)
	create(first, "eng", "ticket", "Ship frontend postponed", "later", scored("9"), false)
	create(first, "eng", "ticket", "Refine frontend", "ready", scored("9"), false)
	create(first, "eng", "ticket", "Ship frontend restricted", "ready", map[string]json.RawMessage{"private": json.RawMessage(`true`), "points-eng": json.RawMessage(`9`)}, false)
	b := create(second, "ops", "ticket", "Ship deployment", "ready", nil, false)
	create(second, "ops", "note", "Ship deployment wrong type", "ready", nil, false)
	create(second, "ops", "ticket", "Ship different area", "ready", nil, false)

	empty := create(first, "eng", "ticket", "ACL probe permitted empty", "later", nil, true)
	present := create(first, "eng", "ticket", "ACL probe permitted present", "later", map[string]json.RawMessage{"flag-eng": json.RawMessage(`"reviewed"`)}, true)
	hidden := create(first, "eng", "ticket", "ACL probe forbidden present", "later", map[string]json.RawMessage{"flag-eng": json.RawMessage(`"unseen"`)}, false)
	create(first, "eng", "ticket", "ACL probe forbidden empty", "later", nil, false)
	wrongKind := create(second, "ops", "ticket", "ACL probe mismatched field kind", "ready", map[string]json.RawMessage{"flag-ops": json.RawMessage(`7`)}, false)
	create(second, "ops", "ticket", "ACL probe mismatched empty", "later", nil, false)
	create(second, "ops", "note", "ACL probe missing field", "later", nil, false)
	query := func(actor store.Principal, input store.CrossProjectRecordQueryInput) store.CrossProjectRecordQueryPage {
		t.Helper()
		page, err := repo.QueryRecordsAcrossProjects(ctx, actor, input)
		must(t, err)
		return page
	}
	assertIDs := func(page store.CrossProjectRecordQueryPage, want ...string) {
		t.Helper()
		ids := make([]string, 0, len(page.Items))
		for _, row := range page.Items {
			ids = append(ids, row.ID)
		}
		slices.Sort(ids)
		slices.Sort(want)
		if !slices.Equal(ids, want) || page.NextCursor != "" {
			t.Fatalf("unexpected merged IDs or continuation: got %v, want %v, cursor %q", ids, want, page.NextCursor)
		}
	}
	stage := &store.CrossSpaceRelatedViewFilter{FieldKey: "stage", FieldKind: "select", Operator: "eq", Value: json.RawMessage(`"发布就绪"`)}
	input := store.CrossProjectRecordQueryInput{Limit: 1, Projects: []store.CrossRecordProjectQuery{
		{ProjectID: first.ID, Query: store.RecordQueryInput{TypeIDs: []string{"ticket-eng"}, Search: " frontend ", Filter: &store.RecordQueryFilter{
			FieldID: "score-eng", Operator: "gte", Value: json.RawMessage(`5`),
		}}},
		{ProjectID: second.ID, Query: store.RecordQueryInput{Search: "deployment"}},
	}, Shared: &store.CrossProjectRecordSharedCriteria{TypeKeys: []string{"unused", "ticket"}, Search: " Ship ", Filter: stage}}
	start := query(member, input)
	if len(start.Items) != 1 || start.Items[0].ID != b.ID || start.NextCursor == "" || start.Items[0].CanEdit {
		t.Fatalf("first page did not apply shared and project-local criteria in order: %+v", start)
	}
	resume := input
	resume.Cursor = start.NextCursor
	resume.Shared = &store.CrossProjectRecordSharedCriteria{TypeKeys: []string{"ticket", "unused"}, Search: "Ship", Filter: stage}
	last := query(member, resume)
	assertIDs(last, a.ID)
	if !last.Items[0].CanEdit || string(last.Items[0].Values["score-eng"]) != `"8"` ||
		!slices.Equal(input.Shared.TypeKeys, []string{"unused", "ticket"}) || input.Shared.Search != " Ship " {
		t.Fatalf("normalized shared query mutated input or lost the formula project projection: %+v", last)
	}
	changed := resume
	changed.Shared = &store.CrossProjectRecordSharedCriteria{TypeKeys: []string{"ticket"}, Search: "Refine", Filter: stage}
	_, err := repo.QueryRecordsAcrossProjects(ctx, member, changed)
	requireDomainError(t, err, http.StatusBadRequest, "invalid_cursor")
	for _, bad := range []store.CrossProjectRecordSharedCriteria{
		{}, {Search: "   "}, {Search: strings.Repeat("查", 201)}, {TypeKeys: []string{"duplicate", "duplicate"}},
	} {
		invalidInput := input
		invalidInput.Shared = &bad
		_, err := repo.QueryRecordsAcrossProjects(ctx, member, invalidInput)
		requireDomainError(t, err, http.StatusBadRequest, "invalid_cross_project_record_query")
	}

	queryACL := func(actor store.Principal, filter *store.CrossSpaceRelatedViewFilter) store.CrossProjectRecordQueryPage {
		t.Helper()
		return query(actor, store.CrossProjectRecordQueryInput{Projects: []store.CrossRecordProjectQuery{{ProjectID: first.ID}, {ProjectID: second.ID}},
			Shared: &store.CrossProjectRecordSharedCriteria{Search: "ACL probe", Filter: filter}})
	}
	isEmpty := store.CrossSpaceRelatedViewFilter{FieldKey: "flag", FieldKind: "text", Operator: "is_empty"}
	unequal := store.CrossSpaceRelatedViewFilter{FieldKey: "flag", FieldKind: "text", Operator: "ne", Value: json.RawMessage(`"irrelevant"`)}
	assertIDs(queryACL(member, &isEmpty), empty.ID)
	assertIDs(queryACL(member, &unequal), present.ID)
	assertIDs(queryACL(admin, &unequal), present.ID, hidden.ID)
	assertIDs(queryACL(member, &store.CrossSpaceRelatedViewFilter{Any: []store.CrossSpaceRelatedViewFilter{isEmpty, *stage}}), empty.ID, wrongKind.ID)

	installation := installLinkTestApplication(t, repo, admin, first, "共享查询应用", "viewer", []string{store.ApplicationScopeWorkItemsRead})
	_, err = openPlatformTestService(repo).SetApplicationProjectGrant(ctx, openPlatformSubject(admin), admin.RequestID, installation.Installation.ID, second.ID, "viewer")
	must(t, err)
	app := issueEventTestPrincipal(t, repo, installation, nil)
	assertIDs(queryACL(app, &isEmpty))
	_, err = repo.QueryRecordsAcrossProjects(ctx, app, resume)
	requireDomainError(t, err, http.StatusBadRequest, "invalid_cursor")
	appFirst := query(app, input)
	if len(appFirst.Items) != 1 || appFirst.Items[0].ID != b.ID || appFirst.NextCursor == "" {
		t.Fatalf("application lost portable option matching: %+v", appFirst)
	}
	appResume := input
	appResume.Cursor = appFirst.NextCursor
	assertIDs(query(app, appResume), a.ID)
	must(t, openPlatformTestService(repo).RemoveApplicationProjectGrant(ctx, openPlatformSubject(admin), admin.RequestID, installation.Installation.ID, second.ID))
	_, err = repo.QueryRecordsAcrossProjects(ctx, app, appResume)
	requireDomainError(t, err, http.StatusNotFound, "project_not_found")

	draft, err := definitionFixtureDraft(ctx, repo, admin, second.SpaceID)
	must(t, err)
	draft.Fields[0].Options[0].Label = "等待复核"
	release := publishDefinitionFixture(t, repo, admin, second.SpaceID, draft)
	secondConfig, err := repo.Config(ctx, admin, second.ID)
	must(t, err)
	_, err = publishDefinitionFixtureToProject(ctx, repo, admin, second.ID, secondConfig.Revision, release.Revision)
	must(t, err)
	_, err = repo.QueryRecordsAcrossProjects(ctx, member, resume)
	requireDomainError(t, err, http.StatusConflict, "stale_query_cursor")
	assertIDs(query(member, input), a.ID)
}
