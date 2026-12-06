package store

import (
	"context"
	"errors"

	"ones.local/backend/internal/crossspacekit"
	"ones.local/backend/internal/notificationkit"
)

type crossSpaceConfiguration interface {
	ConfirmCrossSpaceRelatedViewAttach(context.Context, crossspacekit.Actor, string, string, crossspacekit.CrossSpaceRelatedViewGuard, []crossspacekit.RelatedViewAttachTarget, string) ([]crossspacekit.CrossSpaceRecordLink, error)
	PreviewCrossSpaceRelatedViewAttach(context.Context, crossspacekit.Actor, string, string, crossspacekit.CrossSpaceRelatedViewGuard, []crossspacekit.RelatedViewAttachTarget) (crossspacekit.RelatedViewAttachPreview, error)
	BatchCreateCrossSpaceLinksFromView(context.Context, crossspacekit.Actor, string, string, crossspacekit.CrossSpaceRelatedViewGuard, []crossspacekit.RelatedViewAttachTarget) ([]crossspacekit.CrossSpaceRecordLink, error)
	DeleteCrossSpaceFieldRecordLink(context.Context, crossspacekit.Actor, string, string, string, crossspacekit.CrossSpaceFieldLinkGuard) error
	DeleteCrossSpaceRecordLink(context.Context, crossspacekit.Actor, string, string, string) error
	CreateCrossSpaceRecordLink(context.Context, crossspacekit.Actor, string, string, crossspacekit.CreateCrossSpaceRecordLinkInput) (crossspacekit.CrossSpaceRecordLink, error)
	ListCrossSpaceLinkCandidates(context.Context, crossspacekit.Actor, string, string, crossspacekit.CrossSpaceCandidateQueryInput) (crossspacekit.CrossSpaceCandidatePage, error)
	ListCrossSpaceRelatedViewCreateOptions(context.Context, crossspacekit.Actor, string, string, crossspacekit.CrossSpaceLinkQueryInput) (crossspacekit.CrossSpaceRelatedViewCreateOptions, error)
	ListCrossSpaceRecordLinks(context.Context, crossspacekit.Actor, string, string, crossspacekit.CrossSpaceLinkQueryInput) (crossspacekit.CrossSpaceLinkPage, error)
	ListCrossSpaceSyncRuns(context.Context, crossspacekit.Actor, string, string, string, crossspacekit.ReceiptPageQuery) (crossspacekit.CrossSpaceSyncRunPage, error)
	CrossSpaceRelations(context.Context, crossspacekit.Actor, string) ([]crossspacekit.CrossSpaceRelation, error)
	CreateCrossSpaceRelation(context.Context, crossspacekit.Actor, string, crossspacekit.CreateCrossSpaceRelationInput) (crossspacekit.CrossSpaceRelation, error)
	AcceptCrossSpaceRelation(context.Context, crossspacekit.Actor, string, string, int64) (crossspacekit.CrossSpaceRelation, error)
	RevokeCrossSpaceRelation(context.Context, crossspacekit.Actor, string, string, int64) (crossspacekit.CrossSpaceRelation, error)
	ListCrossSpaceSync(context.Context, crossspacekit.Actor, string, string) ([]crossspacekit.CrossSpaceSyncDirection, error)
	SetCrossSpaceSyncGrant(context.Context, crossspacekit.Actor, string, string, string, crossspacekit.CrossSpaceSyncGrantInput) (crossspacekit.CrossSpaceSyncDirection, error)
	SetCrossSpaceSyncRule(context.Context, crossspacekit.Actor, string, string, string, crossspacekit.CrossSpaceSyncRuleInput) (crossspacekit.CrossSpaceSyncDirection, error)
	ListCrossSpaceFlows(context.Context, crossspacekit.Actor, string, string) ([]crossspacekit.CrossSpaceFlowDirection, error)
	SetCrossSpaceFlowGrant(context.Context, crossspacekit.Actor, string, string, string, crossspacekit.CrossSpaceFlowGrantInput) (crossspacekit.CrossSpaceFlowDirection, error)
	SetCrossSpaceFlowRules(context.Context, crossspacekit.Actor, string, string, string, crossspacekit.CrossSpaceFlowRulesInput) (crossspacekit.CrossSpaceFlowDirection, error)
	ListCrossSpaceNodeSync(context.Context, crossspacekit.Actor, string, string) ([]crossspacekit.CrossSpaceNodeSyncDirection, error)
	SetCrossSpaceNodeSyncGrant(context.Context, crossspacekit.Actor, string, string, string, crossspacekit.CrossSpaceNodeSyncGrantInput) (crossspacekit.CrossSpaceNodeSyncDirection, error)
	SetCrossSpaceNodeSyncRules(context.Context, crossspacekit.Actor, string, string, string, crossspacekit.CrossSpaceNodeSyncRulesInput) (crossspacekit.CrossSpaceNodeSyncDirection, error)
	ProjectCrossSpaceFieldBindings(context.Context, crossspacekit.Actor, string) (crossspacekit.ProjectCrossSpaceFieldBindings, error)
	ReplaceProjectCrossSpaceFieldBindings(context.Context, crossspacekit.Actor, string, crossspacekit.ReplaceProjectCrossSpaceFieldBindingsInput) (crossspacekit.ProjectCrossSpaceFieldBindings, error)
	CrossSpaceFieldCandidates(context.Context, crossspacekit.Actor, string, string, string, crossspacekit.CrossSpaceFieldCandidateQueryInput) (crossspacekit.CrossSpaceCandidatePage, error)
}

