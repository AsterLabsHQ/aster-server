package crossspace_test

import (
	"context"
	"net/http"
	"reflect"
	"testing"
	"time"

	crossspacemodel "github.com/AsterLabsHQ/aster-server/internal/biz/crossspace/model"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestProjectCrossSpaceFieldBindingsOnPostgres(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 40*time.Second)
	defer cancel()
	db := pgfixture.Open(t, ctx)
	world := projectfixture.New(db)
	crossSpace := world.CrossSpace
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	editor := testworld.Actor{TenantID: admin.TenantID, MemberID: "zhou"}
	space, err := world.Definition.CreateSpace(ctx, definitionActor(admin), "跨空间字段来源")
	must(t, err)
	peer := createLinkTestProject(t, world, admin, "跨空间字段目标")
	draft := projectfixture.SampleDefinition()
	draft.Types[0].CrossSpaceFields = []crossspacemodel.ProjectCrossSpaceFieldDefinition{
		{ID: "upstream", Name: "上游工作", Contexts: []string{"detail", "create"}, RequiredOnCreate: true, WorkflowIDs: []string{"regular"}},
		{ID: "downstream", Name: "交付工作", Contexts: []string{"detail"}, WorkflowIDs: []string{"regular"}},
		{ID: "any-flow", Name: "通用工作", Contexts: []string{"create"}},
	}
	template, err := projectfixture.PublishTemplate(ctx, world.Definition, definitionActor(admin), space.ID, draft)
	must(t, err)
	projectInput := configmodel.CreateProjectInput{Name: "使用关联字段", SpaceID: space.ID, TemplateID: template.ID, TemplateRevision: template.Revision}
	project, err := world.Definition.CreateProject(ctx, definitionActor(admin), projectInput)
	must(t, err)
	projectInput.Name = "独立项目映射"
	other, err := world.Definition.CreateProject(ctx, definitionActor(admin), projectInput)
	must(t, err)
	_, err = world.Definition.SetProjectMember(ctx, definitionActor(admin), project.ID, editor.MemberID, "editor")
	must(t, err)
	_, err = crossSpace.ProjectCrossSpaceFieldBindings(ctx, crossSpaceActor(editor), project.ID)
	requireDomainError(t, err, http.StatusForbidden, "project_admin_required")

	limit := 1
	input := crossspacemodel.CreateCrossSpaceRelationInput{Name: "交付对象", ReverseName: "来源对象", TargetMax: &limit,
		Source: crossspacemodel.CrossSpaceRelationEndpoint{SpaceID: peer.SpaceID, ProjectID: peer.ID, TypeID: "requirement"},
		Target: crossspacemodel.CrossSpaceRelationEndpoint{SpaceID: space.ID, ProjectID: project.ID, TypeID: "bug", WorkflowIDs: []string{"regular"}},
	}
	relation, err := crossSpace.CreateCrossSpaceRelation(ctx, crossSpaceActor(admin), peer.SpaceID, input)
	must(t, err)
	// The other project in the space needs its own relation: an endpoint applies to one project.
	otherInput := input
	otherInput.Name, otherInput.ReverseName = "其他项目交付对象", "其他项目来源对象"
	otherInput.Target.ProjectID = other.ID
	otherRelation, err := crossSpace.CreateCrossSpaceRelation(ctx, crossSpaceActor(admin), peer.SpaceID, otherInput)
	must(t, err)
	otherRelation, err = crossSpace.AcceptCrossSpaceRelation(ctx, crossSpaceActor(admin), space.ID, otherRelation.ID, otherRelation.Revision)
	must(t, err)
	makeBinding := func(field string) crossspacemodel.ProjectCrossSpaceFieldBinding {
		return crossspacemodel.ProjectCrossSpaceFieldBinding{TypeID: "bug", FieldID: field, RelationID: relation.ID, CandidateScope: &crossspacemodel.CrossSpaceCandidateScope{}}
	}
	save := func(revision int64, bindings ...crossspacemodel.ProjectCrossSpaceFieldBinding) (crossspacemodel.ProjectCrossSpaceFieldBindings, error) {
		return crossSpace.ReplaceProjectCrossSpaceFieldBindings(ctx, crossSpaceActor(admin), project.ID,
			crossspacemodel.ReplaceProjectCrossSpaceFieldBindingsInput{ExpectedRevision: revision, Bindings: bindings})
	}
	_, err = save(0, makeBinding("upstream"))
	requireDomainError(t, err, http.StatusBadRequest, "invalid_cross_space_field_binding")
	relation, err = crossSpace.AcceptCrossSpaceRelation(ctx, crossSpaceActor(admin), space.ID, relation.ID, relation.Revision)
	must(t, err)
	options, err := crossSpace.ProjectCrossSpaceFieldBindings(ctx, crossSpaceActor(admin), project.ID)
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
	if len(saved.Bindings) != 1 || !reflect.DeepEqual(saved.Bindings[0], makeBinding("upstream")) || saved.Revision != 1 {
		t.Fatalf("unexpected saved binding: %+v", saved)
	}
	unchanged, err := save(saved.Revision, makeBinding("upstream"))
	must(t, err)
	if unchanged.Revision != saved.Revision {
		t.Fatalf("no-op mapping update increments revision: %+v", unchanged)
	}
	_, err = save(0, makeBinding("downstream"))
	requireDomainError(t, err, http.StatusConflict, "stale_cross_space_field_bindings_revision")
	separate, err := crossSpace.ProjectCrossSpaceFieldBindings(ctx, crossSpaceActor(admin), other.ID)
	must(t, err)
	if separate.Revision != 0 || len(separate.Bindings) != 0 {
		t.Fatalf("mapping leaked between projects: %+v", separate)
	}

	draft.Types[0].CrossSpaceFields[0].WorkflowIDs = nil
	caller := definitionActor(admin)
	currentDraft, err := world.Definition.ProjectDefinitionDraft(ctx, caller, project.ID)
	must(t, err)
	broadened, err := world.Definition.SaveProjectDefinitionDraft(ctx, caller, project.ID, configmodel.SaveProjectDefinitionDraftInput{
		Revision: currentDraft.Revision, BaseProjectRevision: saved.ConfigRevision, Configuration: draft,
	})
	must(t, err)
	preview, err := world.Definition.PreviewProjectDefinitionDraft(ctx, caller, project.ID, configmodel.PreviewProjectDefinitionDraftInput{
		Revision: broadened.Revision, BaseProjectRevision: saved.ConfigRevision,
	})
	must(t, err)
	if len(preview.Issues) != 1 || preview.Issues[0].Code != "cross_space_field_binding_incompatible" {
		t.Fatalf("workflow broadening did not block incompatible grant: %+v", preview)
	}
	_, err = world.Definition.PublishProjectDefinitionDraft(ctx, caller, project.ID, configmodel.PublishProjectDefinitionDraftInput{
		Revision: broadened.Revision, BaseProjectRevision: saved.ConfigRevision,
	})
	requireDomainError(t, err, http.StatusConflict, "cross_space_field_binding_incompatible")

	draft.Types[0].CrossSpaceFields = draft.Types[0].CrossSpaceFields[1:]
	adopted, err := publishProjectDefinition(ctx, world.Definition, admin, project.ID, draft)
	must(t, err)
	current, err := crossSpace.ProjectCrossSpaceFieldBindings(ctx, crossSpaceActor(admin), project.ID)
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
		_, err := crossSpace.ReplaceProjectCrossSpaceFieldBindings(overlap, crossSpaceActor(admin), other.ID, crossspacemodel.ReplaceProjectCrossSpaceFieldBindingsInput{
			ExpectedRevision: 0, Bindings: []crossspacemodel.ProjectCrossSpaceFieldBinding{{TypeID: "bug", FieldID: "upstream", RelationID: otherRelation.ID, CandidateScope: &crossspacemodel.CrossSpaceCandidateScope{}}},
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
	separate, err = crossSpace.ProjectCrossSpaceFieldBindings(ctx, crossSpaceActor(admin), other.ID)
	must(t, err)
	if separate.Revision != 0 || len(separate.Bindings) != 0 || len(separate.Options) != 0 {
		t.Fatalf("binding save committed after losing authorization: %+v", separate)
	}
}
