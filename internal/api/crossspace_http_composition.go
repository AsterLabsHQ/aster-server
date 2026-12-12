package api

import (
	"context"
	"net/http"
	"net/url"
	"strings"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"

	crossspaceapi "ones.local/backend/internal/api/crossspace"
	"ones.local/backend/internal/contracts/crossspacecontract"
	domain "ones.local/backend/internal/domain/crossspace"
	"ones.local/backend/internal/kernel/authz"
)

func crossSpaceJSONValidation() crossspaceapi.JSONValidation {
	return crossspaceapi.JSONValidation{
		ObjectProperties: validateObjectProperties,
		ObjectMembers:    validateObjectMembers,
	}
}

func newCrossSpaceHTTPHandler(service crossspaceapi.Service) *crossspaceapi.Handler {
	return crossspaceapi.NewHandler(service, crossspaceapi.Hooks{
		Validation: crossSpaceJSONValidation(),
		ReadJSON:   readJSONInto,
		ReadPage: func(ctx kratoshttp.Context, values url.Values, cursorLimit int) (crossspacecontract.ReceiptPageQuery, bool) {
			input, ok := readRecordPageValues(ctx, values, cursorLimit)
			return crossspacecontract.ReceiptPageQuery(input), ok
		},
		ReadAdjustable:       readAdjustableLinkCandidateQuery,
		ValidViewSource:      validViewSourceQuery,
		WriteError:           writeErrorWithDetails,
		LogFailure:           logRequestFailure,
		JSONBodyLimit:        maxJSONBody,
		ConfigBodyLimit:      maxConfigJSONBody,
		RecordValueBodyLimit: maxRecordValueJSONBody,
	})
}

func validViewSourceQuery(values url.Values) bool {
	if !values.Has("viewId") && !values.Has("sourceId") {
		return true
	}
	return validIdentifier(values.Get("viewId")) && validIdentifier(values.Get("sourceId"))
}

func readAdjustableLinkCandidateQuery(ctx kratoshttp.Context, values url.Values) (bool, bool) {
	if !values.Has("adjustable") || values.Get("adjustable") == "false" {
		return false, true
	}
	if values.Get("adjustable") != "true" || !values.Has("viewId") {
		_ = writeError(ctx, http.StatusBadRequest, "invalid_query", "adjustable must be a boolean and requires a configured view")
		return false, false
	}
	if strings.TrimSpace(values.Get("search")) == "" {
		_ = writeError(ctx, http.StatusBadRequest, "invalid_search", "supply a search term to find adjustable candidates")
		return false, false
	}
	return true, true
}

type crossSpaceHTTPProofKey struct{}

type crossSpaceHTTPCredentialContext struct {
	kratoshttp.Context
	digest [32]byte
}

func (ctx crossSpaceHTTPCredentialContext) Value(key any) any {
	if _, wantsProof := key.(crossSpaceHTTPProofKey); wantsProof {
		return ctx.digest
	}
	return ctx.Context.Value(key)
}

// crossSpaceAuthenticatedContext keeps the verified installation proof available
// for collaborator rechecks under the business transaction.
func crossSpaceAuthenticatedContext(ctx kratoshttp.Context, subject authz.Subject, bearer authz.InstallationBearer) kratoshttp.Context {
	if subject.Kind() != authz.Installation {
		return ctx
	}
	return crossSpaceHTTPCredentialContext{Context: ctx, digest: bearer.TokenDigest()}
}

// CrossSpaceHTTPService adapts the domain to authenticated HTTP callers.
func CrossSpaceHTTPService(service *domain.Service) crossspaceapi.Service {
	if service == nil {
		return nil
	}
	return crossSpaceHTTPService{service: service}
}

type crossSpaceHTTPService struct {
	service *domain.Service
}

