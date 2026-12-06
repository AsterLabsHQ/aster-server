package store_test

import (
	"net/http"
	"reflect"
	"testing"

	"ones.local/backend/internal/store"
	"ones.local/backend/internal/testworld/definitionfixture"
)

func TestProjectCrossSpaceCandidateScopeOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := store.CrossSpaceStoreForTest(db)
	crossSpace := store.CrossSpaceServiceForTest(repo)
	admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	space, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(admin), "候选规则来源空间")
	must(t, err)
	peer := createLinkTestProject(t, repo, admin, "候选规则目标空间")
	_, err = definitionServiceForTest(repo).ReplaceSpaceBusinessLines(ctx, definitionActorForTest(admin), space.ID, definitionfixture.ReplaceBusinessLineDirectoryInput{
		Items: []store.BusinessLineDefinition{{ID: "mobile", Name: "移动端", Active: false}},
	})
	must(t, err)
	_, err = definitionServiceForTest(repo).ReplaceSpaceBusinessLines(ctx, definitionActorForTest(admin), peer.SpaceID, definitionfixture.ReplaceBusinessLineDirectoryInput{
		Items: []store.BusinessLineDefinition{{ID: "other-side", Name: "对端业务线", Active: true}},
	})
	must(t, err)
	draft := sampleProjectDefinition()
	draft.Revision = 1
	draft.Types[0].CrossSpaceFields = []store.ProjectCrossSpaceFieldDefinition{
		{ID: "delivery", Name: "交付对象", Contexts: []string{"create", "detail"}},
		{ID: "obsolete", Name: "旧关联字段", Contexts: []string{"detail"}},
	}
	release := publishDefinitionFixture(t, repo, admin, space.ID, draft)
	project, err := createProjectFromDefinition(ctx, repo, admin, store.CreateProjectInput{
		Name: "候选范围项目", SpaceID: space.ID}, release.Revision)
	must(t, err)
	approve := func(name string) store.CrossSpaceRelation {
		t.Helper()
		relation, err := crossSpace.CreateCrossSpaceRelation(ctx, store.CrossSpaceActorForTest(admin), space.ID, store.CreateCrossSpaceRelationInput{
			Name: name, ReverseName: "反向" + name,
			Source: store.CrossSpaceRelationEndpoint{SpaceID: space.ID, ProjectID: project.ID, TypeID: "bug"},
			Target: store.CrossSpaceRelationEndpoint{SpaceID: peer.SpaceID, ProjectID: peer.ID, TypeID: "bug"},
		})
		must(t, err)
		relation, err = crossSpace.AcceptCrossSpaceRelation(ctx, store.CrossSpaceActorForTest(admin), peer.SpaceID, relation.ID, relation.Revision)
		must(t, err)
		return relation
	}
	relation, old := approve("交付关系"), approve("旧关联")
	binding := store.ProjectCrossSpaceFieldBinding{TypeID: "bug", FieldID: "delivery", RelationID: relation.ID}
	oldBinding := store.ProjectCrossSpaceFieldBinding{TypeID: "bug", FieldID: "obsolete", RelationID: old.ID}
	set := func(revision int64, items ...store.ProjectCrossSpaceFieldBinding) (store.ProjectCrossSpaceFieldBindings, error) {
		t.Helper()
		return crossSpace.ReplaceProjectCrossSpaceFieldBindings(ctx, store.CrossSpaceActorForTest(admin), project.ID, store.ReplaceProjectCrossSpaceFieldBindingsInput{
			ExpectedRevision: revision, Bindings: items,
		})
	}
	invalid := binding
	invalid.CandidateScope = &store.CrossSpaceCandidateScope{ByBusinessLine: []store.CrossSpaceCandidateBusinessLineRule{
		{BusinessLineID: "other-side", TitleContains: "release"},
	}}
	_, err = set(0, invalid)
	requireDomainError(t, err, http.StatusBadRequest, "invalid_cross_space_candidate_scope")

	scoped := binding
	scoped.CandidateScope = &store.CrossSpaceCandidateScope{
		ExcludeStatuses: []string{"retired", "closed"}, TitleContains: " release% ",
		ByBusinessLine: []store.CrossSpaceCandidateBusinessLineRule{{BusinessLineID: "mobile", TitleContains: "mobile_", ExcludeStatuses: []string{"pilot"}}},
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

	draft, err = definitionFixtureDraft(ctx, repo, admin, space.ID)
	must(t, err)
	draft.Types[0].CrossSpaceFields = draft.Types[0].CrossSpaceFields[:1]
	changedRelease := publishDefinitionFixture(t, repo, admin, space.ID, draft)
	_, err = publishDefinitionFixtureToProject(ctx, repo, admin, project.ID, saved.ConfigRevision, changedRelease.Revision)
	must(t, err)
	retained, err := crossSpace.ProjectCrossSpaceFieldBindings(ctx, store.CrossSpaceActorForTest(admin), project.ID)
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
	clearing.CandidateScope = &store.CrossSpaceCandidateScope{}
	cleared, err := set(retained.Revision, clearing)
	must(t, err)
	if cleared.Revision != retained.Revision+1 || cleared.Bindings[0].CandidateScope != nil || !allows("mobile", "closed", "draft") {
		t.Fatalf("explicit clear was not persisted: %+v", cleared)
	}
}
