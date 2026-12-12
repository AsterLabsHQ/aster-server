package views

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strconv"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"

	"ones.local/backend/internal/contracts/viewscontract"
)

const (
	metricBoardsPath         = "/open/v1/metric-boards/"
	metricChartSnapshotsPath = "/open/v1/metric-chart-snapshots"
	maxPanoramaMembership    = 500
	maxPanoramaMetricDims    = 4
)

// WriteService defines the complete 55-method command and domain-scoped read
// boundary owned by internal/domain/views.
type WriteService interface {
	// Project views & access / recycle bin (8)
	ProjectViewAccess(ctx context.Context, actor viewscontract.Actor, projectID, viewID string) (viewscontract.ViewAccessInput, error)
	UpdateProjectViewAccess(ctx context.Context, actor viewscontract.Actor, projectID, viewID string, input viewscontract.ViewAccessInput) (viewscontract.ViewAccessInput, error)
	CreateView(ctx context.Context, actor viewscontract.Actor, projectID string, input viewscontract.ViewInput) (viewscontract.SavedView, error)
	UpdateView(ctx context.Context, actor viewscontract.Actor, projectID, viewID string, input viewscontract.ProjectViewEditInput) (viewscontract.SavedView, error)
	UpdateFixedViewMembership(ctx context.Context, actor viewscontract.Actor, projectID, viewID string, input viewscontract.FixedViewMembershipInput) (viewscontract.SavedView, error)
	DeleteView(ctx context.Context, actor viewscontract.Actor, projectID, viewID string, revision viewscontract.ProjectViewLifecycleRevision) error
	ViewRecycleBin(ctx context.Context, actor viewscontract.Actor, projectID string, input viewscontract.RecordPageQuery) (viewscontract.ViewRecycleBinPage, error)
	RestoreViewFromRecycleBin(ctx context.Context, actor viewscontract.Actor, projectID, viewID string, revision viewscontract.ProjectViewLifecycleRevision) (viewscontract.ViewRecycleBinEntry, error)

	// Panorama views CRUD / membership / access / recycle bin / pins / navigation (14)
	PanoramaViews(ctx context.Context, actor viewscontract.Actor) ([]viewscontract.PanoramaView, error)
	PanoramaView(ctx context.Context, actor viewscontract.Actor, viewID string) (viewscontract.PanoramaView, error)
	PanoramaViewAccess(ctx context.Context, actor viewscontract.Actor, viewID string) (viewscontract.PanoramaViewAccessInput, error)
	UpdatePanoramaViewAccess(ctx context.Context, actor viewscontract.Actor, viewID string, input viewscontract.PanoramaViewAccessInput) (viewscontract.PanoramaViewAccessInput, error)
	CreatePanoramaView(ctx context.Context, actor viewscontract.Actor, input viewscontract.PanoramaViewInput) (viewscontract.PanoramaView, error)
	UpdatePanoramaView(ctx context.Context, actor viewscontract.Actor, viewID string, input viewscontract.PanoramaViewEditInput) (viewscontract.PanoramaView, error)
	DeletePanoramaView(ctx context.Context, actor viewscontract.Actor, viewID string, revision viewscontract.PanoramaSettingsRevision) error
	PanoramaViewRecycleBin(ctx context.Context, actor viewscontract.Actor, spaceID string, input viewscontract.RecordPageQuery) (viewscontract.PanoramaViewRecycleBinPage, error)
	RestorePanoramaViewFromRecycleBin(ctx context.Context, actor viewscontract.Actor, spaceID, viewID string, revision viewscontract.PanoramaRecycleRevision) (viewscontract.PanoramaView, error)
	UpdatePanoramaViewMembership(ctx context.Context, actor viewscontract.Actor, viewID string, input viewscontract.PanoramaViewMembershipInput) (viewscontract.PanoramaView, error)
	PanoramaWorkloadViewPins(ctx context.Context, actor viewscontract.Actor, spaceID string) ([]viewscontract.PanoramaWorkloadViewPin, error)
	PinPanoramaWorkloadView(ctx context.Context, actor viewscontract.Actor, viewID string) (viewscontract.PanoramaWorkloadViewPin, error)
	UnpinPanoramaWorkloadView(ctx context.Context, actor viewscontract.Actor, viewID string) error
	SetPanoramaWorkloadNavigation(ctx context.Context, actor viewscontract.Actor, viewID string, input viewscontract.PanoramaWorkloadNavigationPublication) (viewscontract.PanoramaWorkloadNavigationPublication, error)

	// Panorama metric charts CRUD / recycle bin (7)
	PanoramaMetricCharts(ctx context.Context, actor viewscontract.Actor, viewID string) ([]viewscontract.MetricChart, error)
	PanoramaMetricChart(ctx context.Context, actor viewscontract.Actor, viewID, chartID string) (viewscontract.MetricChart, error)
	CreatePanoramaMetricChart(ctx context.Context, actor viewscontract.Actor, viewID string, input viewscontract.MetricChartInput) (viewscontract.MetricChart, error)
	UpdatePanoramaMetricChart(ctx context.Context, actor viewscontract.Actor, viewID, chartID string, input viewscontract.MetricChartInput) (viewscontract.MetricChart, error)
	DeletePanoramaMetricChart(ctx context.Context, actor viewscontract.Actor, viewID, chartID string, revision int64) error
	PanoramaMetricChartRecycleBin(ctx context.Context, actor viewscontract.Actor, viewID string, input viewscontract.RecordPageQuery) (viewscontract.MetricChartRecycleBinPage, error)
	RestorePanoramaMetricChartFromRecycleBin(ctx context.Context, actor viewscontract.Actor, viewID, chartID string, revision int64) (viewscontract.MetricChartRecycleBinEntry, error)

	// Project view metric charts CRUD / recycle bin (7)
	ProjectViewMetricCharts(ctx context.Context, actor viewscontract.Actor, projectID, viewID string) ([]viewscontract.MetricChart, error)
	ProjectViewMetricChart(ctx context.Context, actor viewscontract.Actor, projectID, viewID, chartID string) (viewscontract.MetricChart, error)
	CreateProjectViewMetricChart(ctx context.Context, actor viewscontract.Actor, projectID, viewID string, input viewscontract.MetricChartInput) (viewscontract.MetricChart, error)
	UpdateProjectViewMetricChart(ctx context.Context, actor viewscontract.Actor, projectID, viewID, chartID string, input viewscontract.MetricChartInput) (viewscontract.MetricChart, error)
	DeleteProjectViewMetricChart(ctx context.Context, actor viewscontract.Actor, projectID, viewID, chartID string, revision int64) error
	ProjectViewMetricChartRecycleBin(ctx context.Context, actor viewscontract.Actor, projectID, viewID string, input viewscontract.RecordPageQuery) (viewscontract.MetricChartRecycleBinPage, error)
	RestoreProjectViewMetricChartFromRecycleBin(ctx context.Context, actor viewscontract.Actor, projectID, viewID, chartID string, revision int64) (viewscontract.MetricChartRecycleBinEntry, error)

	// Metric boards config / access / recycle bin & board charts CRUD / recycle bin (16)
	MetricBoards(ctx context.Context, actor viewscontract.Actor, scope viewscontract.MetricBoardScope) ([]viewscontract.MetricBoard, error)
	MetricBoard(ctx context.Context, actor viewscontract.Actor, id string) (viewscontract.MetricBoard, error)
	CreateMetricBoard(ctx context.Context, actor viewscontract.Actor, scope viewscontract.MetricBoardScope, input viewscontract.MetricBoardInput) (viewscontract.MetricBoard, error)
	UpdateMetricBoard(ctx context.Context, actor viewscontract.Actor, id string, input viewscontract.MetricBoardInput) (viewscontract.MetricBoard, error)
	DeleteMetricBoard(ctx context.Context, actor viewscontract.Actor, id string, revision int64) error
	MetricBoardRecycleBin(ctx context.Context, actor viewscontract.Actor, scope viewscontract.MetricBoardScope, input viewscontract.RecordPageQuery) (viewscontract.MetricBoardRecycleBinPage, error)
	RestoreMetricBoardFromRecycleBin(ctx context.Context, actor viewscontract.Actor, id string, revision int64) (viewscontract.MetricBoardRecycleBinEntry, error)
	MetricBoardAccess(ctx context.Context, actor viewscontract.Actor, id string) (viewscontract.ViewAccessInput, error)
	UpdateMetricBoardAccess(ctx context.Context, actor viewscontract.Actor, id string, input viewscontract.ViewAccessInput) (viewscontract.ViewAccessInput, error)
	MetricBoardCharts(ctx context.Context, actor viewscontract.Actor, boardID string) ([]viewscontract.MetricBoardChart, error)
	MetricBoardChart(ctx context.Context, actor viewscontract.Actor, boardID, chartID string) (viewscontract.MetricBoardChart, error)
	CreateMetricBoardChart(ctx context.Context, actor viewscontract.Actor, boardID string, input viewscontract.MetricBoardChartInput) (viewscontract.MetricBoardChart, error)
	UpdateMetricBoardChart(ctx context.Context, actor viewscontract.Actor, boardID, chartID string, input viewscontract.MetricBoardChartInput) (viewscontract.MetricBoardChart, error)
	DeleteMetricBoardChart(ctx context.Context, actor viewscontract.Actor, boardID, chartID string, revision int64) error
	MetricBoardChartRecycleBin(ctx context.Context, actor viewscontract.Actor, boardID string, input viewscontract.RecordPageQuery) (viewscontract.MetricChartRecycleBinPage, error)
	RestoreMetricBoardChartFromRecycleBin(ctx context.Context, actor viewscontract.Actor, boardID, chartID string, revision int64) (viewscontract.MetricChartRecycleBinEntry, error)

	// Metric chart snapshot refresh (1)
	RefreshMetricChartSnapshot(ctx context.Context, actor viewscontract.Actor, input viewscontract.MetricChartSnapshotRefreshInput) (viewscontract.MetricChartSnapshot, error)

	// Record related view settings (2)
	GetRecordRelatedViewSettings(ctx context.Context, actor viewscontract.Actor, projectID, recordID, viewID string) (viewscontract.RecordRelatedViewSettings, error)
	PutRecordRelatedViewSettings(ctx context.Context, actor viewscontract.Actor, projectID, recordID, viewID string, input viewscontract.RecordRelatedViewSettingsInput) (viewscontract.RecordRelatedViewSettings, error)
}

