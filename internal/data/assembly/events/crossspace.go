package events

import (
	"context"
	"database/sql"

	"github.com/google/wire"

	crossspacemodel "github.com/AsterLabsHQ/aster-server/internal/biz/crossspace/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/crossspace"
	"github.com/AsterLabsHQ/aster-server/internal/data/crossspace/snapshot"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	"github.com/AsterLabsHQ/aster-server/internal/data/definition"
	"github.com/AsterLabsHQ/aster-server/internal/data/review"
	crossspacetx "github.com/AsterLabsHQ/aster-server/internal/data/tx/crossspace"
	workitemdata "github.com/AsterLabsHQ/aster-server/internal/data/workitem"
)

// ProducerSet is sufficient for callers that only append project events.
var ProducerSet = wire.NewSet(wire.Value(crossspacetx.BindingCollaborators{}), NewCrossSpaceService, NewEventHooks)

// NewCrossSpaceService supplies the review gate, workflow snapshots and
// catalogs used to enqueue synchronization in the caller's transaction.
func NewCrossSpaceService(tx *platformdb.TxManager, bindings crossspacetx.BindingCollaborators) *crossspace.Service {
	return crossspace.NewService(tx.DB(), crossspacetx.Collaborators{
		Bindings:                   bindings,
		Sync:                       definition.CrossSpaceSyncCatalogs(),
		Worker:                     workitemdata.CrossSpaceEventReaders(),
		CaptureEventAuthorizations: snapshot.CaptureAuthorizations,
		LoadClosedReviewGate: func(ctx context.Context, tx *sql.Tx, tenantID, projectID, issueRecordID string) (crossspacemodel.ReviewGate, error) {
			gate, err := review.LoadClosedReviewGateTx(ctx, tx, tenantID, projectID, issueRecordID)
			return crossspacemodel.ReviewGate(gate), err
		},
	})
}

func NewEventHooks(repo *crossspace.Service) crossspacetx.Hooks { return repo.EventHooks() }
