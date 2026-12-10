package crossspace_test

import (
	"net/http"
	"reflect"
	"testing"

	"ones.local/backend/internal/crossspacekit"
	"ones.local/backend/internal/definitionkit"
	"ones.local/backend/internal/definitionkit/configmodel"
	"ones.local/backend/internal/domain/definition"
	"ones.local/backend/internal/platform/schema"
	"ones.local/backend/internal/testworld"
	"ones.local/backend/internal/testworld/pgfixture"
	"ones.local/backend/internal/testworld/projectfixture"
)

func TestProjectCrossSpaceCandidateScopeOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	world := projectfixture.New(db)
	crossSpace := world.CrossSpace
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	space, err := world.Definition.CreateSpace(ctx, definitionActor(admin), "候选规则来源空间")
	must(t, err)
	peer := createLinkTestProject(t, world, admin, "候选规则目标空间")
	_, err = world.Definition.ReplaceSpaceBusinessLines(ctx, definitionActor(admin), space.ID, definition.ReplaceBusinessLineDirectoryInput{
		Items: []definitionkit.BusinessLineDefinition{{ID: "mobile", Name: "移动端", Active: false}},
	})
	must(t, err)
	_, err = world.Definition.ReplaceSpaceBusinessLines(ctx, definitionActor(admin), peer.SpaceID, definition.ReplaceBusinessLineDirectoryInput{
		Items: []definitionkit.BusinessLineDefinition{{ID: "other-side", Name: "对端业务线", Active: true}},
	})
	must(t, err)
	draft := projectfixture.SampleDefinition()
	draft.Types[0].CrossSpaceFields = []crossspacekit.ProjectCrossSpaceFieldDefinition{
		{ID: "delivery", Name: "交付对象", Contexts: []string{"create", "detail"}},
		{ID: "obsolete", Name: "旧关联字段", Contexts: []string{"detail"}},
	}
	project, err := createConfiguredProject(ctx, world.Definition, admin, configmodel.CreateProjectInput{
		Name: "候选范围项目", SpaceID: space.ID}, draft)
	must(t, err)
	approve := func(name string) crossspacekit.CrossSpaceRelation {
		t.Helper()
		relation, err := crossSpace.CreateCrossSpaceRelation(ctx, crossSpaceActor(admin), space.ID, crossspacekit.CreateCrossSpaceRelationInput{
			Name: name, ReverseName: "反向" + name,
			Source: crossspacekit.CrossSpaceRelationEndpoint{SpaceID: space.ID, ProjectID: project.ID, TypeID: "bug"},
			Target: crossspacekit.CrossSpaceRelationEndpoint{SpaceID: peer.SpaceID, ProjectID: peer.ID, TypeID: "bug"},
		})
		must(t, err)
		relation, err = crossSpace.AcceptCrossSpaceRelation(ctx, crossSpaceActor(admin), peer.SpaceID, relation.ID, relation.Revision)
		must(t, err)
		return relation
	}
	relation, old := approve("交付关系"), approve("旧关联")
	binding := crossspacekit.ProjectCrossSpaceFieldBinding{TypeID: "bug", FieldID: "delivery", RelationID: relation.ID}
	oldBinding := crossspacekit.ProjectCrossSpaceFieldBinding{TypeID: "bug", FieldID: "obsolete", RelationID: old.ID}
	set := func(revision int64, items ...crossspacekit.ProjectCrossSpaceFieldBinding) (crossspacekit.ProjectCrossSpaceFieldBindings, error) {
		t.Helper()
		return crossSpace.ReplaceProjectCrossSpaceFieldBindings(ctx, crossSpaceActor(admin), project.ID, crossspacekit.ReplaceProjectCrossSpaceFieldBindingsInput{
			ExpectedRevision: revision, Bindings: items,
		})
	}
	invalid := binding
	invalid.CandidateScope = &crossspacekit.CrossSpaceCandidateScope{ByBusinessLine: []crossspacekit.CrossSpaceCandidateBusinessLineRule{
		{BusinessLineID: "other-side", TitleContains: "release"},
	}}
	_, err = set(0, invalid)
	requireDomainError(t, err, http.StatusBadRequest, "invalid_cross_space_candidate_scope")

	scoped := binding
	scoped.CandidateScope = &crossspacekit.CrossSpaceCandidateScope{
		ExcludeStatuses: []string{"retired", "closed"}, TitleContains: " release% ",
		ByBusinessLine: []crossspacekit.CrossSpaceCandidateBusinessLineRule{{BusinessLineID: "mobile", TitleContains: "mobile_", ExcludeStatuses: []string{"pilot"}}},
	}
	saved, err := set(0, scoped, oldBinding)
	must(t, err)
	if saved.Revision != 1 || len(saved.Bindings) != 2 || saved.Bindings[0].CandidateScope == nil ||
		saved.Bindings[0].CandidateScope.TitleContains != "release%" ||
		!reflect.DeepEqual(saved.Bindings[0].CandidateScope.ExcludeStatuses, []string{"closed", "retired"}) {
		t.Fatalf("scope did not normalize: %+v", saved)
	}
	resaved, err := set(saved.Revision, binding, oldBinding)
	must(t, err)
	if resaved.Revision != saved.Revision || !reflect.DeepEqual(resaved.Bindings, saved.Bindings) {
		t.Fatalf("an unchanged binding lost its rule: %+v", resaved)
	}
	reordered, err := set(saved.Revision, oldBinding, scoped)
	must(t, err)
	if reordered.Revision != saved.Revision || !reflect.DeepEqual(reordered.Bindings, saved.Bindings) {
		t.Fatalf("an equivalent update changed the binding: %+v", reordered)
	}
	_, err = set(0, scoped, oldBinding)
	requireDomainError(t, err, http.StatusConflict, "stale_cross_space_field_bindings_revision")

	draft = readProjectDefinition(t, world, admin, project.ID)
	draft.Types[0].CrossSpaceFields = draft.Types[0].CrossSpaceFields[:1]
	_, err = publishProjectDefinition(ctx, world.Definition, admin, project.ID, draft)
	must(t, err)
	retained, err := crossSpace.ProjectCrossSpaceFieldBindings(ctx, crossSpaceActor(admin), project.ID)
	must(t, err)
	if retained.Revision != saved.Revision+1 || !reflect.DeepEqual(retained.Bindings, saved.Bindings[:1]) {
		t.Fatalf("release adoption failed to keep the remaining scope: %+v", retained)
	}

	allows := func(line, status, title string) bool {
		t.Helper()
		var got bool
		must(t, db.QueryRowContext(ctx, `SELECT cross_space_candidate_scope_allows(candidate_scope, $4, $5, $6)
			FROM project_cross_space_field_bindings WHERE (tenant_id, project_id, relation_id) = ($1,$2,$3)`,
			admin.TenantID, project.ID, relation.ID, line, status, title).Scan(&got))
		return got
	}
	for _, check := range []struct {
		line, status, title string
		want                bool
	}{
		{"mobile", "open", "MOBILE_ 1 ReLeAsE%", true},
		{"mobile", "closed", "MOBILE_ 1 ReLeAsE%", false},
		{"mobile", "pilot", "MOBILE_ 1 ReLeAsE%", false},
		{"mobile", "open", "MOBILEX 1 ReLeAsE%", false},
		{"mobile", "open", "MOBILE_ 1 ReLeAsEX", false},
		{"elsewhere", "pilot", "RELEASE%", true},
		{"", "open", "draft", false},
	} {
		if got := allows(check.line, check.status, check.title); got != check.want {
			t.Fatalf("candidate predicate returned %v for %+v", got, check)
		}
	}

	clearing := binding
	clearing.CandidateScope = &crossspacekit.CrossSpaceCandidateScope{}
	cleared, err := set(retained.Revision, clearing)
	must(t, err)
	if cleared.Revision != retained.Revision+1 || cleared.Bindings[0].CandidateScope != nil || !allows("mobile", "closed", "draft") {
		t.Fatalf("explicit clear was not persisted: %+v", cleared)
	}
}
