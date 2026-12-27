package views

import (
	"context"
	"database/sql"

	metricsquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/metrics"
	viewsmodel "github.com/AsterLabsHQ/aster-server/internal/biz/views/model"
	definitiontx "github.com/AsterLabsHQ/aster-server/internal/data/tx/definition"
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
	AppendProjectEvent(ctx context.Context, tx *sql.Tx, actor viewsmodel.Actor, projectID, eventType, resourceType, resourceID string, revision int64, details any) error
}

// ProjectEventWriterFunc adapts a function to ProjectEventWriter.
type ProjectEventWriterFunc func(ctx context.Context, tx *sql.Tx, actor viewsmodel.Actor, projectID, eventType, resourceType, resourceID string, revision int64, details any) error

func (fn ProjectEventWriterFunc) AppendProjectEvent(ctx context.Context, tx *sql.Tx, actor viewsmodel.Actor, projectID, eventType, resourceType, resourceID string, revision int64, details any) error {
	return fn(ctx, tx, actor, projectID, eventType, resourceType, resourceID, revision, details)
}

// SnapshotCalculator resolves, authorizes, and calculates a chart snapshot in
// the caller's RepeatableRead transaction without performing any SQL writes.
type SnapshotCalculator interface {
	CalculateSnapshot(ctx context.Context, tx *sql.Tx, actor viewsmodel.Actor, input viewsmodel.MetricChartSnapshotRefreshInput) (viewsmodel.SnapshotCalculation, error)
}

// SnapshotCalculatorFunc adapts a function to SnapshotCalculator.
type SnapshotCalculatorFunc func(ctx context.Context, tx *sql.Tx, actor viewsmodel.Actor, input viewsmodel.MetricChartSnapshotRefreshInput) (viewsmodel.SnapshotCalculation, error)

func (fn SnapshotCalculatorFunc) CalculateSnapshot(ctx context.Context, tx *sql.Tx, actor viewsmodel.Actor, input viewsmodel.MetricChartSnapshotRefreshInput) (viewsmodel.SnapshotCalculation, error) {
	return fn(ctx, tx, actor, input)
}

// ProjectViewCollaborators supplies read-only project definition, field-ACL
// projection, and record-visibility validation for project views.
type ProjectViewCollaborators struct {
	NormalizeView           func(input *viewsmodel.ViewInput) error
	NormalizeStoredView     func(view *viewsmodel.SavedView)
	PrepareCreate           func(ctx context.Context, tx *sql.Tx, actor viewsmodel.Actor, projectID, role string, input viewsmodel.ViewInput, view *viewsmodel.SavedView) (settingsJSON string, err error)
	PrepareUpdate           func(ctx context.Context, tx *sql.Tx, actor viewsmodel.Actor, projectID, role string, item viewsmodel.SavedView, edit viewsmodel.ProjectViewEditInput) (viewsmodel.ProjectViewUpdatePlan, error)
	ProjectCommandMetadata  func(ctx context.Context, tx *sql.Tx, actor viewsmodel.Actor, projectID, role string, view *viewsmodel.SavedView) error
	CheckMembershipRevision func(ctx context.Context, tx *sql.Tx, actor viewsmodel.Actor, projectID, role string, view viewsmodel.SavedView, expected viewsmodel.ProjectViewMembershipRevision) error
	CheckFixedViewRecords   func(ctx context.Context, tx *sql.Tx, actor viewsmodel.Actor, projectID, typeID, role string, ids []string, activeOnly bool) error
	AuthorizeCompleteWrite  func(ctx context.Context, tx *sql.Tx, actor viewsmodel.Actor, projectID string) error
	ValidateSharedRestore   func(ctx context.Context, tx *sql.Tx, actor viewsmodel.Actor, projectID string, view viewsmodel.SavedView) error
}

// PanoramaViewCollaborators supplies read-only cross-project catalog, workload
// defaults, and source-lock validation for panorama views.
type PanoramaViewCollaborators struct {
	BindDefaults             func(context.Context, *sql.Tx, viewsmodel.Actor, *viewsmodel.PanoramaView, bool) error
	NormalizeCreate          func(input viewsmodel.PanoramaViewInput) (viewsmodel.PanoramaViewInput, error)
	NormalizeEdit            func(input viewsmodel.PanoramaViewEditInput) (viewsmodel.PanoramaViewEditInput, error)
	NormalizeWorkloadDefault func(input *viewsmodel.PanoramaWorkloadTimelineDefaults) (*viewsmodel.PanoramaWorkloadTimelineDefaults, error)
	ProjectDetail            func(ctx context.Context, tx *sql.Tx, actor viewsmodel.Actor, view viewsmodel.PanoramaView) (viewsmodel.PanoramaView, error)
	Summarize                func(view viewsmodel.PanoramaView) viewsmodel.PanoramaView
	LockWorkloadDefaultTeams func(ctx context.Context, tx *sql.Tx, actor viewsmodel.Actor, spaceID string, defaults *viewsmodel.PanoramaWorkloadTimelineDefaults) (bool, error)
	LockProjectsForWrite     func(ctx context.Context, tx *sql.Tx, actor viewsmodel.Actor, before, after []viewsmodel.PanoramaViewSource) error
	LockSourceGroupsForWrite func(ctx context.Context, tx *sql.Tx, actor viewsmodel.Actor, before, after []viewsmodel.PanoramaViewSource) error
	VisibleSourcesBeforeLock func(ctx context.Context, tx *sql.Tx, actor viewsmodel.Actor, view viewsmodel.PanoramaView) ([]viewsmodel.PanoramaViewSource, error)
	ValidateSourcesForWrite  func(ctx context.Context, tx *sql.Tx, actor viewsmodel.Actor, input viewsmodel.PanoramaViewInput) (map[string]string, error)
	ApplySourceAndColumnEdit func(ctx context.Context, tx *sql.Tx, actor viewsmodel.Actor, stored, visible viewsmodel.PanoramaView, edit viewsmodel.PanoramaViewEditInput) (viewsmodel.PanoramaView, error)
	ReadableWorkloadDefaults func(ctx context.Context, tx *sql.Tx, actor viewsmodel.Actor, view viewsmodel.PanoramaView) (bool, error)
	CheckViewRecords         func(ctx context.Context, tx *sql.Tx, actor viewsmodel.Actor, sources []viewsmodel.PanoramaViewSource, roles map[string]string, refs []viewsmodel.PanoramaViewRecordRef, activeOnly bool) error
}

