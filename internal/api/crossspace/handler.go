// Package crossspace serves cross-space relation, synchronization and link routes.
package crossspace

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"

	"ones.local/backend/internal/authz"
	"ones.local/backend/internal/crossspacekit"
	"ones.local/backend/internal/platform/errs"
)

// Service is the cross-space surface available to authenticated HTTP requests.
type Service interface {
	CrossSpaceRelations(ctx context.Context, subject authz.Subject, requestID string, spaceID string) ([]crossspacekit.CrossSpaceRelation, error)
	CreateCrossSpaceRelation(ctx context.Context, subject authz.Subject, requestID string, spaceID string, input crossspacekit.CreateCrossSpaceRelationInput) (crossspacekit.CrossSpaceRelation, error)
	AcceptCrossSpaceRelation(ctx context.Context, subject authz.Subject, requestID string, spaceID, relationID string, expectedRevision int64) (crossspacekit.CrossSpaceRelation, error)
	RevokeCrossSpaceRelation(ctx context.Context, subject authz.Subject, requestID string, spaceID, relationID string, expectedRevision int64) (crossspacekit.CrossSpaceRelation, error)
	ListCrossSpaceSync(ctx context.Context, subject authz.Subject, requestID string, spaceID, relationID string) ([]crossspacekit.CrossSpaceSyncDirection, error)
	ListCrossSpaceSyncRuns(ctx context.Context, subject authz.Subject, requestID string, spaceID, relationID, direction string, input crossspacekit.ReceiptPageQuery) (crossspacekit.CrossSpaceSyncRunPage, error)
	ListCrossSpaceFlows(ctx context.Context, subject authz.Subject, requestID string, spaceID, relationID string) ([]crossspacekit.CrossSpaceFlowDirection, error)
	SetCrossSpaceFlowGrant(ctx context.Context, subject authz.Subject, requestID string, spaceID, relationID, direction string, input crossspacekit.CrossSpaceFlowGrantInput) (crossspacekit.CrossSpaceFlowDirection, error)
	SetCrossSpaceFlowRules(ctx context.Context, subject authz.Subject, requestID string, spaceID, relationID, direction string, input crossspacekit.CrossSpaceFlowRulesInput) (crossspacekit.CrossSpaceFlowDirection, error)
	ListCrossSpaceNodeSync(ctx context.Context, subject authz.Subject, requestID string, spaceID, relationID string) ([]crossspacekit.CrossSpaceNodeSyncDirection, error)
	SetCrossSpaceNodeSyncGrant(ctx context.Context, subject authz.Subject, requestID string, spaceID, relationID, direction string, input crossspacekit.CrossSpaceNodeSyncGrantInput) (crossspacekit.CrossSpaceNodeSyncDirection, error)
	SetCrossSpaceNodeSyncRules(ctx context.Context, subject authz.Subject, requestID string, spaceID, relationID, direction string, input crossspacekit.CrossSpaceNodeSyncRulesInput) (crossspacekit.CrossSpaceNodeSyncDirection, error)
	SetCrossSpaceSyncGrant(ctx context.Context, subject authz.Subject, requestID string, spaceID, relationID, direction string, input crossspacekit.CrossSpaceSyncGrantInput) (crossspacekit.CrossSpaceSyncDirection, error)
	SetCrossSpaceSyncRule(ctx context.Context, subject authz.Subject, requestID string, spaceID, relationID, direction string, input crossspacekit.CrossSpaceSyncRuleInput) (crossspacekit.CrossSpaceSyncDirection, error)
	ProjectCrossSpaceFieldBindings(ctx context.Context, subject authz.Subject, requestID string, projectID string) (crossspacekit.ProjectCrossSpaceFieldBindings, error)
	ReplaceProjectCrossSpaceFieldBindings(ctx context.Context, subject authz.Subject, requestID string, projectID string, input crossspacekit.ReplaceProjectCrossSpaceFieldBindingsInput) (crossspacekit.ProjectCrossSpaceFieldBindings, error)
	BatchCreateCrossSpaceLinksFromView(ctx context.Context, subject authz.Subject, requestID string, projectID, recordID string, guard crossspacekit.CrossSpaceRelatedViewGuard, targets []crossspacekit.RelatedViewAttachTarget) ([]crossspacekit.CrossSpaceRecordLink, error)
	PreviewCrossSpaceRelatedViewAttach(ctx context.Context, subject authz.Subject, requestID string, projectID, recordID string, guard crossspacekit.CrossSpaceRelatedViewGuard, targets []crossspacekit.RelatedViewAttachTarget) (crossspacekit.RelatedViewAttachPreview, error)
	ConfirmCrossSpaceRelatedViewAttach(ctx context.Context, subject authz.Subject, requestID string, projectID, recordID string, guard crossspacekit.CrossSpaceRelatedViewGuard, targets []crossspacekit.RelatedViewAttachTarget, previewHash string) ([]crossspacekit.CrossSpaceRecordLink, error)
	ListCrossSpaceRecordLinks(ctx context.Context, subject authz.Subject, requestID string, projectID, recordID string, input crossspacekit.CrossSpaceLinkQueryInput) (crossspacekit.CrossSpaceLinkPage, error)
	ListCrossSpaceRelatedViewCreateOptions(ctx context.Context, subject authz.Subject, requestID string, projectID, recordID string, input crossspacekit.CrossSpaceLinkQueryInput) (crossspacekit.CrossSpaceRelatedViewCreateOptions, error)
	ListCrossSpaceLinkCandidates(ctx context.Context, subject authz.Subject, requestID string, projectID, recordID string, input crossspacekit.CrossSpaceCandidateQueryInput) (crossspacekit.CrossSpaceCandidatePage, error)
	CrossSpaceFieldCandidates(ctx context.Context, subject authz.Subject, requestID string, projectID, typeID, fieldID string, input crossspacekit.CrossSpaceFieldCandidateQueryInput) (crossspacekit.CrossSpaceCandidatePage, error)
	CreateCrossSpaceRecordLink(ctx context.Context, subject authz.Subject, requestID string, projectID, recordID string, input crossspacekit.CreateCrossSpaceRecordLinkInput) (crossspacekit.CrossSpaceRecordLink, error)
	DeleteCrossSpaceRecordLink(ctx context.Context, subject authz.Subject, requestID string, projectID, recordID, linkID string) error
	DeleteCrossSpaceFieldRecordLink(ctx context.Context, subject authz.Subject, requestID string, projectID, recordID, linkID string, field crossspacekit.CrossSpaceFieldLinkGuard) error
}

