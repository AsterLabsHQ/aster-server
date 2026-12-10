package api

import (
	"context"
	"database/sql"

	"ones.local/backend/internal/automationkit"
	"ones.local/backend/internal/crossspacekit"
	"ones.local/backend/internal/definitionkit"
	"ones.local/backend/internal/definitionkit/configengine"
	"ones.local/backend/internal/domain/automation"
	"ones.local/backend/internal/domain/definition"
	"ones.local/backend/internal/domain/notification"
	"ones.local/backend/internal/domain/review"
	domainsearch "ones.local/backend/internal/domain/search"
	"ones.local/backend/internal/domain/workitem"
	"ones.local/backend/internal/notificationkit"
	platformdb "ones.local/backend/internal/platform/db"
	querymetrics "ones.local/backend/internal/query/metrics"
	"ones.local/backend/internal/reviewkit"
	"ones.local/backend/internal/searchkit"
	"ones.local/backend/internal/workitemkit"
)

// NewAutomationService assembles automation with workspace policy, notification
// commands, and direct domain/workitem execution for work-item mutations.
func NewAutomationService(db *sql.DB) *automation.Service {
	crossSpaceHooks := NewCrossSpaceService(db).Hooks()
	reviewWriter := review.Writer()
	searchWriter := domainsearch.Writer()
	recordFlowWriter := definition.RecordFlowWriter()
	workItems := newWorkItemPipelineService(platformdb.NewTxManager(db), crossSpaceHooks)
	workItemWriter := workItems.Writer()
	events := newProjectEvents(crossSpaceHooks)
	withWriters := func(ctx context.Context) context.Context {
		return workitemkit.WithWriter(definitionkit.WithProjectRecordFlowWriter(reviewkit.WithWriter(searchkit.WithWriter(crossspacekit.WithHooks(ctx, crossSpaceHooks), searchWriter), reviewWriter), recordFlowWriter), workItemWriter)
	}
	collaborators := automationkit.Collaborators{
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
		AppendRuleEvent: func(ctx context.Context, tx *sql.Tx, actor automationkit.Actor, projectID, eventType, ruleID string, revision int64, details map[string]any) error {
			subject, err := actor.AuthorizationSubject()
			if err != nil {
				return err
			}
			return events.AppendProjectEvent(ctx, tx, workitemkit.Actor{Subject: subject, RequestID: actor.RequestID}, projectID,
				eventType, workitemkit.ProjectEventResource{Type: "automation_rule", ID: ruleID, Revision: revision}, details)
		},
		Preview: automationkit.PreviewCollaborators{
			CheckGrant: automation.CheckAutomationRuleGrantTx,
			CheckChannel: func(ctx context.Context, tx *sql.Tx, tenantID, projectID, channelID string) error {
				_, err := notification.ProjectAutomationChannelTx(ctx, tx, tenantID, projectID, channelID, false)
				return err
			},
			CollectionAudience: func(ctx context.Context, tx *sql.Tx, caller automationkit.Actor, rule automationkit.AutomationRuleRevision, revision int64) (automationkit.CollectionPreviewAudience, error) {
				return workitem.LoadAutomationCollectionPreviewAudienceTx(ctx, tx, caller, rule, func() error {
					return definition.ValidateAutomationExecutionDefinitionTx(ctx, tx, rule.TenantID, rule.ProjectID, revision, rule.Trigger, rule.Conditions, rule.Action)
				})
			},
			LoadChannelReceipts: notification.LoadAutomationRunChannelDeliveriesTx,
		},
		Worker: automationkit.WorkerCollaborators{
			LockedProjectScopeActive: automation.LockedProjectScopeActiveTx,
			LoadExecution: func(ctx context.Context, tx *sql.Tx, rule automationkit.AutomationRuleRevision, lock bool) (context.Context, automationkit.Actor, error) {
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
			LoadNotificationChannel: func(ctx context.Context, tx *sql.Tx, input automationkit.WorkItemMutationInput) (notificationkit.ChannelDelivery, error) {
				return workitem.LoadAutomationWorkerChannelTx(ctx, tx, input, notification.ProjectAutomationChannelTx)
			},
			MetricDigestChannel: func(ctx context.Context, tx *sql.Tx, tenantID, projectID, channelID string) (notificationkit.ChannelDelivery, error) {
				return notification.ProjectAutomationChannelTx(ctx, tx, tenantID, projectID, channelID, true)
			},
		},
	}
	collaborators.Worker.TransitionWorkItem = func(ctx context.Context, tx *sql.Tx, input automationkit.WorkItemMutationInput) (string, error) {
		return workItems.TransitionAutomationWorkItemTx(withWriters(ctx), tx, input)
	}
	collaborators.Worker.UpdateWorkItemFields = func(ctx context.Context, tx *sql.Tx, input automationkit.WorkItemMutationInput) (string, error) {
		return workItems.UpdateAutomationWorkItemFieldsTx(withWriters(ctx), tx, input)
	}
	collaborators.Worker.CreateWorkItem = func(ctx context.Context, tx *sql.Tx, input automationkit.WorkItemMutationInput) (string, error) {
		return workItems.CreateAutomationWorkItemTx(withWriters(ctx), tx, input)
	}
	return automation.NewService(db, collaborators, notification.Writer())
}

func authorizeAutomationMetricDigest(ctx context.Context, tx *sql.Tx, actor automationkit.Actor, projectID string, action automationkit.AutomationAction) error {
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
