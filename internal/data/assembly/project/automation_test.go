package project

import (
	"context"
	"database/sql"
	"testing"

	automationtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/automation"
)

func TestAutomationActionModes(t *testing.T) {
	for _, tc := range []struct {
		name            string
		mode            AutomationMode
		dryRun, allowed bool
	}{
		{"HTTP preview", AutomationHTTP, true, true},
		{"HTTP execution", AutomationHTTP, false, false},
		{"worker preview", AutomationExecution, true, true},
		{"worker execution", AutomationExecution, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			called := false
			action := tc.mode.action(func(ctx context.Context) context.Context { return ctx },
				func(_ context.Context, _ *sql.Tx, input automationtx.WorkItemMutationInput) (string, error) {
					called = true
					if input.DryRun != tc.dryRun {
						t.Fatal("dry run flag changed")
					}
					return "", nil
				})
			_, err := action(t.Context(), nil, automationtx.WorkItemMutationInput{DryRun: tc.dryRun})
			if called != tc.allowed || (err == nil) != tc.allowed {
				t.Fatalf("called = %v, err = %v", called, err)
			}
		})
	}
}