func crossSpaceHTTPActor(ctx context.Context, subject authz.Subject, requestID string) crossspacecontract.Actor {
	digest, _ := ctx.Value(crossSpaceHTTPProofKey{}).([32]byte)
	return crossspacecontract.Actor{
		TenantID: subject.TenantID(), MemberID: subject.MemberID(), RequestID: requestID,
		AppID: subject.ApplicationID(), InstallationID: subject.InstallationID(), TokenDigest: digest,
	}
}

func (s crossSpaceHTTPService) CrossSpaceRelations(ctx context.Context, subject authz.Subject, requestID string, spaceID string) ([]crossspacecontract.CrossSpaceRelation, error) {
	return s.service.CrossSpaceRelations(ctx, crossSpaceHTTPActor(ctx, subject, requestID), spaceID)
}

func (s crossSpaceHTTPService) CreateCrossSpaceRelation(ctx context.Context, subject authz.Subject, requestID string, spaceID string, input crossspacecontract.CreateCrossSpaceRelationInput) (crossspacecontract.CrossSpaceRelation, error) {
	return s.service.CreateCrossSpaceRelation(ctx, crossSpaceHTTPActor(ctx, subject, requestID), spaceID, input)
}

func (s crossSpaceHTTPService) AcceptCrossSpaceRelation(ctx context.Context, subject authz.Subject, requestID string, spaceID, relationID string, expectedRevision int64) (crossspacecontract.CrossSpaceRelation, error) {
	return s.service.AcceptCrossSpaceRelation(ctx, crossSpaceHTTPActor(ctx, subject, requestID), spaceID, relationID, expectedRevision)
}

func (s crossSpaceHTTPService) RevokeCrossSpaceRelation(ctx context.Context, subject authz.Subject, requestID string, spaceID, relationID string, expectedRevision int64) (crossspacecontract.CrossSpaceRelation, error) {
	return s.service.RevokeCrossSpaceRelation(ctx, crossSpaceHTTPActor(ctx, subject, requestID), spaceID, relationID, expectedRevision)
}

func (s crossSpaceHTTPService) ListCrossSpaceSync(ctx context.Context, subject authz.Subject, requestID string, spaceID, relationID string) ([]crossspacecontract.CrossSpaceSyncDirection, error) {
	return s.service.ListCrossSpaceSync(ctx, crossSpaceHTTPActor(ctx, subject, requestID), spaceID, relationID)
}

func (s crossSpaceHTTPService) ListCrossSpaceSyncRuns(ctx context.Context, subject authz.Subject, requestID string, spaceID, relationID, direction string, input crossspacecontract.ReceiptPageQuery) (crossspacecontract.CrossSpaceSyncRunPage, error) {
	return s.service.ListCrossSpaceSyncRuns(ctx, crossSpaceHTTPActor(ctx, subject, requestID), spaceID, relationID, direction, input)
}

func (s crossSpaceHTTPService) ListCrossSpaceFlows(ctx context.Context, subject authz.Subject, requestID string, spaceID, relationID string) ([]crossspacecontract.CrossSpaceFlowDirection, error) {
	return s.service.ListCrossSpaceFlows(ctx, crossSpaceHTTPActor(ctx, subject, requestID), spaceID, relationID)
}

func (s crossSpaceHTTPService) SetCrossSpaceFlowGrant(ctx context.Context, subject authz.Subject, requestID string, spaceID, relationID, direction string, input crossspacecontract.CrossSpaceFlowGrantInput) (crossspacecontract.CrossSpaceFlowDirection, error) {
	return s.service.SetCrossSpaceFlowGrant(ctx, crossSpaceHTTPActor(ctx, subject, requestID), spaceID, relationID, direction, input)
}

func (s crossSpaceHTTPService) SetCrossSpaceFlowRules(ctx context.Context, subject authz.Subject, requestID string, spaceID, relationID, direction string, input crossspacecontract.CrossSpaceFlowRulesInput) (crossspacecontract.CrossSpaceFlowDirection, error) {
	return s.service.SetCrossSpaceFlowRules(ctx, crossSpaceHTTPActor(ctx, subject, requestID), spaceID, relationID, direction, input)
}

