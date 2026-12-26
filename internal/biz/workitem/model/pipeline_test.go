package model

import (
	"fmt"
	"slices"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
)

func TestAutomationAssigneeCandidates(t *testing.T) {
	record := Record{
		RoleDefinitions: []configmodel.ProjectRoleDefinition{{ID: "testers"}, {ID: "inactive"}},
		RoleAssignments: map[string][]string{"testers": {"a", "b"}, "inactive": {"x"}, "old": {"y"}},
		HasNodeFlow:     true,
	}
	record.SetInactiveRoleIDs([]string{"inactive"})
	for _, tc := range []struct {
		kind, creator, role string
		want                []string
	}{
		{"members", "owner", "", []string{"named"}},
		{"creator", "owner", "", []string{"owner"}},
		{"creator", "", "", nil},
		{"role", "", "testers", []string{"a", "b"}},
		{"role", "", "inactive", nil},
		{"role", "", "old", nil},
	} {
		got, err := record.AutomationAssigneeCandidates(tc.kind, []string{"named"}, tc.creator, tc.role, true)
		if err != nil || !slices.Equal(got, tc.want) {
			t.Errorf("selector %+v got %v, %v", tc, got, err)
		}
	}
	record.AssigneeIDs = []string{"current"}
	if got, err := record.AutomationAssigneeCandidates("creator", nil, "owner", "", true); got != nil || !errs.HasCode(err, "automation_already_assigned") {
		t.Fatalf("guard did not skip an assigned item: %v, %v", got, err)
	}
	if got, err := record.AutomationAssigneeCandidates("creator", nil, "owner", "", false); err != nil || !slices.Equal(got, []string{"owner"}) {
		t.Fatalf("unguarded selector = %v, %v", got, err)
	}
}

func TestAutomationAssignees(t *testing.T) {
	record := Record{AssigneeIDs: []string{"b", "a"}}
	eligible := map[string]bool{"a": true, "b": true, "c": true}
	for _, tc := range []struct {
		mode       string
		candidates []string
		want       []string
		excluded   int
		code       string
	}{
		{"replace", []string{"c", "gone", "a"}, []string{"a", "c"}, 1, ""},
		{"add", []string{"b", "c", "gone"}, []string{"a", "b", "c"}, 1, ""},
		{"add", []string{"b", "agent"}, []string{"a", "b"}, 1, "automation_assignees_unchanged"},
		{"replace", []string{"a", "b"}, []string{"a", "b"}, 0, "automation_assignees_unchanged"},
		{"add", []string{"agent"}, nil, 1, "automation_no_eligible_assignees"},
		{"replace", []string{"gone", "agent"}, nil, 2, "automation_no_eligible_assignees"},
		{"replace", nil, nil, 0, "automation_no_eligible_assignees"},
	} {
		got, excluded, err := record.AutomationAssignees(tc.mode, tc.candidates, eligible)
		if !slices.Equal(got, tc.want) || excluded != tc.excluded || (tc.code == "" && err != nil) || (tc.code != "" && !errs.HasCode(err, tc.code)) {
			t.Errorf("assignment %+v got %v, excluded %d, err %v", tc, got, excluded, err)
		}
		if !slices.Equal(record.AssigneeIDs, []string{"b", "a"}) {
			t.Fatal("assignment changed the original item")
		}
	}
}

func TestAutomationAssigneesLimitAfterUnion(t *testing.T) {
	var record Record
	for i := range 49 {
		record.AssigneeIDs = append(record.AssigneeIDs, fmt.Sprintf("member_%02d", i))
	}
	eligible := map[string]bool{"member_01": true, "new": true, "extra": true}
	next, _, err := record.AutomationAssignees("add", []string{"member_01", "new"}, eligible)
	if err != nil || len(next) != 50 {
		t.Fatalf("overlap at limit = %v, %v", next, err)
	}
	if got, _, err := record.AutomationAssignees("add", []string{"new", "extra"}, eligible); got != nil || !errs.HasCode(err, "too_many_assignees") {
		t.Fatalf("over limit = %v, %v", got, err)
	}
}
