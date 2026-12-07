package store

import (
	"testing"
)

func TestNormalizeViewScopeLegacyRepresentation(t *testing.T) {
	const recordA = "018fa000-0000-7000-8000-000000000001"
	const recordZ = "018fa000-0000-7000-8000-000000000002"
	selection := []string{recordZ, recordA}
	condition := ViewInput{Scope: viewScopeCondition, RecordIDs: &selection}
	if err := normalizeViewScope(&condition); err != nil || condition.Scope != "" {
		t.Fatalf("condition scope should use the legacy storage representation: %+v, %v", condition, err)
	}
}
