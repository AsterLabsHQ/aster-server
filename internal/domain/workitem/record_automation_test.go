package workitem

import (
	"database/sql"
	"encoding/json"
	"errors"
	"testing"

	"ones.local/backend/internal/authz"
	"ones.local/backend/internal/automationkit"
	"ones.local/backend/internal/platform/errs"
	"ones.local/backend/internal/workitemkit"
)

func TestRequireAutomationFieldUpdateScopesActionToExactTargetAndMode(t *testing.T) {
	subject, err := authz.NewInstallationSubject("tenant", "app", "installation")
	if err != nil {
		t.Fatal(err)
	}
	actor := Actor{Subject: subject}
	tx := new(sql.Tx)
	values := map[string]json.RawMessage{"evidence": json.RawMessage(`"verified"`)}
	rule := automationkit.AutomationRuleRevision{
		TenantID: "tenant", AuthorizationID: 7,
		AutomationRule: automationkit.AutomationRule{
			ID: "set", ProjectID: "project", Revision: 3, InstallationID: "installation",
			Trigger: automationkit.AutomationTrigger{TypeID: "bug"},
			Action:  automationkit.AutomationAction{Kind: "set_fields", Values: values},
		},
	}
	actionJSON, err := json.Marshal(rule.Action)
	if err != nil {
		t.Fatal(err)
	}
	execution := &automationkit.InstallationExecution{
		Tx: tx, Subject: subject, ProjectID: rule.ProjectID, ProjectRevision: 11,
		AuthorizationID: rule.AuthorizationID, RuleID: rule.ID, RuleRevision: rule.Revision,
		SourceTypeID: rule.Trigger.TypeID, ActionJSON: actionJSON,
	}
	ctx := automationkit.WithInstallationExecution(t.Context(), execution)
	source := Record{ID: "019b76da-a800-7afb-8cc7-19e3a0ae7724", Revision: 5, TypeID: "bug"}
	command, err := automationkit.PrepareActionExecution(ctx, tx, automationkit.Actor{
		TenantID: "tenant", AppID: "app", InstallationID: "installation",
	}, rule, 11, automationWorkerSourceFromRecord(source), "", true, func() error {
		t.Fatal("test execution unexpectedly requires a verified receipt")
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	actionCtx := automationkit.WithActionExecution(ctx, command)
	access := newRecordAccess(tx, actor, rule.ProjectID)
	input := recordUpdate{UpdateRecordTxInput: workitemkit.UpdateRecordTxInput{Revision: source.Revision, Values: values}}
	if err := requireAutomationFieldUpdate(actionCtx, access, source, input, true); err != nil {
		t.Fatalf("exact action should preview: %v", err)
	}
	checkDenied := func(name string, err error) {
		t.Helper()
		var domain *errs.Error
		if !errors.As(err, &domain) || domain.Code != "automation_authority_unavailable" {
			t.Errorf("%s: got %v, want automation_authority_unavailable", name, err)
		}
	}
	wrongObject := source
	wrongObject.ID = "019b76da-a800-7afb-8cc7-19e3a0ae7725"
	checkDenied("another record", requireAutomationFieldUpdate(actionCtx, access, wrongObject, input, true))
	wrongVersion := source
	wrongVersion.Revision++
	checkDenied("another record revision", requireAutomationFieldUpdate(actionCtx, access, wrongVersion, input, true))
	title := "not part of this action"
	wrongInput := input
	wrongInput.Title = &title
	checkDenied("extra change", requireAutomationFieldUpdate(actionCtx, access, source, wrongInput, true))
	checkDenied("write under preview command", requireAutomationFieldUpdate(actionCtx, access, source, input, false))
	checkDenied("project proof without command", requireAutomationFieldUpdate(ctx, access, source, input, true))
}
