package configengine

import "testing"

func TestNormalizeConditionViewScopeStorage(t *testing.T) {
	const recordA = "018fa000-0000-7000-8000-000000000001"
	const recordZ = "018fa000-0000-7000-8000-000000000002"
	selection := []string{recordZ, recordA}
	condition := ViewInput{Scope: ViewScopeCondition, RecordIDs: &selection}
	if err := NormalizeViewScope(&condition); err != nil || condition.Scope != ViewScopeCondition {
		t.Fatalf("expected explicit condition scope: %+v, %v", condition, err)
	}
}
