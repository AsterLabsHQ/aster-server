package openplatform

import "testing"

func TestResolveAutomationAssignment(t *testing.T) {
	on, off := true, false
	editor := ApplicationProjectGrant{Role: "editor", AutomationAssign: true}
	for _, test := range []struct {
		name     string
		previous ApplicationProjectGrant
		role     string
		assign   *bool
		allowed  bool
		valid    bool
	}{
		{"new editor", ApplicationProjectGrant{}, "editor", nil, false, true},
		{"explicit grant", ApplicationProjectGrant{}, "editor", &on, true, true},
		{"old client", editor, "editor", nil, true, true},
		{"revoke", editor, "editor", &off, false, true},
		{"downgrade", editor, "viewer", nil, false, true},
		{"viewer", editor, "viewer", &on, false, false},
		{"upgrade", ApplicationProjectGrant{Role: "viewer"}, "editor", nil, false, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			input := SetApplicationProjectGrantInput{Role: test.role, AutomationAssign: test.assign}
			allowed, valid := input.ResolveAutomationAssignment(test.previous)
			if allowed != test.allowed || valid != test.valid {
				t.Fatalf("got allowed=%t valid=%t, want %t %t", allowed, valid, test.allowed, test.valid)
			}
		})
	}
}
