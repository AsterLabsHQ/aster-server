package store

import (
	"slices"
	"testing"
)

func TestFixedViewMembershipShape(t *testing.T) {
	const recordA = "018fa000-0000-7000-8000-000000000001"
	const recordZ = "018fa000-0000-7000-8000-000000000002"
	selection := []string{recordZ, recordA}
	seed, err := fixedViewSeed(ViewInput{Scope: viewScopeFixed, RecordIDs: &selection})
	if err != nil || !slices.Equal(seed, []string{recordA, recordZ}) || selection[0] != recordZ {
		t.Fatalf("seed normalization = %v, %v; input %v", seed, err, selection)
	}
	condition := ViewInput{Scope: viewScopeCondition, RecordIDs: &selection}
	if err := normalizeViewScope(&condition); err != nil || condition.Scope != "" {
		t.Fatalf("condition scope should use the legacy storage representation: %+v, %v", condition, err)
	}
	if _, err := fixedViewSeed(condition); formulaTestErrCode(err) != "invalid_fixed_view_membership" {
		t.Fatalf("condition accepted explicit membership: %v", err)
	}
	const revision = "5555555555555555555555555555555555555555555555555555555555555555"
	for _, input := range []FixedViewMembershipInput{
		{Revision: revision},
		{Revision: revision, AddRecordIDs: []string{recordA, recordA}},
		{Revision: revision, AddRecordIDs: []string{recordA}, RemoveRecordIDs: []string{recordA}},
		{Revision: revision, RemoveRecordIDs: []string{"not a system id"}},
	} {
		if _, err := normalizeFixedViewMembership(input); formulaTestErrCode(err) != "invalid_fixed_view_membership" {
			t.Fatalf("invalid membership change accepted: %+v, %v", input, err)
		}
	}
}
