// Package workitem serves the work-item lifecycle, batch, node-flow, workflow
// migration, read, collaboration, attachment, role default bindings, links,
// and local related view HTTP routes.
package workitem

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"

	crossspacemodel "github.com/AsterLabsHQ/aster-server/internal/biz/crossspace/model"
	workitemquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/workitem"
	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
)

// CrossSpaceAttachService dispatches the cross-space branch of detail related-view
// preview-attach and attach endpoints.
type CrossSpaceAttachService interface {
	Preview(ctx kratoshttp.Context, actor workitembiz.Actor, projectID, recordID string, guard crossspacemodel.CrossSpaceRelatedViewGuard, items []crossspacemodel.RelatedViewAttachTarget) (crossspacemodel.RelatedViewAttachPreview, error)
	Attach(ctx kratoshttp.Context, actor workitembiz.Actor, projectID, recordID string, guard crossspacemodel.CrossSpaceRelatedViewGuard, items []crossspacemodel.RelatedViewAttachTarget, previewHash string) ([]crossspacemodel.CrossSpaceRecordLink, error)
}

// Hooks reuse the shared HTTP validation and response policies from the API root.
type Hooks struct {
	JSONBodyLimit                       int64
	ConfigJSONBodyLimit                 int64
	RecordValueJSONBodyLimit            int64
	RecordRowsJSONBodyLimit             int64
	ReadJSON                            func(kratoshttp.Context, int64, func([]byte) error, any) bool
	ValidateObject                      func([]byte) error
	ValidateObjectMembers               func([]byte, bool, func(string, json.RawMessage) error, ...string) error
	ValidateObjectProperties            func([]byte, ...string) error
	ValidateCreateRecordJSON            func([]byte) error
	ValidateUpdateRecordJSON            func([]byte) error
	ValidateFieldAssignmentsJSON        func([]byte) error
	ValidateConfigurationJSON           func([]byte) error
	ValidateMappedViewOperationProperty func(string, json.RawMessage) error
	ValidateRecordTreeQueryProperty     func(string, json.RawMessage) (bool, error)
	ValidIdentifier                     func(string) bool
	ValidIdentifiers                    func([]string) bool
	ValidRoleAssignments                func(map[string][]string) bool
	ValidRecordPlanPreviewHash          func(string) bool
	LimitRequestBody                    func(kratoshttp.Context, int64) io.ReadCloser
	RequestHasBody                      func(*http.Request) bool
	ReadIdempotencyKey                  func(kratoshttp.Context) (string, bool)
	ReadRecordPage                      func(kratoshttp.Context) (workitembiz.RecordPageQuery, bool)
	ReadRecordPageValues                func(kratoshttp.Context, url.Values, int) (workitembiz.RecordPageQuery, bool)
	ReadRecycleBinPage                  func(kratoshttp.Context) (workitembiz.RecordPageQuery, bool)
	CrossSpaceAttach                    CrossSpaceAttachService
	WriteError                          func(kratoshttp.Context, int, string, string) error
	HandleError                         func(kratoshttp.Context, string, error) error
}

var errServiceNotConfigured = errors.New("workitem service not configured")

type Handler struct {
	service   workitembiz.Repo
	batches   workitembiz.BatchRepo
	presets   workitembiz.PresetRepo
	selection workitembiz.SelectionReader
	projects  workitemquery.ProjectReader
	hooks     Hooks
}

// NewHandler constructs a workitem HTTP Handler.
func NewHandler(service workitembiz.Repo, batches workitembiz.BatchRepo, presets workitembiz.PresetRepo,
	selection workitembiz.SelectionReader, projects workitemquery.ProjectReader, hooks Hooks,
) *Handler {
	return &Handler{service: service, batches: batches, presets: presets, selection: selection, projects: projects, hooks: hooks}
}

func (h *Handler) requireService(ctx kratoshttp.Context, actor workitembiz.Actor) (bool, error) {
	if h.service != nil {
		return true, nil
	}
	return false, h.hooks.HandleError(ctx, actor.RequestID, errServiceNotConfigured)
}

func (h *Handler) validViewSourceQuery(values url.Values) bool {
	if !values.Has("viewId") && !values.Has("sourceId") {
		return true
	}
	return h.hooks.ValidIdentifier(values.Get("viewId")) && h.hooks.ValidIdentifier(values.Get("sourceId"))
}

func readJSON[T any](h *Handler, ctx kratoshttp.Context, sizeLimit int64, validate func([]byte) error) (T, bool) {
	var input T
	if !h.hooks.ReadJSON(ctx, sizeLimit, validate, &input) {
		var zero T
		return zero, false
	}
	return input, true
}
