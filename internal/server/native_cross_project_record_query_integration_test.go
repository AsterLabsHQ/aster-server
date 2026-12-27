package server_test

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	definitionmodel "github.com/AsterLabsHQ/aster-server/internal/biz/definition/model"
	openplatformbiz "github.com/AsterLabsHQ/aster-server/internal/biz/openplatform"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/openplatformfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/workitemqueryfixture"
)

func TestCrossProjectRecordQueryOnPostgres(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	db := openViewIntegrationDB(t, ctx)
	repo := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	member := testworld.Actor{TenantID: admin.TenantID, MemberID: "zhou"}
	viewer := testworld.Actor{TenantID: admin.TenantID, MemberID: "chen"}
	must(t, repo.BootstrapTenantAdmin(ctx, admin.TenantID, admin.MemberID))

	createProject := func(name string, restricted bool) definitionmodel.Project {
		t.Helper()
		space, err := repo.Definition.CreateSpace(ctx, definitionActorForAPITest(t, admin), name)
		must(t, err)
		draft := projectfixture.SampleDefinition()
		draft.Revision = 1
		if restricted {
			draft.Types[0].FieldBindings[1].ReadRoleIDs = []string{"qa"}
		}
		draft.Types[1].Visibility = "participants"
		release := publishViewFixtureTemplate(t, repo, admin, space.ID, draft)
		project, err := createViewFixtureProjectFromTemplate(ctx, repo, definitionActorForAPITest(t, admin), configmodel.CreateProjectInput{Name: name, SpaceID: space.ID}, release)
		must(t, err)
		return project
	}
	first := createProject("受限字段项目", true)
	second := createProject("公开字段项目", false)
	for _, project := range []definitionmodel.Project{first, second} {
		role := "viewer"
		if project.ID == first.ID {
			role = "editor"
		}
		_, err := repo.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, admin), project.ID, member.MemberID, role)
		must(t, err)
		_, err = repo.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, admin), project.ID, viewer.MemberID, "viewer")
		must(t, err)
	}

	create := func(project definitionmodel.Project, kind, title string, values map[string]json.RawMessage) workitemmodel.Record {
		t.Helper()
		item, err := createAPITestRecord(t, repo.WorkItems, ctx, admin, project.ID, workitemmodel.CreateWorkItemInput{TypeID: kind, Title: title, Values: values}, "")
		must(t, err)
		return item
	}
	values := map[string]json.RawMessage{"evidence": json.RawMessage(`"proof"`)}
	firstKeep := create(first, "bug", "keep first", values)
	secondKeep := create(second, "bug", "keep second", values)
	create(second, "bug", "ignore search", nil)
	create(first, "requirement", "keep hidden", nil)
	archived := create(first, "bug", "keep archived", nil)
	_, err := repo.WorkItems.SetRecordArchived(ctx, workItemActorForAPITest(t, admin), first.ID, archived.ID, lifecycleFixtureRevision(t, repo, admin, first.ID, archived.ID), true)
	must(t, err)
	_, err = db.ExecContext(ctx, `UPDATE records SET created_at='2026-01-01T01:00:00Z' WHERE id IN ($1,$2)`, firstKeep.ID, secondKeep.ID)
	must(t, err)

	query := func(actor testworld.Actor, input workitemqueryfixture.CrossProjectRecordQueryInput) workitemqueryfixture.CrossProjectRecordQueryPage {
		t.Helper()
		result, err := repo.WorkItemQuery.QueryRecordsAcrossProjects(ctx, viewFixtureWorkItemCaller(t, actor), input)
		must(t, err)
		return result
	}
	projects := []workitemqueryfixture.CrossRecordProjectQuery{
		{ProjectID: second.ID, Query: workitemqueryfixture.RecordQueryInput{Search: "keep"}},
		{ProjectID: first.ID, Query: workitemqueryfixture.RecordQueryInput{Search: "keep"}},
	}
	request := workitemqueryfixture.CrossProjectRecordQueryInput{Projects: projects, Limit: 1}
	start := query(member, request)
	if len(start.Items) != 1 || start.NextCursor == "" || len(start.ProjectRevisions) != 2 {
		t.Fatalf("expected the first row and both project revisions: %+v", start)
	}
	request.Cursor = start.NextCursor
	request.Limit = 2
	request.Projects = []workitemqueryfixture.CrossRecordProjectQuery{projects[1], projects[0]}
	end := query(member, request)
	if len(end.Items) != 1 || end.NextCursor != "" {
		t.Fatalf("expected the last row despite reordered scope and page-size change: %+v", end)
	}
	want := []string{firstKeep.ID, secondKeep.ID}
	slices.Sort(want)
	slices.Reverse(want)
	rows := append(start.Items, end.Items...)
	if rows[0].ID != want[0] || rows[1].ID != want[1] {
		t.Fatalf("incorrect descending work item order at equal timestamps: %+v", rows)
	}
	for _, item := range rows {
		if item.ProjectID == first.ID {
			if item.ID != firstKeep.ID || item.Values["evidence"] != nil || !item.CanEdit {
				t.Fatalf("incorrect restricted projection or edit capability: %+v", item)
			}
		} else if item.ProjectID != second.ID || item.ID != secondKeep.ID || string(item.Values["evidence"]) != `"proof"` || item.CanEdit {
			t.Fatalf("incorrect public project data or edit capability: %+v", item)
		}
	}
	_, err = repo.WorkItemQuery.QueryRecordsAcrossProjects(ctx, viewFixtureWorkItemCaller(t, viewer), request)
	requireDomainError(t, err, http.StatusBadRequest, "invalid_cursor")
	_, err = repo.WorkItemQuery.QueryRecordsAcrossProjects(ctx, viewFixtureWorkItemCaller(t, otherTenantAdmin(t, db)), request)
	requireDomainError(t, err, http.StatusNotFound, "project_not_found")
	changed := request
	changed.Projects = slices.Clone(request.Projects)
	changed.Projects[0].Query.Search = "other"
	_, err = repo.WorkItemQuery.QueryRecordsAcrossProjects(ctx, viewFixtureWorkItemCaller(t, member), changed)
	requireDomainError(t, err, http.StatusBadRequest, "invalid_cursor")
	changed.Projects = append(changed.Projects, changed.Projects[0])
	_, err = repo.WorkItemQuery.QueryRecordsAcrossProjects(ctx, viewFixtureWorkItemCaller(t, member), changed)
	requireDomainError(t, err, http.StatusBadRequest, "invalid_cross_project_record_query")

	columns := []string{}
	filter := workitemqueryfixture.RecordQueryInput{TypeIDs: []string{"bug"}, FieldIDs: &columns, Filter: &workitemqueryfixture.RecordQueryFilter{
		FieldID: "evidence", Operator: "eq", Value: json.RawMessage(`"proof"`),
	}}
	result := query(member, workitemqueryfixture.CrossProjectRecordQueryInput{Projects: []workitemqueryfixture.CrossRecordProjectQuery{
		{ProjectID: first.ID, Query: filter}, {ProjectID: second.ID, Query: filter},
	}})
	if len(result.Items) != 1 || result.Items[0].ID != secondKeep.ID || len(result.Items[0].Values) != 0 {
		t.Fatalf("hidden value contributed to a filter or projection: %+v", result)
	}
	keep := workitemqueryfixture.RecordQueryFilter{Property: "title", Operator: "contains", Value: json.RawMessage(`"KEEP"`)}
	planned := workitemqueryfixture.RecordQueryFilter{Property: "due_date", Operator: "is_set"}
	for _, filter := range []workitemqueryfixture.RecordQueryFilter{keep, {Any: []workitemqueryfixture.RecordQueryFilter{planned, keep}}} {
		input := workitemqueryfixture.RecordQueryInput{Filter: &filter}
		result := query(member, workitemqueryfixture.CrossProjectRecordQueryInput{Projects: []workitemqueryfixture.CrossRecordProjectQuery{
			{ProjectID: first.ID, Query: input}, {ProjectID: second.ID, Query: input},
		}})
		if len(result.Items) != 2 || result.Items[0].ID != want[0] || result.Items[1].ID != want[1] || result.Items[0].StatusName == "" || result.Items[1].StatusCategory == "" {
			t.Fatalf("a filter by title returned %+v", result)
		}
	}
	draft, err := viewFixtureCurrentDefinition(ctx, repo, definitionActorForAPITest(t, admin), first.ID)
	must(t, err)
	draft.Fields[1].Name = "第二版验证意见"
	release := publishViewFixtureTemplate(t, repo, admin, first.SpaceID, draft)
	_, err = publishViewFixtureTemplateToProject(t, ctx, repo, admin, first.ID, release)
	must(t, err)
	_, err = repo.WorkItemQuery.QueryRecordsAcrossProjects(ctx, viewFixtureWorkItemCaller(t, member), request)
	requireDomainError(t, err, http.StatusConflict, "stale_query_cursor")
	request.Cursor = query(member, workitemqueryfixture.CrossProjectRecordQueryInput{Projects: projects, Limit: 1}).NextCursor

	scopes := []string{openplatformbiz.ApplicationScopeProjectsRead, openplatformbiz.ApplicationScopeWorkItemsRead, openplatformbiz.ApplicationScopeWorkItemsWrite}
	definition, err := repo.OpenPlatform.CreateApplication(ctx, identityTestSubject(t, admin), admin.RequestID, openplatformfixture.CreateApplicationInput{Name: "跨项目读取应用", Scopes: scopes})
	must(t, err)
	installation, err := repo.OpenPlatform.InstallApplication(ctx, identityTestSubject(t, admin), admin.RequestID, openplatformfixture.InstallApplicationInput{ApplicationID: definition.ID, Scopes: scopes})
	must(t, err)
	_, err = repo.OpenPlatform.PutApplicationProjectGrant(ctx, identityTestSubject(t, admin), admin.RequestID, installation.Installation.ID, first.ID, openplatformbiz.SetApplicationProjectGrantInput{Role: "editor", AutomationAssign: false})
	must(t, err)
	_, err = repo.OpenPlatform.PutApplicationProjectGrant(ctx, identityTestSubject(t, admin), admin.RequestID, installation.Installation.ID, second.ID, openplatformbiz.SetApplicationProjectGrantInput{Role: "viewer", AutomationAssign: false})
	must(t, err)
	token, err := repo.OpenPlatform.IssueApplicationToken(ctx, installation.Installation.TenantID, installation.ClientID, installation.ClientSecret, scopes)
	must(t, err)
	app, err := resolveSearchInstallation(repo, ctx, token.AccessToken)
	must(t, err)
	_, err = repo.WorkItemQuery.QueryRecordsAcrossProjects(ctx, viewFixtureWorkItemCaller(t, app), request)
	requireDomainError(t, err, http.StatusBadRequest, "invalid_cursor")
	firstAppPage := query(app, workitemqueryfixture.CrossProjectRecordQueryInput{Projects: projects, Limit: 1})
	if len(firstAppPage.Items) != 1 || firstAppPage.NextCursor == "" || firstAppPage.Items[0].ID != want[0] {
		t.Fatalf("application first page differs from the expected authorized order: %+v", firstAppPage)
	}
	appRequest := workitemqueryfixture.CrossProjectRecordQueryInput{Projects: projects, Limit: 1, Cursor: firstAppPage.NextCursor}
	secondAppPage := query(app, appRequest)
	if len(secondAppPage.Items) != 1 || secondAppPage.NextCursor != "" || secondAppPage.Items[0].ID != want[1] {
		t.Fatalf("application continuation returned the wrong row: %+v", secondAppPage)
	}
	for _, item := range append(firstAppPage.Items, secondAppPage.Items...) {
		if item.CanEdit != (item.ProjectID == first.ID) || (item.ProjectID == first.ID && item.Values["evidence"] != nil) {
			t.Fatalf("application gained unavailable write or field access: %+v", item)
		}
	}
	narrow, err := repo.OpenPlatform.IssueApplicationToken(ctx, installation.Installation.TenantID, installation.ClientID, installation.ClientSecret, []string{openplatformbiz.ApplicationScopeProjectsRead})
	must(t, err)
	narrowApp, err := resolveSearchInstallation(repo, ctx, narrow.AccessToken)
	must(t, err)
	_, err = repo.WorkItemQuery.QueryRecordsAcrossProjects(ctx, viewFixtureWorkItemCaller(t, narrowApp), appRequest)
	requireDomainError(t, err, http.StatusForbidden, "insufficient_scope")
	must(t, repo.OpenPlatform.RemoveApplicationProjectGrant(ctx, identityTestSubject(t, admin), admin.RequestID, installation.Installation.ID, second.ID))
	_, err = repo.WorkItemQuery.QueryRecordsAcrossProjects(ctx, viewFixtureWorkItemCaller(t, app), appRequest)
	requireDomainError(t, err, http.StatusNotFound, "project_not_found")
	must(t, repo.Definition.RemoveProjectMember(ctx, definitionActorForAPITest(t, admin), second.ID, member.MemberID))
	_, err = repo.WorkItemQuery.QueryRecordsAcrossProjects(ctx, viewFixtureWorkItemCaller(t, member), request)
	requireDomainError(t, err, http.StatusNotFound, "project_not_found")

	// Resolve authorization before attempting to resolve any project-local criteria.
	_, err = repo.WorkItemQuery.QueryRecordsAcrossProjects(ctx, viewFixtureWorkItemCaller(t, member), workitemqueryfixture.CrossProjectRecordQueryInput{Projects: []workitemqueryfixture.CrossRecordProjectQuery{
		{ProjectID: first.ID, Query: workitemqueryfixture.RecordQueryInput{TypeIDs: []string{"bug"}, Filter: &workitemqueryfixture.RecordQueryFilter{FieldID: "unknown", Operator: "is_set"}}},
		{ProjectID: second.ID},
	}})
	requireDomainError(t, err, http.StatusNotFound, "project_not_found")
}
