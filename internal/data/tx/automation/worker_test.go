package automation

import (
	"database/sql"
	"encoding/json"
	"errors"
	"testing"

	automationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/automation/model"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
)

func TestPrepareAssignmentStep(t *testing.T) {
	actor := automationmodel.Actor{TenantID: "tenant", AppID: "app", InstallationID: "installation"}
	subject, err := actor.AuthorizationSubject()
	if err != nil {
		t.Fatal(err)
	}
	actions := []automationmodel.AutomationAction{
		{Kind: "set_fields"},
		{Kind: automationmodel.AutomationSetAssignees, Assignees: &automationmodel.AutomationAssignees{
			Kind: "members", MemberIDs: []string{"lin"}, Mode: "replace",
		}},
	}
	raw, err := json.Marshal(actions)
	if err != nil {
		t.Fatal(err)
	}
	rule := AutomationRuleRevision{
		TenantID: actor.TenantID, AuthorizationID: 3, AssignmentGeneration: 1, PublisherID: "admin",
		AutomationRule: automationmodel.AutomationRule{
			ID: "assign", ProjectID: "project", Revision: 1, InstallationID: actor.InstallationID,
			Trigger: automationmodel.AutomationTrigger{TypeID: "bug"}, Actions: actions,
		},
	}
	source := automationmodel.WorkerSource{ID: "019b76da-a800-7afb-8cc7-19e3a0ae7724", Revision: 5, TypeID: "bug"}
	tx := new(sql.Tx)
	execution := &InstallationExecution{
		Tx: tx, Subject: subject, ProjectID: rule.ProjectID, ProjectRevision: 7, AuthorizationID: rule.AuthorizationID,
		RuleID: rule.ID, RuleRevision: rule.Revision, SourceTypeID: source.TypeID, ActionsJSON: raw, InstallationLocked: true,
		AssignmentGeneration: rule.AssignmentGeneration, PublisherID: rule.PublisherID,
	}
	ctx := WithInstallationExecution(t.Context(), execution)
	prepare := func(runID string, check func() error) (*ActionExecution, error) {
		return PrepareStepExecution(ctx, tx, actor, rule, 7, source, runID, 1, runID == "", check)
	}
	for _, generation := range []int64{0, 2} {
		execution.AssignmentGeneration = generation
		if _, err := prepare("", nil); !errs.HasCode(err, "automation_assignment_forbidden") {
			t.Fatalf("accepted disabled or changed assignment grant %d: %v", generation, err)
		}
	}
	execution.AssignmentGeneration = rule.AssignmentGeneration
	execution.SharedProject = true
	if _, err := prepare("", nil); !errs.HasCode(err, "automation_assignment_forbidden") {
		t.Fatalf("accepted a shared project lock: %v", err)
	}
	execution.SharedProject = false
	actions[1].Assignees.MemberIDs[0] = "other"
	preview, err := prepare("", nil)
	if err != nil || !preview.MatchesAssignment() || preview.Action.Assignees.MemberIDs[0] != "lin" {
		t.Fatalf("preview lost the pinned assignment: %+v, %v", preview, err)
	}
	denied := errors.New("wrong run source")
	if _, err := prepare("run", func() error { return denied }); !errors.Is(err, denied) {
		t.Fatalf("accepted a mismatched receipt: %v", err)
	}
	verified := func() error { return nil }
	command, err := prepare("run", verified)
	if err != nil || !command.MatchesAssignment() {
		t.Fatalf("valid assignment rejected: %v", err)
	}
	if _, err := prepare("run", verified); !errs.HasCode(err, "automation_authority_unavailable") {
		t.Fatalf("reused an assignment receipt: %v", err)
	}
	execution.PublisherID = "other"
	if command.MatchesAssignment() {
		t.Fatal("accepted a different publisher")
	}
	execution.PublisherID = rule.PublisherID
	execution.AssignmentGeneration++
	if command.MatchesAssignment() {
		t.Fatal("accepted a different assignment grant")
	}
	execution.AssignmentGeneration = rule.AssignmentGeneration
	for _, change := range []func(*ActionExecution){
		func(c *ActionExecution) { c.StepIndex = 0 },
		func(c *ActionExecution) { c.RunID = "another-run" },
		func(c *ActionExecution) { c.SourceID = "another-item" },
		func(c *ActionExecution) { c.SourceRevision++ },
		func(c *ActionExecution) { c.DryRun = true },
		func(c *ActionExecution) { c.Action.Assignees.MemberIDs[0] = "other" },
	} {
		altered := *command
		altered.Action = command.Action.Clone()
		change(&altered)
		if altered.MatchesAssignment() {
			t.Fatalf("accepted a retargeted assignment: %+v", altered)
		}
	}
}
