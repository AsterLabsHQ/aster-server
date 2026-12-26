package automation

import (
	"context"
	"database/sql"

	automationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/automation/model"
)

// Collaborators provides transaction-bound policy and cross-domain operations.
// Automation owns management transaction boundaries and writes.
type Collaborators struct {
	AuthorizeConfiguration         func(ctx context.Context, tx *sql.Tx, actor automationmodel.Actor, projectID string, write bool) (int64, error)
	LoadProjectTemplates           func(ctx context.Context, tx *sql.Tx, tenantID, projectID string, revision int64) ([]automationmodel.AutomationTemplate, error)
	ListExecutors                  func(ctx context.Context, tx *sql.Tx, tenantID, projectID string) ([]automationmodel.ProjectAutomationExecutor, error)
	LockExecutorGrant              func(ctx context.Context, tx *sql.Tx, tenantID, projectID, installationID string, authorizationID int64) (int64, int64, error)
	RequireAssignees               func(ctx context.Context, tx *sql.Tx, tenantID, projectID string, memberIDs []string) error
	LockExistingRuleGrant          func(ctx context.Context, tx *sql.Tx, rule AutomationRuleRevision) error
	ValidateDefinition             func(ctx context.Context, tx *sql.Tx, tenantID, projectID string, configRevision int64, trigger automationmodel.AutomationTrigger, conditionMatch string, conditions []automationmodel.AutomationCondition, actions []automationmodel.AutomationAction) error
	AuthorizeMetricDigest          func(ctx context.Context, tx *sql.Tx, actor automationmodel.Actor, projectID string, action automationmodel.AutomationAction) error
	LockProjectNotificationChannel func(ctx context.Context, tx *sql.Tx, tenantID, projectID, channelID string) error
	AppendRuleEvent                func(ctx context.Context, tx *sql.Tx, actor automationmodel.Actor, projectID, eventType, ruleID string, revision int64, details map[string]any) error
	Preview                        PreviewCollaborators
	Worker                         WorkerCollaborators
}
