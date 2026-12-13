package definition_test

import (
	"net/http"
	"slices"
	"testing"

	definitionmodel "github.com/AsterLabsHQ/aster-server/internal/biz/definition/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/definitionfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestBusinessLineNodeGrantRosterOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	repo := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	space, err := repo.Definition.CreateSpace(ctx, definitionActorForTest(admin), "业务线节点委派")
	must(t, err)
	other, err := repo.Definition.CreateSpace(ctx, definitionActorForTest(admin), "其他业务线空间")
	must(t, err)
	const lineID = "editorial"
	for _, spaceID := range []string{space.ID, other.ID} {
		_, err := repo.Definition.ReplaceSpaceBusinessLines(ctx, definitionActorForTest(admin), spaceID, definitionfixture.ReplaceBusinessLineDirectoryInput{
			Items: []definitionmodel.BusinessLineDefinition{{ID: lineID, Name: "内容", Active: true}},
		})
		must(t, err)
	}
	_, err = repo.Definition.SpaceBusinessLineNodeGrants(ctx, definitionActorForTest(admin), space.ID, "unknown")
	requireDomainError(t, err, http.StatusNotFound, "business_line_not_found")
	update := func(revision int64, grants []definitionfixture.BusinessLineNodeGrant) (definitionfixture.BusinessLineNodeGrants, error) {
		t.Helper()
		return repo.Definition.ReplaceSpaceBusinessLineNodeGrants(ctx, definitionActorForTest(admin), space.ID, lineID, definitionfixture.ReplaceBusinessLineNodeGrantsInput{
			Revision: revision, Grants: grants,
		})
	}
	initial := definitionfixture.BusinessLineNodeGrant{MemberID: "chen", Role: "admin", IncludeDescendants: true}
	saved, err := update(0, []definitionfixture.BusinessLineNodeGrant{initial})
	must(t, err)
	independent, err := repo.Definition.SpaceBusinessLineNodeGrants(ctx, definitionActorForTest(admin), other.ID, lineID)
	must(t, err)
	if independent.Revision != 0 || independent.Grants == nil || len(independent.Grants) != 0 {
		t.Fatalf("grant leaked through same line ID in another space: %+v", independent)
	}
	if !slices.ContainsFunc(independent.Candidates, func(member definitionfixture.Member) bool {
		return member.ID == initial.MemberID && member.Name != ""
	}) {
		t.Fatalf("active tenant members outside the space must remain eligible for grants: %+v", independent.Candidates)
	}
	_, err = update(saved.Revision, []definitionfixture.BusinessLineNodeGrant{initial, initial})
	requireDomainError(t, err, http.StatusBadRequest, "invalid_business_line_node_grants")

	must(t, repo.BootstrapTenantAdmin(ctx, admin.TenantID, admin.MemberID))
	_, err = repo.Identity.SetTenantMemberActive(ctx, testSubject(admin), admin.RequestID, initial.MemberID, false)
	must(t, err)
	noOp, err := update(saved.Revision, []definitionfixture.BusinessLineNodeGrant{initial})
	must(t, err)
	if noOp.Revision != saved.Revision || !slices.Equal(noOp.Grants, saved.Grants) {
		t.Fatalf("preserving a disabled member changed the roster: %+v", noOp)
	}
	changed := initial
	changed.Role = "super_admin"
	_, err = update(saved.Revision, []definitionfixture.BusinessLineNodeGrant{changed})
	requireDomainError(t, err, http.StatusBadRequest, "invalid_business_line_node_grants")
	additional := definitionfixture.BusinessLineNodeGrant{MemberID: "zhou", Role: "super_admin"}
	expanded, err := update(saved.Revision, []definitionfixture.BusinessLineNodeGrant{additional, initial})
	must(t, err)
	roundTrip, err := repo.Definition.SpaceBusinessLineNodeGrants(ctx, definitionActorForTest(admin), space.ID, lineID)
	must(t, err)
	if expanded.Revision != saved.Revision+1 || roundTrip.Revision != expanded.Revision ||
		!slices.Equal(roundTrip.Grants, []definitionfixture.BusinessLineNodeGrant{initial, additional}) {
		t.Fatalf("unrelated edit lost a dormant grant or failed to canonicalize order: %+v", roundTrip)
	}
	if slices.ContainsFunc(roundTrip.Candidates, func(member definitionfixture.Member) bool { return member.ID == initial.MemberID }) ||
		!slices.ContainsFunc(roundTrip.Candidates, func(member definitionfixture.Member) bool { return member.ID == additional.MemberID }) {
		t.Fatalf("candidate list must exclude dormant members and retain active members: %+v", roundTrip.Candidates)
	}
	removed, err := update(expanded.Revision, []definitionfixture.BusinessLineNodeGrant{additional})
	must(t, err)
	_, err = update(removed.Revision, []definitionfixture.BusinessLineNodeGrant{additional, initial})
	requireDomainError(t, err, http.StatusBadRequest, "invalid_business_line_node_grants")
	if remains, err := repo.Definition.SpaceBusinessLineNodeGrants(ctx, definitionActorForTest(admin), space.ID, lineID); err != nil ||
		remains.Revision != removed.Revision || !slices.Equal(remains.Grants, removed.Grants) {
		t.Fatalf("rejected edit changed a grant or revision: %+v / %v", remains, err)
	}
}
