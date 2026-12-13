package data

import (
	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
	"github.com/AsterLabsHQ/aster-server/internal/data/automation"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	"github.com/AsterLabsHQ/aster-server/internal/data/definition"
	"github.com/AsterLabsHQ/aster-server/internal/data/notification"
	planningdata "github.com/AsterLabsHQ/aster-server/internal/data/planning"
	queryviews "github.com/AsterLabsHQ/aster-server/internal/data/query/views"
	"github.com/AsterLabsHQ/aster-server/internal/data/review"
	searchdata "github.com/AsterLabsHQ/aster-server/internal/data/search"
	crossspacetx "github.com/AsterLabsHQ/aster-server/internal/data/tx/crossspace"
	planningtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/planning"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
	workitemdata "github.com/AsterLabsHQ/aster-server/internal/data/workitem"
)

func workItemRecordWrites() workitemdata.RecordWriteCollaborators {
	return workitemdata.RecordWriteCollaborators{
		AutomationDates: automation.Writer(),
		NodeStarts:      planningdata.NodeStartWriter(),
	}
}

// WorkItemWriter assembles the transaction-bound work-item commands.
func WorkItemWriter() workitemtx.Writer {
	return workitemdata.Writer(workItemRecordWrites())
}

func newEmbeddedPlanningService(tx *platformdb.TxManager, crossSpace crossspacetx.Hooks) *planningdata.Service {
	return planningdata.NewService(tx, planningdata.WorkTimeCollaborators{},
		planningdata.WithProjectEvents(planningtx.ProjectEventWriterFunc(newProjectEvents(crossSpace).appendPlanningEvent)),
		planningdata.WithWorkItemWriter(WorkItemWriter()),
		planningdata.WithAutomationWriter(automation.Writer()),
	)
}

// NewWorkItemService assembles work-item commands and their transaction-bound collaborators.
func NewWorkItemService(tx *platformdb.TxManager, crossSpace crossspacetx.Hooks, opts ...workitemdata.Option) *workitemdata.Service {
	return composeWorkItemService(tx, crossSpace, newEmbeddedPlanningService(tx, crossSpace), workitembiz.NewCreationUsecase(), opts)
}

func newWorkItemPipelineService(tx *platformdb.TxManager, crossSpace crossspacetx.Hooks, planningServices ...*planningdata.Service) *workitemdata.Service {
	var planningSvc *planningdata.Service
	if len(planningServices) > 0 {
		planningSvc = planningServices[0]
	}
	if planningSvc == nil {
		planningSvc = newEmbeddedPlanningService(tx, crossSpace)
	}
	return composeWorkItemService(tx, crossSpace, planningSvc, workitembiz.NewCreationUsecase(), nil)
}

func composeWorkItemService(tx *platformdb.TxManager, crossSpace crossspacetx.Hooks, planningSvc *planningdata.Service,
	creation *workitembiz.CreationUsecase, opts []workitemdata.Option,
) *workitemdata.Service {
	options := []workitemdata.Option{
		workitemdata.WithSearchWriter(searchdata.Writer()),
		workitemdata.WithRecordCreation(creation),
		workitemdata.WithRecordFlowWriter(definition.RecordFlowWriter()),
		workitemdata.WithReviewWriter(review.Writer()),
		workitemdata.WithProjectEvents(newProjectEvents(crossSpace)),
		workitemdata.WithLinkCollaborators(workitemtx.LinkCollaborators{
			QueryDetailTree:                   queryviews.QueryDetailTreeTx,
			RequireDeliverableLinkPublication: planningSvc.RequireDeliverableLinkPublication,
		}),
		workitemdata.WithPlanningHooks(planningSvc.WorkItemPlanningHooks()),
		workitemdata.WithNotificationWriter(notification.Writer()),
		workitemdata.WithCrossSpaceHooks(crossSpace),
	}
	svc := workitemdata.NewService(tx, workItemRecordWrites(), append(options, opts...)...)
	planningSvc.BindWorkItemWriter(svc.Writer())
	return svc
}
