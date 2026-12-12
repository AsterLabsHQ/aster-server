package automationcontract

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"ones.local/backend/internal/contracts/notificationcontract"
	"ones.local/backend/internal/kernel/events"
	"ones.local/backend/internal/platform/errs"
	platformid "ones.local/backend/internal/platform/id"
)

// EventOriginSQL excludes both direct and system-derived effects of automation runs.
// An independently triggered system action can still start an automation.
const EventOriginSQL = events.EventOriginSQL

// ErrWorkerNeedsExclusiveProject aborts a shared event transaction before its
// result is persisted and asks the worker to retry with the broader fence.
var ErrWorkerNeedsExclusiveProject = errors.New("automation work needs the exclusive project lock")

// WorkerSource is the work-item state relevant to automation eligibility and causation.
type WorkerSource struct {
	ID, TypeID, WorkflowID, Status, StatusCategory string
	Revision, RecoveredRevision                    int64
	ArchivedAt                                     *time.Time
	HasNodeFlow                                    bool
}

func (source WorkerSource) TransitionSourceMatches(action AutomationAction) bool {
	return action.Kind != "transition_status" ||
		(!source.HasNodeFlow && source.WorkflowID == action.WorkflowID && source.Status == action.FromStatusID)
}

type NotificationNodeOrigin struct {
	Trigger                     AutomationTrigger
	EventID, NodeID, WorkflowID string
	Attempt                     int
}

type NotificationRecipients struct {
	Members    []string
	Resolution []AutomationNotificationRecipientResolution
}

type WorkItemMutationInput struct {
	Actor          Actor
	ProjectID      string
	SourceID       string
	ConfigRevision int64
	Action         AutomationAction
	DryRun         bool
	Notifications  notificationcontract.Writer
}

type WorkItemMutation func(context.Context, *sql.Tx, WorkItemMutationInput) (string, error)

// WorkerCollaborators operate on other domains within the automation worker transaction.
type WorkerCollaborators struct {
	LockedProjectScopeActive                                 func(context.Context, *sql.Tx, string, string) (bool, error)
	LoadExecution                                            func(context.Context, *sql.Tx, AutomationRuleRevision, bool) (context.Context, Actor, error)
	LoadSource                                               func(context.Context, *sql.Tx, Actor, AutomationRuleRevision, string, bool) (WorkerSource, error)
	ValidateExecutionDefinition                              func(context.Context, *sql.Tx, string, string, int64, AutomationTrigger, []AutomationCondition, AutomationAction) error
	ValidateRecurrenceConditions                             func(context.Context, *sql.Tx, string, string, string, []AutomationCondition) error
	ValidateMetricDigest                                     func(AutomationTrigger, []AutomationCondition, AutomationAction) error
	TransitionWorkItem, UpdateWorkItemFields, CreateWorkItem WorkItemMutation
	LoadNotificationRecipients                               func(context.Context, *sql.Tx, WorkItemMutationInput, NotificationNodeOrigin) (NotificationRecipients, error)
	LoadNotificationChannel                                  func(context.Context, *sql.Tx, WorkItemMutationInput) (notificationcontract.ChannelDelivery, error)
	MetricDigestChannel                                      func(context.Context, *sql.Tx, string, string, string) (notificationcontract.ChannelDelivery, error)
}

func AuthorityUnavailable() error {
	return errs.Forbidden("automation_authority_unavailable", "自动化所需的应用安装及项目授权已失效或不可用")
}

// PrepareActionExecution checks the pinned installation and source. For an
// execution, the caller verifies the successful receipt in the same transaction.
func PrepareActionExecution(ctx context.Context, tx *sql.Tx, actor Actor, rule AutomationRuleRevision, configRevision int64,
	source WorkerSource, runID string, dryRun bool, verifyReceipt func() error,
) (*ActionExecution, error) {
	execution := InstallationExecutionForActor(ctx, actor)
	if execution == nil || !execution.MatchesProject(tx, actor, rule.ProjectID) ||
		execution.RuleID != rule.ID || execution.RuleRevision != rule.Revision || execution.AuthorizationID != rule.AuthorizationID ||
		rule.TenantID != actor.TenantID || rule.InstallationID != actor.InstallationID ||
		!platformid.IsValidUUIDv7(source.ID) || source.Revision < 1 || source.TypeID != execution.SourceTypeID ||
		(dryRun && runID != "") || (!dryRun && (!execution.InstallationLocked || runID == "")) {
		return nil, AuthorityUnavailable()
	}
	if configRevision < 1 {
		return nil, errs.Conflict("project_unpublished", "项目配置尚未发布")
	}
	if execution.ProjectRevision != configRevision {
		return nil, errs.Conflict("stale_config_revision", "自动化执行时项目配置已更新")
	}
	if !dryRun {
		if execution.UsedRuns[runID] || verifyReceipt == nil {
			return nil, AuthorityUnavailable()
		}
		if err := verifyReceipt(); err != nil {
			return nil, err
		}
		if execution.UsedRuns == nil {
			execution.UsedRuns = make(map[string]bool)
		}
		execution.UsedRuns[runID] = true
	}
	var action AutomationAction
	if err := json.Unmarshal(execution.ActionJSON, &action); err != nil {
		return nil, err
	}
	return &ActionExecution{
		Execution: execution, SourceID: source.ID, SourceRevision: source.Revision, RunID: runID, DryRun: dryRun, Action: action,
	}, nil
}
