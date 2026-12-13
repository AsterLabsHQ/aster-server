package crossspace

import (
	"context"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	crossspacebiz "github.com/AsterLabsHQ/aster-server/internal/biz/crossspace"
	crossspacemodel "github.com/AsterLabsHQ/aster-server/internal/biz/crossspace/model"
)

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

// WithCredentials keeps the verified installation proof available
// for collaborator rechecks under the business transaction.
func WithCredentials(ctx kratoshttp.Context, subject authz.Subject, bearer authz.InstallationBearer) kratoshttp.Context {
	if subject.Kind() != authz.Installation {
		return ctx
	}
	return crossSpaceHTTPCredentialContext{Context: ctx, digest: bearer.TokenDigest()}
}

// NewService adapts the domain to authenticated HTTP callers.
func NewService(repo crossspacebiz.Repo) Service {
	if repo == nil {
		return nil
	}
	return crossSpaceHTTPService{repo: repo}
}

type crossSpaceHTTPService struct {
	repo crossspacebiz.Repo
}

// ActorFromContext carries the verified installation proof into the business call.
func ActorFromContext(ctx context.Context, subject authz.Subject, requestID string) crossspacemodel.Actor {
	digest, _ := ctx.Value(crossSpaceHTTPProofKey{}).([32]byte)
	return crossspacemodel.Actor{
		TenantID: subject.TenantID(), MemberID: subject.MemberID(), RequestID: requestID,
		AppID: subject.ApplicationID(), InstallationID: subject.InstallationID(), TokenDigest: digest,
	}
}

func (s crossSpaceHTTPService) CrossSpaceRelations(ctx context.Context, subject authz.Subject, requestID string, spaceID string) ([]crossspacemodel.CrossSpaceRelation, error) {
	return s.repo.CrossSpaceRelations(ctx, ActorFromContext(ctx, subject, requestID), spaceID)
}

func (s crossSpaceHTTPService) CreateCrossSpaceRelation(ctx context.Context, subject authz.Subject, requestID string, spaceID string, input crossspacemodel.CreateCrossSpaceRelationInput) (crossspacemodel.CrossSpaceRelation, error) {
	return s.repo.CreateCrossSpaceRelation(ctx, ActorFromContext(ctx, subject, requestID), spaceID, input)
}

func (s crossSpaceHTTPService) AcceptCrossSpaceRelation(ctx context.Context, subject authz.Subject, requestID string, spaceID, relationID string, expectedRevision int64) (crossspacemodel.CrossSpaceRelation, error) {
	return s.repo.AcceptCrossSpaceRelation(ctx, ActorFromContext(ctx, subject, requestID), spaceID, relationID, expectedRevision)
}

func (s crossSpaceHTTPService) RevokeCrossSpaceRelation(ctx context.Context, subject authz.Subject, requestID string, spaceID, relationID string, expectedRevision int64) (crossspacemodel.CrossSpaceRelation, error) {
	return s.repo.RevokeCrossSpaceRelation(ctx, ActorFromContext(ctx, subject, requestID), spaceID, relationID, expectedRevision)
}

func (s crossSpaceHTTPService) ListCrossSpaceSync(ctx context.Context, subject authz.Subject, requestID string, spaceID, relationID string) ([]crossspacemodel.CrossSpaceSyncDirection, error) {
	return s.repo.ListCrossSpaceSync(ctx, ActorFromContext(ctx, subject, requestID), spaceID, relationID)
}

func (s crossSpaceHTTPService) ListCrossSpaceSyncRuns(ctx context.Context, subject authz.Subject, requestID string, spaceID, relationID, direction string, input crossspacemodel.ReceiptPageQuery) (crossspacemodel.CrossSpaceSyncRunPage, error) {
	return s.repo.ListCrossSpaceSyncRuns(ctx, ActorFromContext(ctx, subject, requestID), spaceID, relationID, direction, input)
}

func (s crossSpaceHTTPService) ListCrossSpaceFlows(ctx context.Context, subject authz.Subject, requestID string, spaceID, relationID string) ([]crossspacemodel.CrossSpaceFlowDirection, error) {
	return s.repo.ListCrossSpaceFlows(ctx, ActorFromContext(ctx, subject, requestID), spaceID, relationID)
}

