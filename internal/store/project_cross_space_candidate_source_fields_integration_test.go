package store_test

import (
	"net/http"
	"reflect"
	"slices"
	"testing"

	"ones.local/backend/internal/store"
)

func TestProjectCrossSpaceCandidateSourceFieldsOnPostgres(t *testing.T) {
	ctx := t.Context()
	repo := store.CrossSpaceStoreForTest(openProjectModelTestDB(t, ctx))
	crossSpace := store.CrossSpaceServiceForTest(repo)
	admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	space, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(admin), "来源条件空间")
	must(t, err)
	peer := createLinkTestProject(t, repo, admin, "来源条件对端")
	draft := sampleProjectDefinition()
	draft.Revision = 1
	draft.Fields = append(draft.Fields,
		store.ProjectField{ID: "platform", Key: "platform", Name: "涉及端", Kind: "select",
			Options: []store.Option{{ID: "ios", Label: "iOS"}, {ID: "android", Label: "Android"}}},
		store.ProjectField{ID: "internal-route", Key: "internal-route", Name: "内部路线", Kind: "text"},
	)
	draft.Types[0].FieldBindings = append(draft.Types[0].FieldBindings,
		store.ProjectFieldBinding{FieldID: "platform"}, store.ProjectFieldBinding{FieldID: "internal-route", ReadRoleIDs: []string{"qa"}},
	)
	draft.Types[0].CrossSpaceFields = []store.ProjectCrossSpaceFieldDefinition{{ID: "delivery", Name: "交付", Contexts: []string{"detail"}}}
	release := publishDefinitionFixture(t, repo, admin, space.ID, draft)
	project, err := createProjectFromDefinition(ctx, repo, admin, store.CreateProjectInput{
		Name: "来源条件项目", SpaceID: space.ID}, release.Revision)
	must(t, err)
	relation, err := crossSpace.CreateCrossSpaceRelation(ctx, store.CrossSpaceActorForTest(admin), space.ID, store.CreateCrossSpaceRelationInput{
		Name: "来源交付", ReverseName: "交付来源",
		Source: store.CrossSpaceRelationEndpoint{SpaceID: space.ID, ProjectID: project.ID, TypeID: "bug"},
		Target: store.CrossSpaceRelationEndpoint{SpaceID: peer.SpaceID, ProjectID: peer.ID, TypeID: "bug"},
	})
	must(t, err)
	relation, err = crossSpace.AcceptCrossSpaceRelation(ctx, store.CrossSpaceActorForTest(admin), peer.SpaceID, relation.ID, relation.Revision)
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
	set := func(revision int64, scope *store.CrossSpaceCandidateScope) (store.ProjectCrossSpaceFieldBindings, error) {
		t.Helper()
		return crossSpace.ReplaceProjectCrossSpaceFieldBindings(ctx, store.CrossSpaceActorForTest(admin), project.ID, store.ReplaceProjectCrossSpaceFieldBindingsInput{
			ExpectedRevision: revision, Bindings: []store.ProjectCrossSpaceFieldBinding{
				{TypeID: "bug", FieldID: "delivery", RelationID: relation.ID, CandidateScope: scope},
			},
		})
	}
	hasField := func(fields []store.CrossSpaceCandidateField, id string) bool {
		return slices.ContainsFunc(fields, func(field store.CrossSpaceCandidateField) bool { return field.ID == id })
	}
	option := read().Options[0]
	if !hasField(option.SourceCandidateFields, "platform") || hasField(option.SourceCandidateFields, "internal-route") ||
		hasField(option.CandidateFields, "platform") || !hasField(option.CandidateFields, "priority") {
		t.Fatalf("unexpected source/target catalogue separation: %+v", option)
	}
	ios := store.CrossSpaceCandidateFieldCondition{FieldID: "platform", Kind: "select", Operator: "eq", Value: "ios"}
	android := store.CrossSpaceCandidateFieldCondition{FieldID: "platform", Kind: "select", Operator: "eq", Value: "android"}
	priority := store.CrossSpaceCandidateFieldCondition{FieldID: "priority", Kind: "select", Operator: "eq", Value: "urgent"}
	for _, rule := range []store.CrossSpaceCandidateSourceFieldRule{
		{ID: "private", When: []store.CrossSpaceCandidateFieldCondition{{FieldID: "internal-route", Kind: "text", Operator: "eq", Value: "hidden"}}, TitleContains: "iOS"},
		{ID: "option", When: []store.CrossSpaceCandidateFieldCondition{{FieldID: "platform", Kind: "select", Operator: "eq", Value: "missing"}}, TitleContains: "iOS"},
		{ID: "wrong-side", When: []store.CrossSpaceCandidateFieldCondition{ios}, FieldConditions: []store.CrossSpaceCandidateFieldCondition{ios}},
	} {
		_, err := set(0, &store.CrossSpaceCandidateScope{BySourceField: []store.CrossSpaceCandidateSourceFieldRule{rule}})
		requireDomainError(t, err, http.StatusBadRequest, "invalid_cross_space_candidate_scope")
	}
	iosRule := store.CrossSpaceCandidateSourceFieldRule{ID: "ios", When: []store.CrossSpaceCandidateFieldCondition{ios},
		TitleContains: "iOS", FieldConditions: []store.CrossSpaceCandidateFieldCondition{priority}}
	androidRule := store.CrossSpaceCandidateSourceFieldRule{ID: "android", When: []store.CrossSpaceCandidateFieldCondition{android}, TitleContains: "Android"}
	saved, err := set(0, &store.CrossSpaceCandidateScope{BySourceField: []store.CrossSpaceCandidateSourceFieldRule{iosRule, androidRule}})
	must(t, err)
	want := &store.CrossSpaceCandidateScope{BySourceField: []store.CrossSpaceCandidateSourceFieldRule{androidRule, iosRule}}
	ordered, err := set(saved.Revision, want)
	must(t, err)
	if saved.Revision != 1 || ordered.Revision != saved.Revision || !reflect.DeepEqual(read().Bindings[0].CandidateScope, want) {
		t.Fatalf("source rules failed canonical persistence: %+v", ordered)
	}

	draft, err = definitionFixtureDraft(ctx, repo, admin, space.ID)
	must(t, err)
	for i, binding := range draft.Types[0].FieldBindings {
		if binding.FieldID == "platform" {
			draft.Types[0].FieldBindings[i].ReadRoleIDs = []string{"qa"}
		}
	}
	newRelease := publishDefinitionFixture(t, repo, admin, space.ID, draft)
	if !hasField(read().Options[0].SourceCandidateFields, "platform") {
		t.Fatal("published but unadopted configuration changed the source catalogue")
	}
	_, err = publishDefinitionFixtureToProject(ctx, repo, admin, project.ID, saved.ConfigRevision, newRelease.Revision)
	must(t, err)
	adopted := read()
	if hasField(adopted.Options[0].SourceCandidateFields, "platform") || !reflect.DeepEqual(adopted.Bindings[0].CandidateScope, want) {
		t.Fatalf("adoption must hide restricted source metadata and preserve the existing rules: %+v", adopted)
	}
	legacy, err := set(adopted.Revision, nil)
	must(t, err)
	if legacy.Revision != adopted.Revision || !reflect.DeepEqual(legacy.Bindings[0].CandidateScope, want) {
		t.Fatalf("legacy save changed unavailable source rules: %+v", legacy)
	}
	modified := iosRule
	modified.When = []store.CrossSpaceCandidateFieldCondition{android}
	_, err = set(legacy.Revision, &store.CrossSpaceCandidateScope{BySourceField: []store.CrossSpaceCandidateSourceFieldRule{modified}})
	requireDomainError(t, err, http.StatusBadRequest, "invalid_cross_space_candidate_scope")
	reduced, err := set(legacy.Revision, &store.CrossSpaceCandidateScope{BySourceField: []store.CrossSpaceCandidateSourceFieldRule{iosRule}})
	must(t, err)
	if reduced.Revision != legacy.Revision+1 || !reflect.DeepEqual(reduced.Bindings[0].CandidateScope.BySourceField, []store.CrossSpaceCandidateSourceFieldRule{iosRule}) {
		t.Fatalf("could not remove an unavailable source rule: %+v", reduced)
	}
}
