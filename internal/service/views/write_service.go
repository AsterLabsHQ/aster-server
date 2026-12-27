package views

import (
	"encoding/json"
	"errors"
	"net/http"
	"strconv"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"

	viewsbiz "github.com/AsterLabsHQ/aster-server/internal/biz/views"
	viewsmodel "github.com/AsterLabsHQ/aster-server/internal/biz/views/model"
	routeauth "github.com/AsterLabsHQ/aster-server/internal/service/route"
)

const (
	metricBoardsPath         = "/open/v1/metric-boards/"
	metricChartSnapshotsPath = "/open/v1/metric-chart-snapshots"
	maxPanoramaMembership    = 500
	maxPanoramaMetricDims    = 4
)

// Hooks supplies shared HTTP decoding, validation, and error helpers from the
// server composition root so the views HTTP adapter depends only on its own interfaces.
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
	ReadRecycleBinPage        func(kratoshttp.Context) (viewsmodel.RecordPageQuery, bool)
	ReadRecycleBinRestoreRev  func(ctx kratoshttp.Context, resource string) (int64, bool)
	ValidateRecordFilter      func(raw json.RawMessage) error
	ValidateFormulaSort       func(raw json.RawMessage) error
	ValidateFieldSorts        func(raw json.RawMessage) error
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

// WriteHandler serves view definitions, chart previews and related settings.
type WriteHandler struct {
	service viewsbiz.Repo
	hooks   Hooks
}

// NewWriteHandler creates a views write HTTP handler.
func NewWriteHandler(service viewsbiz.Repo, hooks Hooks) *WriteHandler {
	return &WriteHandler{service: service, hooks: hooks}
}

type itemList[T any] struct {
	Items []T `json:"items"`
}

func (h *WriteHandler) readMetricDeleteRevision(ctx kratoshttp.Context, resource string) (int64, bool) {
	query, err := routeauth.Query(ctx)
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
