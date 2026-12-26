package model

import (
	"encoding/json"
	"slices"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
)

func TestAutomationAssignees(t *testing.T) {
	members := []string{"a", "b", "c", "d", "e", "f", "g", "h", "i", "j"}
	for _, test := range []struct {
		name   string
		target *AutomationAssignees
		valid  bool
	}{
		{"ten members", &AutomationAssignees{Kind: "members", Mode: "add", MemberIDs: members, OnlyIfUnassigned: true}, true},
		{"creator", &AutomationAssignees{Kind: "creator", Mode: "replace"}, true},
		{"role", &AutomationAssignees{Kind: "role", Mode: "add", RoleID: "qa"}, true},
		{"no target", nil, false},
		{"no mode", &AutomationAssignees{Kind: "creator"}, false},
		{"unknown mode", &AutomationAssignees{Kind: "creator", Mode: "round_robin"}, false},
		{"empty members", &AutomationAssignees{Kind: "members", Mode: "add"}, false},
		{"duplicate", &AutomationAssignees{Kind: "members", Mode: "add", MemberIDs: []string{"a", "a"}}, false},
		{"bad id", &AutomationAssignees{Kind: "members", Mode: "add", MemberIDs: []string{" "}}, false},
		{"eleven members", &AutomationAssignees{Kind: "members", Mode: "add", MemberIDs: append(slices.Clone(members), "k")}, false},
		{"mixed", &AutomationAssignees{Kind: "members", Mode: "add", MemberIDs: members, RoleID: "qa"}, false},
		{"creator and role", &AutomationAssignees{Kind: "creator", Mode: "add", RoleID: "qa"}, false},
		{"missing role", &AutomationAssignees{Kind: "role", Mode: "add"}, false},
		{"role with list", &AutomationAssignees{Kind: "role", Mode: "add", RoleID: "qa", MemberIDs: []string{}}, false},
		{"node role", &AutomationAssignees{Kind: "node_role", Mode: "replace", RoleID: "qa"}, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			action := AutomationAction{Kind: AutomationSetAssignees, Assignees: test.target}
			err := action.ValidateAssignees()
			if (err == nil) != test.valid || err != nil && !errs.HasCode(err, "invalid_automation_definition") {
				t.Fatalf("unexpected validation result: %v", err)
			}
		})
	}
}

func TestAutomationAssigneesClone(t *testing.T) {
	input := AutomationAction{Kind: AutomationSetAssignees, Assignees: &AutomationAssignees{
		Kind: "members", Mode: "replace", MemberIDs: []string{"a"},
	}}
	steps, legacy, err := ResolveAutomationActions(input, nil)
	if err != nil || !legacy || len(steps) != 1 {
		t.Fatalf("resolve assignment: %+v, %v", steps, err)
	}
	steps[0].Assignees.MemberIDs[0] = "b"
	steps[0].Assignees.Mode = "add"
	if input.Assignees.MemberIDs[0] != "a" || input.Assignees.Mode != "replace" {
		t.Fatal("assignment shares mutable input")
	}
	if _, _, err := ResolveAutomationActions(AutomationAction{Assignees: input.Assignees}, steps); err == nil {
		t.Fatal("assignment settings count as a non-empty action")
	}
	input.Values = map[string]json.RawMessage{}
	if err := input.ValidateAssignees(); !errs.HasCode(err, "invalid_automation_definition") {
		t.Fatalf("assignment with unrelated values: %v", err)
	}
}
