package model

import "testing"

func TestAssignmentAuthority(t *testing.T) {
	if AssignmentAuthorized(0, 0) || AssignmentAuthorized(0, 1) || AssignmentAuthorized(1, 0) ||
		AssignmentAuthorized(1, 3) || !AssignmentAuthorized(3, 3) {
		t.Fatal("only the same active assignment grant can authorize the step")
	}
	actions := []AutomationAction{{Kind: "set_dates"}, {Kind: "send_notification"}}
	if RequiresAssignment(actions) {
		t.Fatal("unrelated rules must retain their original grant")
	}
	if !RequiresAssignment(append(actions, AutomationAction{Kind: AutomationSetAssignees})) {
		t.Fatal("a later assignment step also needs authorization")
	}
}
