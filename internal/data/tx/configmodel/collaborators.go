package configmodel

import (
	"context"
	"database/sql"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
)

// RecordNumberSeriesWriter persists immutable project_record_number_series rows
// inside the caller's write transaction until workitem extracts.
type RecordNumberSeriesWriter func(ctx context.Context, tx *sql.Tx, tenantID, projectID string, series []configmodel.RecordNumberSeries) error

// RecordPresetCleaner prevents a reused type ID from inheriting old presets.
type RecordPresetCleaner func(ctx context.Context, tx *sql.Tx, tenantID, projectID string, typeIDs []string) error

// TemplateSampleSeeder creates sample work items and links for built-in project
// templates inside the project creation transaction until workitem extracts.
type TemplateSampleSeeder func(ctx context.Context, tx *sql.Tx, actor configmodel.Actor, projectID string, revision int64, templateID string) error

// ProjectRoleDefaultCollaborator validates and prunes project role default
// bindings owned by workitem during definition publication.
type ProjectRoleDefaultCollaborator interface {
	KeyLimits(definition *configmodel.ProjectDefinition) map[string]int
	CheckAdoption(ctx context.Context, tx *sql.Tx, tenantID, projectID string, limits map[string]int) error
	PruneBindings(ctx context.Context, tx *sql.Tx, tenantID, projectID string, limits map[string]int) error
}

// WorkflowUpgradeBatchExecutor counts and executes work-item workflow migrations
// inside definition's workflow-upgrade job transactions until workitem extracts.
type WorkflowUpgradeBatchExecutor interface {
	CountWorkflowUpgrades(ctx context.Context, tx *sql.Tx, actor configmodel.Actor, projectID, role string, definition configmodel.ProjectDefinition, revision int64) (configmodel.ProjectWorkflowUpgradeCounts, error)
	RunWorkflowUpgradeBatch(ctx context.Context, tx *sql.Tx, actor configmodel.Actor, projectID, role string, revision, targetRevision int64, after, typeID string, definition configmodel.ProjectDefinition) (configmodel.WorkflowUpgradeBatchResult, error)
}
