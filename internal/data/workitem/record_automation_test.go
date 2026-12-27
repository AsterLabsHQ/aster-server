package workitem

import (
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	automationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/automation/model"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	automationtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/automation"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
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
			Actions: []automationmodel.AutomationAction{{Kind: "set_fields", Values: values}},
		},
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
	command, err := automationtx.PrepareStepExecution(ctx, tx, automationmodel.Actor{
		TenantID: "tenant", AppID: "app", InstallationID: "installation",
	}, rule, 11, automationWorkerSourceFromRecord(source), "", 0, true, func() error {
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

func TestRequireAutomationAssignment(t *testing.T) {
	actor := automationmodel.Actor{TenantID: "tenant", AppID: "app", InstallationID: "installation"}
	caller, err := actorFromAutomationActor(actor)
	if err != nil {
		t.Fatal(err)
	}
	action := automationmodel.AutomationAction{Kind: automationmodel.AutomationSetAssignees,
		Assignees: &automationmodel.AutomationAssignees{Kind: "members", Mode: "add", MemberIDs: []string{"qa"}}}
	actions, err := json.Marshal([]automationmodel.AutomationAction{{Kind: "set_fields"}, action})
	if err != nil {
		t.Fatal(err)
	}
	rule := automationtx.AutomationRuleRevision{
		TenantID: actor.TenantID, AuthorizationID: 7, AssignmentGeneration: 2, PublisherID: "owner",
		AutomationRule: automationmodel.AutomationRule{ID: "assign", ProjectID: "project", Revision: 3,
			InstallationID: actor.InstallationID, Trigger: automationmodel.AutomationTrigger{TypeID: "bug"}},
	}
	tx := new(sql.Tx)
	execution := &automationtx.InstallationExecution{
		Tx: tx, Subject: caller.Subject, ProjectID: rule.ProjectID, ProjectRevision: 11,
		AuthorizationID: rule.AuthorizationID, RuleID: rule.ID, RuleRevision: rule.Revision,
		SourceTypeID: rule.Trigger.TypeID, ActionsJSON: actions, AssignmentGeneration: rule.AssignmentGeneration,
		PublisherID: rule.PublisherID, InstallationLocked: true,
	}
	ctx := automationtx.WithInstallationExecution(t.Context(), execution)
	source := workitembiz.Record{ID: "019b76da-a800-7afb-8cc7-19e3a0ae7724", Revision: 5, TypeID: "bug"}
	command, err := automationtx.PrepareStepExecution(ctx, tx, actor, rule, 11, automationWorkerSourceFromRecord(source), "run", 1, false, func() error {
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx = automationtx.WithActionExecution(ctx, command)
	access := newRecordAccess(tx, caller, rule.ProjectID)
	access.writing = true
	input := recordUpdate{
		UpdateRecordTxInput: workitemtx.UpdateRecordTxInput{Revision: source.Revision},
		assigneeResult:      new(automationmodel.AutomationAssigneeResult),
	}
	if err := requireAutomationAssignment(ctx, access, source, input, false); err != nil {
		t.Fatalf("authorized assignment rejected: %v", err)
	}
	denied := func(name string, target workitembiz.Record, update recordUpdate) {
		t.Helper()
		if err := requireAutomationAssignment(ctx, access, target, update, false); !errs.HasCode(err, "automation_authority_unavailable") {
			t.Errorf("%s got %v", name, err)
		}
	}
	other := source
	other.ID = "019b76da-a800-7afb-8cc7-19e3a0ae7725"
	denied("different item", other, input)
	other = source
	other.Revision++
	denied("different revision", other, input)
	changed := input
	changed.AssigneeIDs = []string{"someone-else"}
	denied("caller-supplied assignees", source, changed)
	changed = input
	changed.Values = map[string]json.RawMessage{"secret": json.RawMessage("1")}
	denied("extra field change", source, changed)
	changed = input
	changed.previewOverlay = &automationtx.PreviewSourceOverlay{AssigneeIDs: []string{"hidden"}}
	denied("preview over a write", source, changed)
	execution.SharedProject = true
	denied("shared project", source, input)
	execution.SharedProject = false
	command.StepIndex = 0
	denied("different step", source, input)
	command.StepIndex = 1
	command.Action.Assignees.MemberIDs[0] = "not-qa"
	denied("changed selector", source, input)
}

func TestAutomationAssignmentPreviewOverlay(t *testing.T) {
	overlay := &automationtx.PreviewSourceOverlay{AssigneeIDs: []string{"new"}}
	record := workitembiz.Record{AssigneeIDs: []string{"old"}}
	applyPreviewOverlay(&record, overlay)
	if !slices.Equal(record.AssigneeIDs, []string{"new"}) {
		t.Fatalf("preview assignees = %v", record.AssigneeIDs)
	}
	record.AssigneeIDs[0] = "next"
	if overlay.AssigneeIDs[0] != "new" {
		t.Fatal("later step changed the earlier preview result")
	}
}

func TestAutomationAssigneesOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	const tenant, project = schema.DemoTenantID, schema.DemoProjectID
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := tx.ExecContext(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO tenant_members (tenant_id,id,kind,name) VALUES ($1,'bot','agent','Helper')`, tenant)
	exec(`INSERT INTO project_members (tenant_id,project_id,member_id,role) VALUES ($1,$2,'bot','editor')`, tenant, project)
	exec(`UPDATE tenant_members SET disabled_at = now() WHERE tenant_id = $1 AND id = 'lin'`, tenant)
	exec(`UPDATE users SET status = 'suspended', suspended_at = now()
		WHERE id = (SELECT user_id FROM tenant_members WHERE tenant_id = $1 AND id = 'zhou')`, tenant)
	if err := RequireAutomationAssigneesTx(ctx, tx, tenant, project, []string{"chen"}); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"bot", "lin", "zhou", "unknown"} {
		if err := RequireAutomationAssigneesTx(ctx, tx, tenant, project, []string{"chen", id}); !errs.HasCode(err, "invalid_assignee") {
			t.Errorf("selected member %q got %v", id, err)
		}
	}
	actor, err := actorFromAutomationActor(automationmodel.Actor{TenantID: tenant, AppID: "app", InstallationID: "installation"})
	if err != nil {
		t.Fatal(err)
	}
	access := newRecordAccess(tx, actor, project)
	target := &automationmodel.AutomationAssignees{Kind: "members", Mode: "replace", MemberIDs: []string{"chen", "lin", "zhou", "bot", "unknown"}}
	command := &automationtx.ActionExecution{
		Execution: &automationtx.InstallationExecution{PublisherID: schema.DemoMemberID},
		Action:    automationmodel.AutomationAction{Kind: automationmodel.AutomationSetAssignees, Assignees: target},
	}
	record := workitembiz.Record{AssigneeIDs: []string{schema.DemoMemberID}}
	var result automationmodel.AutomationAssigneeResult
	next, err := automationAssigneeIDs(ctx, access, record, "", command, &result)
	if err != nil || !slices.Equal(next, []string{"chen"}) || result.ExcludedCount != 4 {
		t.Fatalf("resolution = %v, %+v, %v", next, result, err)
	}
	target.MemberIDs = target.MemberIDs[1:]
	next, err = automationAssigneeIDs(ctx, access, record, "", command, &result)
	if !errs.HasCode(err, "automation_no_eligible_assignees") || next != nil || result.ExcludedCount != 4 || len(result.MemberIDs) != 0 {
		t.Fatalf("empty resolution = %v, %+v, %v", next, result, err)
	}
}

func TestAutomationAssignmentDoesNotGrantApplicationUpdates(t *testing.T) {
	installation, err := authz.NewInstallationSubject("tenant", "app", "installation")
	if err != nil {
		t.Fatal(err)
	}
	member, err := authz.NewMemberSubject("tenant", "owner")
	if err != nil {
		t.Fatal(err)
	}
	delegated, err := authz.NewDelegatedSubject(installation, member)
	if err != nil {
		t.Fatal(err)
	}
	for _, subject := range []authz.Subject{installation, delegated} {
		for _, ids := range [][]string{{"member"}, {}} {
			_, err := normalizeRecordUpdate(workitembiz.Actor{Subject: subject}, workitemtx.UpdateRecordTxInput{Revision: 1, AssigneeIDs: ids})
			if !errs.HasCode(err, "application_operation_forbidden") {
				t.Errorf("direct assignment by %v with %v got %v", subject.Kind(), ids, err)
			}
		}
	}
	update := recordUpdate{assigneeResult: new(automationmodel.AutomationAssigneeResult)}
	if update.ordinaryFieldsOnly() {
		t.Fatal("assignment would use the shared project lock")
	}
}