func (s crossSpaceHTTPService) ListCrossSpaceNodeSync(ctx context.Context, subject authz.Subject, requestID string, spaceID, relationID string) ([]crossspacecontract.CrossSpaceNodeSyncDirection, error) {
	return s.service.ListCrossSpaceNodeSync(ctx, crossSpaceHTTPActor(ctx, subject, requestID), spaceID, relationID)
}

func (s crossSpaceHTTPService) SetCrossSpaceNodeSyncGrant(ctx context.Context, subject authz.Subject, requestID string, spaceID, relationID, direction string, input crossspacecontract.CrossSpaceNodeSyncGrantInput) (crossspacecontract.CrossSpaceNodeSyncDirection, error) {
	return s.service.SetCrossSpaceNodeSyncGrant(ctx, crossSpaceHTTPActor(ctx, subject, requestID), spaceID, relationID, direction, input)
}

func (s crossSpaceHTTPService) SetCrossSpaceNodeSyncRules(ctx context.Context, subject authz.Subject, requestID string, spaceID, relationID, direction string, input crossspacecontract.CrossSpaceNodeSyncRulesInput) (crossspacecontract.CrossSpaceNodeSyncDirection, error) {
	return s.service.SetCrossSpaceNodeSyncRules(ctx, crossSpaceHTTPActor(ctx, subject, requestID), spaceID, relationID, direction, input)
}

func (s crossSpaceHTTPService) SetCrossSpaceSyncGrant(ctx context.Context, subject authz.Subject, requestID string, spaceID, relationID, direction string, input crossspacecontract.CrossSpaceSyncGrantInput) (crossspacecontract.CrossSpaceSyncDirection, error) {
	return s.service.SetCrossSpaceSyncGrant(ctx, crossSpaceHTTPActor(ctx, subject, requestID), spaceID, relationID, direction, input)
}

func (s crossSpaceHTTPService) SetCrossSpaceSyncRule(ctx context.Context, subject authz.Subject, requestID string, spaceID, relationID, direction string, input crossspacecontract.CrossSpaceSyncRuleInput) (crossspacecontract.CrossSpaceSyncDirection, error) {
	return s.service.SetCrossSpaceSyncRule(ctx, crossSpaceHTTPActor(ctx, subject, requestID), spaceID, relationID, direction, input)
}

func (s crossSpaceHTTPService) ProjectCrossSpaceFieldBindings(ctx context.Context, subject authz.Subject, requestID string, projectID string) (crossspacecontract.ProjectCrossSpaceFieldBindings, error) {
	return s.service.ProjectCrossSpaceFieldBindings(ctx, crossSpaceHTTPActor(ctx, subject, requestID), projectID)
}

func (s crossSpaceHTTPService) ReplaceProjectCrossSpaceFieldBindings(ctx context.Context, subject authz.Subject, requestID string, projectID string, input crossspacecontract.ReplaceProjectCrossSpaceFieldBindingsInput) (crossspacecontract.ProjectCrossSpaceFieldBindings, error) {
	return s.service.ReplaceProjectCrossSpaceFieldBindings(ctx, crossSpaceHTTPActor(ctx, subject, requestID), projectID, input)
}

func (s crossSpaceHTTPService) BatchCreateCrossSpaceLinksFromView(ctx context.Context, subject authz.Subject, requestID string, projectID, recordID string, guard crossspacecontract.CrossSpaceRelatedViewGuard, targets []crossspacecontract.RelatedViewAttachTarget) ([]crossspacecontract.CrossSpaceRecordLink, error) {
	return s.service.BatchCreateCrossSpaceLinksFromView(ctx, crossSpaceHTTPActor(ctx, subject, requestID), projectID, recordID, guard, targets)
}

