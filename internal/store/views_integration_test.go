package store_test

import (
	"database/sql"
	"net/http"
	"slices"
	"testing"

	"ones.local/backend/internal/store"
)

func exerciseSavedViews(t *testing.T, db *sql.DB, repo *store.Store, admin store.Principal) {
	t.Helper()
	ctx := t.Context()
	project, err := createProjectInOwnSpace(repo, ctx, admin, store.CreateProjectInput{Name: "已存视图验证", TemplateID: "software"})
	must(t, err)
	viewer := store.Principal{TenantID: admin.TenantID, MemberID: "zhou", RequestID: "views-viewer"}
	_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), project.ID, viewer.MemberID, "viewer")
	must(t, err)

	columns := []string{"__status", "requirement_priority", "__assignees"}
	input := store.ViewInput{
		Name: "评审看板", Visibility: "shared", Mode: "board", TypeID: "requirement",
		Search: "交付", StatusID: "review", Descending: true, Columns: &columns, GroupFieldID: "requirement_priority",
	}
	_, err = viewsServiceForTest(repo).CreateView(ctx, viewsActorForTest(viewer), project.ID, input)
	requireStatus(t, err, http.StatusForbidden)
	shared, err := viewsServiceForTest(repo).CreateView(ctx, viewsActorForTest(admin), project.ID, input)
	must(t, err)
	if shared.Revision != 1 || !shared.CanEdit || shared.Stale || shared.Columns == nil || !slices.Equal(*shared.Columns, columns) {
		t.Fatalf("unexpected newly created view: %+v", shared)
	}
	titleOnly := []string{}
	personal, err := viewsServiceForTest(repo).CreateView(ctx, viewsActorForTest(viewer), project.ID, store.ViewInput{
		Name: "只看我自己", Visibility: "private", Mode: "list", Columns: &titleOnly, AssigneeID: viewer.MemberID,
	})
	must(t, err)
	viewsReader := newTestViewsReader(t, db, repo)
	viewerViews, err := viewsReader.Views(ctx, viewer, project.ID)
	must(t, err)
	if len(viewerViews) != 2 || viewerViews[0].ID != personal.ID || !viewerViews[0].CanEdit ||
		viewerViews[0].Columns == nil || len(*viewerViews[0].Columns) != 0 ||
		viewerViews[1].ID != shared.ID || viewerViews[1].CanEdit {
		t.Fatalf("unexpected viewer projection: %+v", viewerViews)
	}
	adminViews, err := viewsReader.Views(ctx, admin, project.ID)
	must(t, err)
	if len(adminViews) != 1 || adminViews[0].ID != shared.ID {
		t.Fatalf("private view leaked to project admin: %+v", adminViews)
	}
	_, err = viewsReader.Views(ctx, store.Principal{TenantID: "another-tenant", MemberID: viewer.MemberID}, project.ID)
	requireStatus(t, err, http.StatusNotFound)
	_, err = viewsServiceForTest(repo).UpdateView(ctx, viewsActorForTest(admin), project.ID, personal.ID, store.ProjectViewEditInput{ViewInput: personal.ViewInput, Revision: personal.SettingsRevision})
	requireStatus(t, err, http.StatusNotFound)
	must(t, viewsServiceForTest(repo).DeleteView(ctx, viewsActorForTest(admin), project.ID, personal.ID, personal.LifecycleRevision))
	_, err = viewsServiceForTest(repo).UpdateView(ctx, viewsActorForTest(viewer), project.ID, shared.ID, store.ProjectViewEditInput{ViewInput: shared.ViewInput, Revision: shared.SettingsRevision})
	requireStatus(t, err, http.StatusForbidden)
	requireStatus(t, viewsServiceForTest(repo).DeleteView(ctx, viewsActorForTest(viewer), project.ID, shared.ID, shared.LifecycleRevision), http.StatusForbidden)

	invalid := input
	invalid.GroupFieldID = "requirement_acceptance"
	_, err = viewsServiceForTest(repo).CreateView(ctx, viewsActorForTest(admin), project.ID, invalid)
	requireStatus(t, err, http.StatusBadRequest)
	invalid = input
	invalid.TypeID, invalid.GroupFieldID, invalid.Columns = "", "", nil
	_, err = viewsServiceForTest(repo).CreateView(ctx, viewsActorForTest(admin), project.ID, invalid)
	requireStatus(t, err, http.StatusBadRequest)
	invalid = input
	invalid.AssigneeID = "chen"
	_, err = viewsServiceForTest(repo).CreateView(ctx, viewsActorForTest(admin), project.ID, invalid)
	requireStatus(t, err, http.StatusBadRequest)

	// A work item retains every status in the workflow it was created with.
	_, err = createRecordForTest(repo, ctx, admin, project.ID, store.CreateRecordInput{TypeID: "requirement", Title: "旧版待规划需求"}, "")
	must(t, err)
	requirementType := func(definition *store.ProjectDefinition) *store.ProjectWorkItemType {
		return &definition.Types[slices.IndexFunc(definition.Types, func(kind store.ProjectWorkItemType) bool { return kind.ID == "requirement" })]
	}
	_, err = editProjectDefinition(ctx, repo, admin, project.ID, func(definition *store.ProjectDefinition) {
		workflowID := requirementType(definition).DefaultWorkflowID
		for i := range definition.Workflows {
			if workflow := &definition.Workflows[i]; workflow.ID == workflowID {
				// Bridge around the removed status so every remaining status stays reachable.
				var into, out []string
				for _, edge := range workflow.Transitions {
					if edge.To == "review" {
						into = append(into, edge.From)
					}
					if edge.From == "review" {
						out = append(out, edge.To)
					}
				}
				workflow.Statuses = slices.DeleteFunc(workflow.Statuses, func(status store.WorkflowStatus) bool { return status.ID == "review" })
				workflow.Transitions = slices.DeleteFunc(workflow.Transitions, func(edge store.ProjectWorkflowTransition) bool {
					return edge.From == "review" || edge.To == "review"
				})
				for _, from := range into {
					for _, to := range out {
						if from != to && !slices.ContainsFunc(workflow.Transitions, func(edge store.ProjectWorkflowTransition) bool {
							return edge.From == from && edge.To == to
						}) {
							workflow.Transitions = append(workflow.Transitions, store.ProjectWorkflowTransition{From: from, To: to})
						}
					}
				}
			}
		}
	})
	must(t, err)
	adminViews, err = viewsReader.Views(ctx, admin, project.ID)
	must(t, err)
	if adminViews[0].Stale {
		t.Fatal("the historical workflow status stopped resolving")
	}
	edited := shared.ViewInput
	edited.Name = "团队评审看板"
	updated, err := viewsServiceForTest(repo).UpdateView(ctx, viewsActorForTest(admin), project.ID, shared.ID, store.ProjectViewEditInput{ViewInput: edited, Revision: shared.SettingsRevision})
	must(t, err)
	if updated.Revision != 2 || updated.Name != edited.Name {
		t.Fatalf("expected saved update: %+v", updated)
	}
	noOp, err := viewsServiceForTest(repo).UpdateView(ctx, viewsActorForTest(admin), project.ID, shared.ID, store.ProjectViewEditInput{ViewInput: updated.ViewInput, Revision: updated.SettingsRevision})
	must(t, err)
	if noOp.Revision != updated.Revision {
		t.Fatal("no-op update changed the revision")
	}
	requireStatus(t, viewsServiceForTest(repo).DeleteView(ctx, viewsActorForTest(admin), project.ID, shared.ID, unmatchedProjectViewLifecycleRevision), http.StatusConflict)

	_, err = editProjectDefinition(ctx, repo, admin, project.ID, func(definition *store.ProjectDefinition) {
		kind := requirementType(definition)
		kind.FieldBindings = slices.DeleteFunc(kind.FieldBindings, func(binding store.ProjectFieldBinding) bool {
			return binding.FieldID == "requirement_priority"
		})
	})
	// A definition change may not break a shared view that the current definition supports.
	requireDomainError(t, err, http.StatusConflict, "project_view_incompatible_with_definition")
	adminViews, err = viewsReader.Views(ctx, admin, project.ID)
	must(t, err)
	if adminViews[0].Stale {
		t.Fatal("a rejected definition change marked the view stale")
	}
	must(t, viewsServiceForTest(repo).DeleteView(ctx, viewsActorForTest(admin), project.ID, shared.ID, updated.LifecycleRevision))
	must(t, viewsServiceForTest(repo).DeleteView(ctx, viewsActorForTest(admin), project.ID, shared.ID, updated.LifecycleRevision))
	must(t, viewsServiceForTest(repo).DeleteView(ctx, viewsActorForTest(viewer), project.ID, personal.ID, personal.LifecycleRevision))
	viewerViews, err = viewsReader.Views(ctx, viewer, project.ID)
	must(t, err)
	if len(viewerViews) != 0 {
		t.Fatalf("deleted views still appear: %+v", viewerViews)
	}

	var count, linkedEvents int
	must(t, db.QueryRowContext(ctx, `SELECT count(*), count(*) FILTER (WHERE payload->'data'->>'viewId' = $3)
		FROM event_outbox WHERE tenant_id = $1 AND project_id = $2
		AND event_type IN ('project.view_created', 'project.view_updated', 'project.view_deleted')`,
		admin.TenantID, project.ID, shared.ID).Scan(&count, &linkedEvents))
	if count != 3 || linkedEvents != 3 {
		t.Fatalf("expected three shared view events and zero private events, got %d total / %d shared", count, linkedEvents)
	}
}

