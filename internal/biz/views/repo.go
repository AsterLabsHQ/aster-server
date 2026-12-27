package views

import (
	"context"

	metricsquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/metrics"
	viewsmodel "github.com/AsterLabsHQ/aster-server/internal/biz/views/model"
)

// Repo defines the views operations.
type Repo interface {
	// Project views & access / recycle bin (8)
	ProjectViewAccess(ctx context.Context, actor viewsmodel.Actor, projectID, viewID string) (viewsmodel.ViewAccessInput, error)
	UpdateProjectViewAccess(ctx context.Context, actor viewsmodel.Actor, projectID, viewID string, input viewsmodel.ViewAccessInput) (viewsmodel.ViewAccessInput, error)
	CreateView(ctx context.Context, actor viewsmodel.Actor, projectID string, input viewsmodel.ViewInput) (viewsmodel.SavedView, error)
	UpdateView(ctx context.Context, actor viewsmodel.Actor, projectID, viewID string, input viewsmodel.ProjectViewEditInput) (viewsmodel.SavedView, error)
	UpdateFixedViewMembership(ctx context.Context, actor viewsmodel.Actor, projectID, viewID string, input viewsmodel.FixedViewMembershipInput) (viewsmodel.SavedView, error)
	DeleteView(ctx context.Context, actor viewsmodel.Actor, projectID, viewID string, revision viewsmodel.ProjectViewLifecycleRevision) error
	ViewRecycleBin(ctx context.Context, actor viewsmodel.Actor, projectID string, input viewsmodel.RecordPageQuery) (viewsmodel.ViewRecycleBinPage, error)
	RestoreViewFromRecycleBin(ctx context.Context, actor viewsmodel.Actor, projectID, viewID string, revision viewsmodel.ProjectViewLifecycleRevision) (viewsmodel.ViewRecycleBinEntry, error)

	// Panorama views CRUD / membership / access / recycle bin / pins / navigation (14)
	PanoramaViews(ctx context.Context, actor viewsmodel.Actor) ([]viewsmodel.PanoramaView, error)
	PanoramaView(ctx context.Context, actor viewsmodel.Actor, viewID string) (viewsmodel.PanoramaView, error)
	PanoramaViewAccess(ctx context.Context, actor viewsmodel.Actor, viewID string) (viewsmodel.PanoramaViewAccessInput, error)
	UpdatePanoramaViewAccess(ctx context.Context, actor viewsmodel.Actor, viewID string, input viewsmodel.PanoramaViewAccessInput) (viewsmodel.PanoramaViewAccessInput, error)
	CreatePanoramaView(ctx context.Context, actor viewsmodel.Actor, input viewsmodel.PanoramaViewInput) (viewsmodel.PanoramaView, error)
	UpdatePanoramaView(ctx context.Context, actor viewsmodel.Actor, viewID string, input viewsmodel.PanoramaViewEditInput) (viewsmodel.PanoramaView, error)
	DeletePanoramaView(ctx context.Context, actor viewsmodel.Actor, viewID string, revision viewsmodel.PanoramaSettingsRevision) error
	PanoramaViewRecycleBin(ctx context.Context, actor viewsmodel.Actor, spaceID string, input viewsmodel.RecordPageQuery) (viewsmodel.PanoramaViewRecycleBinPage, error)
	RestorePanoramaViewFromRecycleBin(ctx context.Context, actor viewsmodel.Actor, spaceID, viewID string, revision viewsmodel.PanoramaRecycleRevision) (viewsmodel.PanoramaView, error)
	UpdatePanoramaViewMembership(ctx context.Context, actor viewsmodel.Actor, viewID string, input viewsmodel.PanoramaViewMembershipInput) (viewsmodel.PanoramaView, error)
	PanoramaWorkloadViewPins(ctx context.Context, actor viewsmodel.Actor, spaceID string) ([]viewsmodel.PanoramaWorkloadViewPin, error)
	PinPanoramaWorkloadView(ctx context.Context, actor viewsmodel.Actor, viewID string) (viewsmodel.PanoramaWorkloadViewPin, error)
	UnpinPanoramaWorkloadView(ctx context.Context, actor viewsmodel.Actor, viewID string) error
	SetPanoramaWorkloadNavigation(ctx context.Context, actor viewsmodel.Actor, viewID string, input viewsmodel.PanoramaWorkloadNavigationPublication) (viewsmodel.PanoramaWorkloadNavigationPublication, error)

	// Panorama metric charts CRUD / recycle bin (7)
	PanoramaMetricCharts(ctx context.Context, actor viewsmodel.Actor, viewID string) ([]viewsmodel.MetricChart, error)
	PanoramaMetricChart(ctx context.Context, actor viewsmodel.Actor, viewID, chartID string) (viewsmodel.MetricChart, error)
	CreatePanoramaMetricChart(ctx context.Context, actor viewsmodel.Actor, viewID string, input viewsmodel.MetricChartInput) (viewsmodel.MetricChart, error)
	UpdatePanoramaMetricChart(ctx context.Context, actor viewsmodel.Actor, viewID, chartID string, input viewsmodel.MetricChartInput) (viewsmodel.MetricChart, error)
	DeletePanoramaMetricChart(ctx context.Context, actor viewsmodel.Actor, viewID, chartID string, revision int64) error
	PanoramaMetricChartRecycleBin(ctx context.Context, actor viewsmodel.Actor, viewID string, input viewsmodel.RecordPageQuery) (viewsmodel.MetricChartRecycleBinPage, error)
	RestorePanoramaMetricChartFromRecycleBin(ctx context.Context, actor viewsmodel.Actor, viewID, chartID string, revision int64) (viewsmodel.MetricChartRecycleBinEntry, error)

	// Project view metric charts CRUD / preview / recycle bin (8)
	ProjectViewMetricCharts(ctx context.Context, actor viewsmodel.Actor, projectID, viewID string) ([]viewsmodel.MetricChart, error)
	ProjectViewMetricChart(ctx context.Context, actor viewsmodel.Actor, projectID, viewID, chartID string) (viewsmodel.MetricChart, error)
	PreviewProjectViewMetricChart(ctx context.Context, actor viewsmodel.Actor, projectID, viewID string, input viewsmodel.MetricChartInput) (metricsquery.ProjectViewMetricResult, error)
	CreateProjectViewMetricChart(ctx context.Context, actor viewsmodel.Actor, projectID, viewID string, input viewsmodel.MetricChartInput) (viewsmodel.MetricChart, error)
	UpdateProjectViewMetricChart(ctx context.Context, actor viewsmodel.Actor, projectID, viewID, chartID string, input viewsmodel.MetricChartInput) (viewsmodel.MetricChart, error)
	DeleteProjectViewMetricChart(ctx context.Context, actor viewsmodel.Actor, projectID, viewID, chartID string, revision int64) error
	ProjectViewMetricChartRecycleBin(ctx context.Context, actor viewsmodel.Actor, projectID, viewID string, input viewsmodel.RecordPageQuery) (viewsmodel.MetricChartRecycleBinPage, error)
	RestoreProjectViewMetricChartFromRecycleBin(ctx context.Context, actor viewsmodel.Actor, projectID, viewID, chartID string, revision int64) (viewsmodel.MetricChartRecycleBinEntry, error)

	// Metric boards config / access / recycle bin & board charts CRUD / preview / recycle bin (17)
	MetricBoards(ctx context.Context, actor viewsmodel.Actor, scope viewsmodel.MetricBoardScope) ([]viewsmodel.MetricBoard, error)
	MetricBoard(ctx context.Context, actor viewsmodel.Actor, id string) (viewsmodel.MetricBoard, error)
	CreateMetricBoard(ctx context.Context, actor viewsmodel.Actor, scope viewsmodel.MetricBoardScope, input viewsmodel.MetricBoardInput) (viewsmodel.MetricBoard, error)
	UpdateMetricBoard(ctx context.Context, actor viewsmodel.Actor, id string, input viewsmodel.MetricBoardInput) (viewsmodel.MetricBoard, error)
	DeleteMetricBoard(ctx context.Context, actor viewsmodel.Actor, id string, revision int64) error
	MetricBoardRecycleBin(ctx context.Context, actor viewsmodel.Actor, scope viewsmodel.MetricBoardScope, input viewsmodel.RecordPageQuery) (viewsmodel.MetricBoardRecycleBinPage, error)
	RestoreMetricBoardFromRecycleBin(ctx context.Context, actor viewsmodel.Actor, id string, revision int64) (viewsmodel.MetricBoardRecycleBinEntry, error)
	MetricBoardAccess(ctx context.Context, actor viewsmodel.Actor, id string) (viewsmodel.ViewAccessInput, error)
	UpdateMetricBoardAccess(ctx context.Context, actor viewsmodel.Actor, id string, input viewsmodel.ViewAccessInput) (viewsmodel.ViewAccessInput, error)
	MetricBoardCharts(ctx context.Context, actor viewsmodel.Actor, boardID string) ([]viewsmodel.MetricBoardChart, error)
	MetricBoardChart(ctx context.Context, actor viewsmodel.Actor, boardID, chartID string) (viewsmodel.MetricBoardChart, error)
	PreviewMetricBoardChart(ctx context.Context, actor viewsmodel.Actor, boardID string, input viewsmodel.MetricBoardChartInput) (metricsquery.MetricBoardChartResult, error)
	CreateMetricBoardChart(ctx context.Context, actor viewsmodel.Actor, boardID string, input viewsmodel.MetricBoardChartInput) (viewsmodel.MetricBoardChart, error)
	UpdateMetricBoardChart(ctx context.Context, actor viewsmodel.Actor, boardID, chartID string, input viewsmodel.MetricBoardChartInput) (viewsmodel.MetricBoardChart, error)
	DeleteMetricBoardChart(ctx context.Context, actor viewsmodel.Actor, boardID, chartID string, revision int64) error
	MetricBoardChartRecycleBin(ctx context.Context, actor viewsmodel.Actor, boardID string, input viewsmodel.RecordPageQuery) (viewsmodel.MetricChartRecycleBinPage, error)
	RestoreMetricBoardChartFromRecycleBin(ctx context.Context, actor viewsmodel.Actor, boardID, chartID string, revision int64) (viewsmodel.MetricChartRecycleBinEntry, error)

	// Metric chart snapshot refresh (1)
	RefreshMetricChartSnapshot(ctx context.Context, actor viewsmodel.Actor, input viewsmodel.MetricChartSnapshotRefreshInput) (viewsmodel.MetricChartSnapshot, error)

	// Record related view settings (2)
	GetRecordRelatedViewSettings(ctx context.Context, actor viewsmodel.Actor, projectID, recordID, viewID string) (viewsmodel.RecordRelatedViewSettings, error)
	PutRecordRelatedViewSettings(ctx context.Context, actor viewsmodel.Actor, projectID, recordID, viewID string, input viewsmodel.RecordRelatedViewSettingsInput) (viewsmodel.RecordRelatedViewSettings, error)
}