func (s crossSpaceHTTPService) PreviewCrossSpaceRelatedViewAttach(ctx context.Context, subject authz.Subject, requestID string, projectID, recordID string, guard crossspacecontract.CrossSpaceRelatedViewGuard, targets []crossspacecontract.RelatedViewAttachTarget) (crossspacecontract.RelatedViewAttachPreview, error) {
	return s.service.PreviewCrossSpaceRelatedViewAttach(ctx, crossSpaceHTTPActor(ctx, subject, requestID), projectID, recordID, guard, targets)
}

func (s crossSpaceHTTPService) ConfirmCrossSpaceRelatedViewAttach(ctx context.Context, subject authz.Subject, requestID string, projectID, recordID string, guard crossspacecontract.CrossSpaceRelatedViewGuard, targets []crossspacecontract.RelatedViewAttachTarget, previewHash string) ([]crossspacecontract.CrossSpaceRecordLink, error) {
	return s.service.ConfirmCrossSpaceRelatedViewAttach(ctx, crossSpaceHTTPActor(ctx, subject, requestID), projectID, recordID, guard, targets, previewHash)
}

func (s crossSpaceHTTPService) ListCrossSpaceRecordLinks(ctx context.Context, subject authz.Subject, requestID string, projectID, recordID string, input crossspacecontract.CrossSpaceLinkQueryInput) (crossspacecontract.CrossSpaceLinkPage, error) {
	return s.service.ListCrossSpaceRecordLinks(ctx, crossSpaceHTTPActor(ctx, subject, requestID), projectID, recordID, input)
}

func (s crossSpaceHTTPService) ListCrossSpaceRelatedViewCreateOptions(ctx context.Context, subject authz.Subject, requestID string, projectID, recordID string, input crossspacecontract.CrossSpaceLinkQueryInput) (crossspacecontract.CrossSpaceRelatedViewCreateOptions, error) {
	return s.service.ListCrossSpaceRelatedViewCreateOptions(ctx, crossSpaceHTTPActor(ctx, subject, requestID), projectID, recordID, input)
}

func (s crossSpaceHTTPService) ListCrossSpaceLinkCandidates(ctx context.Context, subject authz.Subject, requestID string, projectID, recordID string, input crossspacecontract.CrossSpaceCandidateQueryInput) (crossspacecontract.CrossSpaceCandidatePage, error) {
	return s.service.ListCrossSpaceLinkCandidates(ctx, crossSpaceHTTPActor(ctx, subject, requestID), projectID, recordID, input)
}

func (s crossSpaceHTTPService) CrossSpaceFieldCandidates(ctx context.Context, subject authz.Subject, requestID string, projectID, typeID, fieldID string, input crossspacecontract.CrossSpaceFieldCandidateQueryInput) (crossspacecontract.CrossSpaceCandidatePage, error) {
	return s.service.CrossSpaceFieldCandidates(ctx, crossSpaceHTTPActor(ctx, subject, requestID), projectID, typeID, fieldID, input)
}

func (s crossSpaceHTTPService) CreateCrossSpaceRecordLink(ctx context.Context, subject authz.Subject, requestID string, projectID, recordID string, input crossspacecontract.CreateCrossSpaceRecordLinkInput) (crossspacecontract.CrossSpaceRecordLink, error) {
	return s.service.CreateCrossSpaceRecordLink(ctx, crossSpaceHTTPActor(ctx, subject, requestID), projectID, recordID, input)
}

func (s crossSpaceHTTPService) DeleteCrossSpaceRecordLink(ctx context.Context, subject authz.Subject, requestID string, projectID, recordID, linkID string) error {
	return s.service.DeleteCrossSpaceRecordLink(ctx, crossSpaceHTTPActor(ctx, subject, requestID), projectID, recordID, linkID)
}

func (s crossSpaceHTTPService) DeleteCrossSpaceFieldRecordLink(ctx context.Context, subject authz.Subject, requestID string, projectID, recordID, linkID string, field crossspacecontract.CrossSpaceFieldLinkGuard) error {
	return s.service.DeleteCrossSpaceFieldRecordLink(ctx, crossSpaceHTTPActor(ctx, subject, requestID), projectID, recordID, linkID, field)
}
