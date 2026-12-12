package viewscontract

import (
	"context"
	"database/sql"
	"encoding/json"

	"ones.local/backend/internal/contracts/definitioncontract"
)

// CatalogSearchTitleWriter indexes catalog titles for views, boards, and charts
// inside the caller's write transaction.
type CatalogSearchTitleWriter interface {
	WriteCatalogSearchTitle(ctx context.Context, tx *sql.Tx, tenantID, projectID, kind, entityID, title string) error
}

// CatalogSearchTitleWriterFunc adapts a function to CatalogSearchTitleWriter.
type CatalogSearchTitleWriterFunc func(ctx context.Context, tx *sql.Tx, tenantID, projectID, kind, entityID, title string) error

func (fn CatalogSearchTitleWriterFunc) WriteCatalogSearchTitle(ctx context.Context, tx *sql.Tx, tenantID, projectID, kind, entityID, title string) error {
	return fn(ctx, tx, tenantID, projectID, kind, entityID, title)
}

// ProjectEventWriter appends project-scoped audit and outbox events inside the
// caller's transaction.
type ProjectEventWriter interface {
	AppendProjectEvent(ctx context.Context, tx *sql.Tx, actor Actor, projectID, eventType, resourceType, resourceID string, revision int64, details any) error
}

// ProjectEventWriterFunc adapts a function to ProjectEventWriter.
type ProjectEventWriterFunc func(ctx context.Context, tx *sql.Tx, actor Actor, projectID, eventType, resourceType, resourceID string, revision int64, details any) error

func (fn ProjectEventWriterFunc) AppendProjectEvent(ctx context.Context, tx *sql.Tx, actor Actor, projectID, eventType, resourceType, resourceID string, revision int64, details any) error {
	return fn(ctx, tx, actor, projectID, eventType, resourceType, resourceID, revision, details)
}

// SnapshotScope identifies the persistent snapshot stream for a chart.
type SnapshotScope struct {
	Ref          MetricChartRef
	ProjectID    string
	SpaceID      string
	AnchorTypeID string
}

// SnapshotCalculation holds the computed result and public proof for a metric
// chart snapshot refresh prior to persistence.
type SnapshotCalculation struct {
	Scope         SnapshotScope
	ChartRevision int64
	SourceScope   string
	QueryScope    string
	Result        MetricChartSnapshotResult
	ProofJSON     json.RawMessage
}

// SnapshotCalculator resolves, authorizes, and calculates a chart snapshot in
// the caller's RepeatableRead transaction without performing any SQL writes.
type SnapshotCalculator interface {
	CalculateSnapshot(ctx context.Context, tx *sql.Tx, actor Actor, input MetricChartSnapshotRefreshInput) (SnapshotCalculation, error)
}

// SnapshotCalculatorFunc adapts a function to SnapshotCalculator.
type SnapshotCalculatorFunc func(ctx context.Context, tx *sql.Tx, actor Actor, input MetricChartSnapshotRefreshInput) (SnapshotCalculation, error)

func (fn SnapshotCalculatorFunc) CalculateSnapshot(ctx context.Context, tx *sql.Tx, actor Actor, input MetricChartSnapshotRefreshInput) (SnapshotCalculation, error) {
	return fn(ctx, tx, actor, input)
}

// ProjectViewUpdatePlan holds the validated result of preparing a project view
// settings update against live project definitions and field ACLs.
type ProjectViewUpdatePlan struct {
	Candidate    SavedView
	Visible      SavedView
	SettingsJSON string
	Unchanged    bool
}

// ProjectViewCollaborators supplies read-only project definition, field-ACL
// projection, and record-visibility validation for project views.
type ProjectViewCollaborators struct {
	NormalizeView           func(input *ViewInput) error
	NormalizeStoredView     func(view *SavedView)
	PrepareCreate           func(ctx context.Context, tx *sql.Tx, actor Actor, projectID, role string, input ViewInput, view *SavedView) (settingsJSON string, err error)
	PrepareUpdate           func(ctx context.Context, tx *sql.Tx, actor Actor, projectID, role string, item SavedView, edit ProjectViewEditInput) (ProjectViewUpdatePlan, error)
	ProjectCommandMetadata  func(ctx context.Context, tx *sql.Tx, actor Actor, projectID, role string, view *SavedView) error
	CheckMembershipRevision func(ctx context.Context, tx *sql.Tx, actor Actor, projectID, role string, view SavedView, expected ProjectViewMembershipRevision) error
	CheckFixedViewRecords   func(ctx context.Context, tx *sql.Tx, actor Actor, projectID, typeID, role string, ids []string, activeOnly bool) error
	AuthorizeCompleteWrite  func(ctx context.Context, tx *sql.Tx, actor Actor, projectID string) error
	ValidateSharedRestore   func(ctx context.Context, tx *sql.Tx, actor Actor, projectID string, view SavedView) error
}

