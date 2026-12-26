package project

import (
	"context"
	"database/sql"

	automationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/automation/model"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configengine"
	notificationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/notification/model"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	eventwriter "github.com/AsterLabsHQ/aster-server/internal/data/assembly/events"
	"github.com/AsterLabsHQ/aster-server/internal/data/automation"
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

// AutomationMode distinguishes HTTP rule previews from worker execution.
type AutomationMode bool

const (
	AutomationHTTP      AutomationMode = false
	AutomationExecution AutomationMode = true
)

// PreviewAutomationRule uses the same validation as execution, including
// transition, field update and creation checks. HTTP must never apply them.
func (mode AutomationMode) action(withWriters func(context.Context) context.Context, run automationtx.WorkItemMutation) automationtx.WorkItemMutation {
	return func(ctx context.Context, tx *sql.Tx, input automationtx.WorkItemMutationInput) (string, error) {
		if mode == AutomationHTTP && !input.DryRun {
			return "", automationmodel.AuthorityUnavailable()
		}
		return run(withWriters(ctx), tx, input)
	}
}

func NewAutomationRepo(db *sql.DB, crossSpaceHooks crossspacetx.Hooks, workItems *workitem.Service, mode AutomationMode) *automation.Service {
	events := eventwriter.NewWriter(crossSpaceHooks, projectevents.New(notification.ProjectEventWriter()))
	collaborators := automationtx.Collaborators{
		AuthorizeConfiguration: definition.AuthorizeAutomationConfigurationTx,
		LoadProjectTemplates:   definition.LoadAutomationTemplatesTx,
		ListExecutors:          automation.ListAutomationExecutorsTx,
		LockExecutorGrant:      automation.LockAutomationExecutorGrantTx,
		RequireAssignees:       workitem.RequireAutomationAssigneesTx,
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
					return definition.ValidateAutomationExecutionDefinitionTx(ctx, tx, rule.TenantID, rule.ProjectID, revision, rule.Trigger, rule.EffectiveConditionMatch(), rule.Conditions, rule.EffectiveActions())
				})
			},
			LoadChannelReceipts: notification.LoadAutomationRunChannelDeliveriesTx,
		},
	}
	reviewWriter := review.Writer()
	searchWriter := searchdata.Writer()
	recordFlowWriter := definition.RecordFlowWriter()
	workItemWriter := workItems.Writer()
	withWriters := func(ctx context.Context) context.Context {
		return workitemtx.WithWriter(definitiontx.WithProjectRecordFlowWriter(reviewtx.WithWriter(searchtx.WithWriter(crossspacetx.WithHooks(ctx, crossSpaceHooks), searchWriter), reviewWriter), recordFlowWriter), workItemWriter)
	}
	collaborators.Worker = automationtx.WorkerCollaborators{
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
		ExpandConditionOptions:       definition.ExpandAutomationConditionOptionsTx,
		LoadNotificationRecipients:   workitem.LoadAutomationWorkerRecipientsTx,
		LoadNotificationChannel: func(ctx context.Context, tx *sql.Tx, input automationtx.WorkItemMutationInput) (notificationmodel.ChannelDelivery, error) {
			return workitem.LoadAutomationWorkerChannelTx(ctx, tx, input, notification.ProjectAutomationChannelTx)
		},
		TransitionWorkItem:   mode.action(withWriters, workItems.TransitionAutomationWorkItemTx),
		UpdateWorkItemFields: mode.action(withWriters, workItems.UpdateAutomationWorkItemFieldsTx),
		UpdateWorkItemDates:  mode.action(withWriters, workItems.UpdateAutomationWorkItemDatesTx),
		AssignWorkItem:       mode.action(withWriters, workItems.AssignAutomationWorkItemTx),
		CreateWorkItem:       mode.action(withWriters, workItems.CreateAutomationWorkItemTx),
	}
	if mode == AutomationHTTP {
		return automation.NewService(db, collaborators, notification.RuleWriter())
	}
	collaborators.Worker.LockedProjectScopeActive = automation.LockedProjectScopeActiveTx
	collaborators.Worker.ValidateMetricDigest = configengine.ValidateMetricDigestAutomation
	collaborators.Worker.MetricDigestChannel = func(ctx context.Context, tx *sql.Tx, tenantID, projectID, channelID string) (notificationmodel.ChannelDelivery, error) {
		return notification.ProjectAutomationChannelTx(ctx, tx, tenantID, projectID, channelID, true)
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
