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
	agenttx "github.com/AsterLabsHQ/aster-server/internal/data/tx/agent"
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

// PlanningHooksBuilder binds the selected callbacks to the same planning
// instance that receives this pipeline's writer.
type PlanningHooksBuilder func(*planningdata.Service) workitemtx.PlanningHooks

func ProjectPlanningHooks() PlanningHooksBuilder {
	return (*planningdata.Service).WorkItemPlanningHooks
}

func FullPlanningHooks() PlanningHooksBuilder {
	return (*planningdata.Service).RecordCreationPlanningHooks
}

// NewWorkItemService binds the record pipeline and its planning callbacks in both directions.
func NewWorkItemService(tx *platformdb.TxManager, crossSpace crossspacetx.Hooks, planningSvc *planningdata.Service,
	creation *workitembiz.CreationUsecase, reviews reviewtx.Writer, buildHooks PlanningHooksBuilder, opts []workitemdata.Option,
) *workitemdata.Service {
	if planningSvc == nil {
		planningSvc = newEmbeddedPlanningService(tx, crossSpace)
	}
	options := []workitemdata.Option{
		workitemdata.WithSearchWriter(searchdata.Writer()),
		workitemdata.WithRecordCreation(creation),
		workitemdata.WithRecordFlowWriter(definition.RecordFlowWriter()),
		workitemdata.WithReviewWriter(reviews),
		workitemdata.WithProjectEvents(newProjectEvents(crossSpace).AppendRecordEvent),
		workitemdata.WithLinkCollaborators(workitemtx.LinkCollaborators{
			QueryDetailTree:                   queryviews.QueryDetailTreeTx,
			RequireDeliverableLinkPublication: planningSvc.RequireDeliverableLinkPublication,
		}),
		workitemdata.WithPlanningHooks(buildHooks(planningSvc)),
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
	limits filesbiz.Limits, store filestore.Store, buildHooks PlanningHooksBuilder, runs agenttx.RunGate,
	handover workitemtx.HandoverReader,
) *workitemdata.Service {
	return NewWorkItemService(tx, hooks, nil, creation, reviews, buildHooks, []workitemdata.Option{
		workitemdata.WithNotificationIntentReader(actions),
		workitemdata.WithHandoverReader(handover),
		workitemdata.WithFileStore(store),
		workitemdata.WithFileLimits(limits),
		workitemdata.WithAgentRuns(runs),
	})
}

func newProjectEvents(hooks crossspacetx.Hooks) eventwriter.Writer {
	return eventwriter.NewWriter(hooks, projectevents.New(notification.ProjectEventWriter()))
}
