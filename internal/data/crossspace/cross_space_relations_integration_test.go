package crossspace_test

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	crossspacemodel "github.com/AsterLabsHQ/aster-server/internal/biz/crossspace/model"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	identitymodel "github.com/AsterLabsHQ/aster-server/internal/biz/identity/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestCrossSpaceRelationsOnPostgres(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 40*time.Second)
	defer cancel()
	db := pgfixture.Open(t, ctx)
	world := projectfixture.New(db)
	crossSpace := world.CrossSpace
	sourceAdmin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	targetAdmin := testworld.Actor{TenantID: sourceAdmin.TenantID, MemberID: "zhou"}
	source, err := world.Definition.CreateSpace(ctx, definitionActor(sourceAdmin), "需求空间")
	must(t, err)
	target, err := world.Definition.CreateSpace(ctx, definitionActor(targetAdmin), "交付空间")
	must(t, err)
	_, err = world.Definition.SetSpaceMember(ctx, definitionActor(targetAdmin), target.ID, sourceAdmin.MemberID, "member")
	must(t, err)
	group, err := world.Identity.CreateTenantPermissionGroup(ctx, actorSubject(sourceAdmin), sourceAdmin.RequestID, identitymodel.CreateTenantPermissionGroupInput{
		Name: "保密交付", MemberIDs: []string{"chen"},
	})
	must(t, err)

	canonical := projectfixture.SampleDefinition()
	canonical.Types[1].ReadGroupIDs = []string{group.ID}
	sourceProject, err := createConfiguredProject(ctx, world.Definition, sourceAdmin, configmodel.CreateProjectInput{Name: "需求项目", SpaceID: source.ID}, canonical)
	must(t, err)
	identity, err := world.Definition.CreateTemplate(ctx, definitionActor(targetAdmin), configmodel.CreateTemplateInput{
		Name: "独立交付模板", SpaceID: target.ID, DraftOnly: true,
	})
	must(t, err)
	independent := projectfixture.SampleDefinition()
	independent.Types[0].ReadGroupIDs = []string{group.ID}
	templateDraft, err := world.Definition.SaveTemplateDraft(ctx, definitionActor(targetAdmin), identity.ID, configmodel.SaveProjectTemplateDraftInput{
		Name: identity.Name, DraftRevision: 1, Definition: &independent,
	})
	must(t, err)
	identityRelease, err := world.Definition.PublishTemplateDraft(ctx, definitionActor(targetAdmin), identity.ID, configmodel.PublishProjectTemplateDraftInput{DraftRevision: templateDraft.DraftRevision})
	must(t, err)
	targetProject, err := world.Definition.CreateProject(ctx, definitionActor(targetAdmin), configmodel.CreateProjectInput{Name: "交付项目", SpaceID: target.ID,
		TemplateID: identity.ID, TemplateRevision: identityRelease.Revision})
	must(t, err)
	_, err = world.Definition.SetProjectMember(ctx, definitionActor(targetAdmin), targetProject.ID, sourceAdmin.MemberID, "viewer")
	must(t, err)

	limit := 2
	input := crossspacemodel.CreateCrossSpaceRelationInput{
		Name: "  交付缺陷  ", ReverseName: "所属需求", SourceMax: &limit,
		Source: crossspacemodel.CrossSpaceRelationEndpoint{SpaceID: source.ID, ProjectID: sourceProject.ID, TypeID: "requirement"},
		Target: crossspacemodel.CrossSpaceRelationEndpoint{SpaceID: target.ID, ProjectID: targetProject.ID, TypeID: "bug", WorkflowIDs: []string{"regular", "hotfix"}},
	}
	_, err = crossSpace.CreateCrossSpaceRelation(ctx, crossSpaceActor(sourceAdmin), source.ID, input)
	requireDomainError(t, err, http.StatusNotFound, "cross_space_relation_definition_not_found")
	group, err = world.Identity.UpdateTenantPermissionGroup(ctx, actorSubject(sourceAdmin), sourceAdmin.RequestID, group.ID, identitymodel.UpdateTenantPermissionGroupInput{
		Name: group.Name, Revision: group.Revision, Active: true, MemberIDs: []string{"chen", sourceAdmin.MemberID},
	})
	must(t, err)
	wrongFlow := input
	wrongFlow.Target.WorkflowIDs = []string{"unknown"}
	_, err = crossSpace.CreateCrossSpaceRelation(ctx, crossSpaceActor(sourceAdmin), source.ID, wrongFlow)
	requireDomainError(t, err, http.StatusNotFound, "cross_space_relation_definition_not_found")
	_, err = db.ExecContext(ctx, `INSERT INTO tenants (id,name, slug) VALUES ('outside-relation-tenant', '另一组织', 'outside-relation-tenant');
		INSERT INTO spaces (tenant_id,id,name) VALUES ('outside-relation-tenant','outside-relation-space','另一空间')`)
	must(t, err)
	foreign := input
	foreign.Target.SpaceID = "outside-relation-space"
	_, err = crossSpace.CreateCrossSpaceRelation(ctx, crossSpaceActor(sourceAdmin), source.ID, foreign)
	requireDomainError(t, err, http.StatusNotFound, "space_not_found")

	relation, err := crossSpace.CreateCrossSpaceRelation(ctx, crossSpaceActor(sourceAdmin), source.ID, input)
	must(t, err)
	if relation.State != "pending" || relation.Revision != 1 || relation.Name != "交付缺陷" ||
		!slices.Equal(relation.Target.WorkflowIDs, []string{"hotfix", "regular"}) {
		t.Fatalf("incorrect proposed relation: %+v", relation)
	}
	_, err = crossSpace.CreateCrossSpaceRelation(ctx, crossSpaceActor(sourceAdmin), source.ID, input)
	requireDomainError(t, err, http.StatusConflict, "duplicate_cross_space_relation")
	_, err = crossSpace.CrossSpaceRelations(ctx, crossSpaceActor(sourceAdmin), target.ID)
	requireDomainError(t, err, http.StatusForbidden, "space_admin_required")
	_, err = crossSpace.AcceptCrossSpaceRelation(ctx, crossSpaceActor(sourceAdmin), source.ID, relation.ID, relation.Revision)
	requireDomainError(t, err, http.StatusForbidden, "cross_space_relation_target_required")
	_, err = crossSpace.AcceptCrossSpaceRelation(ctx, crossSpaceActor(targetAdmin), target.ID, relation.ID, relation.Revision)
	requireDomainError(t, err, http.StatusNotFound, "space_not_found")
	_, err = world.Definition.SetSpaceMember(ctx, definitionActor(sourceAdmin), source.ID, targetAdmin.MemberID, "member")
	must(t, err)
	_, err = crossSpace.AcceptCrossSpaceRelation(ctx, crossSpaceActor(targetAdmin), target.ID, relation.ID, relation.Revision)
	requireDomainError(t, err, http.StatusNotFound, "cross_space_relation_definition_not_found")
	_, err = world.Identity.UpdateTenantPermissionGroup(ctx, actorSubject(sourceAdmin), sourceAdmin.RequestID, group.ID, identitymodel.UpdateTenantPermissionGroupInput{
		Name: group.Name, Revision: group.Revision, Active: true, MemberIDs: []string{"chen", sourceAdmin.MemberID, targetAdmin.MemberID},
	})
	must(t, err)
	_, err = db.ExecContext(ctx, `ALTER TABLE event_outbox ADD CONSTRAINT reject_cross_space_accept
		CHECK (event_type <> 'project.cross_space_relation_accepted') NOT VALID`)
	must(t, err)
	_, err = crossSpace.AcceptCrossSpaceRelation(ctx, crossSpaceActor(targetAdmin), target.ID, relation.ID, relation.Revision)
	var enqueueError *pgconn.PgError
	if !errors.As(err, &enqueueError) || enqueueError.ConstraintName != "reject_cross_space_accept" {
		t.Fatalf("unexpected acceptance failure: %v", err)
	}
	_, err = db.ExecContext(ctx, `ALTER TABLE event_outbox DROP CONSTRAINT reject_cross_space_accept`)
	must(t, err)
	relations, err := crossSpace.CrossSpaceRelations(ctx, crossSpaceActor(targetAdmin), target.ID)
	must(t, err)
	if len(relations) != 1 || relations[0].Revision != relation.Revision || relations[0].State != "pending" {
		t.Fatalf("failed event changed relationship: %+v", relations)
	}
	active, err := crossSpace.AcceptCrossSpaceRelation(ctx, crossSpaceActor(targetAdmin), target.ID, relation.ID, relation.Revision)
	must(t, err)
	if active.State != "active" || active.Revision != 2 {
		t.Fatalf("incorrect accepted relation: %+v", active)
	}
	must(t, world.Definition.RemoveSpaceMember(ctx, definitionActor(targetAdmin), target.ID, sourceAdmin.MemberID))
	_, err = crossSpace.RevokeCrossSpaceRelation(ctx, crossSpaceActor(sourceAdmin), source.ID, relation.ID, relation.Revision)
	requireDomainError(t, err, http.StatusConflict, "stale_cross_space_relation_revision")
	revoked, err := crossSpace.RevokeCrossSpaceRelation(ctx, crossSpaceActor(sourceAdmin), source.ID, relation.ID, active.Revision)
	must(t, err)
	if revoked.State != "revoked" || revoked.Revision != 3 {
		t.Fatalf("incorrect revoked relation: %+v", revoked)
	}
	_, err = crossSpace.AcceptCrossSpaceRelation(ctx, crossSpaceActor(targetAdmin), target.ID, relation.ID, revoked.Revision)
	requireDomainError(t, err, http.StatusConflict, "invalid_cross_space_relation_state")
	for _, side := range []string{sourceProject.ID, targetProject.ID} {
		var events, audits int
		must(t, db.QueryRowContext(ctx, `SELECT count(*) FROM event_outbox
			WHERE tenant_id = $1 AND project_id = $2 AND payload->'resource'->>'id' = $3`, sourceAdmin.TenantID, side, relation.ID).Scan(&events))
		must(t, db.QueryRowContext(ctx, `SELECT count(*) FROM audit_events
			WHERE tenant_id = $1 AND project_id = $2 AND resource_id = $3`, sourceAdmin.TenantID, side, relation.ID).Scan(&audits))
		if events != 3 || audits != 3 {
			t.Fatalf("unexpected audit and event counts for %s: %d %d", side, audits, events)
		}
	}
}
