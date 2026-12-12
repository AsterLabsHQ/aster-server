package api

import (
	"context"
	"database/sql"

	querymetrics "ones.local/backend/internal/app/query/metrics"
	"ones.local/backend/internal/contracts/automationcontract"
	"ones.local/backend/internal/contracts/crossspacecontract"
	"ones.local/backend/internal/contracts/definitioncontract"
	"ones.local/backend/internal/contracts/notificationcontract"
	"ones.local/backend/internal/contracts/reviewcontract"
	"ones.local/backend/internal/contracts/searchcontract"
	"ones.local/backend/internal/contracts/workitemcontract"
	"ones.local/backend/internal/domain/automation"
	"ones.local/backend/internal/domain/definition"
	"ones.local/backend/internal/domain/notification"
	"ones.local/backend/internal/domain/review"
	domainsearch "ones.local/backend/internal/domain/search"
	"ones.local/backend/internal/domain/workitem"
	"ones.local/backend/internal/kernel/configengine"
	platformdb "ones.local/backend/internal/platform/db"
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
		return workitemcontract.WithWriter(definitioncontract.WithProjectRecordFlowWriter(reviewcontract.WithWriter(searchcontract.WithWriter(crossspacecontract.WithHooks(ctx, crossSpaceHooks), searchWriter), reviewWriter), recordFlowWriter), workItemWriter)
	}
	collaborators := automationcontract.Collaborators{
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
		AppendRuleEvent: func(ctx context.Context, tx *sql.Tx, actor automationcontract.Actor, projectID, eventType, ruleID string, revision int64, details map[string]any) error {
			subject, err := actor.AuthorizationSubject()
			if err != nil {
				return err
			}
			return events.AppendProjectEvent(ctx, tx, workitemcontract.Actor{Subject: subject, RequestID: actor.RequestID}, projectID,
				eventType, workitemcontract.ProjectEventResource{Type: "automation_rule", ID: ruleID, Revision: revision}, details)
		},
		Preview: automationcontract.PreviewCollaborators{
			CheckGrant: automation.CheckAutomationRuleGrantTx,
			CheckChannel: func(ctx context.Context, tx *sql.Tx, tenantID, projectID, channelID string) error {
				_, err := notification.ProjectAutomationChannelTx(ctx, tx, tenantID, projectID, channelID, false)
				return err
			},
			CollectionAudience: func(ctx context.Context, tx *sql.Tx, caller automationcontract.Actor, rule automationcontract.AutomationRuleRevision, revision int64) (automationcontract.CollectionPreviewAudience, error) {
				return workitem.LoadAutomationCollectionPreviewAudienceTx(ctx, tx, caller, rule, func() error {
					return definition.ValidateAutomationExecutionDefinitionTx(ctx, tx, rule.TenantID, rule.ProjectID, revision, rule.Trigger, rule.Conditions, rule.Action)
				})
			},
			LoadChannelReceipts: notification.LoadAutomationRunChannelDeliveriesTx,
		},
		Worker: automationcontract.WorkerCollaborators{
			LockedProjectScopeActive: automation.LockedProjectScopeActiveTx,
			LoadExecution: func(ctx context.Context, tx *sql.Tx, rule automationcontract.AutomationRuleRevision, lock bool) (context.Context, automationcontract.Actor, error) {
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
			LoadNotificationChannel: func(ctx context.Context, tx *sql.Tx, input automationcontract.WorkItemMutationInput) (notificationcontract.ChannelDelivery, error) {
				return workitem.LoadAutomationWorkerChannelTx(ctx, tx, input, notification.ProjectAutomationChannelTx)
			},
			MetricDigestChannel: func(ctx context.Context, tx *sql.Tx, tenantID, projectID, channelID string) (notificationcontract.ChannelDelivery, error) {
				return notification.ProjectAutomationChannelTx(ctx, tx, tenantID, projectID, channelID, true)
			},
		},
	}
	collaborators.Worker.TransitionWorkItem = func(ctx context.Context, tx *sql.Tx, input automationcontract.WorkItemMutationInput) (string, error) {
		return workItems.TransitionAutomationWorkItemTx(withWriters(ctx), tx, input)
	}
	collaborators.Worker.UpdateWorkItemFields = func(ctx context.Context, tx *sql.Tx, input automationcontract.WorkItemMutationInput) (string, error) {
		return workItems.UpdateAutomationWorkItemFieldsTx(withWriters(ctx), tx, input)
	}
	collaborators.Worker.CreateWorkItem = func(ctx context.Context, tx *sql.Tx, input automationcontract.WorkItemMutationInput) (string, error) {
		return workItems.CreateAutomationWorkItemTx(withWriters(ctx), tx, input)
	}
	return automation.NewService(db, collaborators, notification.Writer())
}

func authorizeAutomationMetricDigest(ctx context.Context, tx *sql.Tx, actor automationcontract.Actor, projectID string, action automationcontract.AutomationAction) error {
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
