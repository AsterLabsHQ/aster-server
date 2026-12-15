package pipeline

import (
	filesbiz "github.com/AsterLabsHQ/aster-server/internal/biz/files"
	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
	eventwriter "github.com/AsterLabsHQ/aster-server/internal/data/assembly/events"
	"github.com/AsterLabsHQ/aster-server/internal/data/automation"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	"github.com/AsterLabsHQ/aster-server/internal/data/definition"
	"github.com/AsterLabsHQ/aster-server/internal/data/filestore"
	"github.com/AsterLabsHQ/aster-server/internal/data/notification"
	planningdata "github.com/AsterLabsHQ/aster-server/internal/data/planning"
	"github.com/AsterLabsHQ/aster-server/internal/data/projectevents"
	queryviews "github.com/AsterLabsHQ/aster-server/internal/data/query/views"
	searchdata "github.com/AsterLabsHQ/aster-server/internal/data/search"
	crossspacetx "github.com/AsterLabsHQ/aster-server/internal/data/tx/crossspace"
	planningtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/planning"
	reviewtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/review"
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
		planningdata.WithProjectEvents(planningtx.ProjectEventWriterFunc(newProjectEvents(crossSpace).AppendPlanningEvent)),
		planningdata.WithWorkItemWriter(WorkItemWriter()),
		planningdata.WithAutomationWriter(automation.Writer()),
	)
}

// NewWorkItemService binds the record pipeline and its planning callbacks in both directions.
func NewWorkItemService(tx *platformdb.TxManager, crossSpace crossspacetx.Hooks, planningSvc *planningdata.Service,
	creation *workitembiz.CreationUsecase, reviews reviewtx.Writer, opts []workitemdata.Option,
) *workitemdata.Service {
	if planningSvc == nil {
		planningSvc = newEmbeddedPlanningService(tx, crossSpace)
	}
	options := []workitemdata.Option{
		workitemdata.WithSearchWriter(searchdata.Writer()),
		workitemdata.WithRecordCreation(creation),
		workitemdata.WithRecordFlowWriter(definition.RecordFlowWriter()),
		workitemdata.WithReviewWriter(reviews),
		workitemdata.WithProjectEvents(newProjectEvents(crossSpace)),
		workitemdata.WithLinkCollaborators(workitemtx.LinkCollaborators{
			QueryDetailTree:                   queryviews.QueryDetailTreeTx,
			RequireDeliverableLinkPublication: planningSvc.RequireDeliverableLinkPublication,
		}),
		workitemdata.WithPlanningHooks(planningSvc.WorkItemPlanningHooks()),
		workitemdata.WithNotificationWriter(notification.NodeConsentWriter()),
		workitemdata.WithCrossSpaceHooks(crossSpace),
	}
	svc := workitemdata.NewService(tx, workItemRecordWrites(), append(options, opts...)...)
	planningSvc.BindWorkItemWriter(svc.Writer())
	return svc
}

func NewNotificationIntentReader() workitemtx.NotificationIntentReader {
	return workitemtx.NotificationIntentReader{
		Seed:           notification.NotificationActionSeedTx,
		CheckCandidate: notification.CheckNotificationActionCandidateTx,
	}
}

func NewWorkItemRepo(tx *platformdb.TxManager, hooks crossspacetx.Hooks,
	creation *workitembiz.CreationUsecase, reviews reviewtx.Writer, actions workitemtx.NotificationIntentReader,
	limits filesbiz.Limits, store filestore.Store,
) *workitemdata.Service {
	return NewWorkItemService(tx, hooks, nil, creation, reviews, []workitemdata.Option{
		workitemdata.WithNotificationIntentReader(actions),
		workitemdata.WithFileStore(store),
		workitemdata.WithFileLimits(limits),
	})
}

func newProjectEvents(hooks crossspacetx.Hooks) eventwriter.Writer {
	return eventwriter.NewWriter(hooks, projectevents.New(notification.ProjectEventWriter()))
}
