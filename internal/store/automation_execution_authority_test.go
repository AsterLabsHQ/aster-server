package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"testing"

	"ones.local/backend/internal/automationkit"
)

func TestAutomationActionRequiresItsTransactionRuleSourceAndMode(t *testing.T) {
	actor := Principal{TenantID: "tenant", AppID: "app", InstallationID: "installation"}
	subject, err := actor.AuthorizationSubject()
	if err != nil {
		t.Fatal(err)
	}
	tx, otherTx := new(sql.Tx), new(sql.Tx)
	values := map[string]json.RawMessage{"evidence": json.RawMessage(`"verified"`)}
	rule := automationRuleRevision{
		TenantID: actor.TenantID, AuthorizationID: 7,
		AutomationRule: AutomationRule{ID: "set", ProjectID: "project", Revision: 3,
			InstallationID: actor.InstallationID, Trigger: AutomationTrigger{TypeID: "bug"},
			Action: AutomationAction{Kind: "set_fields", Values: values}},
	}
	actionJSON, err := json.Marshal(rule.Action)
	if err != nil {
		t.Fatal(err)
	}
	execution := &automationInstallationExecution{
		Tx: tx, Subject: subject, ProjectID: rule.ProjectID, ProjectRevision: 11,
		AuthorizationID: rule.AuthorizationID, RuleID: rule.ID, RuleRevision: rule.Revision,
		SourceTypeID: rule.Trigger.TypeID, ActionJSON: actionJSON,
	}
	ctx := automationkit.WithInstallationExecution(t.Context(), execution)
	source := Record{ID: "019b76da-a800-7afb-8cc7-19e3a0ae7724", Revision: 5, TypeID: "bug"}
	wrongRule := rule
	wrongRule.Revision++
	wrongEpoch := rule
	wrongEpoch.AuthorizationID++
	wrongProject := rule
	wrongProject.ProjectID = "other-project"
	wrongSourceType := source
	wrongSourceType.TypeID = "other-type"
	otherActor := actor
	otherActor.InstallationID = "other-installation"
	bearer := actor
	bearer.appTokenDigest[0] = 1

	prepareAction := func(ctx context.Context, tx *sql.Tx, actor Principal, rule automationRuleRevision, configRevision int64,
		source Record, runID string, dryRun bool,
	) (context.Context, *automationkit.ActionExecution, error) {
		command, err := automationkit.PrepareActionExecution(ctx, tx, automationContractActor(actor), rule, configRevision,
			automationWorkerSource(source), runID, dryRun, func() error {
				t.Fatal("test execution unexpectedly requires a verified receipt")
				return nil
			})
		if err != nil {
			return ctx, nil, err
		}
		return automationkit.WithActionExecution(ctx, command), command, nil
	}

	checkDenied := func(name string, err error) {
		t.Helper()
		if automationDomainCode(err) != "automation_authority_unavailable" {
			t.Errorf("%s: got %v, want automation_authority_unavailable", name, err)
		}
	}
	for _, check := range []struct {
		name   string
		tx     *sql.Tx
		actor  Principal
		rule   automationRuleRevision
		source Record
		runID  string
		dryRun bool
	}{
		{"transaction", otherTx, actor, rule, source, "", true},
		{"installation", tx, otherActor, rule, source, "", true},
		{"bearer cannot reuse proof", tx, bearer, rule, source, "", true},
		{"project", tx, actor, wrongProject, source, "", true},
		{"rule revision", tx, actor, wrongRule, source, "", true},
		{"grant epoch", tx, actor, wrongEpoch, source, "", true},
		{"record type", tx, actor, rule, wrongSourceType, "", true},
		{"preview cannot execute", tx, actor, rule, source, "unused-run", false},
		{"preview has no receipt", tx, actor, rule, source, "unused-run", true},
	} {
		_, _, err := prepareAction(ctx, check.tx, check.actor, check.rule, 11, check.source, check.runID, check.dryRun)
		checkDenied(check.name, err)
	}
	_, err = applicationProjectRevision(ctx, tx, actor, rule.ProjectID, ApplicationScopeWorkItemsWrite, true)
	checkDenied("ordinary project write", err)
	_, err = applicationProjectRevision(ctx, tx, actor, "other-project", ApplicationScopeWorkItemsRead, false)
	checkDenied("ordinary read in another project", err)

	// The supplied rule's identity is checked but its action payload is never
	// taken from the caller after the transaction grants the pinned revision.
	changedAction := rule
	changedAction.Action = AutomationAction{Kind: "create_record", TypeID: "requirement", Title: "unexpected"}
	actionCtx, command, err := prepareAction(ctx, tx, actor, changedAction, 11, source, "", true)
	if err != nil {
		t.Fatal(err)
	}
	if command.Action.Kind != "set_fields" || string(command.Action.Values["evidence"]) != `"verified"` {
		t.Fatalf("command did not use its authorized action: %+v", command.Action)
	}
	access := newRecordAccess(tx, actor, rule.ProjectID)
	input := recordUpdate{UpdateRecordInput: UpdateRecordInput{Revision: source.Revision, Values: values}}
	if err := requireAutomationFieldUpdate(actionCtx, access, source, input, true); err != nil {
		t.Fatalf("exact action should preview: %v", err)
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
	_, err = requireAutomationAction(actionCtx, access, source, automationSendNotification, true)
	checkDenied("another action", err)

	// A run already consumed by this transaction cannot mint another command.
	execution.InstallationLocked = true
	execution.UsedRuns = map[string]bool{"used-run": true}
	_, _, err = prepareAction(ctx, tx, actor, rule, 11, source, "used-run", false)
	checkDenied("receipt already used", err)
}

func automationDomainCode(err error) string {
	var domain *Error
	if errors.As(err, &domain) && domain.Status >= 400 && domain.Status < 500 {
		return domain.Code
	}
	return ""
}
