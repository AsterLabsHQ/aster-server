package store_test

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"testing"
	"time"

	"ones.local/backend/internal/store"
	"ones.local/backend/internal/testworld/openplatformfixture"
	"ones.local/backend/internal/testworld/workitemqueryfixture"
)

func TestCrossProjectRecordQueryOnPostgres(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	db := openProjectModelTestDB(t, ctx)
	repo := store.New(db)
	admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	member := store.Principal{TenantID: admin.TenantID, MemberID: "zhou"}
	viewer := store.Principal{TenantID: admin.TenantID, MemberID: "chen"}
	must(t, identityServiceForTest(repo).GrantTenantAdmin(ctx, admin.TenantID, admin.MemberID))

	createProject := func(name string, restricted bool) store.Project {
		t.Helper()
		space, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(admin), name)
		must(t, err)
		draft := sampleProjectDefinition()
		draft.Revision = 1
		if restricted {
			draft.Types[0].FieldBindings[1].ReadRoleIDs = []string{"qa"}
		}
		draft.Types[1].Visibility = "participants"
		draft, err = saveDefinitionFixtureDraft(ctx, repo, admin, space.ID, draft)
		must(t, err)
		release, err := publishDefinitionFixtureDraft(ctx, repo, admin, space.ID, draft.Revision)
		must(t, err)
		project, err := createProjectFromDefinition(ctx, repo, admin, store.CreateProjectInput{Name: name, SpaceID: space.ID}, release.Revision)
		must(t, err)
		return project
	}
	first := createProject("受限字段项目", true)
	second := createProject("公开字段项目", false)
	for _, project := range []store.Project{first, second} {
		role := "viewer"
		if project.ID == first.ID {
			role = "editor"
		}
		_, err := definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), project.ID, member.MemberID, role)
		must(t, err)
		_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), project.ID, viewer.MemberID, "viewer")
		must(t, err)
	}

	create := func(project store.Project, kind, title string, values map[string]json.RawMessage) store.Record {
		t.Helper()
		item, err := createRecordForTest(repo, ctx, admin, project.ID, store.CreateRecordInput{TypeID: kind, Title: title, Values: values}, "")
		must(t, err)
		return item
	}
	values := map[string]json.RawMessage{"evidence": json.RawMessage(`"proof"`)}
	firstKeep := create(first, "bug", "keep first", values)
	secondKeep := create(second, "bug", "keep second", values)
	create(second, "bug", "ignore search", nil)
	create(first, "requirement", "keep hidden", nil)
	archived := create(first, "bug", "keep archived", nil)
	_, err := setWorkItemArchived(repo, ctx, admin, first.ID, archived.ID, lifecycleFixtureRevision(t, repo, admin, first.ID, archived.ID), true)
	must(t, err)
	_, err = db.ExecContext(ctx, `UPDATE records SET created_at='2026-01-01T01:00:00Z' WHERE id IN ($1,$2)`, firstKeep.ID, secondKeep.ID)
	must(t, err)

	query := func(actor store.Principal, input workitemqueryfixture.CrossProjectRecordQueryInput) workitemqueryfixture.CrossProjectRecordQueryPage {
		t.Helper()
		result, err := queryRecordsAcrossProjects(repo, ctx, actor, input)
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
	_, err = queryRecordsAcrossProjects(repo, ctx, viewer, request)
	requireDomainError(t, err, http.StatusBadRequest, "invalid_cursor")
	_, err = queryRecordsAcrossProjects(repo, ctx, otherTenantAdmin(t, db), request)
	requireDomainError(t, err, http.StatusNotFound, "project_not_found")
	changed := request
	changed.Projects = slices.Clone(request.Projects)
	changed.Projects[0].Query.Search = "other"
	_, err = queryRecordsAcrossProjects(repo, ctx, member, changed)
	requireDomainError(t, err, http.StatusBadRequest, "invalid_cursor")
	changed.Projects = append(changed.Projects, changed.Projects[0])
	_, err = queryRecordsAcrossProjects(repo, ctx, member, changed)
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
	draft, err := definitionFixtureDraft(ctx, repo, admin, first.SpaceID)
	must(t, err)
	draft.Fields[1].Name = "第二版验证意见"
	draft, err = saveDefinitionFixtureDraft(ctx, repo, admin, first.SpaceID, draft)
	must(t, err)
	release, err := publishDefinitionFixtureDraft(ctx, repo, admin, first.SpaceID, draft.Revision)
	must(t, err)
	config, err := definitionServiceForTest(repo).Config(ctx, definitionActorForTest(admin), first.ID)
	must(t, err)
	_, err = publishDefinitionFixtureToProject(ctx, repo, admin, first.ID, config.Revision, release.Revision)
	must(t, err)
	_, err = queryRecordsAcrossProjects(repo, ctx, member, request)
	requireDomainError(t, err, http.StatusConflict, "stale_query_cursor")
	request.Cursor = query(member, workitemqueryfixture.CrossProjectRecordQueryInput{Projects: projects, Limit: 1}).NextCursor

	scopes := []string{store.ApplicationScopeProjectsRead, store.ApplicationScopeWorkItemsRead, store.ApplicationScopeWorkItemsWrite}
	definition, err := openPlatformTestService(repo).CreateApplication(ctx, openPlatformSubject(admin), admin.RequestID, openplatformfixture.CreateApplicationInput{Name: "跨项目读取应用", Scopes: scopes})
	must(t, err)
	installation, err := openPlatformTestService(repo).InstallApplication(ctx, openPlatformSubject(admin), admin.RequestID, openplatformfixture.InstallApplicationInput{ApplicationID: definition.ID, Scopes: scopes})
	must(t, err)
	_, err = openPlatformTestService(repo).SetApplicationProjectGrant(ctx, openPlatformSubject(admin), admin.RequestID, installation.Installation.ID, first.ID, "editor")
	must(t, err)
	_, err = openPlatformTestService(repo).SetApplicationProjectGrant(ctx, openPlatformSubject(admin), admin.RequestID, installation.Installation.ID, second.ID, "viewer")
	must(t, err)
	token, err := openPlatformTestService(repo).IssueApplicationToken(ctx, installation.ClientID, installation.ClientSecret, scopes)
	must(t, err)
	app, err := resolveOpenPlatformTestPrincipal(ctx, repo, token.AccessToken)
	must(t, err)
	_, err = queryRecordsAcrossProjects(repo, ctx, app, request)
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
	narrow, err := openPlatformTestService(repo).IssueApplicationToken(ctx, installation.ClientID, installation.ClientSecret, []string{store.ApplicationScopeProjectsRead})
	must(t, err)
	narrowApp, err := resolveOpenPlatformTestPrincipal(ctx, repo, narrow.AccessToken)
	must(t, err)
	_, err = queryRecordsAcrossProjects(repo, ctx, narrowApp, appRequest)
	requireDomainError(t, err, http.StatusForbidden, "insufficient_scope")
	must(t, openPlatformTestService(repo).RemoveApplicationProjectGrant(ctx, openPlatformSubject(admin), admin.RequestID, installation.Installation.ID, second.ID))
	_, err = queryRecordsAcrossProjects(repo, ctx, app, appRequest)
	requireDomainError(t, err, http.StatusNotFound, "project_not_found")
	must(t, definitionServiceForTest(repo).RemoveProjectMember(ctx, definitionActorForTest(admin), second.ID, member.MemberID))
	_, err = queryRecordsAcrossProjects(repo, ctx, member, request)
	requireDomainError(t, err, http.StatusNotFound, "project_not_found")

	// Resolve authorization before attempting to resolve any project-local criteria.
	_, err = queryRecordsAcrossProjects(repo, ctx, member, workitemqueryfixture.CrossProjectRecordQueryInput{Projects: []workitemqueryfixture.CrossRecordProjectQuery{
		{ProjectID: first.ID, Query: workitemqueryfixture.RecordQueryInput{TypeIDs: []string{"bug"}, Filter: &workitemqueryfixture.RecordQueryFilter{FieldID: "unknown", Operator: "is_set"}}},
		{ProjectID: second.ID},
	}})
	requireDomainError(t, err, http.StatusNotFound, "project_not_found")
}
