package workitem

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"testing"

	automationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/automation/model"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
	automationtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/automation"
)

func TestAutomationActionRequiresItsTransactionRuleSourceAndMode(t *testing.T) {
	actor := automationmodel.Actor{TenantID: "tenant", AppID: "app", InstallationID: "installation"}
	subject, err := actor.AuthorizationSubject()
	if err != nil {
		t.Fatal(err)
	}
	tx, otherTx := new(sql.Tx), new(sql.Tx)
	values := map[string]json.RawMessage{"evidence": json.RawMessage(`"verified"`)}
	rule := automationtx.AutomationRuleRevision{
		TenantID: actor.TenantID, AuthorizationID: 7,
		AutomationRule: automationmodel.AutomationRule{ID: "set", ProjectID: "project", Revision: 3,
			InstallationID: actor.InstallationID, Trigger: automationmodel.AutomationTrigger{TypeID: "bug"},
			Actions: []automationmodel.AutomationAction{{Kind: "set_fields", Values: values}}},
	}
	actionsJSON, err := json.Marshal(rule.Actions)
	if err != nil {
		t.Fatal(err)
	}
	execution := &automationtx.InstallationExecution{
		Tx: tx, Subject: subject, ProjectID: rule.ProjectID, ProjectRevision: 11,
		AuthorizationID: rule.AuthorizationID, RuleID: rule.ID, RuleRevision: rule.Revision,
		SourceTypeID: rule.Trigger.TypeID, ActionsJSON: actionsJSON,
	}
	ctx := automationtx.WithInstallationExecution(t.Context(), execution)
	source := workitembiz.Record{ID: "019b76da-a800-7afb-8cc7-19e3a0ae7724", Revision: 5, TypeID: "bug"}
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
	bearer.TokenDigest[0] = 1

	prepareAction := func(ctx context.Context, tx *sql.Tx, actor automationmodel.Actor, rule automationtx.AutomationRuleRevision, configRevision int64,
		source workitembiz.Record, runID string, dryRun bool,
	) (context.Context, *automationtx.ActionExecution, error) {
		command, err := automationtx.PrepareStepExecution(ctx, tx, actor, rule, configRevision,
			automationWorkerSourceFromRecord(source), runID, 0, dryRun, func() error {
				t.Fatal("test execution unexpectedly requires a verified receipt")
				return nil
			})
		if err != nil {
			return ctx, nil, err
		}
		return automationtx.WithActionExecution(ctx, command), command, nil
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
		actor  automationmodel.Actor
		rule   automationtx.AutomationRuleRevision
		source workitembiz.Record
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
	workitemActor, err := actorFromAutomationActor(actor)
	if err != nil {
		t.Fatal(err)
	}
	_, err = applicationProjectRevision(ctx, tx, workitemActor, rule.ProjectID, applicationScopeWorkItemsWrite, true)
	checkDenied("ordinary project write", err)
	_, err = applicationProjectRevision(ctx, tx, workitemActor, "other-project", applicationScopeWorkItemsRead, false)
	checkDenied("ordinary read in another project", err)

	// The supplied rule's identity is checked but its action payload is never
	// taken from the caller after the transaction grants the pinned revision.
	changedAction := rule
	changedAction.Actions = []automationmodel.AutomationAction{{Kind: "create_record", TypeID: "requirement", Title: "unexpected"}}
	actionCtx, command, err := prepareAction(ctx, tx, actor, changedAction, 11, source, "", true)
	if err != nil {
		t.Fatal(err)
	}
	if command.Action.Kind != "set_fields" || string(command.Action.Values["evidence"]) != `"verified"` {
		t.Fatalf("command did not use its authorized action: %+v", command.Action)
	}
	access := newRecordAccess(tx, workitemActor, rule.ProjectID)
	_, err = requireAutomationAction(access, source, automationSendNotification, true, actionCtx)
	checkDenied("another action", err)

	// A step already consumed by this transaction cannot mint another command.
	execution.InstallationLocked = true
	execution.UsedSteps = map[string]map[int]bool{"used-run": {0: true}}
	_, _, err = prepareAction(ctx, tx, actor, rule, 11, source, "used-run", false)
	checkDenied("receipt already used", err)
}

func automationDomainCode(err error) string {
	var domain *errs.Error
	if errors.As(err, &domain) && domain.Status >= 400 && domain.Status < 500 {
		return domain.Code
	}
	return ""
}
