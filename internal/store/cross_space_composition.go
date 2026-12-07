package store

import (
	"context"
	"errors"

	"ones.local/backend/internal/crossspacekit"
	"ones.local/backend/internal/definitionkit"
	"ones.local/backend/internal/notificationkit"
	"ones.local/backend/internal/reviewkit"
	"ones.local/backend/internal/searchkit"
)

var errMissingCrossSpaceWriter = errors.New("cross-space transaction writer is required")

// WithCrossSpaceHooks injects transaction-bound cross-space events and writes.
func WithCrossSpaceHooks(hooks crossspacekit.Hooks) StoreOption {
	return func(store *Store) { store.crossSpaceHooks = hooks }
}

func (s *Store) withCrossSpaceHooks(ctx context.Context) context.Context {
	return s.withViewsWriter(crossspacekit.WithHooks(ctx, s.crossSpaceHooks))
}

// CrossSpaceCollaborators adapts legacy transaction participants to the cross-space service.
func CrossSpaceCollaborators(writer notificationkit.Writer, reviewWriter reviewkit.Writer, searchWriter searchkit.Writer, recordFlowWriters ...definitionkit.ProjectRecordFlowWriter) crossspacekit.Collaborators {
	var recordFlowWriter definitionkit.ProjectRecordFlowWriter
	for _, candidate := range recordFlowWriters {
		if candidate != nil {
			recordFlowWriter = candidate
		}
	}
	return crossspacekit.Collaborators{
		WithNotificationWriter: func(ctx context.Context) context.Context {
			return definitionkit.WithProjectRecordFlowWriter(reviewkit.WithWriter(searchkit.WithWriter(context.WithValue(ctx, notificationWriterKey{}, writer), searchWriter), reviewWriter), recordFlowWriter)
		},
		LoadClosedReviewGate: loadCrossSpaceClosedReviewGateWithWriter(reviewWriter),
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
