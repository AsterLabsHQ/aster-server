package crossspace

import (
	"context"

	crossspacemodel "github.com/AsterLabsHQ/aster-server/internal/biz/crossspace/model"
)

// Repo defines the cross-space collaboration operations.
type Repo interface {
	CrossSpaceRelations(ctx context.Context, actor crossspacemodel.Actor, spaceID string) ([]CrossSpaceRelation, error)
	CreateCrossSpaceRelation(ctx context.Context, actor crossspacemodel.Actor, spaceID string, input CreateCrossSpaceRelationInput) (CrossSpaceRelation, error)
	AcceptCrossSpaceRelation(ctx context.Context, actor crossspacemodel.Actor, spaceID, id string, expectedRevision int64) (CrossSpaceRelation, error)
	RevokeCrossSpaceRelation(ctx context.Context, actor crossspacemodel.Actor, spaceID, id string, expectedRevision int64) (CrossSpaceRelation, error)
	ListCrossSpaceSync(ctx context.Context, actor crossspacemodel.Actor, spaceID, relationID string) ([]CrossSpaceSyncDirection, error)
	ListCrossSpaceSyncRuns(ctx context.Context, actor crossspacemodel.Actor, spaceID, relationID, direction string,
		input crossspacemodel.ReceiptPageQuery) (CrossSpaceSyncRunPage, error)
	ListCrossSpaceFlows(ctx context.Context, actor crossspacemodel.Actor, spaceID, relationID string) ([]CrossSpaceFlowDirection, error)
	SetCrossSpaceFlowGrant(ctx context.Context, actor crossspacemodel.Actor, spaceID, relationID, direction string,
		input CrossSpaceFlowGrantInput) (CrossSpaceFlowDirection, error)
	SetCrossSpaceFlowRules(ctx context.Context, actor crossspacemodel.Actor, spaceID, relationID, direction string,
		input CrossSpaceFlowRulesInput) (CrossSpaceFlowDirection, error)
	ListCrossSpaceNodeSync(ctx context.Context, actor crossspacemodel.Actor, spaceID, relationID string) ([]CrossSpaceNodeSyncDirection, error)
	SetCrossSpaceNodeSyncGrant(ctx context.Context, actor crossspacemodel.Actor, spaceID, relationID, direction string,
		input CrossSpaceNodeSyncGrantInput) (CrossSpaceNodeSyncDirection, error)
	SetCrossSpaceNodeSyncRules(ctx context.Context, actor crossspacemodel.Actor, spaceID, relationID, direction string,
		input CrossSpaceNodeSyncRulesInput) (CrossSpaceNodeSyncDirection, error)
	SetCrossSpaceSyncGrant(ctx context.Context, actor crossspacemodel.Actor, spaceID, relationID, direction string,
		input CrossSpaceSyncGrantInput) (CrossSpaceSyncDirection, error)
	SetCrossSpaceSyncRule(ctx context.Context, actor crossspacemodel.Actor, spaceID, relationID, direction string,
		input CrossSpaceSyncRuleInput) (CrossSpaceSyncDirection, error)
	ProjectCrossSpaceFieldBindings(ctx context.Context, actor crossspacemodel.Actor, projectID string) (ProjectCrossSpaceFieldBindings, error)
	ReplaceProjectCrossSpaceFieldBindings(ctx context.Context, actor crossspacemodel.Actor, projectID string, input ReplaceProjectCrossSpaceFieldBindingsInput) (ProjectCrossSpaceFieldBindings, error)
	BatchCreateCrossSpaceLinksFromView(ctx context.Context, actor crossspacemodel.Actor, anchorProjectID, anchorRecordID string,
		guard crossspacemodel.CrossSpaceRelatedViewGuard, targets []RelatedViewAttachTarget) ([]CrossSpaceRecordLink, error)
	PreviewCrossSpaceRelatedViewAttach(ctx context.Context, actor crossspacemodel.Actor, projectID, recordID string,
		guard crossspacemodel.CrossSpaceRelatedViewGuard, targets []RelatedViewAttachTarget) (RelatedViewAttachPreview, error)
	ConfirmCrossSpaceRelatedViewAttach(ctx context.Context, actor crossspacemodel.Actor, projectID, recordID string,
		guard crossspacemodel.CrossSpaceRelatedViewGuard, targets []RelatedViewAttachTarget, previewHash string) ([]CrossSpaceRecordLink, error)
	ListCrossSpaceRecordLinks(ctx context.Context, actor crossspacemodel.Actor, projectID, recordID string, input CrossSpaceLinkQueryInput) (CrossSpaceLinkPage, error)
	ListCrossSpaceRelatedViewCreateOptions(ctx context.Context, actor crossspacemodel.Actor, projectID, recordID string,
		input CrossSpaceLinkQueryInput) (CrossSpaceRelatedViewCreateOptions, error)
	ListCrossSpaceLinkCandidates(ctx context.Context, actor crossspacemodel.Actor, projectID, recordID string, input CrossSpaceCandidateQueryInput) (CrossSpaceCandidatePage, error)
	CrossSpaceFieldCandidates(ctx context.Context, actor crossspacemodel.Actor, projectID, typeID, fieldID string,
		input CrossSpaceFieldCandidateQueryInput) (CrossSpaceCandidatePage, error)
	CreateCrossSpaceRecordLink(ctx context.Context, actor crossspacemodel.Actor, projectID, recordID string, input CreateCrossSpaceRecordLinkInput) (CrossSpaceRecordLink, error)
	DeleteCrossSpaceRecordLink(ctx context.Context, actor crossspacemodel.Actor, projectID, recordID, linkID string) error
	DeleteCrossSpaceFieldRecordLink(ctx context.Context, actor crossspacemodel.Actor, projectID, recordID, linkID string, field CrossSpaceFieldLinkGuard) error
}
