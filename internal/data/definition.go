package data

import (
	"context"
	"database/sql"

	definitionbiz "github.com/AsterLabsHQ/aster-server/internal/biz/definition"
	definitionmodel "github.com/AsterLabsHQ/aster-server/internal/biz/definition/model"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	"github.com/AsterLabsHQ/aster-server/internal/data/definition"
	notificationdata "github.com/AsterLabsHQ/aster-server/internal/data/notification"
	planningdata "github.com/AsterLabsHQ/aster-server/internal/data/planning"
	searchdata "github.com/AsterLabsHQ/aster-server/internal/data/search"
	crossspacetx "github.com/AsterLabsHQ/aster-server/internal/data/tx/crossspace"
	notificationtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/notification"
	planningtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/planning"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
	viewsdata "github.com/AsterLabsHQ/aster-server/internal/data/views"
	workitemdata "github.com/AsterLabsHQ/aster-server/internal/data/workitem"
)

// NewDefinitionService wires definition commands to transaction-bound domain collaborators.
func NewDefinitionService(tx *platformdb.TxManager, identities definition.SpacePermissionGroupMutations, hooks crossspacetx.Hooks, opts ...definition.Option) *definition.Service {
	return newDefinitionService(tx, identities, hooks, newWorkItemPipelineService(tx, hooks), NewProjectMemberCleanup(hooks), opts...)
}

func newDefinitionService(tx *platformdb.TxManager, identities definition.SpacePermissionGroupMutations, hooks crossspacetx.Hooks, workItems *workitemdata.Service, cleanup definition.ProjectMemberWorkItemCleanup, opts ...definition.Option) *definition.Service {
	events := newProjectEvents(hooks)
	options := []definition.Option{
		definition.WithSpacePermissionGroupMutations(identities),
		definition.WithProjectBusinessLineAccess(func(ctx context.Context, tx *sql.Tx, actor definitionbiz.Actor, projectID string) error {
			return workitemdata.AuthorizeProjectWorkItemsReadTx(ctx, tx, definitionWorkItemActor(actor), projectID)
		}),
		definition.WithSearchWriter(searchdata.Writer()),
		definition.WithNotificationWriter(notificationdata.Writer()),
		definition.WithViewsWriter(viewsdata.Writer()),
		definition.WithPlanningWriter(planningdata.NewDateRuleBindingsWriter(planningtx.ProjectEventWriterFunc(events.AppendPlanningEvent), workItems.Writer().RecordNodeReads)),
		definition.WithRecordNumberSeriesWriter(workitemdata.PersistRecordNumberSeriesTx),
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

type definitionProjectMemberCleanup struct {
	events workitemtx.ProjectEventWriter
}

func (c definitionProjectMemberCleanup) ClearInactiveMemberAssignments(ctx context.Context, tx *sql.Tx, actor definitionbiz.Actor, projectID, memberID string) error {
	return workitemdata.ClearInactiveMemberAssignmentsTx(ctx, tx, c.events, definitionWorkItemActor(actor), projectID, memberID)
}

func (c definitionProjectMemberCleanup) ClearMemberRecordRoles(ctx context.Context, tx *sql.Tx, actor definitionbiz.Actor, projectID, memberID string) error {
	return workitemdata.ClearMemberRecordRolesTx(ctx, tx, c.events, definitionWorkItemActor(actor), projectID, memberID)
}

func (c definitionProjectMemberCleanup) ClearMemberNodeAssignees(ctx context.Context, tx *sql.Tx, actor definitionbiz.Actor, projectID, memberID string) error {
	return workitemdata.ClearMemberNodeAssigneesTx(ctx, tx, c.events, definitionWorkItemActor(actor), projectID, memberID)
}

func (c definitionProjectMemberCleanup) InvalidateMemberNodeVotes(ctx context.Context, tx *sql.Tx, actor definitionbiz.Actor, projectID, memberID string) error {
	ctx = notificationtx.WithWriter(ctx, notificationdata.Writer())
	return workitemdata.InvalidateMemberNodeVotesTx(ctx, tx, c.events, planningdata.NodeStartWriter(), definitionWorkItemActor(actor), projectID, memberID)
}

func (c definitionProjectMemberCleanup) ClearProjectRoleDefaultMember(ctx context.Context, tx *sql.Tx, tenantID, projectID, memberID string) error {
	return workitemdata.ClearProjectRoleDefaultMemberTx(ctx, tx, tenantID, projectID, memberID)
}
