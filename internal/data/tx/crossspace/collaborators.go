package crossspace

import (
	"context"
	"database/sql"
	"encoding/json"

	crossspacemodel "github.com/AsterLabsHQ/aster-server/internal/biz/crossspace/model"
)

// Collaborators supply workspace policy and domain operations using the same transaction.
type Collaborators struct {
	CaptureEventAuthorizations func(context.Context, *sql.Tx, string, string, json.RawMessage) error
	WithNotificationWriter     func(context.Context) context.Context
	LoadClosedReviewGate       func(context.Context, *sql.Tx, string, string, string) (crossspacemodel.ReviewGate, error)
	Worker                     WorkerCollaborators
	LinkWrite                  LinkWriteCollaborators
	LinkRead                   LinkReadCollaborators
	Relations                  RelationCollaborators
	Sync                       SyncCollaborators
	Bindings                   BindingCollaborators
}
