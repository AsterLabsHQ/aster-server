// Package workitem serves the work-item collaboration (comments, followers),
// project attachment, and project role default bindings HTTP routes.
package workitem

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"

	domain "ones.local/backend/internal/domain/workitem"
)

// Service is the workitem domain surface used by the HTTP adapter.
type Service interface {
	RecordComments(context.Context, domain.Actor, string, string, domain.RecordPageQuery) (domain.RecordCommentPage, error)
	RecordComment(context.Context, domain.Actor, string, string, string) (domain.RecordComment, error)
	CreateRecordComment(context.Context, domain.Actor, string, string, domain.CreateRecordCommentInput, string) (domain.RecordComment, error)
	UpdateRecordComment(context.Context, domain.Actor, string, string, string, domain.UpdateRecordCommentInput) (domain.RecordComment, error)
	DeleteRecordComment(context.Context, domain.Actor, string, string, string, int64) error
	RecordFollowers(context.Context, domain.Actor, string, string, domain.RecordPageQuery) (domain.RecordFollowerPage, error)
	SetRecordFollower(context.Context, domain.Actor, string, string, string, bool) error
	FollowedRecords(context.Context, domain.Actor, domain.FollowedRecordQuery) (domain.FollowedRecordPage, error)
	UploadWorkItemAttachment(context.Context, domain.Actor, string, string, []byte) (domain.WorkItemAttachment, error)
	DownloadWorkItemAttachment(context.Context, domain.Actor, string, string, string) (domain.WorkItemAttachment, []byte, error)
	ProjectRoleDefaultBindings(context.Context, domain.Actor, string) (domain.ProjectRoleDefaultBindings, error)
	ReplaceProjectRoleDefaultBindings(context.Context, domain.Actor, string, domain.ReplaceProjectRoleDefaultBindingsInput) (domain.ProjectRoleDefaultBindings, error)
}

// Hooks reuse the shared HTTP validation and response policies from the API root.
type Hooks struct {
	ConfigJSONBodyLimit      int64
	ReadJSON                 func(kratoshttp.Context, int64, func([]byte) error, any) bool
	ValidateObjectMembers    func([]byte, bool, func(string, json.RawMessage) error, ...string) error
	ValidateObjectProperties func([]byte, ...string) error
	ValidIdentifier          func(string) bool
	ValidIdentifiers         func([]string) bool
	LimitRequestBody         func(kratoshttp.Context, int64) io.ReadCloser
	RequestHasBody           func(*http.Request) bool
	ReadIdempotencyKey       func(kratoshttp.Context) (string, bool)
	ReadRecordPage           func(kratoshttp.Context) (domain.RecordPageQuery, bool)
	ReadRecordPageValues     func(kratoshttp.Context, url.Values, int) (domain.RecordPageQuery, bool)
	WriteError               func(kratoshttp.Context, int, string, string) error
	HandleError              func(kratoshttp.Context, string, error) error
}

// Handler binds work-item collaboration HTTP requests to a workitem Service.
type Handler struct {
	service Service
	hooks   Hooks
}

// NewHandler constructs a workitem HTTP Handler.
func NewHandler(service Service, hooks Hooks) *Handler {
	return &Handler{service: service, hooks: hooks}
}

func (h *Handler) requireService(ctx kratoshttp.Context, actor domain.Actor) (bool, error) {
	if h.service != nil {
		return true, nil
	}
	return false, h.hooks.HandleError(ctx, actor.RequestID, errors.New("workitem service not configured"))
}

func readJSON[T any](h *Handler, ctx kratoshttp.Context, sizeLimit int64, validate func([]byte) error) (T, bool) {
	var input T
	if !h.hooks.ReadJSON(ctx, sizeLimit, validate, &input) {
		var zero T
		return zero, false
	}
	return input, true
}
