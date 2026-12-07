package configmodel

import (
	"context"
	"database/sql"

	"ones.local/backend/internal/authz"
	"ones.local/backend/internal/planningkit"
	"ones.local/backend/internal/viewskit"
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

// ConfigRuntime supplies read-only and pure validation, compilation,
// compatibility, simulation, diff, import-planning, merge, and view projection
// collaborators from unextracted workitem/planning/views-read engines.
// Implementations MUST NOT execute SQL writes.
type ConfigRuntime interface {
	NormalizeProjectDefinition(definition *ProjectDefinition) error
	NormalizeConfigWithCatalog(config ProjectConfig, definition *ProjectDefinition) (ProjectConfig, error)
	NormalizeRecordNumberSeries(series []RecordNumberSeries, projectTypes map[string]Type) ([]RecordNumberSeries, error)
	NormalizeAutomationTemplates(templates []AutomationTemplate) error
	NormalizeTaskTemplateDraftEdits(templates []TaskTemplate) error
	MaterializeProjectDefinition(definition ProjectDefinition) ProjectConfig
	MaterializeTaskTemplateResources(templates []TaskTemplate, definition *ProjectDefinition, resolve bool) ([]TaskTemplate, error)
	LoadTaskTemplates(ctx context.Context, tx *sql.Tx, tenantID, projectID string, revision int64) ([]TaskTemplate, error)
	ValidateTaskTemplateCreateForms(definition ProjectDefinition, templates []TaskTemplate) error
	ValidateAutomationTemplates(templates []AutomationTemplate, types []Type, definition *ProjectDefinition) error
	CaptureProjectAutomationTemplates(ctx context.Context, tx *sql.Tx, tenantID, projectID string, config ProjectConfig, definition *ProjectDefinition) ([]AutomationTemplate, error)
	ValidateProjectPublicationInScope(ctx context.Context, tx *sql.Tx, tenantID, spaceID string, definition ProjectDefinition) error
	CollectProjectTemplatePublicationIssues(ctx context.Context, tx *sql.Tx, tenantID, spaceID string, definition ProjectDefinition, visit func(error, TemplatePublicationLocation)) error
	CollectProjectTemplateSectionIssues(ctx context.Context, tx *sql.Tx, tenantID, spaceID string, bundle TemplateBundle, visit func(error, TemplatePublicationLocation)) error
	CheckConfigCompatibility(ctx context.Context, tx *sql.Tx, tenantID, projectID string, previous, next ProjectConfig) error
	CheckModuleDefaultViews(ctx context.Context, tx *sql.Tx, tenantID, projectID string, previous, next ProjectConfig, prior, target *ProjectDefinition) error
	CheckDefinitionViews(ctx context.Context, tx *sql.Tx, tenantID, projectID string, previous, next ProjectConfig, prior, target *ProjectDefinition) error
	RequireProjectViewCriteriaPolicyChange(role string, prior, target *ProjectDefinition) error
	BuildRecordFlowSnapshot(definition ProjectDefinition, kind ProjectWorkItemType, workflowID string) ([]byte, error)
	SnapshotSharedViews(ctx context.Context, tx *sql.Tx, tenantID, projectID string, config ProjectConfig, definition *ProjectDefinition) ([]TemplateViewSnapshot, error)
	NormalizeTemplateViewSnapshots(views []TemplateViewSnapshot) error
	NormalizeTemplateViewScope(input *ViewInput) error
	NormalizeTemplateDraftSharedViews(views []TemplateViewSnapshot) error
	ValidateTemplateCreationViews(config ProjectConfig, definition *ProjectDefinition, views []TemplateViewSnapshot) error
	ValidateTemplatePublicationViews(config ProjectConfig, definition *ProjectDefinition, views []TemplateViewSnapshot) error
	RedactTemplatePreview(includeRestricted bool, bundle TemplateBundle) (ProjectConfig, *ProjectDefinition, []TemplateViewSnapshot)
	FilterTemplateReleaseMemberVisibility(ctx context.Context, tx *sql.Tx, actor Actor, spaceID string, release *ProjectTemplateRelease) error
	PrepareSharedViewSettings(definition *ProjectDefinition, previous *viewskit.SavedView, input ViewInput) (string, error)
	ReadTemplateUpgradeProjectViews(ctx context.Context, tx *sql.Tx, tenantID, projectID string) ([]viewskit.SavedView, error)
	CheckTemplateUpgradeViews(ctx context.Context, tx *sql.Tx, tenantID, projectID string, previousConfig, nextConfig ProjectConfig, prior, target *ProjectDefinition, previousViews []viewskit.SavedView, nextViews []TemplateViewSnapshot) error
	PreviewCrossProjectDateRuleBindings(ctx context.Context, tx *sql.Tx, actor Actor, definition *ProjectDefinition, bindings []ProjectCrossProjectDateRuleBinding, write bool) ([]ProjectCrossProjectDateRuleSlot, []planningkit.DateRuleBindingVersion, *ConfigurationIssue, error)
	TemplateOffersSamples(templateID string) bool
	TemplateSampleTypeIssues(templateID string, types []Type) []ConfigurationIssue
	SimulateProjectDefinition(ctx context.Context, tx *sql.Tx, tenantID, projectID, spaceID string, draft ProjectDefinitionDraft, input ProjectDefinitionSimulationInput) (ProjectDefinitionSimulationResult, error)
	SimulateTemplateDraft(ctx context.Context, tx *sql.Tx, tenantID, spaceID string, bundle TemplateBundle, input TemplateSimulationInput) (TemplateSimulationResult, error)
	ValidateTemplateSimulationInput(input TemplateSimulationInput) error
	DiffProjectDefinitions(previous, proposed ProjectDefinition) ([]ProjectDefinitionPublishChange, map[string]bool, map[string]bool)
	CompareProjectDefinitionHistory(previous, next ProjectDefinition) ([]ProjectDefinitionReleaseChange, error)
	CheckWorkItemTypeReuseClaims(current, proposed ProjectDefinition, claims []ReuseComponentMapping) error
	ExtractWorkItemTypeReuseClosure(definition ProjectDefinition, typeID string) (ProjectDefinition, error)
	PrepareWorkItemTypeReuseDefinition(ctx context.Context, tx *sql.Tx, tenantID, projectID string, current, source ProjectDefinition, sourceTypeID string, groupMappings map[string]string, existing []ReuseComponentMapping) (ProjectDefinition, []ReuseComponentMapping, string, bool, error)
	PlanProjectTemplateImport(source, target TemplateBundle, selections []ProjectTemplateImportReference, renames []ProjectTemplateImportRename) (TemplateBundle, []ProjectTemplateImportItem, error)
	ProjectTemplateImportSubset(merged TemplateBundle, items []ProjectTemplateImportItem) TemplateBundle
	MergeTemplateUpgradeContents(base, local, incoming TemplateBundle, resolutions map[string]string, protected map[string]bool) (TemplateBundle, []ProjectTemplateUpgradeChange, error)
	CloneWorkItemVisibilityRules(rules []WorkItemVisibilityRule) []WorkItemVisibilityRule
}