// Hooks supplies shared HTTP decoding, validation, and error helpers from the
// L5 composition root so the views HTTP adapter stays free of legacy imports.
type Hooks struct {
	JSONBodyLimit             int64
	RecordValueJSONBodyLimit  int64
	PanoramaViewJSONBodyLimit int64
	ReadJSON                  func(ctx kratoshttp.Context, limit int64, dst any, validate func([]byte) error) bool
	ValidateObject            func(raw []byte) error
	ValidateObjectMembers     func(raw []byte, foldNames bool, visit func(string, json.RawMessage) error, nullableFields ...string) error
	ValidateObjectProperties  func(raw []byte, allowed ...string) error
	ValidIdentifier           func(string) bool
	ValidIdentifiers          func([]string) bool
	RequestHasBody            func(*http.Request) bool
	ReadRecycleBinPage        func(kratoshttp.Context) (viewscontract.RecordPageQuery, bool)
	ReadRecycleBinRestoreRev  func(ctx kratoshttp.Context, resource string) (int64, bool)
	ValidateRecordFilter      func(raw json.RawMessage) error
	ValidateFormulaSort       func(raw json.RawMessage) error
	ValidateBusinessLine      func(raw json.RawMessage) error
	ValidateTreeSettings      func(raw json.RawMessage) error
	ValidateScheduleSettings  func(raw json.RawMessage, template bool) error
	ValidateWorkloadDefaults  func(raw json.RawMessage) error
	ValidateMetricDisplay     func(raw json.RawMessage) error
	ValidateTeamIDs           func(raw json.RawMessage) error
	WriteError                func(ctx kratoshttp.Context, status int, code, message string) error
	WriteJSONError            func(ctx kratoshttp.Context, err error)
	HandleError               func(ctx kratoshttp.Context, requestID string, err error) error
}