// PanoramaViewCollaborators supplies read-only cross-project catalog, workload
// defaults, and source-lock validation for panorama views.
type PanoramaViewCollaborators struct {
	BindDefaults             func(context.Context, *sql.Tx, Actor, *PanoramaView, bool) error
	NormalizeCreate          func(input PanoramaViewInput) (PanoramaViewInput, error)
	NormalizeEdit            func(input PanoramaViewEditInput) (PanoramaViewEditInput, error)
	NormalizeWorkloadDefault func(input *PanoramaWorkloadTimelineDefaults) (*PanoramaWorkloadTimelineDefaults, error)
	ProjectDetail            func(ctx context.Context, tx *sql.Tx, actor Actor, view PanoramaView) (PanoramaView, error)
	Summarize                func(view PanoramaView) PanoramaView
	LockWorkloadDefaultTeams func(ctx context.Context, tx *sql.Tx, actor Actor, spaceID string, defaults *PanoramaWorkloadTimelineDefaults) (bool, error)
	LockProjectsForWrite     func(ctx context.Context, tx *sql.Tx, actor Actor, before, after []PanoramaViewSource) error
	LockSourceGroupsForWrite func(ctx context.Context, tx *sql.Tx, actor Actor, before, after []PanoramaViewSource) error
	VisibleSourcesBeforeLock func(ctx context.Context, tx *sql.Tx, actor Actor, view PanoramaView) ([]PanoramaViewSource, error)
	ValidateSourcesForWrite  func(ctx context.Context, tx *sql.Tx, actor Actor, input PanoramaViewInput) (map[string]string, error)
	ApplySourceAndColumnEdit func(ctx context.Context, tx *sql.Tx, actor Actor, stored, visible PanoramaView, edit PanoramaViewEditInput) (PanoramaView, error)
	ReadableWorkloadDefaults func(ctx context.Context, tx *sql.Tx, actor Actor, view PanoramaView) (bool, error)
	CheckViewRecords         func(ctx context.Context, tx *sql.Tx, actor Actor, sources []PanoramaViewSource, roles map[string]string, refs []PanoramaViewRecordRef, activeOnly bool) error
}

// MetricsCollaborators supplies read-only metric query normalization,
// validation, publication capture, and chart metadata projection.
type MetricsCollaborators struct {
	AuthorizeInstallation              func(ctx context.Context, tx *sql.Tx, actor Actor, scope string, lock bool) error
	AuthorizeInstallationProject       func(ctx context.Context, tx *sql.Tx, actor Actor, projectID, scope string, lock bool) (int64, error)
	NormalizeMetricChart               func(input MetricChartInput) (MetricChart, error)
	NormalizeMetricQuery               func(input PanoramaMetricQueryInput) (PanoramaMetricQueryInput, error)
	NormalizeBoardChartSource          func(input MetricBoardChartSource) (MetricBoardChartSource, error)
	ProjectPanoramaChart               func(ctx context.Context, tx *sql.Tx, actor Actor, view PanoramaView, chart *MetricChart, skipUnavailableApp bool) (skip bool, err error)
	CapturePanoramaPublication         func(ctx context.Context, tx *sql.Tx, actor Actor, view PanoramaView) (*PanoramaMetricSourcePublication, error)
	ValidatePanoramaMetricQuery        func(ctx context.Context, tx *sql.Tx, actor Actor, view PanoramaView, query *PanoramaMetricQueryInput) error
	ProjectProjectViewChart            func(ctx context.Context, tx *sql.Tx, actor Actor, projectID string, view SavedView, chart *MetricChart) error
	ValidateProjectViewMetricQuery     func(ctx context.Context, tx *sql.Tx, actor Actor, projectID string, view SavedView, query *PanoramaMetricQueryInput) error
	ProjectMetricBoardChart            func(ctx context.Context, tx *sql.Tx, actor Actor, board MetricBoard, chart MetricChart) (MetricBoardChart, error)
	LockMetricBoardChartSourceProjects func(ctx context.Context, tx *sql.Tx, actor Actor, board MetricBoard, source MetricBoardChartSource) (*PanoramaMetricSourcePublication, error)
	ValidateMetricBoardChartPlan       func(ctx context.Context, tx *sql.Tx, actor Actor, board MetricBoard, source MetricBoardChartSource, publication *PanoramaMetricSourcePublication, query *PanoramaMetricQueryInput) error
}

// RelatedViewSettingsContext holds authorized work-item and configured detail
// view facts loaded in the caller's transaction.
type RelatedViewSettingsContext struct {
	CurrentChoices         RelatedViewBindings
	ViewID                 string
	FormID                 string
	ConfigRevision         int64
	HasCollaboratorsPolicy bool
	CanEdit                bool
	ValidateOperations     func(ctx context.Context, operations RecordRelatedViewOperations) error
}

// RelatedViewSettingsCollaborators supplies read-only anchor work item, detail
// form, collaborator policy, and operations column validation.
type RelatedViewSettingsCollaborators struct {
	NormalizeOperations func(operations RecordRelatedViewOperations) (RecordRelatedViewOperations, error)
	AuthorizeRead       func(ctx context.Context, tx *sql.Tx, actor Actor, projectID, recordID, viewID string) (RelatedViewSettingsContext, error)
	AuthorizeWrite      func(ctx context.Context, tx *sql.Tx, actor Actor, projectID, recordID, viewID string, expectedConfigRevision int64, expectedFormID string) (RelatedViewSettingsContext, error)
}

// Collaborators bundles the transaction-bound cross-domain dependencies
// injected into the views domain service at L5 composition roots.
type Collaborators struct {
	SpaceAudit          definitioncontract.SpaceAuditWriter
	CatalogSearchTitle  CatalogSearchTitleWriter
	ProjectEvents       ProjectEventWriter
	SnapshotCalculator  SnapshotCalculator
	ProjectViews        ProjectViewCollaborators
	PanoramaViews       PanoramaViewCollaborators
	Metrics             MetricsCollaborators
	RelatedViewSettings RelatedViewSettingsCollaborators
}
