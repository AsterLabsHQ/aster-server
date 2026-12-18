package data

import (
	"context"
	"database/sql"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	planningmodel "github.com/AsterLabsHQ/aster-server/internal/biz/planning/model"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/automation"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	"github.com/AsterLabsHQ/aster-server/internal/data/planning"
	crossspacetx "github.com/AsterLabsHQ/aster-server/internal/data/tx/crossspace"
	planningtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/planning"
	"github.com/AsterLabsHQ/aster-server/internal/data/workitem"
)

// NewPlanningService connects the planning domain to transaction-bound
// work-item authority, receipts, project events and plan collaborators.
func NewPlanningService(tx *platformdb.TxManager, authorize planning.PlatformCalendarAuthorization) *planning.Service {
	var crossSpaceHooks crossspacetx.Hooks
	if tx != nil && tx.DB() != nil {
		crossSpaceHooks = NewCrossSpaceService(tx.DB()).Hooks()
	}
	svc := newPlanningService(tx, authorize, crossSpaceHooks)
	if tx != nil && tx.DB() != nil {
		newWorkItemPipelineService(tx, crossSpaceHooks, svc)
	}
	return svc
}

func newPlanningService(tx *platformdb.TxManager, authorize planning.PlatformCalendarAuthorization, crossSpaceHooks crossspacetx.Hooks) *planning.Service {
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
			actor := workitemmodel.Actor{Subject: subject, RequestID: requestID}
			resource := workitemmodel.ProjectEventResource{Type: "work_time_entry", ID: entryID, Revision: revision}
			return events.AppendProjectEvent(ctx, tx, actor, projectID, eventType, resource, map[string]string{"workItemId": recordID})
		},
	},
		planning.WithPlatformCalendarAuthorization(authorize),
		planning.WithProjectEvents(planningtx.ProjectEventWriterFunc(events.AppendPlanningEvent)),
		planning.WithWorkItemWriter(WorkItemWriter()),
		planning.WithAutomationWriter(automation.Writer()),
		planning.WithDateRuleBindingsCollaborators(planningtx.DateRuleBindingsCollaborators{
			VerifyEndpoint: func(ctx context.Context, tx *sql.Tx, actor planningmodel.Actor, endpoint planningmodel.CrossProjectPlanEndpoint, write bool) (planningmodel.DateRuleBindingVersion, error) {
				return svc.VerifyEndpoint(ctx, tx, actor, endpoint, write)
			},
		}),
		planning.WithPersonalPlanCollaborators(planning.NodePersonalPlanCollaborators(workitem.AuthorizeRecordNodePersonalPlanTx)),
	)
	return svc
}
