package store_test

import (
	"context"
	"net/http"
	"testing"
	"time"

	"ones.local/backend/internal/store"
)

func TestProjectCrossSpaceFieldBindingsOnPostgres(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 40*time.Second)
	defer cancel()
	db := openProjectModelTestDB(t, ctx)
	repo := store.CrossSpaceStoreForTest(db)
	crossSpace := store.CrossSpaceServiceForTest(repo)
	admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	editor := store.Principal{TenantID: admin.TenantID, MemberID: "zhou"}
	space, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(admin), "跨空间字段来源")
	must(t, err)
	peer := createLinkTestProject(t, repo, admin, "跨空间字段目标")
	draft := sampleProjectDefinition()
	draft.Revision = 1
	draft.Types[0].CrossSpaceFields = []store.ProjectCrossSpaceFieldDefinition{
		{ID: "upstream", Name: "上游工作", Contexts: []string{"detail", "create"}, RequiredOnCreate: true, WorkflowIDs: []string{"regular"}},
		{ID: "downstream", Name: "交付工作", Contexts: []string{"detail"}, WorkflowIDs: []string{"regular"}},
		{ID: "any-flow", Name: "通用工作", Contexts: []string{"create"}},
	}
	draft, err = saveDefinitionFixtureDraft(ctx, repo, admin, space.ID, draft)
	must(t, err)
	release, err := publishDefinitionFixtureDraft(ctx, repo, admin, space.ID, draft.Revision)
	must(t, err)
	project, err := createProjectFromDefinition(ctx, repo, admin, store.CreateProjectInput{Name: "使用关联字段", SpaceID: space.ID}, release.Revision)
	must(t, err)
	other, err := createProjectFromDefinition(ctx, repo, admin, store.CreateProjectInput{Name: "独立项目映射", SpaceID: space.ID}, release.Revision)
	must(t, err)
	_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), project.ID, editor.MemberID, "editor")
	must(t, err)
	_, err = crossSpace.ProjectCrossSpaceFieldBindings(ctx, store.CrossSpaceActorForTest(editor), project.ID)
	requireDomainError(t, err, http.StatusForbidden, "project_admin_required")

	limit := 1
	input := store.CreateCrossSpaceRelationInput{Name: "交付对象", ReverseName: "来源对象", TargetMax: &limit,
		Source: store.CrossSpaceRelationEndpoint{SpaceID: peer.SpaceID, ProjectID: peer.ID, TypeID: "requirement"},
		Target: store.CrossSpaceRelationEndpoint{SpaceID: space.ID, ProjectID: project.ID, TypeID: "bug", WorkflowIDs: []string{"regular"}},
	}
	relation, err := crossSpace.CreateCrossSpaceRelation(ctx, store.CrossSpaceActorForTest(admin), peer.SpaceID, input)
	must(t, err)
	// The other project in the space needs its own relation: an endpoint applies to one project.
	otherInput := input
	otherInput.Name, otherInput.ReverseName = "其他项目交付对象", "其他项目来源对象"
	otherInput.Target.ProjectID = other.ID
	otherRelation, err := crossSpace.CreateCrossSpaceRelation(ctx, store.CrossSpaceActorForTest(admin), peer.SpaceID, otherInput)
	must(t, err)
	otherRelation, err = crossSpace.AcceptCrossSpaceRelation(ctx, store.CrossSpaceActorForTest(admin), space.ID, otherRelation.ID, otherRelation.Revision)
	must(t, err)
	makeBinding := func(field string) store.ProjectCrossSpaceFieldBinding {
		return store.ProjectCrossSpaceFieldBinding{TypeID: "bug", FieldID: field, RelationID: relation.ID}
	}
	save := func(revision int64, bindings ...store.ProjectCrossSpaceFieldBinding) (store.ProjectCrossSpaceFieldBindings, error) {
		return crossSpace.ReplaceProjectCrossSpaceFieldBindings(ctx, store.CrossSpaceActorForTest(admin), project.ID,
			store.ReplaceProjectCrossSpaceFieldBindingsInput{ExpectedRevision: revision, Bindings: bindings})
	}
	_, err = save(0, makeBinding("upstream"))
	requireDomainError(t, err, http.StatusBadRequest, "invalid_cross_space_field_binding")
	relation, err = crossSpace.AcceptCrossSpaceRelation(ctx, store.CrossSpaceActorForTest(admin), space.ID, relation.ID, relation.Revision)
	must(t, err)
	options, err := crossSpace.ProjectCrossSpaceFieldBindings(ctx, store.CrossSpaceActorForTest(admin), project.ID)
	must(t, err)
	if len(options.Fields) != 3 || len(options.Options) != 2 || options.Options[0].Name != input.ReverseName ||
		options.Options[0].Max == nil || *options.Options[0].Max != limit {
		t.Fatalf("unexpected available grants: %+v", options)
	}
	_, err = save(0, makeBinding("any-flow"))
	requireDomainError(t, err, http.StatusBadRequest, "invalid_cross_space_field_binding")
	_, err = save(0, makeBinding("upstream"), makeBinding("downstream"))
	requireDomainError(t, err, http.StatusBadRequest, "invalid_cross_space_field_binding")
	saved, err := save(0, makeBinding("upstream"))
	must(t, err)
	if len(saved.Bindings) != 1 || saved.Bindings[0] != makeBinding("upstream") || saved.Revision != 1 {
		t.Fatalf("unexpected saved binding: %+v", saved)
	}
	unchanged, err := save(saved.Revision, makeBinding("upstream"))
	must(t, err)
	if unchanged.Revision != saved.Revision {
		t.Fatalf("no-op mapping update increments revision: %+v", unchanged)
	}
	_, err = save(0, makeBinding("downstream"))
	requireDomainError(t, err, http.StatusConflict, "stale_cross_space_field_bindings_revision")
	separate, err := crossSpace.ProjectCrossSpaceFieldBindings(ctx, store.CrossSpaceActorForTest(admin), other.ID)
	must(t, err)
	if separate.Revision != 0 || len(separate.Bindings) != 0 {
		t.Fatalf("mapping leaked between projects: %+v", separate)
	}

	draft.Types[0].CrossSpaceFields[0].WorkflowIDs = nil
	broadened := publishDefinitionFixture(t, repo, admin, space.ID, draft)
	preview, err := previewDefinitionFixturePublication(ctx, repo, admin, project.ID, broadened.Revision)
	must(t, err)
	if len(preview.Issues) != 1 || preview.Issues[0].Code != "cross_space_field_binding_incompatible" {
		t.Fatalf("workflow broadening did not block incompatible grant: %+v", preview)
	}
	_, err = publishDefinitionFixtureToProject(ctx, repo, admin, project.ID, saved.ConfigRevision, broadened.Revision)
	requireDomainError(t, err, http.StatusConflict, "cross_space_field_binding_incompatible")

	draft, err = definitionFixtureDraft(ctx, repo, admin, space.ID)
	must(t, err)
	draft.Types[0].CrossSpaceFields = draft.Types[0].CrossSpaceFields[1:]
	withoutField := publishDefinitionFixture(t, repo, admin, space.ID, draft)
	adopted, err := publishDefinitionFixtureToProject(ctx, repo, admin, project.ID, saved.ConfigRevision, withoutField.Revision)
	must(t, err)
	current, err := crossSpace.ProjectCrossSpaceFieldBindings(ctx, store.CrossSpaceActorForTest(admin), project.ID)
	must(t, err)
	if len(current.Bindings) != 0 || current.Revision != saved.Revision+1 || current.ConfigRevision != adopted.Revision {
		t.Fatalf("removed field left a reusable stale binding: %+v", current)
	}
	var internalEvents, externalEvents int
	must(t, db.QueryRowContext(ctx, `SELECT count(*), count(*) FILTER (WHERE customer_visible) FROM event_outbox
		WHERE tenant_id = $1 AND project_id = $2 AND event_type = 'project.cross_space_field_bindings_updated'`, admin.TenantID, project.ID).Scan(&internalEvents, &externalEvents))
	if internalEvents != 2 || externalEvents != 0 {
		t.Fatalf("mapping events internal=%d external=%d", internalEvents, externalEvents)
	}

	overlap, finishOverlap := context.WithTimeout(ctx, 5*time.Second)
	defer finishOverlap()
	revocation, err := db.BeginTx(overlap, nil)
	must(t, err)
	defer revocation.Rollback()
	var blocker int
	must(t, revocation.QueryRowContext(overlap, `UPDATE cross_space_relations SET state = 'revoked', revision = revision + 1
		WHERE tenant_id = $1 AND id = $2 RETURNING pg_backend_pid()`, admin.TenantID, otherRelation.ID).Scan(&blocker))
	result := make(chan error, 1)
	go func() {
		_, err := crossSpace.ReplaceProjectCrossSpaceFieldBindings(overlap, store.CrossSpaceActorForTest(admin), other.ID, store.ReplaceProjectCrossSpaceFieldBindingsInput{
			ExpectedRevision: 0, Bindings: []store.ProjectCrossSpaceFieldBinding{{TypeID: "bug", FieldID: "upstream", RelationID: otherRelation.ID}},
		})
		result <- err
	}()
	poll := time.NewTicker(20 * time.Millisecond)
	defer poll.Stop()
	for {
		var waiting bool
		must(t, db.QueryRowContext(overlap, `SELECT EXISTS (SELECT 1 FROM pg_stat_activity
			WHERE $1::int = ANY(pg_blocking_pids(pid)))`, blocker).Scan(&waiting))
		if waiting {
			break
		}
		select {
		case err := <-result:
			t.Fatalf("binding save finished before the staged revocation: %v", err)
		case <-overlap.Done():
			t.Fatal("binding save did not wait on the relation")
		case <-poll.C:
		}
	}
	must(t, revocation.Commit())
	select {
	case err := <-result:
		requireDomainError(t, err, http.StatusBadRequest, "invalid_cross_space_field_binding")
	case <-overlap.Done():
		t.Fatal("binding save did not finish after revocation")
	}
	separate, err = crossSpace.ProjectCrossSpaceFieldBindings(ctx, store.CrossSpaceActorForTest(admin), other.ID)
	must(t, err)
	if separate.Revision != 0 || len(separate.Bindings) != 0 || len(separate.Options) != 0 {
		t.Fatalf("binding save committed after losing authorization: %+v", separate)
	}
}
