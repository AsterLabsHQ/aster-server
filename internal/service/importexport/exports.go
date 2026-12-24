package importexport

import (
	"errors"
	"net/http"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"

	workitempb "github.com/AsterLabsHQ/aster-proto/business/workitem/v1"
	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	importexportbiz "github.com/AsterLabsHQ/aster-server/internal/biz/importexport"
	workitemquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/workitem"
	routeauth "github.com/AsterLabsHQ/aster-server/internal/service/route"
)

// ExportHooks reuse the shared HTTP policies. ReadRequest applies the body
// rules of the direct export.
type ExportHooks struct {
	ReadRequest     func(kratoshttp.Context, *workitemquery.RecordExportInput) bool
	ValidIdentifier func(string) bool
	RequestHasBody  func(*http.Request) bool
	WriteError      func(kratoshttp.Context, int, string, string) error
	HandleError     func(kratoshttp.Context, string, error) error
}

// ExportHandler serves background exports.
type ExportHandler struct {
	service importexportbiz.ExportRepo
	hooks   ExportHooks
}

func NewExportHandler(service importexportbiz.ExportRepo, hooks ExportHooks) *ExportHandler {
	return &ExportHandler{service: service, hooks: hooks}
}

// Routes admits members only: an export belongs to the member who started it.
func (h *ExportHandler) Routes() []Route {
	route := func(operation string, handler func(kratoshttp.Context, importexportbiz.Actor, string) error) Route {
		return Route{
			Entry: routeauth.HTTPEntry{Binding: routeauth.HTTP(operation), Credentials: authz.MemberCredentials},
			Handler: func(ctx kratoshttp.Context, actor importexportbiz.Actor) error {
				ctx.Response().Header().Set("Cache-Control", "no-store")
				if h.service == nil {
					return h.hooks.HandleError(ctx, actor.RequestID, errors.New("export service not configured"))
				}
				projectID := ctx.Vars().Get("projectId")
				if !h.hooks.ValidIdentifier(projectID) {
					return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_identifier", "invalid project identifier")
				}
				if ctx.Request().URL.RawQuery != "" {
					return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_query", "exports do not accept query parameters")
				}
				return handler(ctx, actor, projectID)
			},
		}
	}
	return []Route{
		route(workitempb.OperationBusinessRecordsAPICreateRecordExport, h.create),
		route(workitempb.OperationBusinessRecordsAPIListRecordExports, h.list),
		route(workitempb.OperationBusinessRecordsAPIGetRecordExport, h.get),
		route(workitempb.OperationBusinessRecordsAPICancelRecordExport, h.cancel),
		route(workitempb.OperationBusinessRecordsAPIDownloadRecordExport, h.download),
	}
}

func (h *ExportHandler) create(ctx kratoshttp.Context, actor importexportbiz.Actor, projectID string) error {
	var input workitemquery.RecordExportInput
	if !h.hooks.ReadRequest(ctx, &input) {
		return nil
	}
	result, err := h.service.CreateRecordExport(ctx, actor, projectID, input)
	return respondExport(h, ctx, actor, http.StatusAccepted, result, err)
}

func (h *ExportHandler) list(ctx kratoshttp.Context, actor importexportbiz.Actor, projectID string) error {
	result, err := h.service.RecordExports(ctx, actor, projectID)
	return respondExport(h, ctx, actor, http.StatusOK, result, err)
}

func (h *ExportHandler) get(ctx kratoshttp.Context, actor importexportbiz.Actor, projectID string) error {
	result, err := h.service.RecordExport(ctx, actor, projectID, ctx.Vars().Get("exportId"))
	return respondExport(h, ctx, actor, http.StatusOK, result, err)
}

func (h *ExportHandler) cancel(ctx kratoshttp.Context, actor importexportbiz.Actor, projectID string) error {
	if h.hooks.RequestHasBody(ctx.Request()) {
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "unexpected_body", "cancel does not accept a request body")
	}
	result, err := h.service.CancelRecordExport(ctx, actor, projectID, ctx.Vars().Get("exportId"))
	return respondExport(h, ctx, actor, http.StatusOK, result, err)
}

func (h *ExportHandler) download(ctx kratoshttp.Context, actor importexportbiz.Actor, projectID string) error {
	if h.hooks.RequestHasBody(ctx.Request()) {
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "unexpected_body", "download does not accept a request body")
	}
	result, err := h.service.DownloadRecordExport(ctx, actor, projectID, ctx.Vars().Get("exportId"))
	return respondExport(h, ctx, actor, http.StatusOK, result, err)
}

func respondExport[T any](h *ExportHandler, ctx kratoshttp.Context, actor importexportbiz.Actor, status int, result T, err error) error {
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(status, result)
}
