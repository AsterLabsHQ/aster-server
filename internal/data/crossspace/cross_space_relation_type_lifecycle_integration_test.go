package crossspace_test

import (
	"net/http"
	"testing"

	crossspacemodel "github.com/AsterLabsHQ/aster-server/internal/biz/crossspace/model"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	identitymodel "github.com/AsterLabsHQ/aster-server/internal/biz/identity/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestCrossSpaceRelationTypeLifecycleOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	world := projectfixture.New(db)
	crossSpace := world.CrossSpace
	sourceAdmin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	targetAdmin := testworld.Actor{TenantID: sourceAdmin.TenantID, MemberID: "zhou"}
	source, err := world.Definition.CreateSpace(ctx, definitionActor(sourceAdmin), "研发需求")
	must(t, err)
	target, err := world.Definition.CreateSpace(ctx, definitionActor(targetAdmin), "缺陷交付")
	must(t, err)
	_, err = world.Definition.SetSpaceMember(ctx, definitionActor(sourceAdmin), source.ID, targetAdmin.MemberID, "member")
	must(t, err)
	_, err = world.Definition.SetSpaceMember(ctx, definitionActor(targetAdmin), target.ID, sourceAdmin.MemberID, "member")
	must(t, err)
	group, err := world.Identity.CreateTenantPermissionGroup(ctx, actorSubject(sourceAdmin), sourceAdmin.RequestID, identitymodel.CreateTenantPermissionGroupInput{
		Name: "可见交付类型", MemberIDs: []string{sourceAdmin.MemberID},
	})
	must(t, err)

	native := projectfixture.SampleDefinition()
	sourceProject, err := createConfiguredProject(ctx, world.Definition, sourceAdmin, configmodel.CreateProjectInput{Name: "研发需求项目", SpaceID: source.ID}, native)
	must(t, err)
	template, err := world.Definition.CreateTemplate(ctx, definitionActor(targetAdmin), configmodel.CreateTemplateInput{
		Name: "交付生命周期模板", SpaceID: target.ID, DraftOnly: true,
	})
	must(t, err)
	independent := projectfixture.SampleDefinition()
	independent.Types[0].ReadGroupIDs = []string{group.ID}
	saveTemplate := func(revision int64) configmodel.ProjectTemplateDraft {
		t.Helper()
		draft, err := world.Definition.SaveTemplateDraft(ctx, definitionActor(targetAdmin), template.ID, configmodel.SaveProjectTemplateDraftInput{
			Name: template.Name, DraftRevision: revision, Definition: &independent,
		})
		must(t, err)
		return draft
	}
	templateDraft := saveTemplate(1)
	firstRelease, err := world.Definition.PublishTemplateDraft(ctx, definitionActor(targetAdmin), template.ID, configmodel.PublishProjectTemplateDraftInput{DraftRevision: templateDraft.DraftRevision})
	must(t, err)
	targetProject, err := world.Definition.CreateProject(ctx, definitionActor(targetAdmin), configmodel.CreateProjectInput{Name: "缺陷交付项目", SpaceID: target.ID,
		TemplateID: template.ID, TemplateRevision: firstRelease.Revision})
	must(t, err)
	_, err = world.Definition.SetProjectMember(ctx, definitionActor(targetAdmin), targetProject.ID, sourceAdmin.MemberID, "viewer")
	must(t, err)
	// Each endpoint type is disabled by publishing that project's own definition.
	publishSource := func() {
		t.Helper()
		_, err := publishProjectDefinition(ctx, world.Definition, sourceAdmin, sourceProject.ID, native)
		must(t, err)
	}
	publishTarget := func() {
		t.Helper()
		_, err := publishProjectDefinition(ctx, world.Definition, targetAdmin, targetProject.ID, independent)
		must(t, err)
	}

	input := crossspacemodel.CreateCrossSpaceRelationInput{
		Name: "关联交付缺陷", ReverseName: "关联研发需求",
		Source: crossspacemodel.CrossSpaceRelationEndpoint{SpaceID: source.ID, ProjectID: sourceProject.ID, TypeID: "requirement"},
		Target: crossspacemodel.CrossSpaceRelationEndpoint{SpaceID: target.ID, ProjectID: targetProject.ID, TypeID: "bug", WorkflowIDs: []string{"regular"}},
	}
	first, err := crossSpace.CreateCrossSpaceRelation(ctx, crossSpaceActor(sourceAdmin), source.ID, input)
	must(t, err)

	// Editing the definitions without publishing them does not affect proposals or acceptance.
	native.Types[1].Disabled = true
	independent.Types[0].Disabled = true
	templateDraft = saveTemplate(templateDraft.DraftRevision)
	active, err := crossSpace.AcceptCrossSpaceRelation(ctx, crossSpaceActor(targetAdmin), target.ID, first.ID, first.Revision)
	must(t, err)
	input.Name = "待确认的交付关系"
	pending, err := crossSpace.CreateCrossSpaceRelation(ctx, crossSpaceActor(sourceAdmin), source.ID, input)
	must(t, err)
	input.Name = "停用期间不可建立"

	assertBlocked := func() {
		t.Helper()
		_, err := crossSpace.CreateCrossSpaceRelation(ctx, crossSpaceActor(sourceAdmin), source.ID, input)
		requireDomainError(t, err, http.StatusConflict, "work_item_type_disabled")
		_, err = crossSpace.AcceptCrossSpaceRelation(ctx, crossSpaceActor(targetAdmin), target.ID, pending.ID, pending.Revision)
		requireDomainError(t, err, http.StatusConflict, "work_item_type_disabled")
	}
	publishSource()
	assertBlocked()
	retry, err := crossSpace.AcceptCrossSpaceRelation(ctx, crossSpaceActor(targetAdmin), target.ID, active.ID, active.Revision)
	must(t, err)
	if retry.State != "active" || retry.Revision != active.Revision {
		t.Fatalf("published disable changed an accepted relation: %+v", retry)
	}

	native.Types[1].Disabled = false
	publishSource()
	publishTarget()
	assertBlocked()

	// A reader without the type permission cannot distinguish a disabled endpoint.
	_, err = world.Identity.UpdateTenantPermissionGroup(ctx, actorSubject(sourceAdmin), sourceAdmin.RequestID, group.ID, identitymodel.UpdateTenantPermissionGroupInput{
		Name: group.Name, Revision: group.Revision, Active: true,
	})
	must(t, err)
	_, err = crossSpace.CreateCrossSpaceRelation(ctx, crossSpaceActor(sourceAdmin), source.ID, input)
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

	revoked, err := crossSpace.RevokeCrossSpaceRelation(ctx, crossSpaceActor(targetAdmin), target.ID, active.ID, active.Revision)
	must(t, err)
	if revoked.State != "revoked" || revoked.Revision != active.Revision+1 {
		t.Fatalf("disabled counterpart prevented revocation: %+v", revoked)
	}
	independent.Types[0].Disabled = false
	publishTarget()
	accepted, err := crossSpace.AcceptCrossSpaceRelation(ctx, crossSpaceActor(targetAdmin), target.ID, pending.ID, pending.Revision)
	must(t, err)
	if accepted.State != "active" || accepted.Revision != pending.Revision+1 {
		t.Fatalf("valid pending relationship did not survive the disables: %+v", accepted)
	}
}
