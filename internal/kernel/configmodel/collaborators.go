package configmodel

import (
	"context"
	"database/sql"

	"ones.local/backend/internal/kernel/authz"
)

// Actor carries the verified identity and request correlation ID at the
// definition service boundary.
type Actor struct {
	authz.Subject
	RequestID string
	Bearer    authz.InstallationBearer
}

func (a Actor) IsApplication() bool {
	return a.Kind() == authz.Installation || a.Kind() == authz.Delegated
}

// RecordNumberSeriesWriter persists immutable project_record_number_series rows
// inside the caller's write transaction until workitem extracts.
type RecordNumberSeriesWriter func(ctx context.Context, tx *sql.Tx, tenantID, projectID string, series []RecordNumberSeries) error

// TemplateSampleSeeder creates sample work items and links for built-in project
// templates inside the project creation transaction until workitem extracts.
type TemplateSampleSeeder func(ctx context.Context, tx *sql.Tx, actor Actor, projectID string, revision int64, templateID string) error

// ProjectRoleDefaultCollaborator validates and prunes project role default
// bindings owned by workitem during definition publication.
type ProjectRoleDefaultCollaborator interface {
	KeyLimits(definition *ProjectDefinition) map[string]int
	CheckAdoption(ctx context.Context, tx *sql.Tx, tenantID, projectID string, limits map[string]int) error
	PruneBindings(ctx context.Context, tx *sql.Tx, tenantID, projectID string, limits map[string]int) error
}

// WorkflowUpgradeBatchResult reports the outcome of one workflow-upgrade batch
// over records owned by workitem.
type WorkflowUpgradeBatchResult struct {
	CandidateCount int
	BatchLimit     int
	LastRecordID   string
	Outcomes       []RecordWorkflowMigrationOutcome
}

// WorkflowUpgradeBatchExecutor counts and executes work-item workflow migrations
// inside definition's workflow-upgrade job transactions until workitem extracts.
type WorkflowUpgradeBatchExecutor interface {
	CountWorkflowUpgrades(ctx context.Context, tx *sql.Tx, actor Actor, projectID, role string, definition ProjectDefinition, revision int64) (ProjectWorkflowUpgradeCounts, error)
	RunWorkflowUpgradeBatch(ctx context.Context, tx *sql.Tx, actor Actor, projectID, role string, revision, targetRevision int64, after, typeID string, definition ProjectDefinition) (WorkflowUpgradeBatchResult, error)
}

// TemplateBundle carries the portable configuration, definition, and shared
// views of a project template version.
type TemplateBundle struct {
	Config     ProjectConfig
	Definition ProjectDefinition
	Views      []TemplateViewSnapshot
}

// ReuseComponentMapping records one claimed or historical component mapping for
// a work-item type reuse relationship.
type ReuseComponentMapping struct {
	Source  ProjectTemplateImportReference
	Local   ProjectTemplateImportReference
	Key     string
	Claimed bool
}
