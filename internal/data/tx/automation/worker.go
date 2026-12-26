package automation

import (
	"context"
	"database/sql"
	"encoding/json"

	automationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/automation/model"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	platformid "github.com/AsterLabsHQ/aster-server/internal/biz/id"
	notificationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/notification/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/outbox"
	notificationtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/notification"
)

// EventOriginSQL excludes both direct and system-derived effects of automation runs.
// An independently triggered system action can still start an automation.
const EventOriginSQL = outbox.EventOriginSQL

// PreviewSourceOverlay carries source-item changes projected by earlier dry-run steps.
type PreviewSourceOverlay struct {
	Status      string
	Values      map[string]json.RawMessage
	StartDate   *string
	DueDate     *string
	AssigneeIDs []string
}

type WorkItemMutationInput struct {
	Actor          automationmodel.Actor
	ProjectID      string
	SourceID       string
	ConfigRevision int64
	Action         automationmodel.AutomationAction
	DryRun         bool
	PreviewOverlay *PreviewSourceOverlay
	AssigneeResult *automationmodel.AutomationAssigneeResult
	Notifications  notificationtx.Writer
}

type WorkItemMutation func(context.Context, *sql.Tx, WorkItemMutationInput) (string, error)

// WorkerCollaborators operate on other domains within the automation worker transaction.
type WorkerCollaborators struct {
	LockedProjectScopeActive                                                      func(context.Context, *sql.Tx, string, string) (bool, error)
	LoadExecution                                                                 func(context.Context, *sql.Tx, AutomationRuleRevision, bool) (context.Context, automationmodel.Actor, error)
	LoadSource                                                                    func(context.Context, *sql.Tx, automationmodel.Actor, AutomationRuleRevision, string, bool) (automationmodel.WorkerSource, error)
	ValidateExecutionDefinition                                                   func(context.Context, *sql.Tx, string, string, int64, automationmodel.AutomationTrigger, string, []automationmodel.AutomationCondition, []automationmodel.AutomationAction) error
	ValidateRecurrenceConditions                                                  func(context.Context, *sql.Tx, string, string, string, []automationmodel.AutomationCondition) error
	ExpandConditionOptions                                                        func(context.Context, *sql.Tx, string, string, string, []automationmodel.AutomationCondition) ([]automationmodel.AutomationCondition, error)
	ValidateMetricDigest                                                          func(automationmodel.AutomationTrigger, []automationmodel.AutomationCondition, automationmodel.AutomationAction) error
	TransitionWorkItem, UpdateWorkItemFields, UpdateWorkItemDates, CreateWorkItem WorkItemMutation
	AssignWorkItem                                                                WorkItemMutation
	LoadNotificationRecipients                                                    func(context.Context, *sql.Tx, WorkItemMutationInput, automationmodel.NotificationNodeOrigin) (automationmodel.NotificationRecipients, error)
	LoadNotificationChannel                                                       func(context.Context, *sql.Tx, WorkItemMutationInput) (notificationmodel.ChannelDelivery, error)
	MetricDigestChannel                                                           func(context.Context, *sql.Tx, string, string, string) (notificationmodel.ChannelDelivery, error)
}

// PrepareActionExecution checks the pinned installation and source for step 0.
func PrepareActionExecution(ctx context.Context, tx *sql.Tx, actor automationmodel.Actor, rule AutomationRuleRevision, configRevision int64,
	source automationmodel.WorkerSource, runID string, dryRun bool, verifyReceipt func() error,
) (*ActionExecution, error) {
	return PrepareStepExecution(ctx, tx, actor, rule, configRevision, source, runID, 0, dryRun, verifyReceipt)
}

// PrepareStepExecution checks the pinned installation, source and step index. For an
// execution, the caller verifies the successful receipt in the same transaction.
func PrepareStepExecution(ctx context.Context, tx *sql.Tx, actor automationmodel.Actor, rule AutomationRuleRevision, configRevision int64,
	source automationmodel.WorkerSource, runID string, stepIndex int, dryRun bool, verifyReceipt func() error,
) (*ActionExecution, error) {
	execution := InstallationExecutionForActor(ctx, actor)
	if execution == nil || !execution.MatchesProject(tx, actor, rule.ProjectID) ||
		execution.RuleID != rule.ID || execution.RuleRevision != rule.Revision || execution.AuthorizationID != rule.AuthorizationID ||
		rule.TenantID != actor.TenantID || rule.InstallationID != actor.InstallationID ||
		!platformid.IsValidUUIDv7(source.ID) || source.Revision < 1 || source.TypeID != execution.SourceTypeID ||
		stepIndex < 0 ||
		(dryRun && runID != "") || (!dryRun && (!execution.InstallationLocked || runID == "")) {
		return nil, automationmodel.AuthorityUnavailable()
	}
	if configRevision < 1 {
		return nil, errs.Conflict("project_unpublished", "项目配置尚未发布")
	}
	if execution.ProjectRevision != configRevision {
		return nil, errs.Conflict("stale_config_revision", "自动化执行时项目配置已更新")
	}
	var actions []automationmodel.AutomationAction
	if len(execution.ActionsJSON) > 0 {
		if err := json.Unmarshal(execution.ActionsJSON, &actions); err != nil {
			return nil, err
		}
	} else {
		var single automationmodel.AutomationAction
		if err := json.Unmarshal(execution.ActionJSON, &single); err != nil {
			return nil, err
		}
		actions = []automationmodel.AutomationAction{single}
	}
	if stepIndex >= len(actions) {
		return nil, automationmodel.AuthorityUnavailable()
	}
	assign := actions[stepIndex].Kind == automationmodel.AutomationSetAssignees
	if assign && (execution.SharedProject || execution.PublisherID == "" || execution.PublisherID != rule.PublisherID ||
		!automationmodel.AssignmentAuthorized(rule.AssignmentGeneration, execution.AssignmentGeneration)) {
		return nil, automationmodel.AssignmentForbidden()
	}
	if !dryRun {
		if execution.UsedRuns[runID] || execution.UsedSteps[runID][stepIndex] || verifyReceipt == nil {
			return nil, automationmodel.AuthorityUnavailable()
		}
		if err := verifyReceipt(); err != nil {
			return nil, err
		}
		if execution.UsedSteps == nil {
			execution.UsedSteps = make(map[string]map[int]bool)
		}
		if execution.UsedSteps[runID] == nil {
			execution.UsedSteps[runID] = make(map[int]bool)
		}
		execution.UsedSteps[runID][stepIndex] = true
		if len(actions) == 1 {
			if execution.UsedRuns == nil {
				execution.UsedRuns = make(map[string]bool)
			}
			execution.UsedRuns[runID] = true
		}
	}
	command := &ActionExecution{
		Execution: execution, SourceID: source.ID, SourceRevision: source.Revision, RunID: runID, StepIndex: stepIndex, DryRun: dryRun, Action: actions[stepIndex],
	}
	if assign {
		pinned := *command
		authority := *execution
		pinned.Execution = &authority
		pinned.Action = command.Action.Clone()
		command.assignment = &pinned
	}
	return command, nil
}
