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
	repo := store.New(db)
	admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	editor := store.Principal{TenantID: admin.TenantID, MemberID: "zhou"}
	space, err := repo.CreateSpace(ctx, admin, "跨空间字段来源")
	must(t, err)
	peer := createLinkTestProject(t, repo, admin, "跨空间字段目标")
	draft := sampleSpaceConfiguration()
	draft.Revision = 1
	draft.Types[0].CrossSpaceFields = []store.SpaceCrossSpaceField{
		{ID: "upstream", Name: "上游工作", Contexts: []string{"detail", "create"}, RequiredOnCreate: true, WorkflowIDs: []string{"regular"}},
		{ID: "downstream", Name: "交付工作", Contexts: []string{"detail"}, WorkflowIDs: []string{"regular"}},
		{ID: "any-flow", Name: "通用工作", Contexts: []string{"create"}},
	}
	draft, err = repo.SaveSpaceDraft(ctx, admin, space.ID, draft)
	must(t, err)
	release, err := repo.PublishSpaceDraft(ctx, admin, space.ID, draft.Revision)
	must(t, err)
	project, err := repo.CreateProject(ctx, admin, store.CreateProjectInput{Name: "使用关联字段", SpaceID: space.ID, SpaceReleaseRevision: release.Revision})
	must(t, err)
	other, err := repo.CreateProject(ctx, admin, store.CreateProjectInput{Name: "独立项目映射", SpaceID: space.ID, SpaceReleaseRevision: release.Revision})
	must(t, err)
	_, err = repo.SetProjectMember(ctx, admin, project.ID, editor.MemberID, "editor")
	must(t, err)
	_, err = repo.ProjectCrossSpaceFieldBindings(ctx, editor, project.ID)
	requireDomainError(t, err, http.StatusForbidden, "project_admin_required")

	limit := 1
	input := store.CreateCrossSpaceRelationInput{Name: "交付对象", ReverseName: "来源对象", TargetMax: &limit,
		Source: store.CrossSpaceRelationEndpoint{SpaceID: peer.SpaceID, TypeID: "requirement"},
		Target: store.CrossSpaceRelationEndpoint{SpaceID: space.ID, TypeID: "bug", WorkflowIDs: []string{"regular"}},
	}
	relation, err := repo.CreateCrossSpaceRelation(ctx, admin, peer.SpaceID, input)
	must(t, err)
	makeBinding := func(field string) store.ProjectCrossSpaceFieldBinding {
		return store.ProjectCrossSpaceFieldBinding{TypeID: "bug", FieldID: field, RelationID: relation.ID}
	}
	save := func(revision int64, bindings ...store.ProjectCrossSpaceFieldBinding) (store.ProjectCrossSpaceFieldBindings, error) {
		return repo.ReplaceProjectCrossSpaceFieldBindings(ctx, admin, project.ID,
			store.ReplaceProjectCrossSpaceFieldBindingsInput{ExpectedRevision: revision, Bindings: bindings})
	}
	_, err = save(0, makeBinding("upstream"))
	requireDomainError(t, err, http.StatusBadRequest, "invalid_cross_space_field_binding")
	relation, err = repo.AcceptCrossSpaceRelation(ctx, admin, space.ID, relation.ID, relation.Revision)
	must(t, err)
	options, err := repo.ProjectCrossSpaceFieldBindings(ctx, admin, project.ID)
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
	separate, err := repo.ProjectCrossSpaceFieldBindings(ctx, admin, other.ID)
	must(t, err)
	if separate.Revision != 0 || len(separate.Bindings) != 0 {
		t.Fatalf("mapping leaked between projects: %+v", separate)
	}

	draft.Types[0].CrossSpaceFields[0].WorkflowIDs = nil
	broadened := publishAccessPolicyRelease(t, repo, admin, space.ID, draft)
	preview, err := repo.PreviewProjectSpaceRelease(ctx, admin, project.ID, broadened.Revision)
	must(t, err)
	if len(preview.Issues) != 1 || preview.Issues[0].Code != "cross_space_field_binding_incompatible" {
		t.Fatalf("workflow broadening did not block incompatible grant: %+v", preview)
	}
	_, err = repo.AdoptProjectSpaceRelease(ctx, admin, project.ID, saved.ConfigRevision, broadened.Revision)
	requireDomainError(t, err, http.StatusConflict, "cross_space_field_binding_incompatible")

	draft, err = repo.SpaceDraft(ctx, admin, space.ID)
	must(t, err)
	draft.Types[0].CrossSpaceFields = draft.Types[0].CrossSpaceFields[1:]
	withoutField := publishAccessPolicyRelease(t, repo, admin, space.ID, draft)
	adopted, err := repo.AdoptProjectSpaceRelease(ctx, admin, project.ID, saved.ConfigRevision, withoutField.Revision)
	must(t, err)
	current, err := repo.ProjectCrossSpaceFieldBindings(ctx, admin, project.ID)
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
		WHERE tenant_id = $1 AND id = $2 RETURNING pg_backend_pid()`, admin.TenantID, relation.ID).Scan(&blocker))
	result := make(chan error, 1)
	go func() {
		_, err := repo.ReplaceProjectCrossSpaceFieldBindings(overlap, admin, other.ID, store.ReplaceProjectCrossSpaceFieldBindingsInput{
			ExpectedRevision: 0, Bindings: []store.ProjectCrossSpaceFieldBinding{makeBinding("upstream")},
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
	separate, err = repo.ProjectCrossSpaceFieldBindings(ctx, admin, other.ID)
	must(t, err)
	if separate.Revision != 0 || len(separate.Bindings) != 0 || len(separate.Options) != 0 {
		t.Fatalf("binding save committed after losing authorization: %+v", separate)
	}
}

func TestProjectTemplateCrossSpaceFieldBindingUpgradeOnPostgres(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 40*time.Second)
	defer cancel()
	db := openProjectModelTestDB(t, ctx)
	repo := store.New(db)
	owner := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	space, err := repo.CreateSpace(ctx, owner, "独立模板空间")
	must(t, err)
	peer := createLinkTestProject(t, repo, owner, "独立模板关联目标")
	definition := sampleSpaceConfiguration()
	definition.Revision = 1
	definition.Types[0].CrossSpaceFields = []store.SpaceCrossSpaceField{
		{ID: "external", Name: "交付", Contexts: []string{"create", "detail"}},
	}
	native := publishAccessPolicyRelease(t, repo, owner, space.ID, definition)
	nativeProject, err := repo.CreateProject(ctx, owner, store.CreateProjectInput{
		Name: "原生项目", SpaceID: space.ID, SpaceReleaseRevision: native.Revision,
	})
	must(t, err)
	template, err := repo.CreateTemplate(ctx, owner, store.CreateTemplateInput{
		Name: "独立模板", SpaceID: space.ID, DraftOnly: true, IndependentDefinitions: true,
	})
	must(t, err)
	publish := func(revision int64) store.ProjectTemplateRelease {
		t.Helper()
		draft, err := repo.SaveTemplateDraft(ctx, owner, template.ID, store.SaveProjectTemplateDraftInput{
			Name: template.Name, DraftRevision: revision, SpaceConfiguration: &definition,
		})
		must(t, err)
		release, err := repo.PublishTemplateDraft(ctx, owner, template.ID, draft.DraftRevision)
		must(t, err)
		return release
	}
	first := publish(1)
	project, err := repo.CreateProject(ctx, owner, store.CreateProjectInput{
		Name: "独立模板项目", SpaceID: space.ID, TemplateID: template.ID, TemplateRevision: first.Revision,
	})
	must(t, err)
	grant, err := repo.CreateCrossSpaceRelation(ctx, owner, space.ID, store.CreateCrossSpaceRelationInput{
		Name: "交付", ReverseName: "上游",
		Source: store.CrossSpaceRelationEndpoint{SpaceID: space.ID, TemplateID: template.ID, TypeID: "bug"},
		Target: store.CrossSpaceRelationEndpoint{SpaceID: peer.SpaceID, TypeID: "requirement"},
	})
	must(t, err)
	_, err = repo.AcceptCrossSpaceRelation(ctx, owner, peer.SpaceID, grant.ID, grant.Revision)
	must(t, err)
	binding := store.ProjectCrossSpaceFieldBinding{TypeID: "bug", FieldID: "external", RelationID: grant.ID}
	nativeBindings, err := repo.ProjectCrossSpaceFieldBindings(ctx, owner, nativeProject.ID)
	must(t, err)
	if len(nativeBindings.Fields) != 1 || len(nativeBindings.Options) != 0 {
		t.Fatalf("project using same type ID from another definition family saw relation: %+v", nativeBindings)
	}
	_, err = repo.ReplaceProjectCrossSpaceFieldBindings(ctx, owner, nativeProject.ID, store.ReplaceProjectCrossSpaceFieldBindingsInput{
		Bindings: []store.ProjectCrossSpaceFieldBinding{binding},
	})
	requireDomainError(t, err, http.StatusBadRequest, "invalid_cross_space_field_binding")
	saved, err := repo.ReplaceProjectCrossSpaceFieldBindings(ctx, owner, project.ID, store.ReplaceProjectCrossSpaceFieldBindingsInput{
		Bindings: []store.ProjectCrossSpaceFieldBinding{binding},
	})
	must(t, err)
	definition.Types[0].CrossSpaceFields = nil
	second := publish(first.DraftRevision)
	upgrade := store.ProjectTemplateUpgradeInput{
		TemplateRevision: second.Revision, ExpectedRevision: saved.ConfigRevision, Sections: []string{"spaceConfiguration"},
	}
	preview, err := repo.PreviewProjectTemplateUpgrade(ctx, owner, project.ID, upgrade)
	must(t, err)
	if !preview.CanApply {
		t.Fatalf("expected removable mapping on upgrade: %+v", preview)
	}
	cleared, err := repo.ReplaceProjectCrossSpaceFieldBindings(ctx, owner, project.ID, store.ReplaceProjectCrossSpaceFieldBindingsInput{
		ExpectedRevision: saved.Revision, Bindings: []store.ProjectCrossSpaceFieldBinding{},
	})
	must(t, err)
	_, err = repo.ApplyProjectTemplateUpgrade(ctx, owner, project.ID, upgrade, preview.PreviewHash)
	requireDomainError(t, err, http.StatusConflict, "stale_template_upgrade_preview")
	rebound, err := repo.ReplaceProjectCrossSpaceFieldBindings(ctx, owner, project.ID, store.ReplaceProjectCrossSpaceFieldBindingsInput{
		ExpectedRevision: cleared.Revision, Bindings: []store.ProjectCrossSpaceFieldBinding{binding},
	})
	must(t, err)
	preview, err = repo.PreviewProjectTemplateUpgrade(ctx, owner, project.ID, upgrade)
	must(t, err)
	_, err = repo.ApplyProjectTemplateUpgrade(ctx, owner, project.ID, upgrade, preview.PreviewHash)
	must(t, err)
	after, err := repo.ProjectCrossSpaceFieldBindings(ctx, owner, project.ID)
	must(t, err)
	if len(after.Bindings) != 0 || len(after.Fields) != 0 || after.Revision != rebound.Revision+1 {
		t.Fatalf("template upgrade left obsolete mapping: %+v", after)
	}
}
