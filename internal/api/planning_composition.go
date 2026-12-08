package api

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"net/http"

	"ones.local/backend/internal/authz"
	"ones.local/backend/internal/domain/planning"
	domainworkitem "ones.local/backend/internal/domain/workitem"
	"ones.local/backend/internal/planningkit"
	platformdb "ones.local/backend/internal/platform/db"
	"ones.local/backend/internal/platform/errs"
	"ones.local/backend/internal/store"
	"ones.local/backend/internal/workitemkit"
)

// NewPlanningService connects the planning domain to transaction-bound
// work-item authorization, idempotency receipts, outbox emission, peer
// date-rule endpoint verification, and node personal-plan collaborators.
func NewPlanningService(tx *platformdb.TxManager) *planning.Service {
	workItemWriter := domainworkitem.Writer()
	return planning.NewService(tx, planning.WorkTimeCollaborators{
		AuthorizeRecordRead:  store.AuthorizeWorkTimeRecordReadTx,
		AuthorizeSummaryRead: store.AuthorizeWorkTimeSummaryReadTx,
		AuthorizeWrite:       store.AuthorizeWorkTimeWriteTx,
		LookupIdempotency:    store.LookupWorkTimeIdempotencyTx,
		SaveIdempotency: func(ctx context.Context, tx *sql.Tx, subject authz.Subject, projectID, key string, digest [sha256.Size]byte, response any) error {
			return store.SaveWorkTimeIdempotencyTx(workitemkit.WithWriter(ctx, workItemWriter), tx, subject, projectID, key, digest, response)
		},
		AppendWorkTimeEntryOutbox: store.AppendWorkTimeEntryOutboxTx,
	},
		planning.WithProjectEvents(planningkit.ProjectEventWriterFunc(store.AppendPlanningProjectEventTx)),
		planning.WithDateRuleBindingsCollaborators(planningkit.DateRuleBindingsCollaborators{
			VerifyEndpoint: store.VerifyCrossProjectDateRuleBindingEndpointTx,
		}),
		planning.WithPersonalPlanCollaborators(planningkit.PersonalPlanCollaborators{
			LoadContext: store.LoadRecordNodePersonalPlanContextTx,
		}),
	)
}

func invalidPlanningApplicationToken() error {
	return &errs.Error{Status: http.StatusUnauthorized, Code: "invalid_token", Message: "应用访问令牌无效或已过期"}
}
