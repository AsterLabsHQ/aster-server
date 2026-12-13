package server_test

import (
	"net/http"
	"slices"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	identitybiz "github.com/AsterLabsHQ/aster-server/internal/biz/identity"
	workitemquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/workitem"
	viewsmodel "github.com/AsterLabsHQ/aster-server/internal/biz/views/model"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/identity"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestPrivateAndSharedSavedViewsOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openViewIntegrationDB(t, ctx)
	repo := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID, RequestID: "integration"}
	project, err := viewFixtureProject(t, repo, ctx, admin, configmodel.CreateProjectInput{Name: "已存视图验证", TemplateID: "software"})
	must(t, err)
	viewer := testworld.Actor{TenantID: admin.TenantID, MemberID: "zhou", RequestID: "views-viewer"}
	_, err = repo.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, admin), project.ID, viewer.MemberID, "viewer")
	must(t, err)

	columns := []string{"__status", "requirement_priority", "__assignees"}
	input := viewsmodel.ViewInput{
		Name: "评审看板", Visibility: "shared", Mode: "board", TypeID: "requirement",
		Search: "交付", StatusID: "review", Descending: true, Columns: &columns, GroupFieldID: "requirement_priority",
	}
	_, err = repo.Views.CreateView(ctx, viewFixtureActor(t, viewer), project.ID, input)
	requireViewStatus(t, err, http.StatusForbidden)
	shared, err := repo.Views.CreateView(ctx, viewFixtureActor(t, admin), project.ID, input)
	must(t, err)
	if shared.Revision != 1 || !shared.CanEdit || shared.Stale || shared.Columns == nil || !slices.Equal(*shared.Columns, columns) {
		t.Fatalf("unexpected newly created view: %+v", shared)
	}
	titleOnly := []string{}
	personal, err := repo.Views.CreateView(ctx, viewFixtureActor(t, viewer), project.ID, viewsmodel.ViewInput{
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
	foreign, err := repo.Identity.CreateTenant(ctx, identity.CreateTenantInput{
		Slug: "saved-views-foreign", Name: "Foreign organization", OwnerLogin: "foreign-owner", OwnerName: "Foreign owner",
	})
	must(t, err)
	_, err = viewsReader.Views(ctx, testworld.Actor{TenantID: foreign.TenantID, MemberID: foreign.MemberID}, project.ID)
	requireViewStatus(t, err, http.StatusNotFound)
	_, err = repo.Views.UpdateView(ctx, viewFixtureActor(t, admin), project.ID, personal.ID, viewsmodel.ProjectViewEditInput{ViewInput: personal.ViewInput, Revision: personal.SettingsRevision})
	requireViewStatus(t, err, http.StatusNotFound)
	must(t, repo.Views.DeleteView(ctx, viewFixtureActor(t, admin), project.ID, personal.ID, personal.LifecycleRevision))
	_, err = repo.Views.UpdateView(ctx, viewFixtureActor(t, viewer), project.ID, shared.ID, viewsmodel.ProjectViewEditInput{ViewInput: shared.ViewInput, Revision: shared.SettingsRevision})
	requireViewStatus(t, err, http.StatusForbidden)
	requireViewStatus(t, repo.Views.DeleteView(ctx, viewFixtureActor(t, viewer), project.ID, shared.ID, shared.LifecycleRevision), http.StatusForbidden)

	invalid := input
	invalid.GroupFieldID = "requirement_acceptance"
	_, err = repo.Views.CreateView(ctx, viewFixtureActor(t, admin), project.ID, invalid)
	requireViewStatus(t, err, http.StatusBadRequest)
	invalid = input
	invalid.TypeID, invalid.GroupFieldID, invalid.Columns = "", "", nil
	_, err = repo.Views.CreateView(ctx, viewFixtureActor(t, admin), project.ID, invalid)
	requireViewStatus(t, err, http.StatusBadRequest)
	invalid = input
	invalid.AssigneeID = "chen"
	_, err = repo.Views.CreateView(ctx, viewFixtureActor(t, admin), project.ID, invalid)
	requireViewStatus(t, err, http.StatusBadRequest)

	// A work item retains every status in the workflow it was created with.
	_, err = createAPITestRecord(t, repo.WorkItems, ctx, admin, project.ID, workitemmodel.CreateWorkItemInput{TypeID: "requirement", Title: "旧版待规划需求"}, "")
	must(t, err)
	requirementType := func(definition *configmodel.ProjectDefinition) *configmodel.ProjectWorkItemType {
		return &definition.Types[slices.IndexFunc(definition.Types, func(kind configmodel.ProjectWorkItemType) bool { return kind.ID == "requirement" })]
	}
	_, err = editViewFixtureDefinition(t, ctx, repo, admin, project.ID, func(definition *configmodel.ProjectDefinition) {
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
				workflow.Statuses = slices.DeleteFunc(workflow.Statuses, func(status configmodel.WorkflowStatus) bool { return status.ID == "review" })
				workflow.Transitions = slices.DeleteFunc(workflow.Transitions, func(edge configmodel.ProjectWorkflowTransition) bool {
					return edge.From == "review" || edge.To == "review"
				})
				for _, from := range into {
					for _, to := range out {
						if from != to && !slices.ContainsFunc(workflow.Transitions, func(edge configmodel.ProjectWorkflowTransition) bool {
							return edge.From == from && edge.To == to
						}) {
							workflow.Transitions = append(workflow.Transitions, configmodel.ProjectWorkflowTransition{From: from, To: to})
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
	updated, err := repo.Views.UpdateView(ctx, viewFixtureActor(t, admin), project.ID, shared.ID, viewsmodel.ProjectViewEditInput{ViewInput: edited, Revision: shared.SettingsRevision})
	must(t, err)
	if updated.Revision != 2 || updated.Name != edited.Name {
		t.Fatalf("expected saved update: %+v", updated)
	}
	noOp, err := repo.Views.UpdateView(ctx, viewFixtureActor(t, admin), project.ID, shared.ID, viewsmodel.ProjectViewEditInput{ViewInput: updated.ViewInput, Revision: updated.SettingsRevision})
	must(t, err)
	if noOp.Revision != updated.Revision {
		t.Fatal("no-op update changed the revision")
	}
	requireViewStatus(t, repo.Views.DeleteView(ctx, viewFixtureActor(t, admin), project.ID, shared.ID, unmatchedProjectViewLifecycleRevision), http.StatusConflict)

	_, err = editViewFixtureDefinition(t, ctx, repo, admin, project.ID, func(definition *configmodel.ProjectDefinition) {
		kind := requirementType(definition)
		kind.FieldBindings = slices.DeleteFunc(kind.FieldBindings, func(binding configmodel.ProjectFieldBinding) bool {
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
	must(t, repo.Views.DeleteView(ctx, viewFixtureActor(t, admin), project.ID, shared.ID, updated.LifecycleRevision))
	must(t, repo.Views.DeleteView(ctx, viewFixtureActor(t, admin), project.ID, shared.ID, updated.LifecycleRevision))
	must(t, repo.Views.DeleteView(ctx, viewFixtureActor(t, viewer), project.ID, personal.ID, personal.LifecycleRevision))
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
	db := openViewIntegrationDB(t, ctx)
	repo := projectfixture.New(db)
	viewsReader := newTestViewsReader(t, db, repo)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	reader := testworld.Actor{TenantID: admin.TenantID, MemberID: "zhou"}
	outside := testworld.Actor{TenantID: admin.TenantID, MemberID: "lin"}
	formerAssignee := testworld.Actor{TenantID: admin.TenantID, MemberID: "chen"}
	members := []testworld.Actor{reader, outside, formerAssignee}
	space, err := repo.Definition.CreateSpace(ctx, definitionActorForAPITest(t, admin), "视图历史类型范围")
	must(t, err)
	for _, actor := range members {
		_, err = repo.Definition.SetSpaceMember(ctx, definitionActorForAPITest(t, admin), space.ID, actor.MemberID, "member")
		must(t, err)
	}
	group, err := repo.Identity.CreateTenantPermissionGroup(ctx, identityTestSubject(t, admin), admin.RequestID, identitybiz.CreateTenantPermissionGroupInput{
		Name: "历史类型读取组", MemberIDs: []string{reader.MemberID},
	})
	must(t, err)
	const removedTypeID = "sensitive"
	definitions := viewFixtureRollupDefinition()
	definitions.Types = append(definitions.Types, configmodel.ProjectWorkItemType{
		ID: removedTypeID, Key: removedTypeID, Name: "历史机密类型", Disabled: true, ReadGroupIDs: []string{group.ID},
	})
	release := publishViewFixtureTemplate(t, repo, admin, space.ID, definitions)
	project, err := createViewFixtureProjectFromTemplate(ctx, repo, definitionActorForAPITest(t, admin), configmodel.CreateProjectInput{
		Name: "回收类型前后的视图权限", SpaceID: space.ID}, release)
	must(t, err)
	for _, actor := range members {
		_, err = repo.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, admin), project.ID, actor.MemberID, "viewer")
		must(t, err)
	}
	view, err := repo.Views.CreateView(ctx, viewFixtureActor(t, admin), project.ID, viewsmodel.ViewInput{
		Name: "历史排查", TypeID: removedTypeID, Visibility: "shared", Mode: "list", Search: "财务复盘",
		AssigneeID: formerAssignee.MemberID,
		Access: &viewsmodel.ViewAccessSettings{Mode: "restricted", Grants: []viewsmodel.ViewAccessGrant{
			{MemberID: reader.MemberID, Role: "viewer"}, {MemberID: outside.MemberID, Role: "viewer"},
		}},
	})
	must(t, err)
	untyped, err := repo.Views.CreateView(ctx, viewFixtureActor(t, admin), project.ID, viewsmodel.ViewInput{Name: "全部工作项", Visibility: "shared", Mode: "list"})
	must(t, err)
	assertVisibility := func(actor testworld.Actor, expected bool) {
		t.Helper()
		views, err := viewsReader.Views(ctx, actor, project.ID)
		must(t, err)
		if slices.ContainsFunc(views, func(item viewsmodel.SavedView) bool { return item.ID == view.ID }) != expected ||
			!slices.ContainsFunc(views, func(item viewsmodel.SavedView) bool { return item.ID == untyped.ID }) {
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
	must(t, repo.Definition.RemoveProjectMember(ctx, definitionActorForAPITest(t, admin), project.ID, formerAssignee.MemberID))
	stale, err := viewsReader.View(ctx, reader, project.ID, view.ID)
	must(t, err)
	if !stale.Stale {
		t.Fatalf("removed assignee did not make the view stale: %+v", stale)
	}

	draft, err := viewFixtureCurrentDefinition(ctx, repo, definitionActorForAPITest(t, admin), project.ID)
	must(t, err)
	draft.Types = slices.DeleteFunc(draft.Types, func(kind configmodel.ProjectWorkItemType) bool { return kind.ID == removedTypeID })
	next := publishViewFixtureTemplate(t, repo, admin, space.ID, draft)
	_, err = publishViewFixtureTemplateToProject(t, ctx, repo, admin, project.ID, next)
	must(t, err)
	assertVisibility(reader, false)
	assertVisibility(outside, false)
	assertVisibility(admin, true)
	_, err = repo.WorkItemQuery.QueryRecords(ctx, viewFixtureWorkItemCaller(t, reader), project.ID, workitemquery.RecordQueryInput{ViewID: view.ID})
	requireDomainError(t, err, http.StatusNotFound, "view_not_found")
	_, err = repo.WorkItemQuery.ExportRecords(ctx, viewFixtureWorkItemCaller(t, reader), project.ID, workitemquery.RecordExportInput{Query: &workitemquery.RecordQueryInput{ViewID: view.ID}})
	requireDomainError(t, err, http.StatusNotFound, "view_not_found")
}
