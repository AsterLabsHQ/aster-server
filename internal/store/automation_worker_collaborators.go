package store

import (
	"context"
	"database/sql"

	"ones.local/backend/internal/automationkit"
	"ones.local/backend/internal/crossspacekit"
	"ones.local/backend/internal/definitionkit"
	"ones.local/backend/internal/definitionkit/configengine"
	"ones.local/backend/internal/notificationkit"
	"ones.local/backend/internal/reviewkit"
	"ones.local/backend/internal/searchkit"
	"ones.local/backend/internal/workitemkit"
)

func automationWorkerCollaborators(crossSpace crossspacekit.Hooks, reviewWriter reviewkit.Writer, searchWriter searchkit.Writer, recordFlowWriter definitionkit.ProjectRecordFlowWriter, workItemWriter workitemkit.Writer) automationkit.WorkerCollaborators {
	return automationkit.WorkerCollaborators{
		LockedProjectScopeActive: lockedProjectScopeActive,
		LoadExecution: func(ctx context.Context, tx *sql.Tx, rule automationkit.AutomationRuleRevision, lock bool) (context.Context, automationkit.Actor, error) {
			scoped, principal, err := loadAutomationRuleExecution(ctx, tx, rule, lock)
			if err == nil {
				scoped = workitemkit.WithWriter(definitionkit.WithProjectRecordFlowWriter(reviewkit.WithWriter(searchkit.WithWriter(crossspacekit.WithHooks(scoped, crossSpace), searchWriter), reviewWriter), recordFlowWriter), workItemWriter)
			}
			return scoped, automationContractActor(principal), err
		},
		LoadSource:                   loadAutomationWorkerSource,
		ValidateExecutionDefinition:  validateAutomationExecutionDefinition,
		ValidateRecurrenceConditions: validateAutomationRecurrenceConditionsTx,
		ValidateMetricDigest:         configengine.ValidateMetricDigestAutomation,
		LoadNotificationRecipients:   loadAutomationWorkerRecipients,
		LoadNotificationChannel:      loadAutomationWorkerChannel,
		MetricDigestChannel:          metricDigestChannel,
	}
}

func loadAutomationWorkerSource(ctx context.Context, tx *sql.Tx, actor automationkit.Actor, rule automationRuleRevision, sourceID string) (automationkit.WorkerSource, error) {
	if !ValidWorkItemID(sourceID) {
		return automationkit.WorkerSource{}, invisibleRecord()
	}
	principal := principalFromAutomationActor(actor)
	access, err := loadRecordAccess(ctx, tx, principal, rule.ProjectID)
	if err != nil {
		return automationkit.WorkerSource{}, err
	}
	if err := access.requireVisible(ctx, sourceID); err != nil {
		return automationkit.WorkerSource{}, err
	}
	source, err := findRecord(ctx, tx, actor.TenantID, rule.ProjectID, sourceID)
	if err != nil {
		return automationkit.WorkerSource{}, err
	}
	return automationWorkerSource(source), nil
}

func automationWorkerSource(source Record) automationkit.WorkerSource {
	item := automationkit.WorkerSource{
		ID: source.ID, TypeID: source.TypeID, WorkflowID: source.WorkflowID, Status: source.Status,
		Revision: source.Revision, RecoveredRevision: source.recoveredRevision, ArchivedAt: source.ArchivedAt, HasNodeFlow: source.HasNodeFlow,
	}
	if source.Workflow != nil {
		item.StatusCategory = workitemkit.WorkflowStatusCategory(source.Workflow.Statuses, source.Status)
	}
	return item
}

func validateAutomationRecurrenceConditionsTx(ctx context.Context, tx *sql.Tx, tenantID, projectID, typeID string, conditions []automationkit.AutomationCondition) error {
	types, err := loadProjectTypes(ctx, tx, tenantID, projectID)
	if err != nil {
		return err
	}
	kind := indexBy(types, func(kind Type) string { return kind.ID })[typeID]
	return configengine.ValidateAutomationRecurrenceConditions(kind, conditions)
}

func loadAutomationActionWorkItem(ctx context.Context, tx *sql.Tx, input automationkit.WorkItemMutationInput) (recordAccess, Record, error) {
	actor := principalFromAutomationActor(input.Actor)
	access, err := loadRecordAccess(ctx, tx, actor, input.ProjectID)
	if err != nil {
		return recordAccess{}, Record{}, err
	}
	source, err := findRecord(ctx, tx, actor.TenantID, input.ProjectID, input.SourceID)
	return access, source, err
}

func loadAutomationWorkerRecipients(ctx context.Context, tx *sql.Tx, input automationkit.WorkItemMutationInput,
	origin automationkit.NotificationNodeOrigin,
) (automationkit.NotificationRecipients, error) {
	access, source, err := loadAutomationActionWorkItem(ctx, tx, input)
	if err != nil {
		return automationkit.NotificationRecipients{}, err
	}
	if err := access.requireRecordVisibility(ctx, source.ID, true); err != nil {
		return automationkit.NotificationRecipients{}, err
	}
	plans, err := resolveAutomationNotificationRecipients(ctx, access, []Record{source}, input.Action,
		automationNotificationNodeOrigin{trigger: origin.Trigger, eventID: origin.EventID, nodeID: origin.NodeID, workflowID: origin.WorkflowID, attempt: origin.Attempt})
	if err != nil {
		return automationkit.NotificationRecipients{}, err
	}
	plan := plans[source.ID]
	if !input.DryRun && len(plan.recipients) != 0 {
		if _, err := requireAutomationAction(ctx, access, source, automationSendNotification, false); err != nil {
			return automationkit.NotificationRecipients{}, err
		}
	}
	return automationkit.NotificationRecipients{Members: plan.recipients, Resolution: plan.resolution}, nil
}

func loadAutomationWorkerChannel(ctx context.Context, tx *sql.Tx, input automationkit.WorkItemMutationInput) (notificationkit.ChannelDelivery, error) {
	access, source, err := loadAutomationActionWorkItem(ctx, tx, input)
	if err != nil {
		return notificationkit.ChannelDelivery{}, err
	}
	command, err := requireAutomationAction(ctx, access, source, automationSendChannelMessage, input.DryRun)
	if err != nil || command.Action.ChannelID != input.Action.ChannelID {
		return notificationkit.ChannelDelivery{}, automationAuthorityUnavailable()
	}
	reference, err := requireProjectNotificationChannel(ctx, tx, access.actor.TenantID, access.projectID, input.Action.ChannelID, !input.DryRun)
	if err != nil {
		return notificationkit.ChannelDelivery{}, err
	}
	if err := access.requireRecordVisibility(ctx, source.ID, true); err != nil {
		return notificationkit.ChannelDelivery{}, err
	}
	return notificationkit.ChannelDelivery{
		SpaceID: reference.spaceID, ChannelID: input.Action.ChannelID, ChannelKind: reference.kind, Generation: reference.generation,
	}, nil
}
