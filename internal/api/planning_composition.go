package api

import (
	"context"
	"database/sql"

	planningapi "ones.local/backend/internal/api/planning"
	"ones.local/backend/internal/contracts/crossspacecontract"
	"ones.local/backend/internal/contracts/planningcontract"
	"ones.local/backend/internal/contracts/workitemcontract"
	"ones.local/backend/internal/domain/automation"
	"ones.local/backend/internal/domain/planning"
	"ones.local/backend/internal/domain/workitem"
	"ones.local/backend/internal/kernel/authz"
	platformdb "ones.local/backend/internal/platform/db"
)

// NewPlanningService connects the planning domain to transaction-bound
// work-item authority, receipts, project events and plan collaborators.
func NewPlanningService(tx *platformdb.TxManager) *planning.Service {
	var crossSpaceHooks crossspacecontract.Hooks
	if tx != nil && tx.DB() != nil {
		crossSpaceHooks = NewCrossSpaceService(tx.DB()).Hooks()
	}
	events := newProjectEvents(crossSpaceHooks)
	var svc *planning.Service
	svc = planning.NewService(tx, planning.WorkTimeCollaborators{
		AuthorizeRecordRead:  workitem.AuthorizeWorkTimeRecordReadTx,
		AuthorizeSummaryRead: workitem.AuthorizeWorkTimeSummaryReadTx,
		AuthorizeWrite:       workitem.AuthorizeWorkTimeWriteTx,
		LookupIdempotency:    workitem.LookupWorkTimeIdempotencyTx,
		SaveIdempotency:      workitem.SaveWorkTimeIdempotencyTx,
		AppendWorkTimeEntryOutbox: func(ctx context.Context, tx *sql.Tx, subject authz.Subject, requestID,
			projectID, recordID, entryID string, revision int64, eventType string,
		) error {
			actor := workitemcontract.Actor{Subject: subject, RequestID: requestID}
			resource := workitemcontract.ProjectEventResource{Type: "work_time_entry", ID: entryID, Revision: revision}
			return events.AppendProjectEvent(ctx, tx, actor, projectID, eventType, resource, map[string]string{"workItemId": recordID})
		},
	},
		planning.WithProjectEvents(planningcontract.ProjectEventWriterFunc(events.appendPlanningEvent)),
		planning.WithWorkItemWriter(WorkItemWriter()),
		planning.WithAutomationWriter(automation.Writer()),
		planning.WithDateRuleBindingsCollaborators(planningcontract.DateRuleBindingsCollaborators{
			VerifyEndpoint: func(ctx context.Context, tx *sql.Tx, actor planningcontract.Actor, endpoint planningcontract.CrossProjectPlanEndpoint, write bool) (planningcontract.DateRuleBindingVersion, error) {
				return svc.VerifyEndpoint(ctx, tx, actor, endpoint, write)
			},
		}),
		planning.WithPersonalPlanCollaborators(planning.NodePersonalPlanCollaborators(workitem.AuthorizeRecordNodePersonalPlanTx)),
	)
	if tx != nil && tx.DB() != nil {
		workItems := newWorkItemPipelineService(tx, crossSpaceHooks, svc)
		svc.BindWorkItemWriter(workItems.Writer())
	}
	return svc
}

func validRecordPlanPreviewHash(value string) bool {
	return planningapi.ValidRecordPlanPreviewHash(value)
}
