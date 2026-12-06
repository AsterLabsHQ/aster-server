package store

import (
	"context"
	"errors"

	"ones.local/backend/internal/crossspacekit"
	"ones.local/backend/internal/notificationkit"
)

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