// MetricsCollaborators supplies read-only metric query normalization,
// validation, publication capture, and chart metadata projection.
type MetricsCollaborators struct {
	AuthorizeInstallation              func(ctx context.Context, tx *sql.Tx, actor viewsmodel.Actor, scope string, lock bool) error
	AuthorizeInstallationProject       func(ctx context.Context, tx *sql.Tx, actor viewsmodel.Actor, projectID, scope string, lock bool) (int64, error)
	NormalizeMetricChart               func(input viewsmodel.MetricChartInput) (viewsmodel.MetricChart, error)
	NormalizeMetricQuery               func(input viewsmodel.PanoramaMetricQueryInput) (viewsmodel.PanoramaMetricQueryInput, error)
	NormalizeBoardChartSource          func(input viewsmodel.MetricBoardChartSource) (viewsmodel.MetricBoardChartSource, error)
	ProjectPanoramaChart               func(ctx context.Context, tx *sql.Tx, actor viewsmodel.Actor, view viewsmodel.PanoramaView, chart *viewsmodel.MetricChart, skipUnavailableApp bool) (skip bool, err error)
	CapturePanoramaPublication         func(ctx context.Context, tx *sql.Tx, actor viewsmodel.Actor, view viewsmodel.PanoramaView) (*viewsmodel.PanoramaMetricSourcePublication, error)
	ValidatePanoramaMetricQuery        func(ctx context.Context, tx *sql.Tx, actor viewsmodel.Actor, view viewsmodel.PanoramaView, query *viewsmodel.PanoramaMetricQueryInput) error
	ProjectProjectViewChart            func(ctx context.Context, tx *sql.Tx, actor viewsmodel.Actor, projectID string, view viewsmodel.SavedView, chart *viewsmodel.MetricChart) error
	PreviewProjectViewChart            func(ctx context.Context, tx *sql.Tx, actor viewsmodel.Actor, projectID, viewID string, chart viewsmodel.MetricChart) (metricsquery.ProjectViewMetricResult, error)
	ValidateProjectViewMetricQuery     func(ctx context.Context, tx *sql.Tx, actor viewsmodel.Actor, projectID string, view viewsmodel.SavedView, query *viewsmodel.PanoramaMetricQueryInput) error
	ProjectMetricBoardChart            func(ctx context.Context, tx *sql.Tx, actor viewsmodel.Actor, board viewsmodel.MetricBoard, chart viewsmodel.MetricChart) (viewsmodel.MetricBoardChart, error)
	LockMetricBoardChartSourceProjects func(ctx context.Context, tx *sql.Tx, actor viewsmodel.Actor, board viewsmodel.MetricBoard, source viewsmodel.MetricBoardChartSource) (*viewsmodel.PanoramaMetricSourcePublication, error)
	PreviewBoardChart                  func(ctx context.Context, tx *sql.Tx, actor viewsmodel.Actor, board viewsmodel.MetricBoard, chart *viewsmodel.MetricChart) (metricsquery.MetricBoardChartResult, error)
	ValidateMetricBoardChartPlan       func(ctx context.Context, tx *sql.Tx, actor viewsmodel.Actor, board viewsmodel.MetricBoard, source viewsmodel.MetricBoardChartSource, publication *viewsmodel.PanoramaMetricSourcePublication, query *viewsmodel.PanoramaMetricQueryInput) error
}

// RelatedViewSettingsCollaborators supplies read-only anchor work item, detail
// form, collaborator policy, and operations column validation.
type RelatedViewSettingsCollaborators struct {
	NormalizeOperations func(operations viewsmodel.RecordRelatedViewOperations) (viewsmodel.RecordRelatedViewOperations, error)
	AuthorizeRead       func(ctx context.Context, tx *sql.Tx, actor viewsmodel.Actor, projectID, recordID, viewID string) (viewsmodel.RelatedViewSettingsContext, error)
	AuthorizeWrite      func(ctx context.Context, tx *sql.Tx, actor viewsmodel.Actor, projectID, recordID, viewID string, expectedConfigRevision int64, expectedFormID string) (viewsmodel.RelatedViewSettingsContext, error)
}

// Collaborators bundles the transaction-bound cross-domain dependencies
// injected into the views domain service at server composition roots.
type Collaborators struct {
	SpaceAudit          definitiontx.SpaceAuditWriter
	CatalogSearchTitle  CatalogSearchTitleWriter
	ProjectEvents       ProjectEventWriter
	SnapshotCalculator  SnapshotCalculator
	ProjectViews        ProjectViewCollaborators
	PanoramaViews       PanoramaViewCollaborators
	Metrics             MetricsCollaborators
	RelatedViewSettings RelatedViewSettingsCollaborators
}
