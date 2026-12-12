package crossspace_test

import (
	"net/http"
	"reflect"
	"testing"

	"ones.local/backend/internal/contracts/crossspacecontract"
	"ones.local/backend/internal/contracts/identitycontract"
	"ones.local/backend/internal/kernel/configmodel"
	"ones.local/backend/internal/platform/schema"
	"ones.local/backend/internal/tools/testworld"
	"ones.local/backend/internal/tools/testworld/pgfixture"
	"ones.local/backend/internal/tools/testworld/projectfixture"
)

func TestProjectCrossSpaceSharedPathsOnPostgres(t *testing.T) {
	ctx := t.Context()
	world := projectfixture.New(pgfixture.Open(t, ctx))
	crossSpace := world.CrossSpace
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	otherAdmin := testworld.Actor{TenantID: admin.TenantID, MemberID: "zhou"}
	source, err := world.Definition.CreateSpace(ctx, definitionActor(admin), "需求空间")
	must(t, err)
	target := createLinkTestProject(t, world, admin, "迭代空间")
	via, err := world.Definition.CreateSpace(ctx, definitionActor(admin), "路线图空间")
	must(t, err)
	for _, id := range []string{target.SpaceID, via.ID} {
		_, err := world.Definition.SetSpaceMember(ctx, definitionActor(admin), id, otherAdmin.MemberID, "member")
		must(t, err)
	}
	group, err := world.Definition.CreateSpaceUserGroup(ctx, definitionActor(admin), via.ID, identitycontract.CreateTenantPermissionGroupInput{
		Name: "路线图读者", MemberIDs: []string{admin.MemberID},
	})
	must(t, err)
	viaDraft := projectfixture.SampleDefinition()
	viaDraft.Types[0].Name = "路线图"
	viaDraft.Types[0].ReadGroupIDs = []string{group.ID}
	viaProject, err := createConfiguredProject(ctx, world.Definition, admin, configmodel.CreateProjectInput{Name: "路线图项目", SpaceID: via.ID}, viaDraft)
	must(t, err)
	_, err = world.Definition.SetProjectMember(ctx, definitionActor(admin), viaProject.ID, otherAdmin.MemberID, "viewer")
	must(t, err)
	sourceDraft := projectfixture.SampleDefinition()
	sourceDraft.Types[0].CrossSpaceFields = []crossspacecontract.ProjectCrossSpaceFieldDefinition{{ID: "iteration", Name: "规划迭代", Contexts: []string{"create", "detail"}}}
	project, err := createConfiguredProject(ctx, world.Definition, admin, configmodel.CreateProjectInput{
		Name: "需求项目", SpaceID: source.ID}, sourceDraft)
	must(t, err)
	_, err = world.Definition.SetProjectMember(ctx, definitionActor(admin), project.ID, otherAdmin.MemberID, "admin")
	must(t, err)
	connect := func(from, to crossspacecontract.CrossSpaceRelationEndpoint, name, reverseName string) crossspacecontract.CrossSpaceRelation {
		t.Helper()
		relation, err := crossSpace.CreateCrossSpaceRelation(ctx, crossSpaceActor(admin), from.SpaceID, crossspacecontract.CreateCrossSpaceRelationInput{
			Source: from, Target: to, Name: name, ReverseName: reverseName,
		})
		must(t, err)
		relation, err = crossSpace.AcceptCrossSpaceRelation(ctx, crossSpaceActor(admin), to.SpaceID, relation.ID, relation.Revision)
		must(t, err)
		return relation
	}
	sourceEndpoint := crossspacecontract.CrossSpaceRelationEndpoint{SpaceID: source.ID, ProjectID: project.ID, TypeID: "bug"}
	targetEndpoint := crossspacecontract.CrossSpaceRelationEndpoint{SpaceID: target.SpaceID, ProjectID: target.ID, TypeID: "bug"}
	viaEndpoint := crossspacecontract.CrossSpaceRelationEndpoint{SpaceID: via.ID, ProjectID: viaProject.ID, TypeID: "bug"}
	main := connect(sourceEndpoint, targetEndpoint, "规划迭代", "迭代需求")
	first := connect(viaEndpoint, sourceEndpoint, "路线需求", "所属路线")
	second := connect(targetEndpoint, viaEndpoint, "迭代所属路线", "路线迭代")
	wrong := connect(targetEndpoint, crossspacecontract.CrossSpaceRelationEndpoint{SpaceID: via.ID, ProjectID: viaProject.ID, TypeID: "requirement"}, "其他路线类型", "其他路线迭代")
	path := crossspacecontract.CrossSpaceCandidateSharedPath{SourceRelationID: first.ID, TargetRelationID: second.ID}
	read := func(actor testworld.Actor) []crossspacecontract.CrossSpaceCandidateSharedPathOption {
		t.Helper()
		config, err := crossSpace.ProjectCrossSpaceFieldBindings(ctx, crossSpaceActor(actor), project.ID)
		must(t, err)
		for _, option := range config.Options {
			if option.RelationID == main.ID {
				return option.SharedPathOptions
			}
		}
		t.Fatal("main relation missing from field options")
		return nil
	}
	set := func(actor testworld.Actor, revision int64, scope *crossspacecontract.CrossSpaceCandidateScope) (crossspacecontract.ProjectCrossSpaceFieldBindings, error) {
		t.Helper()
		return crossSpace.ReplaceProjectCrossSpaceFieldBindings(ctx, crossSpaceActor(actor), project.ID, crossspacecontract.ReplaceProjectCrossSpaceFieldBindingsInput{
			ExpectedRevision: revision,
			Bindings: []crossspacecontract.ProjectCrossSpaceFieldBinding{
				{TypeID: "bug", FieldID: "iteration", RelationID: main.ID, CandidateScope: scope},
			},
		})
	}
	want := []crossspacecontract.CrossSpaceCandidateSharedPathOption{{
		CrossSpaceCandidateSharedPath: path, SourceRelationName: "所属路线", TargetRelationName: "迭代所属路线",
		ViaSpaceID: via.ID, ViaTypeID: "bug", ViaSpaceName: via.Name, ViaTypeName: "路线图",
	}}
	if got := read(admin); !reflect.DeepEqual(got, want) {
		t.Fatalf("unexpected shared paths: %+v", got)
	}
	if got := read(otherAdmin); len(got) != 0 {
		t.Fatalf("scope catalogue leaked the group-restricted mediator: %+v", got)
	}
	_, err = set(otherAdmin, 0, &crossspacecontract.CrossSpaceCandidateScope{SharedPath: &path})
	requireDomainError(t, err, http.StatusBadRequest, "invalid_cross_space_candidate_scope")
	for _, invalidPath := range []crossspacecontract.CrossSpaceCandidateSharedPath{
		{SourceRelationID: first.ID, TargetRelationID: wrong.ID},
		{SourceRelationID: second.ID, TargetRelationID: first.ID},
		{SourceRelationID: main.ID, TargetRelationID: second.ID},
		{SourceRelationID: first.ID, TargetRelationID: first.ID},
	} {
		_, err := set(admin, 0, &crossspacecontract.CrossSpaceCandidateScope{SharedPath: &invalidPath})
		requireDomainError(t, err, http.StatusBadRequest, "invalid_cross_space_candidate_scope")
	}
	saved, err := set(admin, 0, &crossspacecontract.CrossSpaceCandidateScope{SharedPath: &path})
	must(t, err)
	if saved.Revision != 1 || !reflect.DeepEqual(saved.Bindings[0].CandidateScope.SharedPath, &path) {
		t.Fatalf("shared path not saved: %+v", saved.Bindings)
	}
	_, err = crossSpace.RevokeCrossSpaceRelation(ctx, crossSpaceActor(admin), via.ID, first.ID, first.Revision)
	must(t, err)
	if got := read(admin); len(got) != 0 {
		t.Fatalf("revoked relation remained an available path: %+v", got)
	}
	retained, err := set(admin, saved.Revision, nil)
	must(t, err)
	if retained.Revision != saved.Revision || !reflect.DeepEqual(retained.Bindings[0].CandidateScope.SharedPath, &path) {
		t.Fatalf("legacy save changed a revoked path: %+v", retained)
	}
	updated, err := set(admin, retained.Revision, &crossspacecontract.CrossSpaceCandidateScope{TitleContains: "发布", SharedPath: &path})
	must(t, err)
	if updated.Revision != retained.Revision+1 || updated.Bindings[0].CandidateScope.TitleContains != "发布" ||
		!reflect.DeepEqual(updated.Bindings[0].CandidateScope.SharedPath, &path) {
		t.Fatalf("editing an unrelated condition changed the revoked path: %+v", updated)
	}
	cleared, err := set(admin, updated.Revision, &crossspacecontract.CrossSpaceCandidateScope{})
	must(t, err)
	if cleared.Revision != updated.Revision+1 || cleared.Bindings[0].CandidateScope != nil {
		t.Fatalf("revoked path could not be removed: %+v", cleared)
	}
	_, err = set(admin, cleared.Revision, &crossspacecontract.CrossSpaceCandidateScope{SharedPath: &path})
	requireDomainError(t, err, http.StatusBadRequest, "invalid_cross_space_candidate_scope")
}
