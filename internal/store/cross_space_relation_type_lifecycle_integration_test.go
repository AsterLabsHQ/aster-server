package store_test

import (
	"net/http"
	"testing"

	"ones.local/backend/internal/store"
)

func TestCrossSpaceRelationTypeLifecycleOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := store.CrossSpaceStoreForTest(db)
	crossSpace := store.CrossSpaceServiceForTest(repo)
	sourceAdmin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	targetAdmin := store.Principal{TenantID: sourceAdmin.TenantID, MemberID: "zhou"}
	source, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(sourceAdmin), "研发需求")
	must(t, err)
	target, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(targetAdmin), "缺陷交付")
	must(t, err)
	_, err = definitionServiceForTest(repo).SetSpaceMember(ctx, definitionActorForTest(sourceAdmin), source.ID, targetAdmin.MemberID, "member")
	must(t, err)
	_, err = definitionServiceForTest(repo).SetSpaceMember(ctx, definitionActorForTest(targetAdmin), target.ID, sourceAdmin.MemberID, "member")
	must(t, err)
	group, err := identityServiceForTest(repo).CreateTenantPermissionGroup(ctx, identitySubjectForTest(sourceAdmin), sourceAdmin.RequestID, store.CreateTenantPermissionGroupInput{
		Name: "可见交付类型", MemberIDs: []string{sourceAdmin.MemberID},
	})
	must(t, err)

	native := sampleProjectDefinition()
	native.Revision = 1
	native, err = saveDefinitionFixtureDraft(ctx, repo, sourceAdmin, source.ID, native)
	must(t, err)
	nativeRelease, err := publishDefinitionFixtureDraft(ctx, repo, sourceAdmin, source.ID, native.Revision)
	must(t, err)
	sourceProject, err := createProjectFromDefinition(ctx, repo, sourceAdmin, store.CreateProjectInput{Name: "研发需求项目", SpaceID: source.ID}, nativeRelease.Revision)
	must(t, err)
	template, err := definitionServiceForTest(repo).CreateTemplate(ctx, definitionActorForTest(targetAdmin), store.CreateTemplateInput{
		Name: "交付生命周期模板", SpaceID: target.ID, DraftOnly: true,
	})
	must(t, err)
	independent := sampleProjectDefinition()
	independent.Types[0].ReadGroupIDs = []string{group.ID}
	saveTemplate := func(revision int64) store.ProjectTemplateDraft {
		t.Helper()
		draft, err := definitionServiceForTest(repo).SaveTemplateDraft(ctx, definitionActorForTest(targetAdmin), template.ID, store.SaveProjectTemplateDraftInput{
			Name: template.Name, DraftRevision: revision, Definition: &independent,
		})
		must(t, err)
		return draft
	}
	templateDraft := saveTemplate(1)
	firstRelease, err := definitionServiceForTest(repo).PublishTemplateDraft(ctx, definitionActorForTest(targetAdmin), template.ID, store.PublishProjectTemplateDraftInput{DraftRevision: templateDraft.DraftRevision})
	must(t, err)
	targetProject, err := definitionServiceForTest(repo).CreateProject(ctx, definitionActorForTest(targetAdmin), store.CreateProjectInput{Name: "缺陷交付项目", SpaceID: target.ID,
		TemplateID: template.ID, TemplateRevision: firstRelease.Revision})
	must(t, err)
	_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(targetAdmin), targetProject.ID, sourceAdmin.MemberID, "viewer")
	must(t, err)
	// Each endpoint type is disabled by publishing that project's own definition.
	publishSource := func() {
		t.Helper()
		_, err := publishProjectDefinition(ctx, repo, sourceAdmin, sourceProject.ID, native)
		must(t, err)
	}
	publishTarget := func() {
		t.Helper()
		_, err := publishProjectDefinition(ctx, repo, targetAdmin, targetProject.ID, independent)
		must(t, err)
	}

	input := store.CreateCrossSpaceRelationInput{
		Name: "关联交付缺陷", ReverseName: "关联研发需求",
		Source: store.CrossSpaceRelationEndpoint{SpaceID: source.ID, ProjectID: sourceProject.ID, TypeID: "requirement"},
		Target: store.CrossSpaceRelationEndpoint{SpaceID: target.ID, ProjectID: targetProject.ID, TypeID: "bug", WorkflowIDs: []string{"regular"}},
	}
	first, err := crossSpace.CreateCrossSpaceRelation(ctx, store.CrossSpaceActorForTest(sourceAdmin), source.ID, input)
	must(t, err)

	// Editing the definitions without publishing them does not affect proposals or acceptance.
	native.Types[1].Disabled = true
	independent.Types[0].Disabled = true
	templateDraft = saveTemplate(templateDraft.DraftRevision)
	active, err := crossSpace.AcceptCrossSpaceRelation(ctx, store.CrossSpaceActorForTest(targetAdmin), target.ID, first.ID, first.Revision)
	must(t, err)
	input.Name = "待确认的交付关系"
	pending, err := crossSpace.CreateCrossSpaceRelation(ctx, store.CrossSpaceActorForTest(sourceAdmin), source.ID, input)
	must(t, err)
	input.Name = "停用期间不可建立"

	assertBlocked := func() {
		t.Helper()
		_, err := crossSpace.CreateCrossSpaceRelation(ctx, store.CrossSpaceActorForTest(sourceAdmin), source.ID, input)
		requireDomainError(t, err, http.StatusConflict, "work_item_type_disabled")
		_, err = crossSpace.AcceptCrossSpaceRelation(ctx, store.CrossSpaceActorForTest(targetAdmin), target.ID, pending.ID, pending.Revision)
		requireDomainError(t, err, http.StatusConflict, "work_item_type_disabled")
	}
	publishSource()
	assertBlocked()
	retry, err := crossSpace.AcceptCrossSpaceRelation(ctx, store.CrossSpaceActorForTest(targetAdmin), target.ID, active.ID, active.Revision)
	must(t, err)
	if retry.State != "active" || retry.Revision != active.Revision {
		t.Fatalf("published disable changed an accepted relation: %+v", retry)
	}

	native.Types[1].Disabled = false
	publishSource()
	publishTarget()
	assertBlocked()

	// A reader without the type permission cannot distinguish a disabled endpoint.
	_, err = identityServiceForTest(repo).UpdateTenantPermissionGroup(ctx, identitySubjectForTest(sourceAdmin), sourceAdmin.RequestID, group.ID, store.UpdateTenantPermissionGroupInput{
		Name: group.Name, Revision: group.Revision, Active: true,
	})
	must(t, err)
	_, err = crossSpace.CreateCrossSpaceRelation(ctx, store.CrossSpaceActorForTest(sourceAdmin), source.ID, input)
	requireDomainError(t, err, http.StatusNotFound, "cross_space_relation_definition_not_found")
	for _, projectID := range []string{sourceProject.ID, targetProject.ID} {
		var events, audits int
		must(t, db.QueryRowContext(ctx, `SELECT count(*) FROM event_outbox
			WHERE tenant_id = $1 AND project_id = $2 AND event_type LIKE 'project.cross_space_relation_%'`, sourceAdmin.TenantID, projectID).Scan(&events))
		must(t, db.QueryRowContext(ctx, `SELECT count(*) FROM audit_events
			WHERE tenant_id = $1 AND project_id = $2 AND event_type LIKE 'project.cross_space_relation_%'`, sourceAdmin.TenantID, projectID).Scan(&audits))
		if events != 3 || audits != 3 {
			t.Fatalf("rejected changes or successful retry emitted side effects in %s: %d events, %d audits", projectID, events, audits)
		}
	}

	revoked, err := crossSpace.RevokeCrossSpaceRelation(ctx, store.CrossSpaceActorForTest(targetAdmin), target.ID, active.ID, active.Revision)
	must(t, err)
	if revoked.State != "revoked" || revoked.Revision != active.Revision+1 {
		t.Fatalf("disabled counterpart prevented revocation: %+v", revoked)
	}
	independent.Types[0].Disabled = false
	publishTarget()
	accepted, err := crossSpace.AcceptCrossSpaceRelation(ctx, store.CrossSpaceActorForTest(targetAdmin), target.ID, pending.ID, pending.Revision)
	must(t, err)
	if accepted.State != "active" || accepted.Revision != pending.Revision+1 {
		t.Fatalf("valid pending relationship did not survive the disables: %+v", accepted)
	}
}
