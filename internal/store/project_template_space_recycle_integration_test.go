package store_test

import (
	"net/http"
	"slices"
	"testing"

	"ones.local/backend/internal/store"
)

func TestProjectTemplateHomeSpaceRecycleVisibilityOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := store.New(db)
	owner := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	home, err := repo.CreateSpace(ctx, owner, "Template home scope")
	must(t, err)
	peer, err := repo.CreateSpace(ctx, owner, "Active neighboring scope")
	must(t, err)
	definition := sampleSpaceConfiguration()
	definition.Revision = 1
	peerDraft, err := repo.SaveSpaceDraft(ctx, owner, peer.ID, definition)
	must(t, err)
	_, err = repo.PublishSpaceDraft(ctx, owner, peer.ID, peerDraft.Revision)
	must(t, err)

	hosted, err := repo.CreateTemplate(ctx, owner, store.CreateTemplateInput{
		Name: "Scoped template", SpaceID: home.ID, DraftOnly: true, IndependentDefinitions: true,
	})
	must(t, err)
	hostedDraft, err := repo.SaveTemplateDraft(ctx, owner, hosted.ID, store.SaveProjectTemplateDraftInput{
		DraftRevision: 1, Name: hosted.Name, SpaceConfiguration: &definition,
	})
	must(t, err)
	release, err := repo.PublishTemplateDraft(ctx, owner, hosted.ID, hostedDraft.DraftRevision)
	must(t, err)
	independentTombstone, err := repo.CreateTemplate(ctx, owner, store.CreateTemplateInput{
		Name: "Recycled template", SpaceID: home.ID, DraftOnly: true, IndependentDefinitions: true,
	})
	must(t, err)
	_, err = repo.DeleteTemplate(ctx, owner, independentTombstone.ID, independentTombstone.LifecycleRevision)
	must(t, err)

	project, err := repo.CreateProject(ctx, owner, store.CreateProjectInput{Name: "Legacy template source", TemplateID: "software"})
	must(t, err)
	unscoped, err := repo.CreateTemplate(ctx, owner, store.CreateTemplateInput{Name: "Unscoped template", ProjectID: project.ID})
	must(t, err)
	if unscoped.SpaceID != "" {
		t.Fatalf("fixture did not create an unscoped template: %+v", unscoped)
	}

	input := store.CreateCrossSpaceRelationInput{
		Name: "Existing relation", ReverseName: "Existing relation reverse",
		Source: store.CrossSpaceRelationEndpoint{SpaceID: peer.ID, TypeID: "requirement"},
		Target: store.CrossSpaceRelationEndpoint{SpaceID: home.ID, TemplateID: hosted.ID, TypeID: "bug"},
	}
	relation, err := repo.CreateCrossSpaceRelation(ctx, owner, peer.ID, input)
	must(t, err)
	relation, err = repo.AcceptCrossSpaceRelation(ctx, owner, home.ID, relation.ID, relation.Revision)
	must(t, err)
	pending, err := repo.CreateCrossSpaceRelation(ctx, owner, home.ID, store.CreateCrossSpaceRelationInput{
		Name: "Pending relation", ReverseName: "Pending relation reverse",
		Source: input.Target, Target: input.Source,
	})
	must(t, err)
	projectInput := store.CreateProjectInput{Name: "Adopt the scoped template", SpaceID: home.ID, TemplateID: hosted.ID, TemplateRevision: release.Revision}
	_, err = repo.PreviewProjectCreation(ctx, owner, projectInput)
	must(t, err)

	_, err = db.ExecContext(ctx, `UPDATE spaces SET deleted_at = statement_timestamp(), deleted_by_member_id = $3, lifecycle_revision = 2
		WHERE (tenant_id, id) = ($1, $2)`, owner.TenantID, home.ID, owner.MemberID)
	must(t, err)
	templates, err := repo.Templates(ctx, owner)
	must(t, err)
	has := func(id string) bool {
		return slices.ContainsFunc(templates, func(template store.Template) bool { return template.ID == id })
	}
	if has(hosted.ID) || !has(unscoped.ID) || !has("software") {
		t.Fatalf("unexpected active template catalog: %+v", templates)
	}
	drafts, err := repo.TemplateDrafts(ctx, owner)
	must(t, err)
	if slices.ContainsFunc(drafts, func(draft store.ProjectTemplateDraftSummary) bool { return draft.ID == hosted.ID }) {
		t.Fatal("hidden home space exposed the template draft")
	}
	bin, err := repo.TemplateRecycleBin(ctx, owner, store.RecordPageQuery{})
	must(t, err)
	if slices.ContainsFunc(bin.Items, func(item store.TemplateRecycleBinEntry) bool { return item.ID == independentTombstone.ID }) {
		t.Fatal("hidden home space exposed an individually recycled template")
	}
	_, err = repo.TemplateDraft(ctx, owner, hosted.ID)
	requireDomainError(t, err, http.StatusNotFound, "template_not_found")
	_, err = repo.TemplateRelease(ctx, owner, hosted.ID, release.Revision)
	requireDomainError(t, err, http.StatusNotFound, "template_not_found")
	_, err = repo.PreviewTemplateSpaceCopy(ctx, owner, hosted.ID, release.Revision, store.TemplateSpaceCopyInput{Name: "Rejected copy"})
	requireDomainError(t, err, http.StatusNotFound, "template_not_found")
	_, err = repo.PreviewSpaceTemplateImport(ctx, owner, peer.ID, store.SpaceTemplateImportInput{
		SourceTemplateID: hosted.ID, SourceTemplateRevision: release.Revision, ExpectedDraftRevision: peerDraft.Revision,
		Selections: []store.SpaceDefinitionRef{{Kind: "type", ID: "bug"}},
	})
	requireDomainError(t, err, http.StatusNotFound, "template_not_found")
	_, err = repo.CreateProject(ctx, owner, projectInput)
	requireStatus(t, err, http.StatusNotFound)
	_, err = repo.RestoreTemplateFromRecycleBin(ctx, owner, independentTombstone.ID, independentTombstone.LifecycleRevision+1)
	requireDomainError(t, err, http.StatusNotFound, "template_not_found")
	input.Name = "New relation"
	_, err = repo.CreateCrossSpaceRelation(ctx, owner, peer.ID, input)
	requireDomainError(t, err, http.StatusNotFound, "space_not_found")
	relations, err := repo.CrossSpaceRelations(ctx, owner, peer.ID)
	must(t, err)
	if !slices.ContainsFunc(relations, func(current store.CrossSpaceRelation) bool {
		return current.ID == relation.ID && current.State == "active" && current.Revision == relation.Revision
	}) {
		t.Fatalf("the surviving space lost its existing relation: %+v", relations)
	}
	_, err = repo.AcceptCrossSpaceRelation(ctx, owner, peer.ID, pending.ID, pending.Revision)
	requireDomainError(t, err, http.StatusNotFound, "space_not_found")
	revoked, err := repo.RevokeCrossSpaceRelation(ctx, owner, peer.ID, relation.ID, relation.Revision)
	must(t, err)
	if revoked.State != "revoked" || revoked.Revision != relation.Revision+1 {
		t.Fatalf("the surviving space could not revoke its existing relation: %+v", revoked)
	}

	_, err = db.ExecContext(ctx, `UPDATE spaces SET deleted_at = NULL, deleted_by_member_id = NULL, lifecycle_revision = 3
		WHERE (tenant_id, id) = ($1, $2)`, owner.TenantID, home.ID)
	must(t, err)
	restored, err := repo.TemplateRelease(ctx, owner, hosted.ID, release.Revision)
	must(t, err)
	if restored.ID != release.ID || restored.Revision != release.Revision || restored.LifecycleRevision != release.LifecycleRevision {
		t.Fatalf("space restoration changed the template version: %+v", restored)
	}
	accepted, err := repo.AcceptCrossSpaceRelation(ctx, owner, peer.ID, pending.ID, pending.Revision)
	must(t, err)
	if accepted.State != "active" || accepted.Revision != pending.Revision+1 {
		t.Fatalf("the restored space could not participate in a prior proposal: %+v", accepted)
	}
	relations, err = repo.CrossSpaceRelations(ctx, owner, home.ID)
	must(t, err)
	if !slices.ContainsFunc(relations, func(current store.CrossSpaceRelation) bool {
		return current.ID == revoked.ID && current.State == "revoked" && current.Revision == revoked.Revision
	}) {
		t.Fatalf("space restoration reversed the surviving space's revocation: %+v", relations)
	}
	bin, err = repo.TemplateRecycleBin(ctx, owner, store.RecordPageQuery{})
	must(t, err)
	if !slices.ContainsFunc(bin.Items, func(item store.TemplateRecycleBinEntry) bool { return item.ID == independentTombstone.ID }) {
		t.Fatalf("space restoration cleared an independent template recycle marker: %+v", bin)
	}
}
