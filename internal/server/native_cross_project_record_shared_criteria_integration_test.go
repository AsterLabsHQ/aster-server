package server_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	definitionmodel "github.com/AsterLabsHQ/aster-server/internal/biz/definition/model"
	openplatformbiz "github.com/AsterLabsHQ/aster-server/internal/biz/openplatform"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/workitemqueryfixture"
)

func TestCrossProjectRecordSharedCriteriaOnPostgres(t *testing.T) {
	ctx := t.Context()
	repo := projectfixture.New(openViewIntegrationDB(t, ctx))
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	member := testworld.Actor{TenantID: admin.TenantID, MemberID: "zhou"}
	const analyst = "analyst"
	must(t, repo.BootstrapTenantAdmin(ctx, admin.TenantID, admin.MemberID))
	makeProject := func(suffix, flagKind, role string) definitionmodel.Project {
		t.Helper()
		space, err := repo.Definition.CreateSpace(ctx, definitionActorForAPITest(t, admin), "共享查询 "+suffix)
		must(t, err)
		config := configmodel.ProjectDefinition{Revision: 1,
			Types: []configmodel.ProjectWorkItemType{
				{ID: "ticket-" + suffix, Key: "ticket", Name: "发布任务", RoleIDs: []string{analyst},
					FieldBindings: []configmodel.ProjectFieldBinding{{FieldID: "state-" + suffix}, {FieldID: "points-" + suffix}, {FieldID: "score-" + suffix}, {FieldID: "private"},
						{FieldID: "flag-" + suffix}},
					VisibilityRules: []configmodel.WorkItemVisibilityRule{{ID: "private-participants", Name: "仅参与人", Match: "all", Participants: true,
						Conditions: []configmodel.WorkItemVisibilityCondition{{FieldID: "private", Operator: "equals", Value: json.RawMessage(`true`)}},
					}},
				},
				{ID: "note-" + suffix, Key: "note", Name: "发布备注", FieldBindings: []configmodel.ProjectFieldBinding{{FieldID: "state-" + suffix}}},
			},
			Roles: []configmodel.ProjectRoleDefinition{{ID: analyst, Key: analyst, Name: "分析员"}},
			Fields: []configmodel.ProjectField{
				{ID: "state-" + suffix, Key: "stage", Name: "发布状态", Kind: "select", Options: []configmodel.Option{
					{ID: "ready-" + suffix, Label: "发布就绪"}, {ID: "later-" + suffix, Label: "延期发布"},
				}},
				{ID: "points-" + suffix, Key: "points", Name: "点数", Kind: "number"},
				{ID: "score-" + suffix, Key: "score", Name: "公式点数", Kind: "formula", Formula: &configmodel.FormulaDefinition{
					ResultKind: "number", Expression: configmodel.FormulaExpression{Op: "field", FieldID: "points-" + suffix},
				}},
				{ID: "private", Key: "private", Name: "私密事项", Kind: "boolean"},
				{ID: "flag-" + suffix, Key: "flag", Name: "评审参考", Kind: flagKind},
			},
		}
		if flagKind == "text" {
			config.Types[0].FieldBindings[4].ReadRoleIDs = []string{analyst}
		}
		release := publishViewFixtureTemplate(t, repo, admin, space.ID, config)
		project, err := createViewFixtureProjectFromTemplate(ctx, repo, definitionActorForAPITest(t, admin), configmodel.CreateProjectInput{Name: "共享查询项目 " + suffix, SpaceID: space.ID}, release)
		must(t, err)
		_, err = repo.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, admin), project.ID, member.MemberID, role)
		must(t, err)
		return project
	}
	first, second := makeProject("eng", "text", "editor"), makeProject("ops", "number", "viewer")
	create := func(project definitionmodel.Project, suffix, kind, title, stage string, extra map[string]json.RawMessage, readable bool) workitemmodel.Record {
		t.Helper()
		values := map[string]json.RawMessage{"state-" + suffix: json.RawMessage(`"` + stage + `-` + suffix + `"`)}
		for id, value := range extra {
			values[id] = value
		}
		input := workitemmodel.CreateWorkItemInput{TypeID: kind + "-" + suffix, Title: title, Values: values}
		if readable {
			input.RoleAssignments = map[string][]string{analyst: {member.MemberID}}
		}
		row, err := createAPITestRecord(t, repo.WorkItems, ctx, admin, project.ID, input, "")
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
	query := func(actor testworld.Actor, input workitemqueryfixture.CrossProjectRecordQueryInput) workitemqueryfixture.CrossProjectRecordQueryPage {
		t.Helper()
		page, err := repo.WorkItemQuery.QueryRecordsAcrossProjects(ctx, viewFixtureWorkItemCaller(t, actor), input)
		must(t, err)
		return page
	}
	assertIDs := func(page workitemqueryfixture.CrossProjectRecordQueryPage, want ...string) {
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
	stage := &workitemqueryfixture.PortableFilter{FieldKey: "stage", FieldKind: "select", Operator: "eq", Value: json.RawMessage(`"发布就绪"`)}
	input := workitemqueryfixture.CrossProjectRecordQueryInput{Limit: 1, Projects: []workitemqueryfixture.CrossRecordProjectQuery{
		{ProjectID: first.ID, Query: workitemqueryfixture.RecordQueryInput{TypeIDs: []string{"ticket-eng"}, Search: " frontend ", Filter: &workitemqueryfixture.RecordQueryFilter{
			FieldID: "score-eng", Operator: "gte", Value: json.RawMessage(`5`),
		}}},
		{ProjectID: second.ID, Query: workitemqueryfixture.RecordQueryInput{Search: "deployment"}},
	}, Shared: &workitemqueryfixture.CrossProjectRecordSharedCriteria{TypeKeys: []string{"unused", "ticket"}, Search: " Ship ", Filter: stage}}
	start := query(member, input)
	if len(start.Items) != 1 || start.Items[0].ID != b.ID || start.NextCursor == "" || start.Items[0].CanEdit {
		t.Fatalf("first page did not apply shared and project-local criteria in order: %+v", start)
	}
	resume := input
	resume.Cursor = start.NextCursor
	resume.Shared = &workitemqueryfixture.CrossProjectRecordSharedCriteria{TypeKeys: []string{"ticket", "unused"}, Search: "Ship", Filter: stage}
	last := query(member, resume)
	assertIDs(last, a.ID)
	if !last.Items[0].CanEdit || string(last.Items[0].Values["score-eng"]) != `"8"` ||
		!slices.Equal(input.Shared.TypeKeys, []string{"unused", "ticket"}) || input.Shared.Search != " Ship " {
		t.Fatalf("normalized shared query mutated input or lost the formula project projection: %+v", last)
	}
	changed := resume
	changed.Shared = &workitemqueryfixture.CrossProjectRecordSharedCriteria{TypeKeys: []string{"ticket"}, Search: "Refine", Filter: stage}
	_, err := repo.WorkItemQuery.QueryRecordsAcrossProjects(ctx, viewFixtureWorkItemCaller(t, member), changed)
	requireDomainError(t, err, http.StatusBadRequest, "invalid_cursor")
	for _, bad := range []workitemqueryfixture.CrossProjectRecordSharedCriteria{
		{}, {Search: "   "}, {Search: strings.Repeat("查", 201)}, {TypeKeys: []string{"duplicate", "duplicate"}},
	} {
		invalidInput := input
		invalidInput.Shared = &bad
		_, err := repo.WorkItemQuery.QueryRecordsAcrossProjects(ctx, viewFixtureWorkItemCaller(t, member), invalidInput)
		requireDomainError(t, err, http.StatusBadRequest, "invalid_cross_project_record_query")
	}

	queryACL := func(actor testworld.Actor, filter *workitemqueryfixture.PortableFilter) workitemqueryfixture.CrossProjectRecordQueryPage {
		t.Helper()
		return query(actor, workitemqueryfixture.CrossProjectRecordQueryInput{Projects: []workitemqueryfixture.CrossRecordProjectQuery{{ProjectID: first.ID}, {ProjectID: second.ID}},
			Shared: &workitemqueryfixture.CrossProjectRecordSharedCriteria{Search: "ACL probe", Filter: filter}})
	}
	isEmpty := workitemqueryfixture.PortableFilter{FieldKey: "flag", FieldKind: "text", Operator: "is_empty"}
	unequal := workitemqueryfixture.PortableFilter{FieldKey: "flag", FieldKind: "text", Operator: "ne", Value: json.RawMessage(`"irrelevant"`)}
	assertIDs(queryACL(member, &isEmpty), empty.ID)
	assertIDs(queryACL(member, &unequal), present.ID)
	assertIDs(queryACL(admin, &unequal), present.ID, hidden.ID)
	assertIDs(queryACL(member, &workitemqueryfixture.PortableFilter{Any: []workitemqueryfixture.PortableFilter{isEmpty, *stage}}), empty.ID, wrongKind.ID)

	installation := installViewFixtureApp(t, repo, admin, first, "共享查询应用", "viewer", []string{openplatformbiz.ApplicationScopeWorkItemsRead})
	_, err = repo.OpenPlatform.PutApplicationProjectGrant(ctx, identityTestSubject(t, admin), admin.RequestID, installation.Installation.ID, second.ID, openplatformbiz.SetApplicationProjectGrantInput{Role: "viewer", AutomationAssign: false})
	must(t, err)
	app := issueViewFixtureApp(t, repo, installation, nil)
	assertIDs(queryACL(app, &isEmpty))
	_, err = repo.WorkItemQuery.QueryRecordsAcrossProjects(ctx, viewFixtureWorkItemCaller(t, app), resume)
	requireDomainError(t, err, http.StatusBadRequest, "invalid_cursor")
	appFirst := query(app, input)
	if len(appFirst.Items) != 1 || appFirst.Items[0].ID != b.ID || appFirst.NextCursor == "" {
		t.Fatalf("application lost portable option matching: %+v", appFirst)
	}
	appResume := input
	appResume.Cursor = appFirst.NextCursor
	assertIDs(query(app, appResume), a.ID)
	must(t, repo.OpenPlatform.RemoveApplicationProjectGrant(ctx, identityTestSubject(t, admin), admin.RequestID, installation.Installation.ID, second.ID))
	_, err = repo.WorkItemQuery.QueryRecordsAcrossProjects(ctx, viewFixtureWorkItemCaller(t, app), appResume)
	requireDomainError(t, err, http.StatusNotFound, "project_not_found")

	draft, err := viewFixtureCurrentDefinition(ctx, repo, definitionActorForAPITest(t, admin), second.ID)
	must(t, err)
	draft.Fields[0].Options[0].Label = "等待复核"
	release := publishViewFixtureTemplate(t, repo, admin, second.SpaceID, draft)
	_, err = publishViewFixtureTemplateToProject(t, ctx, repo, admin, second.ID, release)
	must(t, err)
	_, err = repo.WorkItemQuery.QueryRecordsAcrossProjects(ctx, viewFixtureWorkItemCaller(t, member), resume)
	requireDomainError(t, err, http.StatusConflict, "stale_query_cursor")
	assertIDs(query(member, input), a.ID)
}
