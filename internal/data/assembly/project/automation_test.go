package project

import (
	"context"
	"database/sql"
	"reflect"
	"testing"

	automationtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/automation"
	crossspacetx "github.com/AsterLabsHQ/aster-server/internal/data/tx/crossspace"
	"github.com/AsterLabsHQ/aster-server/internal/data/workitem"
)

func TestAutomationRepoCallbacks(t *testing.T) {
	for _, tc := range []struct {
		name string
		mode AutomationMode
	}{
		{"HTTP", AutomationHTTP},
		{"execution", AutomationExecution},
	} {
		t.Run(tc.name, func(t *testing.T) {
			items := workitem.NewService(nil, workitem.RecordWriteCollaborators{})
			repo := NewAutomationRepo(nil, crossspacetx.Hooks{}, items, tc.mode)
			service := reflect.ValueOf(repo).Elem()
			worker := service.FieldByName("collaborators").FieldByName("Worker")
			for i := 0; i < worker.NumField(); i++ {
				name := worker.Type().Field(i).Name
				// Preview also needs the transition, update and create actions.
				want := true
				switch name {
				case "LockedProjectScopeActive", "ValidateMetricDigest", "MetricDigestChannel":
					want = tc.mode == AutomationExecution
				}
				if present := !worker.Field(i).IsNil(); present != want {
					t.Errorf("Worker.%s present = %t, want %t", name, present, want)
				}
			}
			writer := service.FieldByName("notificationWriter")
			for i := 0; i < writer.NumField(); i++ {
				name := writer.Type().Field(i).Name
				want := tc.mode == AutomationExecution || name == "CancelRuleChannelDeliveries"
				if present := !writer.Field(i).IsNil(); present != want {
					t.Errorf("notificationWriter.%s present = %t, want %t", name, present, want)
				}
			}
		})
	}
}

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
