package project

import (
	"context"
	"database/sql"

	definitionbiz "github.com/AsterLabsHQ/aster-server/internal/biz/definition"
	definitionmodel "github.com/AsterLabsHQ/aster-server/internal/biz/definition/model"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	eventwriter "github.com/AsterLabsHQ/aster-server/internal/data/assembly/events"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	"github.com/AsterLabsHQ/aster-server/internal/data/definition"
	"github.com/AsterLabsHQ/aster-server/internal/data/notification"
	planningdata "github.com/AsterLabsHQ/aster-server/internal/data/planning"
	"github.com/AsterLabsHQ/aster-server/internal/data/projectevents"
	searchdata "github.com/AsterLabsHQ/aster-server/internal/data/search"
	crossspacetx "github.com/AsterLabsHQ/aster-server/internal/data/tx/crossspace"
	planningtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/planning"
	viewsdata "github.com/AsterLabsHQ/aster-server/internal/data/views"
	workitemdata "github.com/AsterLabsHQ/aster-server/internal/data/workitem"
)

func NewDefinitionRepo(tx *platformdb.TxManager, identities definition.SpacePermissionGroupMutations, hooks crossspacetx.Hooks, items *workitemdata.Service, cleanup definition.ProjectMemberWorkItemCleanup) *definition.Service {
	return NewDefinitionService(tx, identities, hooks, items, cleanup)
}

func NewDefinitionService(tx *platformdb.TxManager, identities definition.SpacePermissionGroupMutations, hooks crossspacetx.Hooks, workItems *workitemdata.Service, cleanup definition.ProjectMemberWorkItemCleanup, opts ...definition.Option) *definition.Service {
	events := eventwriter.NewWriter(hooks, projectevents.New(notification.ProjectEventWriter()))
	options := []definition.Option{
		definition.WithSpacePermissionGroupMutations(identities),
		definition.WithProjectBusinessLineAccess(func(ctx context.Context, tx *sql.Tx, actor definitionbiz.Actor, projectID string) error {
			return workitemdata.AuthorizeProjectWorkItemsReadTx(ctx, tx, definitionWorkItemActor(actor), projectID)
		}),
		definition.WithSearchWriter(searchdata.Writer()),
		definition.WithNotificationWriter(notification.Writer()),
		definition.WithViewsWriter(viewsdata.Writer()),
		definition.WithPlanningWriter(planningdata.NewDateRuleBindingsWriter(planningtx.ProjectEventWriterFunc(events.AppendPlanningEvent), workItems.Writer().RecordNodeReads)),
		definition.WithRecordNumberSeriesWriter(workitemdata.PersistRecordNumberSeriesTx),
		definition.WithRecordPresetCleaner(workitemdata.DeleteRecordPresetsForTypesTx),
		definition.WithTemplateSampleSeeder(workItems.TemplateSampleSeeder()),
		definition.WithProjectRoleDefaultCollaborator(workitemdata.ProjectRoleDefaultCollaborator()),
		definition.WithWorkflowUpgradeBatchExecutor(workItems.WorkflowUpgradeBatchExecutor()),
		definition.WithProjectEventAppender(func(ctx context.Context, tx *sql.Tx, actor definitionbiz.Actor, projectID, eventType string, resource definitionmodel.SpaceEventResource, data any) error {
			return events.AppendProjectEvent(ctx, tx, definitionWorkItemActor(actor), projectID, eventType,
				workitemmodel.ProjectEventResource{Type: resource.Type, ID: resource.ID, Revision: resource.Revision}, data)
		}),
		definition.WithProjectMemberWorkItemCleanup(cleanup),
		definition.WithCrossSpaceHooks(hooks),
	}
	return definition.NewService(tx, append(options, opts...)...)
}

func definitionWorkItemActor(actor definitionbiz.Actor) workitemmodel.Actor {
	return workitemmodel.Actor{Subject: actor.Subject, Bearer: actor.Bearer, RequestID: actor.RequestID}
}
