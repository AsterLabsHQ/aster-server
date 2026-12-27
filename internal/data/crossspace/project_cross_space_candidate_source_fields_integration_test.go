package crossspace_test

import (
	"net/http"
	"reflect"
	"slices"
	"testing"

	crossspacemodel "github.com/AsterLabsHQ/aster-server/internal/biz/crossspace/model"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestProjectCrossSpaceCandidateSourceFieldsOnPostgres(t *testing.T) {
	ctx := t.Context()
	world := projectfixture.New(pgfixture.Open(t, ctx))
	crossSpace := world.CrossSpace
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	space, err := world.Definition.CreateSpace(ctx, definitionActor(admin), "来源条件空间")
	must(t, err)
	peer := createLinkTestProject(t, world, admin, "来源条件对端")
	draft := projectfixture.SampleDefinition()
	draft.Fields = append(draft.Fields,
		configmodel.ProjectField{ID: "platform", Key: "platform", Name: "涉及端", Kind: "select",
			Options: []configmodel.Option{{ID: "ios", Label: "iOS"}, {ID: "android", Label: "Android"}}},
		configmodel.ProjectField{ID: "internal-route", Key: "internal-route", Name: "内部路线", Kind: "text"},
	)
	draft.Types[0].FieldBindings = append(draft.Types[0].FieldBindings,
		configmodel.ProjectFieldBinding{FieldID: "platform"}, configmodel.ProjectFieldBinding{FieldID: "internal-route", ReadRoleIDs: []string{"qa"}},
	)
	draft.Types[0].CrossSpaceFields = []crossspacemodel.ProjectCrossSpaceFieldDefinition{{ID: "delivery", Name: "交付", Contexts: []string{"detail"}}}
	project, err := createConfiguredProject(ctx, world.Definition, admin, configmodel.CreateProjectInput{
		Name: "来源条件项目", SpaceID: space.ID}, draft)
	must(t, err)
	relation, err := crossSpace.CreateCrossSpaceRelation(ctx, crossSpaceActor(admin), space.ID, crossspacemodel.CreateCrossSpaceRelationInput{
		Name: "来源交付", ReverseName: "交付来源",
		Source: crossspacemodel.CrossSpaceRelationEndpoint{SpaceID: space.ID, ProjectID: project.ID, TypeID: "bug"},
		Target: crossspacemodel.CrossSpaceRelationEndpoint{SpaceID: peer.SpaceID, ProjectID: peer.ID, TypeID: "bug"},
	})
	must(t, err)
	relation, err = crossSpace.AcceptCrossSpaceRelation(ctx, crossSpaceActor(admin), peer.SpaceID, relation.ID, relation.Revision)
	must(t, err)
	read := func() crossspacemodel.ProjectCrossSpaceFieldBindings {
		t.Helper()
		config, err := crossSpace.ProjectCrossSpaceFieldBindings(ctx, crossSpaceActor(admin), project.ID)
		must(t, err)
		if len(config.Options) != 1 {
			t.Fatalf("expected one binding option: %+v", config.Options)
		}
		return config
	}
	set := func(revision int64, scope *crossspacemodel.CrossSpaceCandidateScope) (crossspacemodel.ProjectCrossSpaceFieldBindings, error) {
		t.Helper()
		return crossSpace.ReplaceProjectCrossSpaceFieldBindings(ctx, crossSpaceActor(admin), project.ID, crossspacemodel.ReplaceProjectCrossSpaceFieldBindingsInput{
			ExpectedRevision: revision, Bindings: []crossspacemodel.ProjectCrossSpaceFieldBinding{
				{TypeID: "bug", FieldID: "delivery", RelationID: relation.ID, CandidateScope: scope},
			},
		})
	}
	hasField := func(fields []crossspacemodel.CrossSpaceCandidateField, id string) bool {
		return slices.ContainsFunc(fields, func(field crossspacemodel.CrossSpaceCandidateField) bool { return field.ID == id })
	}
	option := read().Options[0]
	if !hasField(option.SourceCandidateFields, "platform") || hasField(option.SourceCandidateFields, "internal-route") ||
		hasField(option.CandidateFields, "platform") || !hasField(option.CandidateFields, "priority") {
		t.Fatalf("unexpected source/target catalogue separation: %+v", option)
	}
	ios := crossspacemodel.CrossSpaceCandidateFieldCondition{FieldID: "platform", Kind: "select", Operator: "eq", Value: "ios"}
	android := crossspacemodel.CrossSpaceCandidateFieldCondition{FieldID: "platform", Kind: "select", Operator: "eq", Value: "android"}
	priority := crossspacemodel.CrossSpaceCandidateFieldCondition{FieldID: "priority", Kind: "select", Operator: "eq", Value: "urgent"}
	for _, rule := range []crossspacemodel.CrossSpaceCandidateSourceFieldRule{
		{ID: "private", When: []crossspacemodel.CrossSpaceCandidateFieldCondition{{FieldID: "internal-route", Kind: "text", Operator: "eq", Value: "hidden"}}, TitleContains: "iOS"},
		{ID: "option", When: []crossspacemodel.CrossSpaceCandidateFieldCondition{{FieldID: "platform", Kind: "select", Operator: "eq", Value: "missing"}}, TitleContains: "iOS"},
		{ID: "wrong-side", When: []crossspacemodel.CrossSpaceCandidateFieldCondition{ios}, FieldConditions: []crossspacemodel.CrossSpaceCandidateFieldCondition{ios}},
	} {
		_, err := set(0, &crossspacemodel.CrossSpaceCandidateScope{BySourceField: []crossspacemodel.CrossSpaceCandidateSourceFieldRule{rule}})
		requireDomainError(t, err, http.StatusBadRequest, "invalid_cross_space_candidate_scope")
	}
	iosRule := crossspacemodel.CrossSpaceCandidateSourceFieldRule{ID: "ios", When: []crossspacemodel.CrossSpaceCandidateFieldCondition{ios},
		TitleContains: "iOS", FieldConditions: []crossspacemodel.CrossSpaceCandidateFieldCondition{priority}}
	androidRule := crossspacemodel.CrossSpaceCandidateSourceFieldRule{ID: "android", When: []crossspacemodel.CrossSpaceCandidateFieldCondition{android}, TitleContains: "Android"}
	saved, err := set(0, &crossspacemodel.CrossSpaceCandidateScope{BySourceField: []crossspacemodel.CrossSpaceCandidateSourceFieldRule{iosRule, androidRule}})
	must(t, err)
	want := &crossspacemodel.CrossSpaceCandidateScope{BySourceField: []crossspacemodel.CrossSpaceCandidateSourceFieldRule{androidRule, iosRule}}
	ordered, err := set(saved.Revision, want)
	must(t, err)
	if saved.Revision != 1 || ordered.Revision != saved.Revision || !reflect.DeepEqual(read().Bindings[0].CandidateScope, want) {
		t.Fatalf("source rules failed canonical persistence: %+v", ordered)
	}

	draft = readProjectDefinition(t, world, admin, project.ID)
	for i, binding := range draft.Types[0].FieldBindings {
		if binding.FieldID == "platform" {
			draft.Types[0].FieldBindings[i].ReadRoleIDs = []string{"qa"}
		}
	}
	caller := definitionActor(admin)
	current, err := world.Definition.ProjectDefinitionDraft(ctx, caller, project.ID)
	must(t, err)
	staged, err := world.Definition.SaveProjectDefinitionDraft(ctx, caller, project.ID, configmodel.SaveProjectDefinitionDraftInput{
		Revision: current.Revision, BaseProjectRevision: saved.ConfigRevision, Configuration: draft,
	})
	must(t, err)
	if !hasField(read().Options[0].SourceCandidateFields, "platform") {
		t.Fatal("published but unadopted configuration changed the source catalogue")
	}
	_, err = world.Definition.PublishProjectDefinitionDraft(ctx, caller, project.ID, configmodel.PublishProjectDefinitionDraftInput{
		Revision: staged.Revision, BaseProjectRevision: saved.ConfigRevision,
	})
	must(t, err)
	adopted := read()
	if hasField(adopted.Options[0].SourceCandidateFields, "platform") || !reflect.DeepEqual(adopted.Bindings[0].CandidateScope, want) {
		t.Fatalf("adoption must hide restricted source metadata and preserve the existing rules: %+v", adopted)
	}
	resaved, err := set(adopted.Revision, want)
	must(t, err)
	if resaved.Revision != adopted.Revision || !reflect.DeepEqual(resaved.Bindings[0].CandidateScope, want) {
		t.Fatalf("resaving changed unavailable source rules: %+v", resaved)
	}
	modified := iosRule
	modified.When = []crossspacemodel.CrossSpaceCandidateFieldCondition{android}
	_, err = set(resaved.Revision, &crossspacemodel.CrossSpaceCandidateScope{BySourceField: []crossspacemodel.CrossSpaceCandidateSourceFieldRule{modified}})
	requireDomainError(t, err, http.StatusBadRequest, "invalid_cross_space_candidate_scope")
	reduced, err := set(resaved.Revision, &crossspacemodel.CrossSpaceCandidateScope{BySourceField: []crossspacemodel.CrossSpaceCandidateSourceFieldRule{iosRule}})
	must(t, err)
	if reduced.Revision != resaved.Revision+1 || !reflect.DeepEqual(reduced.Bindings[0].CandidateScope.BySourceField, []crossspacemodel.CrossSpaceCandidateSourceFieldRule{iosRule}) {
		t.Fatalf("could not remove an unavailable source rule: %+v", reduced)
	}
}
