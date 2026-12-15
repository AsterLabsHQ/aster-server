// Package importexport serves the work-item import HTTP routes.
package importexport

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"

	sharedworkitempb "github.com/AsterLabsHQ/aster-proto/common/workitem/v1"
	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	importexportbiz "github.com/AsterLabsHQ/aster-server/internal/biz/importexport"
	routeauth "github.com/AsterLabsHQ/aster-server/internal/service/route"
)

// Hooks reuse the shared HTTP validation and response policies.
type Hooks struct {
	ReadJSON                 func(kratoshttp.Context, any, func([]byte) error) bool
	ValidateObjectMembers    func([]byte, bool, func(string, json.RawMessage) error, ...string) error
	ValidateObjectProperties func([]byte, ...string) error
	ValidIdentifier          func(string) bool
	LimitRequestBody         func(kratoshttp.Context, int64) io.ReadCloser
	RequestHasBody           func(*http.Request) bool
	ReadIdempotencyKey       func(kratoshttp.Context) (string, bool)
	WriteAttachment          func(kratoshttp.Context, []byte, string, string) error
	WriteError               func(kratoshttp.Context, int, string, string) error
	HandleError              func(kratoshttp.Context, string, error) error
}

type Handler struct {
	service importexportbiz.Repo
	hooks   Hooks
}

func NewHandler(service importexportbiz.Repo, hooks Hooks) *Handler {
	return &Handler{service: service, hooks: hooks}
}

type Route struct {
	Entry   routeauth.HTTPEntry
	Handler func(kratoshttp.Context, importexportbiz.Actor) error
}

func (h *Handler) Routes(installationScope []string) []Route {
	route := func(binding routeauth.Binding, handler func(kratoshttp.Context, importexportbiz.Actor) error) Route {
		return Route{
			Entry: routeauth.HTTPEntry{
				Binding: binding, Credentials: authz.MemberOrInstallationCredentials,
				ApplicationScopes: [][]string{installationScope},
			},
			Handler: func(ctx kratoshttp.Context, actor importexportbiz.Actor) error {
				if h.service == nil {
					return h.hooks.HandleError(ctx, actor.RequestID, errors.New("import export service not configured"))
				}
				return handler(ctx, actor)
			},
		}
	}
	return []Route{
		route(routeauth.HTTP(sharedworkitempb.OperationFilesAPIDownloadRecordImportTemplate), h.recordImportTemplate),
		route(routeauth.HTTP(sharedworkitempb.OperationFilesAPICreateRecordImport), h.createRecordImport),
		route(routeauth.HTTP(sharedworkitempb.OperationFilesAPIGetRecordImport), h.recordImport),
		route(routeauth.HTTP(sharedworkitempb.OperationFilesAPIUpdateRecordImportMapping), h.updateRecordImportMapping),
		route(routeauth.HTTP(sharedworkitempb.OperationFilesAPIPreviewRecordImport), h.previewRecordImport),
		route(routeauth.HTTP(sharedworkitempb.OperationFilesAPIApplyRecordImport), h.applyRecordImport),
		route(routeauth.HTTP(sharedworkitempb.OperationFilesAPICancelRecordImport), h.cancelRecordImport),
		route(routeauth.HTTP(sharedworkitempb.OperationFilesAPIDownloadRecordImportErrors), h.recordImportErrors),
	}
}

func readJSON[T any](h *Handler, ctx kratoshttp.Context, validate func([]byte) error) (T, bool) {
	var input T
	if !h.hooks.ReadJSON(ctx, &input, validate) {
		var zero T
		return zero, false
	}
	return input, true
}