func (s crossSpaceHTTPService) SetCrossSpaceFlowGrant(ctx context.Context, subject authz.Subject, requestID string, spaceID, relationID, direction string, input crossspacemodel.CrossSpaceFlowGrantInput) (crossspacemodel.CrossSpaceFlowDirection, error) {
	return s.repo.SetCrossSpaceFlowGrant(ctx, ActorFromContext(ctx, subject, requestID), spaceID, relationID, direction, input)
}

func (s crossSpaceHTTPService) SetCrossSpaceFlowRules(ctx context.Context, subject authz.Subject, requestID string, spaceID, relationID, direction string, input crossspacemodel.CrossSpaceFlowRulesInput) (crossspacemodel.CrossSpaceFlowDirection, error) {
	return s.repo.SetCrossSpaceFlowRules(ctx, ActorFromContext(ctx, subject, requestID), spaceID, relationID, direction, input)
}

func (s crossSpaceHTTPService) ListCrossSpaceNodeSync(ctx context.Context, subject authz.Subject, requestID string, spaceID, relationID string) ([]crossspacemodel.CrossSpaceNodeSyncDirection, error) {
	return s.repo.ListCrossSpaceNodeSync(ctx, ActorFromContext(ctx, subject, requestID), spaceID, relationID)
}

func (s crossSpaceHTTPService) SetCrossSpaceNodeSyncGrant(ctx context.Context, subject authz.Subject, requestID string, spaceID, relationID, direction string, input crossspacemodel.CrossSpaceNodeSyncGrantInput) (crossspacemodel.CrossSpaceNodeSyncDirection, error) {
	return s.repo.SetCrossSpaceNodeSyncGrant(ctx, ActorFromContext(ctx, subject, requestID), spaceID, relationID, direction, input)
}

func (s crossSpaceHTTPService) SetCrossSpaceNodeSyncRules(ctx context.Context, subject authz.Subject, requestID string, spaceID, relationID, direction string, input crossspacemodel.CrossSpaceNodeSyncRulesInput) (crossspacemodel.CrossSpaceNodeSyncDirection, error) {
	return s.repo.SetCrossSpaceNodeSyncRules(ctx, ActorFromContext(ctx, subject, requestID), spaceID, relationID, direction, input)
}

func (s crossSpaceHTTPService) SetCrossSpaceSyncGrant(ctx context.Context, subject authz.Subject, requestID string, spaceID, relationID, direction string, input crossspacemodel.CrossSpaceSyncGrantInput) (crossspacemodel.CrossSpaceSyncDirection, error) {
	return s.repo.SetCrossSpaceSyncGrant(ctx, ActorFromContext(ctx, subject, requestID), spaceID, relationID, direction, input)
}

func (s crossSpaceHTTPService) SetCrossSpaceSyncRule(ctx context.Context, subject authz.Subject, requestID string, spaceID, relationID, direction string, input crossspacemodel.CrossSpaceSyncRuleInput) (crossspacemodel.CrossSpaceSyncDirection, error) {
	return s.repo.SetCrossSpaceSyncRule(ctx, ActorFromContext(ctx, subject, requestID), spaceID, relationID, direction, input)
}

func (s crossSpaceHTTPService) ProjectCrossSpaceFieldBindings(ctx context.Context, subject authz.Subject, requestID string, projectID string) (crossspacemodel.ProjectCrossSpaceFieldBindings, error) {
	return s.repo.ProjectCrossSpaceFieldBindings(ctx, ActorFromContext(ctx, subject, requestID), projectID)
}

func (s crossSpaceHTTPService) ReplaceProjectCrossSpaceFieldBindings(ctx context.Context, subject authz.Subject, requestID string, projectID string, input crossspacemodel.ReplaceProjectCrossSpaceFieldBindingsInput) (crossspacemodel.ProjectCrossSpaceFieldBindings, error) {
	return s.repo.ReplaceProjectCrossSpaceFieldBindings(ctx, ActorFromContext(ctx, subject, requestID), projectID, input)
}

func (s crossSpaceHTTPService) BatchCreateCrossSpaceLinksFromView(ctx context.Context, subject authz.Subject, requestID string, projectID, recordID string, guard crossspacemodel.CrossSpaceRelatedViewGuard, targets []crossspacemodel.RelatedViewAttachTarget) ([]crossspacemodel.CrossSpaceRecordLink, error) {
	return s.repo.BatchCreateCrossSpaceLinksFromView(ctx, ActorFromContext(ctx, subject, requestID), projectID, recordID, guard, targets)
}

