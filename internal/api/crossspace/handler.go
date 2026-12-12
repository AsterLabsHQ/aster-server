// Package crossspace serves cross-space relation, synchronization and link routes.
package crossspace

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"

	"ones.local/backend/internal/contracts/crossspacecontract"
	"ones.local/backend/internal/kernel/authz"
	"ones.local/backend/internal/platform/errs"
)

// Service is the cross-space surface available to authenticated HTTP requests.
type Service interface {
	CrossSpaceRelations(ctx context.Context, subject authz.Subject, requestID string, spaceID string) ([]crossspacecontract.CrossSpaceRelation, error)
	CreateCrossSpaceRelation(ctx context.Context, subject authz.Subject, requestID string, spaceID string, input crossspacecontract.CreateCrossSpaceRelationInput) (crossspacecontract.CrossSpaceRelation, error)
	AcceptCrossSpaceRelation(ctx context.Context, subject authz.Subject, requestID string, spaceID, relationID string, expectedRevision int64) (crossspacecontract.CrossSpaceRelation, error)
	RevokeCrossSpaceRelation(ctx context.Context, subject authz.Subject, requestID string, spaceID, relationID string, expectedRevision int64) (crossspacecontract.CrossSpaceRelation, error)
	ListCrossSpaceSync(ctx context.Context, subject authz.Subject, requestID string, spaceID, relationID string) ([]crossspacecontract.CrossSpaceSyncDirection, error)
	ListCrossSpaceSyncRuns(ctx context.Context, subject authz.Subject, requestID string, spaceID, relationID, direction string, input crossspacecontract.ReceiptPageQuery) (crossspacecontract.CrossSpaceSyncRunPage, error)
	ListCrossSpaceFlows(ctx context.Context, subject authz.Subject, requestID string, spaceID, relationID string) ([]crossspacecontract.CrossSpaceFlowDirection, error)
	SetCrossSpaceFlowGrant(ctx context.Context, subject authz.Subject, requestID string, spaceID, relationID, direction string, input crossspacecontract.CrossSpaceFlowGrantInput) (crossspacecontract.CrossSpaceFlowDirection, error)
	SetCrossSpaceFlowRules(ctx context.Context, subject authz.Subject, requestID string, spaceID, relationID, direction string, input crossspacecontract.CrossSpaceFlowRulesInput) (crossspacecontract.CrossSpaceFlowDirection, error)
	ListCrossSpaceNodeSync(ctx context.Context, subject authz.Subject, requestID string, spaceID, relationID string) ([]crossspacecontract.CrossSpaceNodeSyncDirection, error)
	SetCrossSpaceNodeSyncGrant(ctx context.Context, subject authz.Subject, requestID string, spaceID, relationID, direction string, input crossspacecontract.CrossSpaceNodeSyncGrantInput) (crossspacecontract.CrossSpaceNodeSyncDirection, error)
	SetCrossSpaceNodeSyncRules(ctx context.Context, subject authz.Subject, requestID string, spaceID, relationID, direction string, input crossspacecontract.CrossSpaceNodeSyncRulesInput) (crossspacecontract.CrossSpaceNodeSyncDirection, error)
	SetCrossSpaceSyncGrant(ctx context.Context, subject authz.Subject, requestID string, spaceID, relationID, direction string, input crossspacecontract.CrossSpaceSyncGrantInput) (crossspacecontract.CrossSpaceSyncDirection, error)
	SetCrossSpaceSyncRule(ctx context.Context, subject authz.Subject, requestID string, spaceID, relationID, direction string, input crossspacecontract.CrossSpaceSyncRuleInput) (crossspacecontract.CrossSpaceSyncDirection, error)
	ProjectCrossSpaceFieldBindings(ctx context.Context, subject authz.Subject, requestID string, projectID string) (crossspacecontract.ProjectCrossSpaceFieldBindings, error)
	ReplaceProjectCrossSpaceFieldBindings(ctx context.Context, subject authz.Subject, requestID string, projectID string, input crossspacecontract.ReplaceProjectCrossSpaceFieldBindingsInput) (crossspacecontract.ProjectCrossSpaceFieldBindings, error)
	BatchCreateCrossSpaceLinksFromView(ctx context.Context, subject authz.Subject, requestID string, projectID, recordID string, guard crossspacecontract.CrossSpaceRelatedViewGuard, targets []crossspacecontract.RelatedViewAttachTarget) ([]crossspacecontract.CrossSpaceRecordLink, error)
	PreviewCrossSpaceRelatedViewAttach(ctx context.Context, subject authz.Subject, requestID string, projectID, recordID string, guard crossspacecontract.CrossSpaceRelatedViewGuard, targets []crossspacecontract.RelatedViewAttachTarget) (crossspacecontract.RelatedViewAttachPreview, error)
	ConfirmCrossSpaceRelatedViewAttach(ctx context.Context, subject authz.Subject, requestID string, projectID, recordID string, guard crossspacecontract.CrossSpaceRelatedViewGuard, targets []crossspacecontract.RelatedViewAttachTarget, previewHash string) ([]crossspacecontract.CrossSpaceRecordLink, error)
	ListCrossSpaceRecordLinks(ctx context.Context, subject authz.Subject, requestID string, projectID, recordID string, input crossspacecontract.CrossSpaceLinkQueryInput) (crossspacecontract.CrossSpaceLinkPage, error)
	ListCrossSpaceRelatedViewCreateOptions(ctx context.Context, subject authz.Subject, requestID string, projectID, recordID string, input crossspacecontract.CrossSpaceLinkQueryInput) (crossspacecontract.CrossSpaceRelatedViewCreateOptions, error)
	ListCrossSpaceLinkCandidates(ctx context.Context, subject authz.Subject, requestID string, projectID, recordID string, input crossspacecontract.CrossSpaceCandidateQueryInput) (crossspacecontract.CrossSpaceCandidatePage, error)
	CrossSpaceFieldCandidates(ctx context.Context, subject authz.Subject, requestID string, projectID, typeID, fieldID string, input crossspacecontract.CrossSpaceFieldCandidateQueryInput) (crossspacecontract.CrossSpaceCandidatePage, error)
	CreateCrossSpaceRecordLink(ctx context.Context, subject authz.Subject, requestID string, projectID, recordID string, input crossspacecontract.CreateCrossSpaceRecordLinkInput) (crossspacecontract.CrossSpaceRecordLink, error)
	DeleteCrossSpaceRecordLink(ctx context.Context, subject authz.Subject, requestID string, projectID, recordID, linkID string) error
	DeleteCrossSpaceFieldRecordLink(ctx context.Context, subject authz.Subject, requestID string, projectID, recordID, linkID string, field crossspacecontract.CrossSpaceFieldLinkGuard) error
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
	ReadPage             func(kratoshttp.Context, url.Values, int) (crossspacecontract.ReceiptPageQuery, bool)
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

func (h *Handler) readPage(ctx kratoshttp.Context) (crossspacecontract.ReceiptPageQuery, bool) {
	values, err := url.ParseQuery(ctx.Request().URL.RawQuery)
	if err != nil {
		_ = h.writeError(ctx, http.StatusBadRequest, errs.CodeInvalidQuery, "supply valid query parameters")
		return crossspacecontract.ReceiptPageQuery{}, false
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
