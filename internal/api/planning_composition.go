package api

import (
	"ones.local/backend/internal/domain/planning"
	platformdb "ones.local/backend/internal/platform/db"
	"ones.local/backend/internal/store"
)

// NewPlanningService connects the planning domain to transaction-bound
// work-item authorization, idempotency receipts, and outbox emission.
func NewPlanningService(tx *platformdb.TxManager) *planning.Service {
	return planning.NewService(tx, planning.WorkTimeCollaborators{
		AuthorizeRecordRead:       store.AuthorizeWorkTimeRecordReadTx,
		AuthorizeSummaryRead:      store.AuthorizeWorkTimeSummaryReadTx,
		AuthorizeWrite:            store.AuthorizeWorkTimeWriteTx,
		LookupIdempotency:         store.LookupWorkTimeIdempotencyTx,
		SaveIdempotency:           store.SaveWorkTimeIdempotencyTx,
		AppendWorkTimeEntryOutbox: store.AppendWorkTimeEntryOutboxTx,
	})
}