var errMissingCrossSpaceConfiguration = errors.New("cross-space configuration service is required")

// WithCrossSpaceConfiguration attaches the extracted configuration commands to the old Store entry points.
func WithCrossSpaceConfiguration(service crossSpaceConfiguration) StoreOption {
	return func(store *Store) { store.crossSpaceConfiguration = service }
}

var errMissingCrossSpaceWriter = errors.New("cross-space transaction writer is required")

// WithCrossSpaceHooks injects transaction-bound cross-space events and writes.
func WithCrossSpaceHooks(hooks crossspacekit.Hooks) StoreOption {
	return func(store *Store) { store.crossSpaceHooks = hooks }
}

func (s *Store) withCrossSpaceHooks(ctx context.Context) context.Context {
	return crossspacekit.WithHooks(ctx, s.crossSpaceHooks)
}

// CrossSpaceCollaborators adapts legacy transaction participants to the cross-space service.
func CrossSpaceCollaborators(writer notificationkit.Writer) crossspacekit.Collaborators {
	return crossspacekit.Collaborators{
		WithNotificationWriter: func(ctx context.Context) context.Context {
			return context.WithValue(ctx, notificationWriterKey{}, writer)
		},
		LoadClosedReviewGate: loadCrossSpaceClosedReviewGate,
		Worker:               crossSpaceWorkerCollaborators(),
		LinkWrite:            crossSpaceLinkWriteCollaborators(),
		LinkRead:             crossSpaceLinkReadCollaborators(),
		Relations:            crossSpaceRelationCollaborators(),
		Sync:                 crossSpaceSyncCollaborators(),
		Bindings:             crossSpaceBindingCollaborators(),
	}
}

func crossSpaceActor(principal Principal) crossspacekit.Actor {
	return crossspacekit.Actor{
		TenantID: principal.TenantID, MemberID: principal.MemberID, RequestID: principal.RequestID,
		AppID: principal.AppID, InstallationID: principal.InstallationID, TokenDigest: principal.appTokenDigest,
	}
}

func crossSpacePrincipal(actor crossspacekit.Actor) Principal {
	return Principal{
		TenantID: actor.TenantID, MemberID: actor.MemberID, RequestID: actor.RequestID,
		AppID: actor.AppID, InstallationID: actor.InstallationID, appTokenDigest: actor.TokenDigest,
	}
}