func TestSavedViewTypeRemovalPreservesAuthorizationOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := newDefinitionTestStore(db)
	viewsReader := newTestViewsReader(t, db, repo)
	admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	reader := store.Principal{TenantID: admin.TenantID, MemberID: "zhou"}
	outside := store.Principal{TenantID: admin.TenantID, MemberID: "lin"}
	formerAssignee := store.Principal{TenantID: admin.TenantID, MemberID: "chen"}
	members := []store.Principal{reader, outside, formerAssignee}
	space, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(admin), "视图历史类型范围")
	must(t, err)
	for _, actor := range members {
		_, err = definitionServiceForTest(repo).SetSpaceMember(ctx, definitionActorForTest(admin), space.ID, actor.MemberID, "member")
		must(t, err)
	}
	group, err := identityServiceForTest(repo).CreateTenantPermissionGroup(ctx, identitySubjectForTest(admin), admin.RequestID, store.CreateTenantPermissionGroupInput{
		Name: "历史类型读取组", MemberIDs: []string{reader.MemberID},
	})
	must(t, err)
	const removedTypeID = "sensitive"
	definitions := rollupFixture()
	definitions.Types = append(definitions.Types, store.ProjectWorkItemType{
		ID: removedTypeID, Key: removedTypeID, Name: "历史机密类型", Disabled: true, ReadGroupIDs: []string{group.ID},
	})
	release := publishDefinitionFixture(t, repo, admin, space.ID, definitions)
	project, err := createProjectFromDefinition(ctx, repo, admin, store.CreateProjectInput{
		Name: "回收类型前后的视图权限", SpaceID: space.ID}, release.Revision)
	must(t, err)
	for _, actor := range members {
		_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), project.ID, actor.MemberID, "viewer")
		must(t, err)
	}
	view, err := viewsServiceForTest(repo).CreateView(ctx, viewsActorForTest(admin), project.ID, store.ViewInput{
		Name: "历史排查", TypeID: removedTypeID, Visibility: "shared", Mode: "list", Search: "财务复盘",
		AssigneeID: formerAssignee.MemberID,
		Access: &store.ViewAccessSettings{Mode: "restricted", Grants: []store.ViewAccessGrant{
			{MemberID: reader.MemberID, Role: "viewer"}, {MemberID: outside.MemberID, Role: "viewer"},
		}},
	})
	must(t, err)
	untyped, err := viewsServiceForTest(repo).CreateView(ctx, viewsActorForTest(admin), project.ID, store.ViewInput{Name: "全部工作项", Visibility: "shared", Mode: "list"})
	must(t, err)
	assertVisibility := func(actor store.Principal, expected bool) {
		t.Helper()
		views, err := viewsReader.Views(ctx, actor, project.ID)
		must(t, err)
		if slices.ContainsFunc(views, func(item store.SavedView) bool { return item.ID == view.ID }) != expected ||
			!slices.ContainsFunc(views, func(item store.SavedView) bool { return item.ID == untyped.ID }) {
			t.Fatalf("unexpected views for %s: %+v", actor.MemberID, views)
		}
		detail, err := viewsReader.View(ctx, actor, project.ID, view.ID)
		if expected {
			must(t, err)
			if actor == admin && (!detail.Stale || !detail.CanEdit) {
				t.Fatalf("administrator lost stale repair access: %+v", detail)
			}
			return
		}
		requireDomainError(t, err, http.StatusNotFound, "view_not_found")
	}
	assertVisibility(reader, true)
	assertVisibility(outside, false)
	// Adoption permits already-stale views to remain so unrelated changes can
	// proceed. Removing an assignee is a normal way for a view to become stale.
	must(t, definitionServiceForTest(repo).RemoveProjectMember(ctx, definitionActorForTest(admin), project.ID, formerAssignee.MemberID))
	stale, err := viewsReader.View(ctx, reader, project.ID, view.ID)
	must(t, err)
	if !stale.Stale {
		t.Fatalf("removed assignee did not make the view stale: %+v", stale)
	}

	draft, err := definitionFixtureDraft(ctx, repo, admin, space.ID)
	must(t, err)
	draft.Types = slices.DeleteFunc(draft.Types, func(kind store.ProjectWorkItemType) bool { return kind.ID == removedTypeID })
	next := publishDefinitionFixture(t, repo, admin, space.ID, draft)
	config, err := definitionServiceForTest(repo).Config(ctx, definitionActorForTest(admin), project.ID)
	must(t, err)
	_, err = publishDefinitionFixtureToProject(ctx, repo, admin, project.ID, config.Revision, next.Revision)
	must(t, err)
	assertVisibility(reader, false)
	assertVisibility(outside, false)
	assertVisibility(admin, true)
	_, err = queryRecords(repo, ctx, reader, project.ID, store.RecordQueryInput{ViewID: view.ID})
	requireDomainError(t, err, http.StatusNotFound, "view_not_found")
	_, err = exportRecords(repo, ctx, reader, project.ID, recordExportInput{Query: &store.RecordQueryInput{ViewID: view.ID}})
	requireDomainError(t, err, http.StatusNotFound, "view_not_found")
}
