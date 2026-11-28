package store_test

import (
	"net/http"
	"testing"

	"ones.local/backend/internal/store"
)

func TestCrossSpaceRelationTypeLifecycleOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := store.New(db)
	sourceAdmin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	targetAdmin := store.Principal{TenantID: sourceAdmin.TenantID, MemberID: "zhou"}
	source, err := repo.CreateSpace(ctx, sourceAdmin, "研发需求")
	must(t, err)
	target, err := repo.CreateSpace(ctx, targetAdmin, "缺陷交付")
	must(t, err)
	_, err = repo.SetSpaceMember(ctx, sourceAdmin, source.ID, targetAdmin.MemberID, "member")
	must(t, err)
	_, err = repo.SetSpaceMember(ctx, targetAdmin, target.ID, sourceAdmin.MemberID, "member")
	must(t, err)
	group, err := repo.CreateTenantPermissionGroup(ctx, sourceAdmin, store.CreateTenantPermissionGroupInput{
		Name: "可见交付类型", MemberIDs: []string{sourceAdmin.MemberID},
	})
	must(t, err)

	native := sampleSpaceConfiguration()
	native.Revision = 1
	native, err = repo.SaveSpaceDraft(ctx, sourceAdmin, source.ID, native)
	must(t, err)
	_, err = repo.PublishSpaceDraft(ctx, sourceAdmin, source.ID, native.Revision)
	must(t, err)
	template, err := repo.CreateTemplate(ctx, targetAdmin, store.CreateTemplateInput{
		Name: "交付生命周期模板", SpaceID: target.ID, DraftOnly: true, IndependentDefinitions: true,
	})
	must(t, err)
	independent := sampleSpaceConfiguration()
	independent.Types[0].ReadGroupIDs = []string{group.ID}
	saveTemplate := func(revision int64) store.ProjectTemplateDraft {
		t.Helper()
		draft, err := repo.SaveTemplateDraft(ctx, targetAdmin, template.ID, store.SaveProjectTemplateDraftInput{
			Name: template.Name, DraftRevision: revision, SpaceConfiguration: &independent,
		})
		must(t, err)
		return draft
	}
	templateDraft := saveTemplate(1)
	firstRelease, err := repo.PublishTemplateDraft(ctx, targetAdmin, template.ID, templateDraft.DraftRevision)
	must(t, err)

	input := store.CreateCrossSpaceRelationInput{
		Name: "关联交付缺陷", ReverseName: "关联研发需求",
		Source: store.CrossSpaceRelationEndpoint{SpaceID: source.ID, TypeID: "requirement"},
		Target: store.CrossSpaceRelationEndpoint{SpaceID: target.ID, TemplateID: template.ID, TypeID: "bug", WorkflowIDs: []string{"regular"}},
	}
	first, err := repo.CreateCrossSpaceRelation(ctx, sourceAdmin, source.ID, input)
	must(t, err)

	// Saving either draft does not affect proposals or acceptance.
	native.Types[1].Disabled = true
	native, err = repo.SaveSpaceDraft(ctx, sourceAdmin, source.ID, native)
	must(t, err)
	independent.Types[0].Disabled = true
	templateDraft = saveTemplate(templateDraft.DraftRevision)
	active, err := repo.AcceptCrossSpaceRelation(ctx, targetAdmin, target.ID, first.ID, first.Revision)
	must(t, err)
	input.Name = "待确认的交付关系"
	pending, err := repo.CreateCrossSpaceRelation(ctx, sourceAdmin, source.ID, input)
	must(t, err)
	input.Name = "停用期间不可建立"

	assertBlocked := func() {
		t.Helper()
		_, err := repo.CreateCrossSpaceRelation(ctx, sourceAdmin, source.ID, input)
		requireDomainError(t, err, http.StatusConflict, "work_item_type_disabled")
		_, err = repo.AcceptCrossSpaceRelation(ctx, targetAdmin, target.ID, pending.ID, pending.Revision)
		requireDomainError(t, err, http.StatusConflict, "work_item_type_disabled")
	}
	_, err = repo.PublishSpaceDraft(ctx, sourceAdmin, source.ID, native.Revision)
	must(t, err)
	assertBlocked()
	retry, err := repo.AcceptCrossSpaceRelation(ctx, targetAdmin, target.ID, active.ID, active.Revision)
	must(t, err)
	if retry.State != "active" || retry.Revision != active.Revision {
		t.Fatalf("published disable changed an accepted relation: %+v", retry)
	}

	native.Types[1].Disabled = false
	native, err = repo.SaveSpaceDraft(ctx, sourceAdmin, source.ID, native)
	must(t, err)
	_, err = repo.PublishSpaceDraft(ctx, sourceAdmin, source.ID, native.Revision)
	must(t, err)
	_, err = repo.PublishTemplateDraft(ctx, targetAdmin, template.ID, templateDraft.DraftRevision)
	must(t, err)
	assertBlocked()

	// A reader without the type permission cannot distinguish a disabled endpoint.
	_, err = repo.UpdateTenantPermissionGroup(ctx, sourceAdmin, group.ID, store.UpdateTenantPermissionGroupInput{
		Name: group.Name, Revision: group.Revision, Active: true,
	})
	must(t, err)
	_, err = repo.CreateCrossSpaceRelation(ctx, sourceAdmin, source.ID, input)
	requireDomainError(t, err, http.StatusNotFound, "cross_space_relation_definition_not_found")
	for _, spaceID := range []string{source.ID, target.ID} {
		var events, audits int
		must(t, db.QueryRowContext(ctx, `SELECT count(*) FROM space_config_outbox
			WHERE tenant_id = $1 AND space_id = $2 AND payload->'resource'->>'type' = 'cross_space_relation'`, sourceAdmin.TenantID, spaceID).Scan(&events))
		must(t, db.QueryRowContext(ctx, `SELECT count(*) FROM space_config_audit_events
			WHERE tenant_id = $1 AND space_id = $2 AND details ? 'relationId'`, sourceAdmin.TenantID, spaceID).Scan(&audits))
		if events != 3 || audits != 3 {
			t.Fatalf("rejected changes or successful retry emitted side effects in %s: %d events, %d audits", spaceID, events, audits)
		}
	}

	revoked, err := repo.RevokeCrossSpaceRelation(ctx, targetAdmin, target.ID, active.ID, active.Revision)
	must(t, err)
	if revoked.State != "revoked" || revoked.Revision != active.Revision+1 {
		t.Fatalf("disabled counterpart prevented revocation: %+v", revoked)
	}
	independent.Types[0].Disabled = false
	templateDraft = saveTemplate(templateDraft.DraftRevision)
	_, err = repo.PublishTemplateDraft(ctx, targetAdmin, template.ID, templateDraft.DraftRevision)
	must(t, err)
	accepted, err := repo.AcceptCrossSpaceRelation(ctx, targetAdmin, target.ID, pending.ID, pending.Revision)
	must(t, err)
	if accepted.State != "active" || accepted.Revision != pending.Revision+1 {
		t.Fatalf("valid pending relationship did not survive the disables: %+v", accepted)
	}
	var endpointRevision int64
	must(t, db.QueryRowContext(ctx, `SELECT target_template_revision FROM cross_space_relations WHERE tenant_id = $1 AND id = $2`,
		sourceAdmin.TenantID, accepted.ID).Scan(&endpointRevision))
	if endpointRevision != firstRelease.Revision {
		t.Fatalf("acceptance changed the proposal's release evidence to %d, want %d", endpointRevision, firstRelease.Revision)
	}
}
