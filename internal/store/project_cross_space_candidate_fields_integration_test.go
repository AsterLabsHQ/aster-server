package store_test

import (
	"net/http"
	"reflect"
	"slices"
	"testing"

	"ones.local/backend/internal/store"
	"ones.local/backend/internal/testworld/definitionfixture"
)

func TestProjectCrossSpaceCandidateFieldsOnPostgres(t *testing.T) {
	ctx := t.Context()
	repo := store.AttachCrossSpaceForTest(newIdentityStoreForTest(openProjectModelTestDB(t, ctx)))
	crossSpace := store.CrossSpaceServiceForTest(repo)
	admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	owner := store.Principal{TenantID: admin.TenantID, MemberID: "zhou"}
	space, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(admin), "关联范围来源")
	must(t, err)
	peer, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(owner), "关联范围目标")
	must(t, err)
	_, err = definitionServiceForTest(repo).SetSpaceMember(ctx, definitionActorForTest(owner), peer.ID, admin.MemberID, "member")
	must(t, err)
	_, err = definitionServiceForTest(repo).SetSpaceMember(ctx, definitionActorForTest(admin), space.ID, owner.MemberID, "member")
	must(t, err)
	group, err := definitionServiceForTest(repo).CreateSpaceUserGroup(ctx, definitionActorForTest(owner), peer.ID, store.CreateTenantPermissionGroupInput{
		Name: "交付负责人", MemberIDs: []string{admin.MemberID},
	})
	must(t, err)

	draft := sampleProjectDefinition()
	draft.Revision = 1
	draft.Types[0].CrossSpaceFields = []store.ProjectCrossSpaceFieldDefinition{{ID: "delivery", Name: "交付", Contexts: []string{"detail"}}}
	release := publishDefinitionFixture(t, repo, admin, space.ID, draft)
	project, err := createProjectFromDefinition(ctx, repo, admin, store.CreateProjectInput{
		Name: "候选条件", SpaceID: space.ID}, release.Revision)
	must(t, err)
	_, err = definitionServiceForTest(repo).ReplaceSpaceBusinessLines(ctx, definitionActorForTest(admin), space.ID, definitionfixture.ReplaceBusinessLineDirectoryInput{
		Items: []store.BusinessLineDefinition{{ID: "mobile", Name: "移动端", Active: true}},
	})
	must(t, err)

	peerDraft := sampleProjectDefinition()
	peerDraft.Revision = 1
	peerDraft.Types[0].ReadGroupIDs = []string{group.ID}
	peerDraft.Fields = append(peerDraft.Fields,
		store.ProjectField{ID: "client", Key: "client", Name: "客户端", Kind: "multi_select", Options: []store.Option{{ID: "ios", Label: "iOS"}}},
		store.ProjectField{ID: "internal", Key: "internal", Name: "仅交付负责人", Kind: "text"},
		store.ProjectField{ID: "qa-note", Key: "qa-note", Name: "仅质量确认", Kind: "text"},
	)
	peerDraft.Types[0].FieldBindings = append(peerDraft.Types[0].FieldBindings,
		store.ProjectFieldBinding{FieldID: "client"},
		store.ProjectFieldBinding{FieldID: "internal", ReadGroupIDs: []string{group.ID}},
		store.ProjectFieldBinding{FieldID: "qa-note", ReadRoleIDs: []string{"qa"}},
	)
	peerRelease := publishDefinitionFixture(t, repo, owner, peer.ID, peerDraft)
	peerProject, err := createProjectFromDefinition(ctx, repo, owner, store.CreateProjectInput{Name: "交付对端", SpaceID: peer.ID}, peerRelease.Revision)
	must(t, err)
	_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(owner), peerProject.ID, admin.MemberID, "viewer")
	must(t, err)
	relation, err := crossSpace.CreateCrossSpaceRelation(ctx, store.CrossSpaceActorForTest(admin), space.ID, store.CreateCrossSpaceRelationInput{
		Name: "交付", ReverseName: "反向交付",
		Source: store.CrossSpaceRelationEndpoint{SpaceID: space.ID, ProjectID: project.ID, TypeID: "bug"},
		Target: store.CrossSpaceRelationEndpoint{SpaceID: peer.ID, ProjectID: peerProject.ID, TypeID: "bug"},
	})
	must(t, err)
	relation, err = crossSpace.AcceptCrossSpaceRelation(ctx, store.CrossSpaceActorForTest(owner), peer.ID, relation.ID, relation.Revision)
	must(t, err)
	read := func() store.ProjectCrossSpaceFieldBindings {
		t.Helper()
		config, err := crossSpace.ProjectCrossSpaceFieldBindings(ctx, store.CrossSpaceActorForTest(admin), project.ID)
		must(t, err)
		if len(config.Options) != 1 {
			t.Fatalf("expected one binding option: %+v", config.Options)
		}
		return config
	}
	available := read().Options[0].CandidateFields
	if len(available) != 3 || !slices.ContainsFunc(available, func(field store.CrossSpaceCandidateField) bool {
		return field.ID == "client" && field.Kind == "multi_select" && reflect.DeepEqual(field.Options, []store.Option{{ID: "ios", Label: "iOS"}})
	}) || slices.ContainsFunc(available, func(field store.CrossSpaceCandidateField) bool {
		return field.ID == "internal" || field.ID == "qa-note"
	}) {
		t.Fatalf("candidate catalogue leaked restricted fields or missed public options: %+v", available)
	}

	binding := store.ProjectCrossSpaceFieldBinding{TypeID: "bug", FieldID: "delivery", RelationID: relation.ID}
	set := func(revision int64, scope *store.CrossSpaceCandidateScope) (store.ProjectCrossSpaceFieldBindings, error) {
		t.Helper()
		binding.CandidateScope = scope
		return crossSpace.ReplaceProjectCrossSpaceFieldBindings(ctx, store.CrossSpaceActorForTest(admin), project.ID, store.ReplaceProjectCrossSpaceFieldBindingsInput{
			ExpectedRevision: revision, Bindings: []store.ProjectCrossSpaceFieldBinding{binding},
		})
	}
	for _, condition := range []store.CrossSpaceCandidateFieldCondition{
		{FieldID: "internal", Kind: "text", Operator: "eq", Value: "私密文本"},
		{FieldID: "qa-note", Kind: "text", Operator: "contains", Value: "私密文本"},
		{FieldID: "client", Kind: "multi_select", Operator: "contains", Value: "missing"},
		{FieldID: "priority", Kind: "text", Operator: "eq", Value: "urgent"},
	} {
		_, err := set(0, &store.CrossSpaceCandidateScope{FieldConditions: []store.CrossSpaceCandidateFieldCondition{condition}})
		requireDomainError(t, err, http.StatusBadRequest, "invalid_cross_space_candidate_scope")
	}
	scope := &store.CrossSpaceCandidateScope{
		FieldConditions: []store.CrossSpaceCandidateFieldCondition{{FieldID: "priority", Kind: "select", Operator: "eq", Value: "urgent"}},
		ByBusinessLine: []store.CrossSpaceCandidateBusinessLineRule{{BusinessLineID: "mobile", FieldConditions: []store.CrossSpaceCandidateFieldCondition{
			{FieldID: "client", Kind: "multi_select", Operator: "contains", Value: "ios"},
		}}},
	}
	saved, err := set(0, scope)
	must(t, err)
	if saved.Revision != 1 || !reflect.DeepEqual(read().Bindings[0].CandidateScope, scope) {
		t.Fatalf("candidate predicates were not persisted: %+v", saved)
	}
	must(t, definitionServiceForTest(repo).RemoveSpaceMember(ctx, definitionActorForTest(owner), peer.ID, admin.MemberID))
	if actual := read().Options[0].CandidateFields; len(actual) != 0 {
		t.Fatalf("candidate catalogue still disclosed peer fields after revocation: %+v", actual)
	}
	legacy, err := set(saved.Revision, nil)
	must(t, err)
	if legacy.Revision != saved.Revision || !reflect.DeepEqual(legacy.Bindings[0].CandidateScope, scope) {
		t.Fatalf("legacy client lost its existing candidate predicates: %+v", legacy)
	}
	modified := *scope
	modified.FieldConditions = []store.CrossSpaceCandidateFieldCondition{{FieldID: "priority", Kind: "select", Operator: "eq", Value: "normal"}}
	_, err = set(saved.Revision, &modified)
	requireDomainError(t, err, http.StatusBadRequest, "invalid_cross_space_candidate_scope")
	scope.TitleContains = "交付"
	updated, err := set(saved.Revision, scope)
	must(t, err)
	if updated.Revision != saved.Revision+1 || !reflect.DeepEqual(updated.Bindings[0].CandidateScope, scope) {
		t.Fatalf("changing a builtin condition did not preserve unavailable predicates: %+v", updated)
	}
	cleared, err := set(updated.Revision, &store.CrossSpaceCandidateScope{})
	must(t, err)
	if cleared.Revision != updated.Revision+1 || cleared.Bindings[0].CandidateScope != nil {
		t.Fatalf("formerly accessible scope could not be cleared: %+v", cleared)
	}
}
