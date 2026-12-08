package api

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"net/http"

	planningapi "ones.local/backend/internal/api/planning"
	"ones.local/backend/internal/authz"
	"ones.local/backend/internal/crossspacekit"
	"ones.local/backend/internal/domain/notification"
	"ones.local/backend/internal/domain/planning"
	domainworkitem "ones.local/backend/internal/domain/workitem"
	"ones.local/backend/internal/notificationkit"
	"ones.local/backend/internal/planningkit"
	platformdb "ones.local/backend/internal/platform/db"
	"ones.local/backend/internal/platform/errs"
	"ones.local/backend/internal/store"
	"ones.local/backend/internal/workitemkit"
)

// NewPlanningService connects the planning domain to transaction-bound
// work-item authorization, idempotency receipts, outbox emission, peer
// date-rule endpoint verification, node personal-plan collaborators, and
// work-item record pipeline mutations.
func NewPlanningService(tx *platformdb.TxManager) *planning.Service {
	var crossSpaceHooks crossspacekit.Hooks
	if tx != nil && tx.DB() != nil {
		crossSpaceHooks = NewCrossSpaceService(tx.DB()).Hooks()
	}
	var svc *planning.Service
	workItemWriter := domainworkitem.Writer()
	bindEventCtx := func(ctx context.Context) context.Context {
		if _, ok := notificationkit.WriterFrom(ctx); !ok {
			ctx = notificationkit.WithWriter(ctx, notification.Writer())
		}
		if workitemkit.WriterFrom(ctx).RecordCommands == nil {
			ctx = workitemkit.WithWriter(ctx, workItemWriter)
		}
		if svc != nil && planningkit.WriterFrom(ctx).PlanCore == nil {
			ctx = planningkit.WithWriter(ctx, svc.Writer())
		}
		if crossSpaceHooks.OnProjectEvent != nil && crossspacekit.HooksFrom(ctx).OnProjectEvent == nil {
			ctx = crossspacekit.WithHooks(ctx, crossSpaceHooks)
		}
		return ctx
	}
	svc = planning.NewService(tx, planning.WorkTimeCollaborators{
		AuthorizeRecordRead:  store.AuthorizeWorkTimeRecordReadTx,
		AuthorizeSummaryRead: store.AuthorizeWorkTimeSummaryReadTx,
		AuthorizeWrite:       store.AuthorizeWorkTimeWriteTx,
		LookupIdempotency:    store.LookupWorkTimeIdempotencyTx,
		SaveIdempotency: func(ctx context.Context, tx *sql.Tx, subject authz.Subject, projectID, key string, digest [sha256.Size]byte, response any) error {
			return store.SaveWorkTimeIdempotencyTx(workitemkit.WithWriter(ctx, workItemWriter), tx, subject, projectID, key, digest, response)
		},
		AppendWorkTimeEntryOutbox: store.AppendWorkTimeEntryOutboxTx,
	},
		planning.WithProjectEvents(planningkit.ProjectEventWriterFunc(func(ctx context.Context, sqlTx *sql.Tx, actor planningkit.Actor, projectID, eventType, resourceType, resourceID string, revision int64, details any) error {
			return store.AppendPlanningProjectEventTx(bindEventCtx(ctx), sqlTx, actor, projectID, eventType, resourceType, resourceID, revision, details)
		})),
		planning.WithWorkItemWriter(workItemWriter),
		planning.WithDateRuleBindingsCollaborators(planningkit.DateRuleBindingsCollaborators{
			VerifyEndpoint: store.VerifyCrossProjectDateRuleBindingEndpointTx,
		}),
		planning.WithPersonalPlanCollaborators(planningkit.PersonalPlanCollaborators{
			LoadContext: store.LoadRecordNodePersonalPlanContextTx,
		}),
	)
	if tx != nil && tx.DB() != nil {
		workItems := newWorkItemPipelineService(tx, nil, crossSpaceHooks)
		workItemWriter = workItems.Writer()
		svc.BindWorkItemWriter(workItemWriter)
	}
	return svc
}

func invalidPlanningApplicationToken() error {
	return &errs.Error{Status: http.StatusUnauthorized, Code: "invalid_token", Message: "应用访问令牌无效或已过期"}
}

func validPlanActivityID(value string) bool {
	return planningapi.ValidPlanActivityID(value)
}

func validateRecordPlanArray(raw json.RawMessage, limit int, validate func(json.RawMessage) error) error {
	return planningapi.ValidateRecordPlanArray(raw, limit, validate)
}

func validatePlanDependencyJSON(raw json.RawMessage, validateID func(string) bool) error {
	return planningapi.ValidatePlanDependencyJSON(raw, validateID)
}