// WriteHandler serves all 55 HTTP endpoints for the views write domain.
type WriteHandler struct {
	service WriteService
	hooks   Hooks
}

// NewWriteHandler creates a views write HTTP handler.
func NewWriteHandler(service WriteService, hooks Hooks) *WriteHandler {
	return &WriteHandler{service: service, hooks: hooks}
}

type itemList[T any] struct {
	Items []T `json:"items"`
}

func (h *WriteHandler) readMetricDeleteRevision(ctx kratoshttp.Context, resource string) (int64, bool) {
	query, err := url.ParseQuery(ctx.Request().URL.RawQuery)
	if err != nil || len(query) != 1 || len(query["revision"]) != 1 {
		_ = h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_revision", "supply one current "+resource+" revision")
		return 0, false
	}
	revision, err := strconv.ParseInt(query.Get("revision"), 10, 64)
	if err != nil || revision < 1 {
		_ = h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_revision", "supply a positive "+resource+" revision")
		return 0, false
	}
	return revision, true
}

func (h *WriteHandler) readMetricChartDeleteRevision(ctx kratoshttp.Context) (int64, bool) {
	return h.readMetricDeleteRevision(ctx, "chart")
}

func (h *WriteHandler) ensureService(ctx kratoshttp.Context, requestID string) bool {
	if h.service == nil {
		_ = h.hooks.HandleError(ctx, requestID, errors.New("views write service not configured"))
		return false
	}
	return true
}
