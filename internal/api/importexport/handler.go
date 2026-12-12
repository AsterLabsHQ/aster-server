// Package importexport serves the work-item import HTTP routes.
package importexport

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"

	domain "ones.local/backend/internal/domain/importexport"
	"ones.local/backend/internal/kernel/authz"
)

// Service is the import surface used by the HTTP adapter.
type Service interface {
	RecordImportTemplate(context.Context, domain.Actor, string, string, string) (domain.RecordImportTemplateResult, error)
	CreateRecordImport(context.Context, domain.Actor, string, domain.CreateRecordImportInput) (domain.RecordImportSession, error)
	RecordImport(context.Context, domain.Actor, string, string) (domain.RecordImportSession, error)
	UpdateRecordImportMapping(context.Context, domain.Actor, string, string, domain.UpdateRecordImportMappingInput) (domain.RecordImportSession, error)
	PreviewRecordImport(context.Context, domain.Actor, string, string) (domain.RecordImportPreviewResult, error)
	ApplyRecordImport(context.Context, domain.Actor, string, string, domain.ApplyRecordImportInput) (domain.RecordImportSession, error)
	CancelRecordImport(context.Context, domain.Actor, string, string) (domain.RecordImportSession, error)
	RecordImportErrors(context.Context, domain.Actor, string, string, string) (domain.RecordImportTemplateResult, error)
}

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
	service Service
	hooks   Hooks
}

func NewHandler(service Service, hooks Hooks) *Handler {
	return &Handler{service: service, hooks: hooks}
}

type Route struct {
	Entry   authz.HTTPEntry
	Handler func(kratoshttp.Context, domain.Actor) error
}

func (h *Handler) Routes(installationScope []string) []Route {
	route := func(method, path string, handler func(kratoshttp.Context, domain.Actor) error) Route {
		return Route{
			Entry: authz.HTTPEntry{
				Method: method, Path: path, Credentials: authz.MemberOrInstallationCredentials,
				ApplicationScopes: [][]string{installationScope},
			},
			Handler: func(ctx kratoshttp.Context, actor domain.Actor) error {
				if h.service == nil {
					return h.hooks.HandleError(ctx, actor.RequestID, errors.New("import export service not configured"))
				}
				return handler(ctx, actor)
			},
		}
	}
	const projectPath = "/open/v1/projects/{projectId}"
	const sessionsPath = projectPath + "/record-imports"
	const sessionPath = sessionsPath + "/{importId}"
	return []Route{
		route(http.MethodGet, projectPath+"/record-import-template", h.recordImportTemplate),
		route(http.MethodPost, sessionsPath, h.createRecordImport),
		route(http.MethodGet, sessionPath, h.recordImport),
		route(http.MethodPut, sessionPath+"/mapping", h.updateRecordImportMapping),
		route(http.MethodPost, sessionPath+":preview", h.previewRecordImport),
		route(http.MethodPost, sessionPath+":apply", h.applyRecordImport),
		route(http.MethodPost, sessionPath+":cancel", h.cancelRecordImport),
		route(http.MethodGet, sessionPath+"/errors", h.recordImportErrors),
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
