// Package review serves the review element and review issue HTTP routes.
package review

import (
	"encoding/json"
	"errors"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"

	workitempb "github.com/AsterLabsHQ/aster-proto/business/workitem/v1"
	sharedworkitempb "github.com/AsterLabsHQ/aster-proto/common/workitem/v1"
	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	reviewbiz "github.com/AsterLabsHQ/aster-server/internal/biz/review"
	routeauth "github.com/AsterLabsHQ/aster-server/internal/service/route"
)

const (
	maxJSONBody            int64 = 1 << 16
	maxRecordValueJSONBody int64 = 1 << 18
)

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
	service reviewbiz.Operations
	hooks   Hooks
}

func NewHandler(service reviewbiz.Operations, hooks Hooks) *Handler {
	return &Handler{service: service, hooks: hooks}
}

type Route struct {
	Entry   routeauth.HTTPEntry
	Handler func(kratoshttp.Context, reviewbiz.Actor) error
}

func (h *Handler) Routes(workItemsRead []string) []Route {
	wrap := func(entry routeauth.HTTPEntry, handler func(kratoshttp.Context, reviewbiz.Actor) error) Route {
		return Route{
			Entry: entry,
			Handler: func(ctx kratoshttp.Context, actor reviewbiz.Actor) error {
				if h.service == nil {
					return h.hooks.HandleError(ctx, actor.RequestID, errors.New("review service not configured"))
				}
				return handler(ctx, actor)
			},
		}
	}
	return []Route{
		wrap(routeauth.HTTPEntry{
			Binding:     routeauth.HTTP(workitempb.OperationBusinessWorkflowAPITrimRecordReviewElement),
			Credentials: authz.MemberCredentials,
		}, h.trimRecordReviewElement),
		wrap(routeauth.HTTPEntry{
			Binding:     routeauth.HTTP(workitempb.OperationBusinessWorkflowAPIAddRecordReviewElement),
			Credentials: authz.MemberCredentials,
		}, h.addRecordReviewElement),
		wrap(routeauth.HTTPEntry{
			Binding:     routeauth.HTTP(workitempb.OperationBusinessWorkflowAPIRaiseRecordReviewIssue),
			Credentials: authz.MemberCredentials,
		}, h.raiseRecordReviewIssue),
		wrap(routeauth.HTTPEntry{
			Binding:           routeauth.HTTP(sharedworkitempb.OperationWorkflowAPIListRecordReviewIssues),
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
