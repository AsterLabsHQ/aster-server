package project

import (
	"context"
	"database/sql"

	automationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/automation/model"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configengine"
	notificationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/notification/model"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data"
	"github.com/AsterLabsHQ/aster-server/internal/data/automation"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	"github.com/AsterLabsHQ/aster-server/internal/data/definition"
	"github.com/AsterLabsHQ/aster-server/internal/data/notification"
	"github.com/AsterLabsHQ/aster-server/internal/data/projectevents"
	querymetrics "github.com/AsterLabsHQ/aster-server/internal/data/query/metrics"
	"github.com/AsterLabsHQ/aster-server/internal/data/review"
	searchdata "github.com/AsterLabsHQ/aster-server/internal/data/search"
	automationtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/automation"
	crossspacetx "github.com/AsterLabsHQ/aster-server/internal/data/tx/crossspace"
	definitiontx "github.com/AsterLabsHQ/aster-server/internal/data/tx/definition"
	reviewtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/review"
	searchtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/search"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
	"github.com/AsterLabsHQ/aster-server/internal/data/workitem"
)

// NewAutomationService assembles automation with workspace policy, notification
// commands, and the work-item writer.
func NewAutomationService(db *sql.DB) *automation.Service {
	hooks := data.NewCrossSpaceService(db).Hooks()
	return NewAutomationRepo(db, hooks, data.NewWorkItemService(platformdb.NewTxManager(db), hooks))
}

// NewAutomationRepo reuses the injected command pipeline and event hooks.
func NewAutomationRepo(db *sql.DB, crossSpaceHooks crossspacetx.Hooks, workItems *workitem.Service) *automation.Service {
	reviewWriter := review.Writer()
	searchWriter := searchdata.Writer()
	recordFlowWriter := definition.RecordFlowWriter()
	workItemWriter := workItems.Writer()
	events := projectevents.NewWriter(crossSpaceHooks, notification.Writer())
	withWriters := func(ctx context.Context) context.Context {
		return workitemtx.WithWriter(definitiontx.WithProjectRecordFlowWriter(reviewtx.WithWriter(searchtx.WithWriter(crossspacetx.WithHooks(ctx, crossSpaceHooks), searchWriter), reviewWriter), recordFlowWriter), workItemWriter)
	}
	collaborators := automationtx.Collaborators{
		AuthorizeConfiguration: definition.AuthorizeAutomationConfigurationTx,
		LoadProjectTemplates:   definition.LoadAutomationTemplatesTx,
		ListExecutors:          automation.ListAutomationExecutorsTx,
		LockExecutorGrant:      automation.LockAutomationExecutorGrantTx,
		LockExistingRuleGrant:  automation.LockAutomationRuleGrantTx,
		ValidateDefinition:     definition.ValidateAutomationDefinitionTx,
		AuthorizeMetricDigest:  authorizeAutomationMetricDigest,
		LockProjectNotificationChannel: func(ctx context.Context, tx *sql.Tx, tenantID, projectID, channelID string) error {
			_, err := notification.ProjectAutomationChannelTx(ctx, tx, tenantID, projectID, channelID, true)
			return err
		},
		AppendRuleEvent: func(ctx context.Context, tx *sql.Tx, actor automationmodel.Actor, projectID, eventType, ruleID string, revision int64, details map[string]any) error {
			subject, err := actor.AuthorizationSubject()
			if err != nil {
				return err
			}
			return events.AppendProjectEvent(ctx, tx, workitemmodel.Actor{Subject: subject, RequestID: actor.RequestID}, projectID,
				eventType, workitemmodel.ProjectEventResource{Type: "automation_rule", ID: ruleID, Revision: revision}, details)
		},
		Preview: automationtx.PreviewCollaborators{
			CheckGrant: automation.CheckAutomationRuleGrantTx,
			CheckChannel: func(ctx context.Context, tx *sql.Tx, tenantID, projectID, channelID string) error {
				_, err := notification.ProjectAutomationChannelTx(ctx, tx, tenantID, projectID, channelID, false)
				return err
			},
			CollectionAudience: func(ctx context.Context, tx *sql.Tx, caller automationmodel.Actor, rule automationtx.AutomationRuleRevision, revision int64) (automationmodel.CollectionPreviewAudience, error) {
				return workitem.LoadAutomationCollectionPreviewAudienceTx(ctx, tx, caller, rule, func() error {
					return definition.ValidateAutomationExecutionDefinitionTx(ctx, tx, rule.TenantID, rule.ProjectID, revision, rule.Trigger, rule.Conditions, rule.Action)
				})
			},
			LoadChannelReceipts: notification.LoadAutomationRunChannelDeliveriesTx,
		},
		Worker: automationtx.WorkerCollaborators{
			LockedProjectScopeActive: automation.LockedProjectScopeActiveTx,
			LoadExecution: func(ctx context.Context, tx *sql.Tx, rule automationtx.AutomationRuleRevision, lock bool) (context.Context, automationmodel.Actor, error) {
				scoped, actor, err := automation.LoadAutomationRuleExecutionTx(ctx, tx, rule, lock)
				if err != nil {
					return scoped, actor, err
				}
				return withWriters(scoped), actor, nil
			},
			LoadSource:                   workitem.LoadAutomationWorkerSourceTx,
			ValidateExecutionDefinition:  definition.ValidateAutomationExecutionDefinitionTx,
			ValidateRecurrenceConditions: definition.ValidateAutomationRecurrenceConditionsTx,
			ValidateMetricDigest:         configengine.ValidateMetricDigestAutomation,
			LoadNotificationRecipients:   workitem.LoadAutomationWorkerRecipientsTx,
			LoadNotificationChannel: func(ctx context.Context, tx *sql.Tx, input automationtx.WorkItemMutationInput) (notificationmodel.ChannelDelivery, error) {
				return workitem.LoadAutomationWorkerChannelTx(ctx, tx, input, notification.ProjectAutomationChannelTx)
			},
			MetricDigestChannel: func(ctx context.Context, tx *sql.Tx, tenantID, projectID, channelID string) (notificationmodel.ChannelDelivery, error) {
				return notification.ProjectAutomationChannelTx(ctx, tx, tenantID, projectID, channelID, true)
			},
		},
	}
	collaborators.Worker.TransitionWorkItem = func(ctx context.Context, tx *sql.Tx, input automationtx.WorkItemMutationInput) (string, error) {
		return workItems.TransitionAutomationWorkItemTx(withWriters(ctx), tx, input)
	}
	collaborators.Worker.UpdateWorkItemFields = func(ctx context.Context, tx *sql.Tx, input automationtx.WorkItemMutationInput) (string, error) {
		return workItems.UpdateAutomationWorkItemFieldsTx(withWriters(ctx), tx, input)
	}
	collaborators.Worker.CreateWorkItem = func(ctx context.Context, tx *sql.Tx, input automationtx.WorkItemMutationInput) (string, error) {
		return workItems.CreateAutomationWorkItemTx(withWriters(ctx), tx, input)
	}
	return automation.NewService(db, collaborators, notification.Writer())
}

func authorizeAutomationMetricDigest(ctx context.Context, tx *sql.Tx, actor automationmodel.Actor, projectID string, action automationmodel.AutomationAction) error {
	subject, err := actor.AuthorizationSubject()
	if err != nil {
		return err
	}
	for _, chart := range action.Charts {
		if err := querymetrics.AuthorizeMetricDigestChartTx(ctx, tx, subject, chart, action.ChannelID != ""); err != nil {
			return err
		}
	}
	return notification.RequireMetricDigestMembersTx(ctx, tx, actor.TenantID, projectID, action.MemberIDs)
}
