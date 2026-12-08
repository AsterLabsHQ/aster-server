package store_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"

	"ones.local/backend/internal/store"
)

func TestProjectViewAccessOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := newDefinitionTestStore(db)
	admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	collaborator := store.Principal{TenantID: admin.TenantID, MemberID: "zhou"}
	reader := store.Principal{TenantID: admin.TenantID, MemberID: "lin"}
	outside := store.Principal{TenantID: admin.TenantID, MemberID: "chen"}
	space, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(admin), "视图访问控制验收")
	must(t, err)
	for _, actor := range []store.Principal{collaborator, reader, outside} {
		_, err := definitionServiceForTest(repo).SetSpaceMember(ctx, definitionActorForTest(admin), space.ID, actor.MemberID, "member")
		must(t, err)
	}
	group, err := identityServiceForTest(repo).CreateTenantPermissionGroup(ctx, identitySubjectForTest(admin), admin.RequestID, store.CreateTenantPermissionGroupInput{
		Name: "财务工作项的类型权限组", MemberIDs: []string{reader.MemberID},
	})
	must(t, err)
	definitions := rollupFixture()
	definitions.Types = append(definitions.Types, store.ProjectWorkItemType{ID: "sensitive", Key: "sensitive", Name: "机密类型", ReadGroupIDs: []string{group.ID}})
	release := publishDefinitionFixture(t, repo, admin, space.ID, definitions)
	project, err := createProjectFromDefinition(ctx, repo, admin, store.CreateProjectInput{Name: "共享视图访问", SpaceID: space.ID}, release.Revision)
	must(t, err)
	_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), project.ID, collaborator.MemberID, "viewer")
	must(t, err)
	for _, actor := range []store.Principal{reader, outside} {
		_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), project.ID, actor.MemberID, "editor")
		must(t, err)
	}
	create := func(title string, assignees ...string) store.Record {
		t.Helper()
		record, err := createRecordForTest(repo, ctx, admin, project.ID, store.CreateRecordInput{TypeID: "gate", Title: title, AssigneeIDs: assignees}, "")
		must(t, err)
		return record
	}
	first := create("可见评审一", collaborator.MemberID, reader.MemberID)
	second := create("可见评审二", collaborator.MemberID, reader.MemberID)
	private := create("受工作项访问限制")
	candidate := create("协作者可加入的记录", collaborator.MemberID)
	unselected := create("协作者没有权限加入的记录")
	selected := []string{first.ID, second.ID, private.ID}
	settings := store.ViewAccessSettings{Mode: "restricted", Grants: []store.ViewAccessGrant{
		{MemberID: collaborator.MemberID, Role: "collaborator"}, {MemberID: reader.MemberID, Role: "viewer"},
	}}
	input := store.ViewInput{Name: "指定人员评审", TypeID: "gate", Visibility: "shared", Mode: "list", Scope: "fixed", RecordIDs: &selected, Access: &settings}
	invalidInput := input
	invalidInput.Access = &store.ViewAccessSettings{Mode: "restricted", Grants: []store.ViewAccessGrant{{MemberID: "fang", Role: "viewer"}}}
	_, err = viewsServiceForTest(repo).CreateView(ctx, viewsActorForTest(admin), project.ID, invalidInput)
	requireStatus(t, err, http.StatusBadRequest)
	viewsReader := newTestViewsReader(t, db, repo)
	views, err := viewsReader.Views(ctx, admin, project.ID)
	must(t, err)
	if len(views) != 0 {
		t.Fatal("failed restricted create left a shared view")
	}
	view, err := viewsServiceForTest(repo).CreateView(ctx, viewsActorForTest(admin), project.ID, input)
	must(t, err)
	if view.AccessMode != "restricted" || !view.CanEdit || !view.CanDelete || !view.CanManageAccess || view.Access != nil {
		t.Fatalf("invalid admin view response: %+v", view)
	}
	config, err := definitionServiceForTest(repo).Config(ctx, definitionActorForTest(admin), project.ID)
	must(t, err)
	const moduleID = "review-queue"
	config.Modules = append(config.Modules, store.Module{ID: moduleID, TypeID: "gate", Name: "评审入口", DefaultViewID: view.ID})
	_, err = definitionServiceForTest(repo).PublishConfig(ctx, definitionActorForTest(admin), project.ID, projectContent(config))
	must(t, err)
	assertModule := func(actor store.Principal, expected bool) {
		t.Helper()
		workspace, err := readWorkItemWorkspace(repo, ctx, actor, project.ID)
		must(t, err)
		present := slices.ContainsFunc(workspace.Modules, func(module store.Module) bool {
			return module.ID == moduleID || module.DefaultViewID == view.ID
		})
		if present != expected {
			t.Fatalf("module with a restricted default for %s: present = %t, want %t", actor.MemberID, present, expected)
		}
	}
	assertModule(collaborator, true)
	readView := func(actor store.Principal) store.SavedView {
		t.Helper()
		response, err := viewsReader.View(ctx, actor, project.ID, view.ID)
		must(t, err)
		return response
	}
	assertHidden := func(actor store.Principal) {
		t.Helper()
		assertModule(actor, false)
		views, err := viewsReader.Views(ctx, actor, project.ID)
		must(t, err)
		if slices.ContainsFunc(views, func(v store.SavedView) bool { return v.ID == view.ID }) {
			t.Fatalf("view metadata exposed to %s", actor.MemberID)
		}
		_, err = viewsReader.View(ctx, actor, project.ID, view.ID)
		requireDomainError(t, err, http.StatusNotFound, "view_not_found")
		_, err = queryRecords(repo, ctx, actor, project.ID, store.RecordQueryInput{ViewID: view.ID})
		requireDomainError(t, err, http.StatusNotFound, "view_not_found")
		_, err = exportRecords(repo, ctx, actor, project.ID, recordExportInput{Query: &store.RecordQueryInput{ViewID: view.ID}})
		requireDomainError(t, err, http.StatusNotFound, "view_not_found")
	}
	assertHidden(outside)
	editable, readable := readView(collaborator), readView(reader)
	if !editable.CanEdit || editable.CanDelete || editable.CanManageAccess || readable.CanEdit || readable.CanDelete || readable.CanManageAccess {
		t.Fatalf("incorrect delegated capabilities: %v / %v", editable, readable)
	}
	encoded, err := json.Marshal(editable)
	must(t, err)
	if strings.Contains(string(encoded), `"grants"`) || strings.Contains(string(encoded), reader.MemberID) || strings.Contains(string(encoded), `"recordIds"`) {
		t.Fatalf("view metadata exposes raw grants or members: %s", encoded)
	}
	_, err = viewsServiceForTest(repo).ProjectViewAccess(ctx, viewsActorForTest(collaborator), project.ID, view.ID)
	requireStatus(t, err, http.StatusForbidden)
	_, err = viewsServiceForTest(repo).UpdateProjectViewAccess(ctx, viewsActorForTest(collaborator), project.ID, view.ID,
		store.ViewAccessInput{Revision: 1, ViewAccessSettings: store.ViewAccessSettings{Mode: "project", Grants: []store.ViewAccessGrant{}}})
	requireStatus(t, err, http.StatusForbidden)
	requireStatus(t, viewsServiceForTest(repo).DeleteView(ctx, viewsActorForTest(collaborator), project.ID, view.ID, unmatchedProjectViewLifecycleRevision), http.StatusForbidden)

	operation := store.FixedViewMembershipInput{Revision: editable.MembershipRevision, AddRecordIDs: []string{unselected.ID}}
	_, err = viewsServiceForTest(repo).UpdateFixedViewMembership(ctx, viewsActorForTest(collaborator), project.ID, view.ID, operation)
	requireDomainError(t, err, http.StatusForbidden, "fixed_view_add_authority_required")
	operation.AddRecordIDs = []string{candidate.ID}
	_, err = viewsServiceForTest(repo).UpdateFixedViewMembership(ctx, viewsActorForTest(reader), project.ID, view.ID, operation)
	requireStatus(t, err, http.StatusForbidden)
	changed := editable.ViewInput
	changed.Name = "已由协作者维护"
	updated, err := viewsServiceForTest(repo).UpdateView(ctx, viewsActorForTest(collaborator), project.ID, view.ID, store.ProjectViewEditInput{ViewInput: changed, Revision: editable.SettingsRevision})
	must(t, err)
	if updated.Revision != 2 || updated.Name != changed.Name || updated.AccessMode != "restricted" {
		t.Fatalf("delegated settings update lost restricted access: %+v", updated)
	}
	operation.Revision = updated.MembershipRevision
	_, err = viewsServiceForTest(repo).UpdateFixedViewMembership(ctx, viewsActorForTest(collaborator), project.ID, view.ID, operation)
	requireDomainError(t, err, http.StatusForbidden, "fixed_view_add_authority_required")
	adminView := readView(admin)
	operation.Revision = adminView.MembershipRevision
	addedByAdmin, err := viewsServiceForTest(repo).UpdateFixedViewMembership(ctx, viewsActorForTest(admin), project.ID, view.ID, operation)
	must(t, err)
	added := readView(collaborator)
	if addedByAdmin.Revision != 3 || added.MembershipRevision == updated.MembershipRevision || !added.CanEdit || added.CanManageAccess || added.CanAddFixedMembers {
		t.Fatalf("incorrect fixed membership response: %+v", added)
	}
	list := store.RecordQueryInput{ViewID: view.ID, Sort: "created_asc"}
	page, err := queryRecords(repo, ctx, collaborator, project.ID, list)
	must(t, err)
	got := make([]string, 0, len(page.Items))
	for _, item := range page.Items {
		got = append(got, item.ID)
	}
	if !slices.Equal(got, []string{first.ID, second.ID, candidate.ID}) {
		t.Fatalf("view delegation changed underlying record authorization: %v", got)
	}
	list.Limit = 1
	firstPage, err := queryRecords(repo, ctx, collaborator, project.ID, list)
	must(t, err)
	if firstPage.NextCursor == "" {
		t.Fatal("expected a cursor for the restricted view")
	}
	list.Cursor = firstPage.NextCursor
	newPolicy := store.ViewAccessInput{Revision: 3, ViewAccessSettings: store.ViewAccessSettings{Mode: "project", Grants: settings.Grants}}
	_, err = db.ExecContext(ctx, `ALTER TABLE event_outbox ADD CONSTRAINT test_project_view_access_event CHECK (event_type <> 'project.view_updated') NOT VALID`)
	must(t, err)
	if _, err := viewsServiceForTest(repo).UpdateProjectViewAccess(ctx, viewsActorForTest(admin), project.ID, view.ID, newPolicy); err == nil {
		t.Fatal("permission change bypassed the failed audit event")
	}
	assertHidden(outside)
	prior, err := viewsServiceForTest(repo).ProjectViewAccess(ctx, viewsActorForTest(admin), project.ID, view.ID)
	must(t, err)
	if prior.Revision != 3 || prior.Mode != "restricted" || len(prior.Grants) != 2 {
		t.Fatalf("permission event failure leaked a mode or revision change: %+v", prior)
	}
	_, err = db.ExecContext(ctx, `ALTER TABLE event_outbox DROP CONSTRAINT test_project_view_access_event`)
	must(t, err)
	public, err := viewsServiceForTest(repo).UpdateProjectViewAccess(ctx, viewsActorForTest(admin), project.ID, view.ID, newPolicy)
	must(t, err)
	if public.Revision != 4 || !readView(collaborator).CanEdit || readView(outside).CanEdit {
		t.Fatalf("project-wide read with delegated edit did not persist: %+v", public)
	}
	assertModule(outside, true)
	_, err = queryRecords(repo, ctx, collaborator, project.ID, list)
	requireDomainError(t, err, http.StatusConflict, "stale_query_cursor")
	changedPolicy := store.ViewAccessInput{Revision: public.Revision, ViewAccessSettings: store.ViewAccessSettings{
		Mode: "restricted", Grants: []store.ViewAccessGrant{{MemberID: outside.MemberID, Role: "viewer"}},
	}}
	restricted, err := viewsServiceForTest(repo).UpdateProjectViewAccess(ctx, viewsActorForTest(admin), project.ID, view.ID, changedPolicy)
	must(t, err)
	assertHidden(collaborator)
	changedPolicy.Revision = restricted.Revision
	noOp, err := viewsServiceForTest(repo).UpdateProjectViewAccess(ctx, viewsActorForTest(admin), project.ID, view.ID, changedPolicy)
	must(t, err)
	if noOp.Revision != restricted.Revision {
		t.Fatalf("same grant policy advanced revision: %+v", noOp)
	}
	must(t, definitionServiceForTest(repo).RemoveProjectMember(ctx, definitionActorForTest(admin), project.ID, outside.MemberID))
	_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), project.ID, outside.MemberID, "editor")
	must(t, err)
	assertHidden(outside)
	state, err := viewsServiceForTest(repo).ProjectViewAccess(ctx, viewsActorForTest(admin), project.ID, view.ID)
	must(t, err)
	if len(state.Grants) != 0 || state.Mode != "restricted" {
		t.Fatalf("rejoining unexpectedly restored a prior grant: %+v", state)
	}
	var exposedEvents int
	must(t, db.QueryRowContext(ctx, `SELECT count(*) FROM event_outbox WHERE tenant_id=$1 AND project_id=$2
		AND payload->'resource'->>'id'=$3 AND (customer_visible OR (payload->'data') <> jsonb_build_object('viewId',$3::text))`,
		admin.TenantID, project.ID, view.ID).Scan(&exposedEvents))
	if exposedEvents != 0 {
		t.Fatalf("shared view audit exposed IDs or permission details in %d events", exposedEvents)
	}

	typeGate, err := viewsServiceForTest(repo).CreateView(ctx, viewsActorForTest(admin), project.ID, store.ViewInput{Name: "固定类型隔离", Visibility: "shared", TypeID: "sensitive", Mode: "list",
		Access: &store.ViewAccessSettings{Mode: "restricted", Grants: []store.ViewAccessGrant{{MemberID: collaborator.MemberID, Role: "collaborator"}}},
	})
	must(t, err)
	_, err = viewsReader.View(ctx, collaborator, project.ID, typeGate.ID)
	requireDomainError(t, err, http.StatusNotFound, "view_not_found")
}
