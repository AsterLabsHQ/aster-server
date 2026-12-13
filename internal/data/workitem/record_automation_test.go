package workitem

import (
	"database/sql"
	"encoding/json"
	"errors"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	automationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/automation/model"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
	automationtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/automation"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
)

func TestRequireAutomationFieldUpdateScopesActionToExactTargetAndMode(t *testing.T) {
	subject, err := authz.NewInstallationSubject("tenant", "app", "installation")
	if err != nil {
		t.Fatal(err)
	}
	actor := workitembiz.Actor{Subject: subject}
	tx := new(sql.Tx)
	values := map[string]json.RawMessage{"evidence": json.RawMessage(`"verified"`)}
	rule := automationtx.AutomationRuleRevision{
		TenantID: "tenant", AuthorizationID: 7,
		AutomationRule: automationmodel.AutomationRule{
			ID: "set", ProjectID: "project", Revision: 3, InstallationID: "installation",
			Trigger: automationmodel.AutomationTrigger{TypeID: "bug"},
			Action:  automationmodel.AutomationAction{Kind: "set_fields", Values: values},
		},
	}
	actionJSON, err := json.Marshal(rule.Action)
	if err != nil {
		t.Fatal(err)
	}
	execution := &automationtx.InstallationExecution{
		Tx: tx, Subject: subject, ProjectID: rule.ProjectID, ProjectRevision: 11,
		AuthorizationID: rule.AuthorizationID, RuleID: rule.ID, RuleRevision: rule.Revision,
		SourceTypeID: rule.Trigger.TypeID, ActionJSON: actionJSON,
	}
	ctx := automationtx.WithInstallationExecution(t.Context(), execution)
	source := workitembiz.Record{ID: "019b76da-a800-7afb-8cc7-19e3a0ae7724", Revision: 5, TypeID: "bug"}
	command, err := automationtx.PrepareActionExecution(ctx, tx, automationmodel.Actor{
		TenantID: "tenant", AppID: "app", InstallationID: "installation",
	}, rule, 11, automationWorkerSourceFromRecord(source), "", true, func() error {
		t.Fatal("test execution unexpectedly requires a verified receipt")
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	actionCtx := automationtx.WithActionExecution(ctx, command)
	access := newRecordAccess(tx, actor, rule.ProjectID)
	input := recordUpdate{UpdateRecordTxInput: workitemtx.UpdateRecordTxInput{Revision: source.Revision, Values: values}}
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
