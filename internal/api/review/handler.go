// Package review serves the review element and review issue HTTP routes.
package review

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"

	domain "ones.local/backend/internal/domain/review"
	"ones.local/backend/internal/kernel/authz"
)

const (
	maxJSONBody            int64 = 1 << 16
	maxRecordValueJSONBody int64 = 1 << 18
)

// Service is the review domain surface used by the HTTP adapter.
type Service interface {
	TrimRecordReviewElement(context.Context, domain.Actor, string, string, string, domain.TrimRecordReviewElementInput) (json.RawMessage, error)
	AddRecordReviewElement(context.Context, domain.Actor, string, string, string, domain.AddRecordReviewElementInput) (json.RawMessage, error)
	RaiseRecordReviewIssue(context.Context, domain.Actor, string, string, string, domain.RaiseRecordReviewIssueInput) (domain.RaisedRecordReviewIssue, error)
	RecordReviewIssues(context.Context, domain.Actor, string, string, string, int, domain.RecordReviewIssueQuery) (domain.RecordReviewIssuePage, error)
}

// Hooks reuse the shared HTTP validation and response policies from the API root.
type Hooks struct {
	ReadJSON                 func(kratoshttp.Context, int64, any, func([]byte) error) bool
	ValidateObjectMembers    func([]byte, bool, func(string, json.RawMessage) error, ...string) error
	ValidateObjectProperties func([]byte, ...string) error
	ValidateFieldAssignments func([]byte) error
	ValidIdentifier          func(string) bool
	ValidUniqueIdentifiers   func([]string, int) bool
	ValidWorkItemID          func(string) bool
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

func (h *Handler) Routes(workItemsRead []string) []Route {
	wrap := func(entry authz.HTTPEntry, handler func(kratoshttp.Context, domain.Actor) error) Route {
		return Route{
			Entry: entry,
			Handler: func(ctx kratoshttp.Context, actor domain.Actor) error {
				if h.service == nil {
					return h.hooks.HandleError(ctx, actor.RequestID, errors.New("review service not configured"))
				}
				return handler(ctx, actor)
			},
		}
	}
	const nodePath = "/open/v1/projects/{projectId}/records/{recordId}/node-flow/nodes/{nodeId}"
	return []Route{
		wrap(authz.HTTPEntry{
			Method:      http.MethodPost,
			Path:        nodePath + "/review-elements:trim",
			Credentials: authz.MemberCredentials,
		}, h.trimRecordReviewElement),
		wrap(authz.HTTPEntry{
			Method:      http.MethodPost,
			Path:        nodePath + "/review-elements:add",
			Credentials: authz.MemberCredentials,
		}, h.addRecordReviewElement),
		wrap(authz.HTTPEntry{
			Method:      http.MethodPost,
			Path:        nodePath + "/review-issues",
			Credentials: authz.MemberCredentials,
		}, h.raiseRecordReviewIssue),
		wrap(authz.HTTPEntry{
			Method:            http.MethodGet,
			Path:              nodePath + "/review-issues",
			Credentials:       authz.MemberOrInstallationCredentials,
			ApplicationScopes: [][]string{workItemsRead},
		}, h.listRecordReviewIssues),
	}
}

func readJSON[T any](h *Handler, ctx kratoshttp.Context, sizeLimit int64, validate func([]byte) error) (T, bool) {
	var input T
	if !h.hooks.ReadJSON(ctx, sizeLimit, &input, validate) {
		var zero T
		return zero, false
	}
	return input, true
}