func (s crossSpaceHTTPService) PreviewCrossSpaceRelatedViewAttach(ctx context.Context, subject authz.Subject, requestID string, projectID, recordID string, guard crossspacemodel.CrossSpaceRelatedViewGuard, targets []crossspacemodel.RelatedViewAttachTarget) (crossspacemodel.RelatedViewAttachPreview, error) {
	return s.repo.PreviewCrossSpaceRelatedViewAttach(ctx, ActorFromContext(ctx, subject, requestID), projectID, recordID, guard, targets)
}

func (s crossSpaceHTTPService) ConfirmCrossSpaceRelatedViewAttach(ctx context.Context, subject authz.Subject, requestID string, projectID, recordID string, guard crossspacemodel.CrossSpaceRelatedViewGuard, targets []crossspacemodel.RelatedViewAttachTarget, previewHash string) ([]crossspacemodel.CrossSpaceRecordLink, error) {
	return s.repo.ConfirmCrossSpaceRelatedViewAttach(ctx, ActorFromContext(ctx, subject, requestID), projectID, recordID, guard, targets, previewHash)
}

func (s crossSpaceHTTPService) ListCrossSpaceRecordLinks(ctx context.Context, subject authz.Subject, requestID string, projectID, recordID string, input crossspacemodel.CrossSpaceLinkQueryInput) (crossspacemodel.CrossSpaceLinkPage, error) {
	return s.repo.ListCrossSpaceRecordLinks(ctx, ActorFromContext(ctx, subject, requestID), projectID, recordID, input)
}

func (s crossSpaceHTTPService) ListCrossSpaceRelatedViewCreateOptions(ctx context.Context, subject authz.Subject, requestID string, projectID, recordID string, input crossspacemodel.CrossSpaceLinkQueryInput) (crossspacemodel.CrossSpaceRelatedViewCreateOptions, error) {
	return s.repo.ListCrossSpaceRelatedViewCreateOptions(ctx, ActorFromContext(ctx, subject, requestID), projectID, recordID, input)
}

func (s crossSpaceHTTPService) ListCrossSpaceLinkCandidates(ctx context.Context, subject authz.Subject, requestID string, projectID, recordID string, input crossspacemodel.CrossSpaceCandidateQueryInput) (crossspacemodel.CrossSpaceCandidatePage, error) {
	return s.repo.ListCrossSpaceLinkCandidates(ctx, ActorFromContext(ctx, subject, requestID), projectID, recordID, input)
}

func (s crossSpaceHTTPService) CrossSpaceFieldCandidates(ctx context.Context, subject authz.Subject, requestID string, projectID, typeID, fieldID string, input crossspacemodel.CrossSpaceFieldCandidateQueryInput) (crossspacemodel.CrossSpaceCandidatePage, error) {
	return s.repo.CrossSpaceFieldCandidates(ctx, ActorFromContext(ctx, subject, requestID), projectID, typeID, fieldID, input)
}

func (s crossSpaceHTTPService) CreateCrossSpaceRecordLink(ctx context.Context, subject authz.Subject, requestID string, projectID, recordID string, input crossspacemodel.CreateCrossSpaceRecordLinkInput) (crossspacemodel.CrossSpaceRecordLink, error) {
	return s.repo.CreateCrossSpaceRecordLink(ctx, ActorFromContext(ctx, subject, requestID), projectID, recordID, input)
}

func (s crossSpaceHTTPService) DeleteCrossSpaceRecordLink(ctx context.Context, subject authz.Subject, requestID string, projectID, recordID, linkID string) error {
	return s.repo.DeleteCrossSpaceRecordLink(ctx, ActorFromContext(ctx, subject, requestID), projectID, recordID, linkID)
}

func (s crossSpaceHTTPService) DeleteCrossSpaceFieldRecordLink(ctx context.Context, subject authz.Subject, requestID string, projectID, recordID, linkID string, field crossspacemodel.CrossSpaceFieldLinkGuard) error {
	return s.repo.DeleteCrossSpaceFieldRecordLink(ctx, ActorFromContext(ctx, subject, requestID), projectID, recordID, linkID, field)
}
