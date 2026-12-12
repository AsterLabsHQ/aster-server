package automationcontract

import (
	"context"
	"database/sql"
)

type ProjectAutomationTemplate struct {
	AutomationTemplate
	Rule                        *AutomationRule `json:"rule,omitempty"`
	ActivatedFromConfigRevision int64           `json:"activatedFromConfigRevision,omitempty"`
}

type ProjectAutomationTemplateCatalog struct {
	Items          []ProjectAutomationTemplate `json:"items"`
	ConfigRevision int64                       `json:"configRevision"`
}

type ProjectAutomationExecutor struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

type ActivateProjectAutomationTemplateInput struct {
	ExpectedConfigRevision int64  `json:"expectedConfigRevision"`
	InstallationID         string `json:"installationId"`
}

// Collaborators provides transaction-bound policy and cross-domain operations.
// Automation owns management transaction boundaries and writes.
type Collaborators struct {
	AuthorizeConfiguration         func(ctx context.Context, tx *sql.Tx, actor Actor, projectID string, write bool) (int64, error)
	LoadProjectTemplates           func(ctx context.Context, tx *sql.Tx, tenantID, projectID string, revision int64) ([]AutomationTemplate, error)
	ListExecutors                  func(ctx context.Context, tx *sql.Tx, tenantID, projectID string) ([]ProjectAutomationExecutor, error)
	LockExecutorGrant              func(ctx context.Context, tx *sql.Tx, tenantID, projectID, installationID string, authorizationID int64) (int64, error)
	LockExistingRuleGrant          func(ctx context.Context, tx *sql.Tx, rule AutomationRuleRevision) error
	ValidateDefinition             func(ctx context.Context, tx *sql.Tx, tenantID, projectID string, configRevision int64, trigger AutomationTrigger, conditions []AutomationCondition, action AutomationAction) error
	AuthorizeMetricDigest          func(ctx context.Context, tx *sql.Tx, actor Actor, projectID string, action AutomationAction) error
	LockProjectNotificationChannel func(ctx context.Context, tx *sql.Tx, tenantID, projectID, channelID string) error
	AppendRuleEvent                func(ctx context.Context, tx *sql.Tx, actor Actor, projectID, eventType, ruleID string, revision int64, details map[string]any) error
	Preview                        PreviewCollaborators
	Worker                         WorkerCollaborators
}
