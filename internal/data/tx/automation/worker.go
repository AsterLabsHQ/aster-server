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

type WorkItemMutationInput struct {
	Actor          automationmodel.Actor
	ProjectID      string
	SourceID       string
	ConfigRevision int64
	Action         automationmodel.AutomationAction
	DryRun         bool
	Notifications  notificationtx.Writer
}

type WorkItemMutation func(context.Context, *sql.Tx, WorkItemMutationInput) (string, error)

// WorkerCollaborators operate on other domains within the automation worker transaction.
type WorkerCollaborators struct {
	LockedProjectScopeActive                                 func(context.Context, *sql.Tx, string, string) (bool, error)
	LoadExecution                                            func(context.Context, *sql.Tx, AutomationRuleRevision, bool) (context.Context, automationmodel.Actor, error)
	LoadSource                                               func(context.Context, *sql.Tx, automationmodel.Actor, AutomationRuleRevision, string, bool) (automationmodel.WorkerSource, error)
	ValidateExecutionDefinition                              func(context.Context, *sql.Tx, string, string, int64, automationmodel.AutomationTrigger, []automationmodel.AutomationCondition, automationmodel.AutomationAction) error
	ValidateRecurrenceConditions                             func(context.Context, *sql.Tx, string, string, string, []automationmodel.AutomationCondition) error
	ValidateMetricDigest                                     func(automationmodel.AutomationTrigger, []automationmodel.AutomationCondition, automationmodel.AutomationAction) error
	TransitionWorkItem, UpdateWorkItemFields, CreateWorkItem WorkItemMutation
	LoadNotificationRecipients                               func(context.Context, *sql.Tx, WorkItemMutationInput, automationmodel.NotificationNodeOrigin) (automationmodel.NotificationRecipients, error)
	LoadNotificationChannel                                  func(context.Context, *sql.Tx, WorkItemMutationInput) (notificationmodel.ChannelDelivery, error)
	MetricDigestChannel                                      func(context.Context, *sql.Tx, string, string, string) (notificationmodel.ChannelDelivery, error)
}

// PrepareActionExecution checks the pinned installation and source. For an
// execution, the caller verifies the successful receipt in the same transaction.
func PrepareActionExecution(ctx context.Context, tx *sql.Tx, actor automationmodel.Actor, rule AutomationRuleRevision, configRevision int64,
	source automationmodel.WorkerSource, runID string, dryRun bool, verifyReceipt func() error,
) (*ActionExecution, error) {
	execution := InstallationExecutionForActor(ctx, actor)
	if execution == nil || !execution.MatchesProject(tx, actor, rule.ProjectID) ||
		execution.RuleID != rule.ID || execution.RuleRevision != rule.Revision || execution.AuthorizationID != rule.AuthorizationID ||
		rule.TenantID != actor.TenantID || rule.InstallationID != actor.InstallationID ||
		!platformid.IsValidUUIDv7(source.ID) || source.Revision < 1 || source.TypeID != execution.SourceTypeID ||
		(dryRun && runID != "") || (!dryRun && (!execution.InstallationLocked || runID == "")) {
		return nil, automationmodel.AuthorityUnavailable()
	}
	if configRevision < 1 {
		return nil, errs.Conflict("project_unpublished", "项目配置尚未发布")
	}
	if execution.ProjectRevision != configRevision {
		return nil, errs.Conflict("stale_config_revision", "自动化执行时项目配置已更新")
	}
	if !dryRun {
		if execution.UsedRuns[runID] || verifyReceipt == nil {
			return nil, automationmodel.AuthorityUnavailable()
		}
		if err := verifyReceipt(); err != nil {
			return nil, err
		}
		if execution.UsedRuns == nil {
			execution.UsedRuns = make(map[string]bool)
		}
		execution.UsedRuns[runID] = true
	}
	var action automationmodel.AutomationAction
	if err := json.Unmarshal(execution.ActionJSON, &action); err != nil {
		return nil, err
	}
	return &ActionExecution{
		Execution: execution, SourceID: source.ID, SourceRevision: source.Revision, RunID: runID, DryRun: dryRun, Action: action,
	}, nil
}
