package crossspace_test

import (
	"net/http"
	"reflect"
	"slices"
	"testing"

	"ones.local/backend/internal/contracts/crossspacecontract"
	"ones.local/backend/internal/contracts/definitioncontract"
	"ones.local/backend/internal/contracts/identitycontract"
	"ones.local/backend/internal/domain/definition"
	"ones.local/backend/internal/kernel/configmodel"
	"ones.local/backend/internal/platform/schema"
	"ones.local/backend/internal/tools/testworld"
	"ones.local/backend/internal/tools/testworld/pgfixture"
	"ones.local/backend/internal/tools/testworld/projectfixture"
)

func TestProjectCrossSpaceCandidateFieldsOnPostgres(t *testing.T) {
	ctx := t.Context()
	world := projectfixture.New(pgfixture.Open(t, ctx))
	crossSpace := world.CrossSpace
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	owner := testworld.Actor{TenantID: admin.TenantID, MemberID: "zhou"}
	space, err := world.Definition.CreateSpace(ctx, definitionActor(admin), "关联范围来源")
	must(t, err)
	peer, err := world.Definition.CreateSpace(ctx, definitionActor(owner), "关联范围目标")
	must(t, err)
	_, err = world.Definition.SetSpaceMember(ctx, definitionActor(owner), peer.ID, admin.MemberID, "member")
	must(t, err)
	_, err = world.Definition.SetSpaceMember(ctx, definitionActor(admin), space.ID, owner.MemberID, "member")
	must(t, err)
	group, err := world.Definition.CreateSpaceUserGroup(ctx, definitionActor(owner), peer.ID, identitycontract.CreateTenantPermissionGroupInput{
		Name: "交付负责人", MemberIDs: []string{admin.MemberID},
	})
	must(t, err)

	draft := projectfixture.SampleDefinition()
	draft.Types[0].CrossSpaceFields = []crossspacecontract.ProjectCrossSpaceFieldDefinition{{ID: "delivery", Name: "交付", Contexts: []string{"detail"}}}
	project, err := createConfiguredProject(ctx, world.Definition, admin, configmodel.CreateProjectInput{
		Name: "候选条件", SpaceID: space.ID}, draft)
	must(t, err)
	_, err = world.Definition.ReplaceSpaceBusinessLines(ctx, definitionActor(admin), space.ID, definition.ReplaceBusinessLineDirectoryInput{
		Items: []definitioncontract.BusinessLineDefinition{{ID: "mobile", Name: "移动端", Active: true}},
	})
	must(t, err)

	peerDraft := projectfixture.SampleDefinition()
	peerDraft.Types[0].ReadGroupIDs = []string{group.ID}
	peerDraft.Fields = append(peerDraft.Fields,
		configmodel.ProjectField{ID: "client", Key: "client", Name: "客户端", Kind: "multi_select", Options: []configmodel.Option{{ID: "ios", Label: "iOS"}}},
		configmodel.ProjectField{ID: "internal", Key: "internal", Name: "仅交付负责人", Kind: "text"},
		configmodel.ProjectField{ID: "qa-note", Key: "qa-note", Name: "仅质量确认", Kind: "text"},
	)
	peerDraft.Types[0].FieldBindings = append(peerDraft.Types[0].FieldBindings,
		configmodel.ProjectFieldBinding{FieldID: "client"},
		configmodel.ProjectFieldBinding{FieldID: "internal", ReadGroupIDs: []string{group.ID}},
		configmodel.ProjectFieldBinding{FieldID: "qa-note", ReadRoleIDs: []string{"qa"}},
	)
	peerProject, err := createConfiguredProject(ctx, world.Definition, owner, configmodel.CreateProjectInput{Name: "交付对端", SpaceID: peer.ID}, peerDraft)
	must(t, err)
	_, err = world.Definition.SetProjectMember(ctx, definitionActor(owner), peerProject.ID, admin.MemberID, "viewer")
	must(t, err)
	relation, err := crossSpace.CreateCrossSpaceRelation(ctx, crossSpaceActor(admin), space.ID, crossspacecontract.CreateCrossSpaceRelationInput{
		Name: "交付", ReverseName: "反向交付",
		Source: crossspacecontract.CrossSpaceRelationEndpoint{SpaceID: space.ID, ProjectID: project.ID, TypeID: "bug"},
		Target: crossspacecontract.CrossSpaceRelationEndpoint{SpaceID: peer.ID, ProjectID: peerProject.ID, TypeID: "bug"},
	})
	must(t, err)
	relation, err = crossSpace.AcceptCrossSpaceRelation(ctx, crossSpaceActor(owner), peer.ID, relation.ID, relation.Revision)
	must(t, err)
	read := func() crossspacecontract.ProjectCrossSpaceFieldBindings {
		t.Helper()
		config, err := crossSpace.ProjectCrossSpaceFieldBindings(ctx, crossSpaceActor(admin), project.ID)
		must(t, err)
		if len(config.Options) != 1 {
			t.Fatalf("expected one binding option: %+v", config.Options)
		}
		return config
	}
	available := read().Options[0].CandidateFields
	if len(available) != 3 || !slices.ContainsFunc(available, func(field crossspacecontract.CrossSpaceCandidateField) bool {
		return field.ID == "client" && field.Kind == "multi_select" && reflect.DeepEqual(field.Options, []configmodel.Option{{ID: "ios", Label: "iOS"}})
	}) || slices.ContainsFunc(available, func(field crossspacecontract.CrossSpaceCandidateField) bool {
		return field.ID == "internal" || field.ID == "qa-note"
	}) {
		t.Fatalf("candidate catalogue leaked restricted fields or missed public options: %+v", available)
	}

	binding := crossspacecontract.ProjectCrossSpaceFieldBinding{TypeID: "bug", FieldID: "delivery", RelationID: relation.ID}
	set := func(revision int64, scope *crossspacecontract.CrossSpaceCandidateScope) (crossspacecontract.ProjectCrossSpaceFieldBindings, error) {
		t.Helper()
		binding.CandidateScope = scope
		return crossSpace.ReplaceProjectCrossSpaceFieldBindings(ctx, crossSpaceActor(admin), project.ID, crossspacecontract.ReplaceProjectCrossSpaceFieldBindingsInput{
			ExpectedRevision: revision, Bindings: []crossspacecontract.ProjectCrossSpaceFieldBinding{binding},
		})
	}
	for _, condition := range []crossspacecontract.CrossSpaceCandidateFieldCondition{
		{FieldID: "internal", Kind: "text", Operator: "eq", Value: "私密文本"},
		{FieldID: "qa-note", Kind: "text", Operator: "contains", Value: "私密文本"},
		{FieldID: "client", Kind: "multi_select", Operator: "contains", Value: "missing"},
		{FieldID: "priority", Kind: "text", Operator: "eq", Value: "urgent"},
	} {
		_, err := set(0, &crossspacecontract.CrossSpaceCandidateScope{FieldConditions: []crossspacecontract.CrossSpaceCandidateFieldCondition{condition}})
		requireDomainError(t, err, http.StatusBadRequest, "invalid_cross_space_candidate_scope")
	}
	scope := &crossspacecontract.CrossSpaceCandidateScope{
		FieldConditions: []crossspacecontract.CrossSpaceCandidateFieldCondition{{FieldID: "priority", Kind: "select", Operator: "eq", Value: "urgent"}},
		ByBusinessLine: []crossspacecontract.CrossSpaceCandidateBusinessLineRule{{BusinessLineID: "mobile", FieldConditions: []crossspacecontract.CrossSpaceCandidateFieldCondition{
			{FieldID: "client", Kind: "multi_select", Operator: "contains", Value: "ios"},
		}}},
	}
	saved, err := set(0, scope)
	must(t, err)
	if saved.Revision != 1 || !reflect.DeepEqual(read().Bindings[0].CandidateScope, scope) {
		t.Fatalf("candidate predicates were not persisted: %+v", saved)
	}
	must(t, world.Definition.RemoveSpaceMember(ctx, definitionActor(owner), peer.ID, admin.MemberID))
	if actual := read().Options[0].CandidateFields; len(actual) != 0 {
		t.Fatalf("candidate catalogue still disclosed peer fields after revocation: %+v", actual)
	}
	legacy, err := set(saved.Revision, nil)
	must(t, err)
	if legacy.Revision != saved.Revision || !reflect.DeepEqual(legacy.Bindings[0].CandidateScope, scope) {
		t.Fatalf("legacy client lost its existing candidate predicates: %+v", legacy)
	}
	modified := *scope
	modified.FieldConditions = []crossspacecontract.CrossSpaceCandidateFieldCondition{{FieldID: "priority", Kind: "select", Operator: "eq", Value: "normal"}}
	_, err = set(saved.Revision, &modified)
	requireDomainError(t, err, http.StatusBadRequest, "invalid_cross_space_candidate_scope")
	scope.TitleContains = "交付"
	updated, err := set(saved.Revision, scope)
	must(t, err)
	if updated.Revision != saved.Revision+1 || !reflect.DeepEqual(updated.Bindings[0].CandidateScope, scope) {
		t.Fatalf("changing a builtin condition did not preserve unavailable predicates: %+v", updated)
	}
	cleared, err := set(updated.Revision, &crossspacecontract.CrossSpaceCandidateScope{})
	must(t, err)
	if cleared.Revision != updated.Revision+1 || cleared.Bindings[0].CandidateScope != nil {
		t.Fatalf("formerly accessible scope could not be cleared: %+v", cleared)
	}
}
