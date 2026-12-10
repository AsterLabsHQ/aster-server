package api

import (
	"context"
	"database/sql"

	planningapi "ones.local/backend/internal/api/planning"
	"ones.local/backend/internal/authz"
	"ones.local/backend/internal/crossspacekit"
	"ones.local/backend/internal/domain/automation"
	"ones.local/backend/internal/domain/planning"
	"ones.local/backend/internal/domain/workitem"
	"ones.local/backend/internal/planningkit"
	platformdb "ones.local/backend/internal/platform/db"
	"ones.local/backend/internal/workitemkit"
)

// NewPlanningService connects the planning domain to transaction-bound
// work-item authority, receipts, project events and plan collaborators.
func NewPlanningService(tx *platformdb.TxManager) *planning.Service {
	var crossSpaceHooks crossspacekit.Hooks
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
			actor := workitemkit.Actor{Subject: subject, RequestID: requestID}
			resource := workitemkit.ProjectEventResource{Type: "work_time_entry", ID: entryID, Revision: revision}
			return events.AppendProjectEvent(ctx, tx, actor, projectID, eventType, resource, map[string]string{"workItemId": recordID})
		},
	},
		planning.WithProjectEvents(planningkit.ProjectEventWriterFunc(events.appendPlanningEvent)),
		planning.WithWorkItemWriter(WorkItemWriter()),
		planning.WithAutomationWriter(automation.Writer()),
		planning.WithDateRuleBindingsCollaborators(planningkit.DateRuleBindingsCollaborators{
			VerifyEndpoint: func(ctx context.Context, tx *sql.Tx, actor planningkit.Actor, endpoint planningkit.CrossProjectPlanEndpoint, write bool) (planningkit.DateRuleBindingVersion, error) {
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
