package store_test

import (
	"net/http"
	"slices"
	"testing"

	"ones.local/backend/internal/store"
)

func TestBusinessLineNodeGrantRosterOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := store.New(db)
	admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	space, err := repo.CreateSpace(ctx, admin, "业务线节点委派")
	must(t, err)
	other, err := repo.CreateSpace(ctx, admin, "其他业务线空间")
	must(t, err)
	const lineID = "editorial"
	for _, spaceID := range []string{space.ID, other.ID} {
		_, err := repo.ReplaceSpaceBusinessLines(ctx, admin, spaceID, store.ReplaceBusinessLineDirectoryInput{
			Items: []store.BusinessLineDefinition{{ID: lineID, Name: "内容", Active: true}},
		})
		must(t, err)
	}
	_, err = repo.SpaceBusinessLineNodeGrants(ctx, admin, space.ID, "unknown")
	requireDomainError(t, err, http.StatusNotFound, "business_line_not_found")
	update := func(revision int64, grants []store.BusinessLineNodeGrant) (store.BusinessLineNodeGrants, error) {
		t.Helper()
		return repo.ReplaceSpaceBusinessLineNodeGrants(ctx, admin, space.ID, lineID, store.ReplaceBusinessLineNodeGrantsInput{
			Revision: revision, Grants: grants,
		})
	}
	initial := store.BusinessLineNodeGrant{MemberID: "chen", Role: "admin", IncludeDescendants: true}
	saved, err := update(0, []store.BusinessLineNodeGrant{initial})
	must(t, err)
	independent, err := repo.SpaceBusinessLineNodeGrants(ctx, admin, other.ID, lineID)
	must(t, err)
	if independent.Revision != 0 || independent.Grants == nil || len(independent.Grants) != 0 {
		t.Fatalf("grant leaked through same line ID in another space: %+v", independent)
	}
	if !slices.ContainsFunc(independent.Candidates, func(member store.Member) bool {
		return member.ID == initial.MemberID && member.Name != ""
	}) {
		t.Fatalf("active tenant members outside the space must remain eligible for grants: %+v", independent.Candidates)
	}
	_, err = update(saved.Revision, []store.BusinessLineNodeGrant{initial, initial})
	requireDomainError(t, err, http.StatusBadRequest, "invalid_business_line_node_grants")

	must(t, identityServiceForTest(repo).GrantTenantAdmin(ctx, admin.TenantID, admin.MemberID))
	_, err = identityServiceForTest(repo).SetTenantMemberActive(ctx, identitySubjectForTest(admin), admin.RequestID, initial.MemberID, false)
	must(t, err)
	noOp, err := update(saved.Revision, []store.BusinessLineNodeGrant{initial})
	must(t, err)
	if noOp.Revision != saved.Revision || !slices.Equal(noOp.Grants, saved.Grants) {
		t.Fatalf("preserving a disabled member changed the roster: %+v", noOp)
	}
	changed := initial
	changed.Role = "super_admin"
	_, err = update(saved.Revision, []store.BusinessLineNodeGrant{changed})
	requireDomainError(t, err, http.StatusBadRequest, "invalid_business_line_node_grants")
	additional := store.BusinessLineNodeGrant{MemberID: "zhou", Role: "super_admin"}
	expanded, err := update(saved.Revision, []store.BusinessLineNodeGrant{additional, initial})
	must(t, err)
	roundTrip, err := repo.SpaceBusinessLineNodeGrants(ctx, admin, space.ID, lineID)
	must(t, err)
	if expanded.Revision != saved.Revision+1 || roundTrip.Revision != expanded.Revision ||
		!slices.Equal(roundTrip.Grants, []store.BusinessLineNodeGrant{initial, additional}) {
		t.Fatalf("unrelated edit lost a dormant grant or failed to canonicalize order: %+v", roundTrip)
	}
	if slices.ContainsFunc(roundTrip.Candidates, func(member store.Member) bool { return member.ID == initial.MemberID }) ||
		!slices.ContainsFunc(roundTrip.Candidates, func(member store.Member) bool { return member.ID == additional.MemberID }) {
		t.Fatalf("candidate list must exclude dormant members and retain active members: %+v", roundTrip.Candidates)
	}
	removed, err := update(expanded.Revision, []store.BusinessLineNodeGrant{additional})
	must(t, err)
	_, err = update(removed.Revision, []store.BusinessLineNodeGrant{additional, initial})
	requireDomainError(t, err, http.StatusBadRequest, "invalid_business_line_node_grants")
	if remains, err := repo.SpaceBusinessLineNodeGrants(ctx, admin, space.ID, lineID); err != nil ||
		remains.Revision != removed.Revision || !slices.Equal(remains.Grants, removed.Grants) {
		t.Fatalf("rejected edit changed a grant or revision: %+v / %v", remains, err)
	}
}
