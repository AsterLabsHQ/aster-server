package store_test

import (
	"context"
	"net/http"
	"slices"
	"testing"
	"time"

	"ones.local/backend/internal/store"
)

func TestProjectTemplateRecycleBinOnPostgres(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	db := openProjectModelTestDB(t, ctx)
	repo := store.New(db)
	owner := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID, RequestID: "template-recycle"}
	member := store.Principal{TenantID: owner.TenantID, MemberID: "zhou"}
	foreign := bootstrapLocalTestPrincipal(t, db)
	space, err := repo.CreateSpace(ctx, owner, "Template recycle scope")
	must(t, err)
	_, err = repo.SetSpaceMember(ctx, owner, space.ID, member.MemberID, "member")
	must(t, err)
	tpl, err := repo.CreateTemplate(ctx, owner, store.CreateTemplateInput{
		Name: "Lifecycle template", SpaceID: space.ID, DraftOnly: true, IndependentDefinitions: true,
	})
	must(t, err)
	definition := sampleSpaceConfiguration()
	draft, err := repo.SaveTemplateDraft(ctx, owner, tpl.ID, store.SaveProjectTemplateDraftInput{
		DraftRevision: 1, Name: tpl.Name, SpaceConfiguration: &definition,
	})
	must(t, err)
	release, err := repo.PublishTemplateDraft(ctx, owner, tpl.ID, draft.DraftRevision)
	must(t, err)
	creation := store.CreateProjectInput{Name: "Adopted template", SpaceID: space.ID, TemplateID: tpl.ID, TemplateRevision: release.Revision}
	project, err := repo.CreateProject(ctx, owner, creation)
	must(t, err)
	if tpl.LifecycleRevision != 1 || draft.LifecycleRevision != 1 || release.LifecycleRevision != 1 {
		t.Fatalf("authoring changed lifecycle revision: %+v / %+v / %+v", tpl, draft.Template, release.Template)
	}
	_, err = repo.DeleteTemplate(ctx, member, tpl.ID, 1)
	requireDomainError(t, err, http.StatusNotFound, "template_not_found")
	_, err = repo.DeleteTemplate(ctx, foreign, tpl.ID, 1)
	requireDomainError(t, err, http.StatusNotFound, "template_not_found")
	_, err = repo.DeleteTemplate(ctx, owner, tpl.ID, 2)
	requireDomainError(t, err, http.StatusConflict, "stale_template_lifecycle_revision")

	otherSpace, err := repo.CreateSpace(ctx, owner, "Linked template scope")
	must(t, err)
	definition.Revision = 1
	otherDraft, err := repo.SaveSpaceDraft(ctx, owner, otherSpace.ID, definition)
	must(t, err)
	_, err = repo.PublishSpaceDraft(ctx, owner, otherSpace.ID, otherDraft.Revision)
	must(t, err)
	relationInput := store.CreateCrossSpaceRelationInput{
		Name: "Delivery", ReverseName: "Requirement",
		Source: store.CrossSpaceRelationEndpoint{SpaceID: otherSpace.ID, TypeID: "requirement"},
		Target: store.CrossSpaceRelationEndpoint{SpaceID: space.ID, TemplateID: tpl.ID, TypeID: "bug"},
	}
	relation, err := repo.CreateCrossSpaceRelation(ctx, owner, otherSpace.ID, relationInput)
	must(t, err)
	_, err = repo.DeleteTemplate(ctx, owner, tpl.ID, 1)
	requireDomainError(t, err, http.StatusConflict, "template_has_live_dependencies")
	active, err := repo.AcceptCrossSpaceRelation(ctx, owner, space.ID, relation.ID, relation.Revision)
	must(t, err)
	_, err = repo.DeleteTemplate(ctx, owner, tpl.ID, 1)
	requireDomainError(t, err, http.StatusConflict, "template_has_live_dependencies")
	_, err = repo.RevokeCrossSpaceRelation(ctx, owner, otherSpace.ID, active.ID, active.Revision)
	must(t, err)
	syncSpace, err := repo.CreateSpace(ctx, owner, "Template sync recipient")
	must(t, err)
	syncDraft, err := repo.SpaceDraft(ctx, owner, syncSpace.ID)
	must(t, err)
	importInput := store.SpaceTemplateImportInput{SourceTemplateID: tpl.ID, SourceTemplateRevision: release.Revision,
		ExpectedDraftRevision: syncDraft.Revision, Selections: []store.SpaceDefinitionRef{{Kind: "type", ID: "bug"}}, FollowSource: true}
	importPreview, err := repo.PreviewSpaceTemplateImport(ctx, owner, syncSpace.ID, importInput)
	must(t, err)
	_, err = repo.ImportSpaceTemplate(ctx, owner, syncSpace.ID, importInput, importPreview.PreviewHash)
	must(t, err)
	links, err := repo.SpaceTemplateSyncLinks(ctx, owner, syncSpace.ID)
	must(t, err)
	if len(links) != 1 {
		t.Fatalf("expected a live link to the template: %+v", links)
	}
	_, err = repo.DeleteTemplate(ctx, owner, tpl.ID, 1)
	requireDomainError(t, err, http.StatusConflict, "template_has_live_dependencies")
	_, err = repo.DetachSpaceTemplateSyncLink(ctx, owner, syncSpace.ID, links[0].ID)
	must(t, err)

	deleted, err := repo.DeleteTemplate(ctx, owner, tpl.ID, tpl.LifecycleRevision)
	must(t, err)
	if deleted.ID != tpl.ID || deleted.Revision != 2 || deleted.DeletedAt == nil || deleted.DeletedByMemberID != owner.MemberID {
		t.Fatalf("bad tombstone: %+v", deleted)
	}
	items, err := repo.Templates(ctx, member)
	must(t, err)
	drafts, err := repo.TemplateDrafts(ctx, owner)
	must(t, err)
	if slices.ContainsFunc(items, func(item store.Template) bool { return item.ID == tpl.ID }) ||
		slices.ContainsFunc(drafts, func(item store.ProjectTemplateDraftSummary) bool { return item.ID == tpl.ID }) {
		t.Fatal("active listings exposed a deleted template")
	}
	_, err = repo.TemplateDraft(ctx, owner, tpl.ID)
	requireDomainError(t, err, http.StatusNotFound, "template_not_found")
	_, err = repo.TemplateRelease(ctx, owner, tpl.ID, release.Revision)
	requireDomainError(t, err, http.StatusNotFound, "template_not_found")
	_, err = repo.CreateProject(ctx, owner, creation)
	requireDomainError(t, err, http.StatusNotFound, "template_not_found")
	_, err = repo.PreviewTemplateSpaceCopy(ctx, owner, tpl.ID, release.Revision, store.TemplateSpaceCopyInput{Name: "Deleted source"})
	requireDomainError(t, err, http.StatusNotFound, "template_not_found")
	_, err = repo.PreviewSpaceTemplateImport(ctx, owner, syncSpace.ID, importInput)
	requireDomainError(t, err, http.StatusNotFound, "template_not_found")
	links, err = repo.SpaceTemplateSyncLinks(ctx, owner, syncSpace.ID)
	must(t, err)
	if len(links) != 1 || links[0].Status != "detached" {
		t.Fatalf("detached provenance was removed with the source template: %+v", links)
	}
	_, err = repo.CreateTemplate(ctx, owner, store.CreateTemplateInput{
		Name: "Rejected derivation", SpaceID: space.ID, DraftOnly: true, SourceTemplateID: tpl.ID, SourceTemplateRevision: release.Revision,
	})
	requireDomainError(t, err, http.StatusNotFound, "template_release_not_found")
	_, err = repo.CreateCrossSpaceRelation(ctx, owner, otherSpace.ID, relationInput)
	requireDomainError(t, err, http.StatusNotFound, "cross_space_relation_definition_not_found")
	workspace, err := repo.Workspace(ctx, owner, project.ID)
	must(t, err)
	if len(workspace.Types) != len(definition.Types) {
		t.Fatalf("existing project lost its pinned definitions: %+v", workspace.Types)
	}

	_, err = db.ExecContext(ctx, `INSERT INTO project_templates (tenant_id, id, name, created_by, snapshot)
		VALUES ($1, 'unscoped-recycle', 'Unscoped template', $2, '{}')`, owner.TenantID, owner.MemberID)
	must(t, err)
	_, err = repo.DeleteTemplate(ctx, member, "unscoped-recycle", 1)
	requireDomainError(t, err, http.StatusNotFound, "template_not_found")
	_, err = repo.DeleteTemplate(ctx, owner, "unscoped-recycle", 1)
	must(t, err)
	bin, err := repo.TemplateRecycleBin(ctx, owner, store.RecordPageQuery{Limit: 1})
	must(t, err)
	if len(bin.Items) != 1 || bin.Items[0].ID != "unscoped-recycle" || bin.NextCursor == "" {
		t.Fatalf("bad first bin page: %+v", bin)
	}
	bin, err = repo.TemplateRecycleBin(ctx, owner, store.RecordPageQuery{Limit: 1, Cursor: bin.NextCursor})
	must(t, err)
	if len(bin.Items) != 1 || bin.Items[0].ID != tpl.ID || bin.NextCursor != "" {
		t.Fatalf("bad second bin page: %+v", bin)
	}
	for _, actor := range []store.Principal{member, foreign} {
		bin, err := repo.TemplateRecycleBin(ctx, actor, store.RecordPageQuery{})
		must(t, err)
		if len(bin.Items) != 0 {
			t.Fatalf("recycle bin leaked across access boundary: %+v", bin)
		}
	}
	_, err = repo.RestoreTemplateFromRecycleBin(ctx, owner, tpl.ID, 1)
	requireDomainError(t, err, http.StatusConflict, "stale_template_lifecycle_revision")
	restored, err := repo.RestoreTemplateFromRecycleBin(ctx, owner, tpl.ID, deleted.Revision)
	must(t, err)
	if restored.Revision != 3 || restored.DeletedAt != nil || restored.DeletedByMemberID != "" {
		t.Fatalf("bad restored template: %+v", restored)
	}
	again, err := repo.TemplateRelease(ctx, owner, tpl.ID, release.Revision)
	must(t, err)
	if again.Revision != release.Revision || again.LifecycleRevision != 3 || again.Name != release.Name {
		t.Fatalf("restore changed published release: %+v", again)
	}
	var audit, events int
	must(t, db.QueryRowContext(ctx, `SELECT count(*) FROM project_template_lifecycle_audit WHERE (tenant_id, template_id, actor_member_id, request_id)=($1,$2,$3,$4)`,
		owner.TenantID, tpl.ID, owner.MemberID, owner.RequestID).Scan(&audit))
	must(t, db.QueryRowContext(ctx, `SELECT count(*) FROM space_config_outbox WHERE (tenant_id, space_id)=($1,$2)
		AND event_type IN ('space.project_template_deleted', 'space.project_template_restored')
		AND payload->'resource'->>'type'='project_template_lifecycle' AND payload->'resource'->>'id'=$3`, owner.TenantID, space.ID, tpl.ID).Scan(&events))
	if audit != 2 || events != 2 {
		t.Fatalf("missing lifecycle audit or events: %d / %d", audit, events)
	}
}