// JSONValidation reuses the API's strict object decoder at the transport boundary.
type JSONValidation struct {
	ObjectProperties func([]byte, ...string) error
	ObjectMembers    func([]byte, bool, func(string, json.RawMessage) error, ...string) error
}

// Hooks links cross-space transport to the common request decoder and access log.
type Hooks struct {
	Validation           JSONValidation
	ReadJSON             func(kratoshttp.Context, int64, func([]byte) error, any) bool
	ReadPage             func(kratoshttp.Context, url.Values, int) (crossspacekit.ReceiptPageQuery, bool)
	ReadAdjustable       func(kratoshttp.Context, url.Values) (bool, bool)
	ValidViewSource      func(url.Values) bool
	WriteError           func(kratoshttp.Context, int, string, string, any) error
	LogFailure           func(context.Context, string, string, error)
	JSONBodyLimit        int64
	ConfigBodyLimit      int64
	RecordValueBodyLimit int64
}

type Handler struct {
	service Service
	hooks   Hooks
}

func NewHandler(service Service, hooks Hooks) *Handler {
	return &Handler{service: service, hooks: hooks}
}

func readJSON[T any](h *Handler, ctx kratoshttp.Context, limit int64, validate func([]byte) error) (T, bool) {
	var input T
	ok := h.hooks.ReadJSON(ctx, limit, validate, &input)
	return input, ok
}

func (h *Handler) readPage(ctx kratoshttp.Context) (crossspacekit.ReceiptPageQuery, bool) {
	values, err := url.ParseQuery(ctx.Request().URL.RawQuery)
	if err != nil {
		_ = h.writeError(ctx, http.StatusBadRequest, errs.CodeInvalidQuery, "supply valid query parameters")
		return crossspacekit.ReceiptPageQuery{}, false
	}
	return h.hooks.ReadPage(ctx, values, 512)
}

func (h *Handler) writeError(ctx kratoshttp.Context, status int, code, message string) error {
	return h.hooks.WriteError(ctx, status, code, message, nil)
}

func (h *Handler) handleError(ctx kratoshttp.Context, requestID string, err error) error {
	mapped := errs.MapHTTP(err)
	if mapped.WWWAuthenticate != "" {
		ctx.Response().Header().Set("WWW-Authenticate", mapped.WWWAuthenticate)
	}
	if mapped.Internal {
		h.hooks.LogFailure(ctx, "API request failed", requestID, err)
	}
	return h.hooks.WriteError(ctx, mapped.Status, mapped.Code, mapped.Message, mapped.Details)
}

type Route struct {
	Entry   authz.HTTPEntry
	Handler func(kratoshttp.Context, authz.Subject, string) error
}

func (h *Handler) route(method, path string, handler func(kratoshttp.Context, authz.Subject, string) error, appScopes ...[]string) Route {
	credentials := authz.MemberCredentials
	if len(appScopes) != 0 {
		credentials = authz.MemberOrInstallationCredentials
	}
	return Route{
		Entry: authz.HTTPEntry{Method: method, Path: path, Credentials: credentials, ApplicationScopes: appScopes},
		Handler: func(ctx kratoshttp.Context, subject authz.Subject, requestID string) error {
			if h.service == nil {
				return h.handleError(ctx, requestID, errors.New("cross-space HTTP service not configured"))
			}
			return handler(ctx, subject, requestID)
		},
	}
}
