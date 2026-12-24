// Package scheduling connects scheduling commands to the work-item pipeline.
package scheduling

import (
	"context"
	"database/sql"

	"github.com/google/wire"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	planningbiz "github.com/AsterLabsHQ/aster-server/internal/biz/planning"
	planningmodel "github.com/AsterLabsHQ/aster-server/internal/biz/planning/model"
	"github.com/AsterLabsHQ/aster-server/internal/biz/workflow"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	eventwriter "github.com/AsterLabsHQ/aster-server/internal/data/assembly/events"
	"github.com/AsterLabsHQ/aster-server/internal/data/assembly/workitem/pipeline"
	"github.com/AsterLabsHQ/aster-server/internal/data/automation"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	"github.com/AsterLabsHQ/aster-server/internal/data/notification"
	"github.com/AsterLabsHQ/aster-server/internal/data/planning"
	"github.com/AsterLabsHQ/aster-server/internal/data/projectevents"
	crossspacetx "github.com/AsterLabsHQ/aster-server/internal/data/tx/crossspace"
	planningtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/planning"
	"github.com/AsterLabsHQ/aster-server/internal/data/workitem"
)

var ProviderSet = wire.NewSet(
	NewPlanningRepo,
	wire.Bind(new(planningbiz.Repo), new(*planning.Service)),
	wire.Bind(new(workflow.Planning), new(*planning.Service)),
)

// NoCalendarAuthorization is used by workflow workers and workitem only.
func NoCalendarAuthorization() planning.PlatformCalendarAuthorization { return nil }

func NewPlanningRepo(tx *platformdb.TxManager, hooks crossspacetx.Hooks, items *workitem.Service, authorize planning.PlatformCalendarAuthorization) *planning.Service {
	plans := NewPlanningService(tx, authorize, hooks)
	plans.BindWorkItemWriter(items.Writer())
	return plans
}

// NewPlanningService sets up the planning side before the record writer is bound.
func NewPlanningService(tx *platformdb.TxManager, authorize planning.PlatformCalendarAuthorization, crossSpaceHooks crossspacetx.Hooks) *planning.Service {
	events := eventwriter.NewWriter(crossSpaceHooks, projectevents.New(notification.ProjectEventWriter()))
	var svc *planning.Service
	svc = planning.NewService(tx, planning.WorkTimeCollaborators{
		AuthorizeRecordRead:  workitem.AuthorizeWorkTimeRecordReadTx,
		AuthorizeSummaryRead: workitem.AuthorizeWorkTimeSummaryReadTx,
		ReadableSummaryNodes: workitem.ReadableWorkTimeNodesTx,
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
		planning.WithWorkItemWriter(pipeline.WorkItemWriter()),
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
