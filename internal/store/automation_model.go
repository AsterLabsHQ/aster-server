package store

import (
	"context"
	"database/sql"

	"ones.local/backend/internal/automationkit"
	"ones.local/backend/internal/definitionkit/configengine"
)

const (
	automationDeadlineEventType        = configengine.AutomationDeadlineEventType
	automationDeadlinePlannedDueDate   = configengine.AutomationDeadlinePlannedDueDate
	automationDeadlineDateField        = configengine.AutomationDeadlineDateField
	automationDeadlineNodePlannedStart = configengine.AutomationDeadlineNodePlannedStart
	automationDeadlineNodePlannedDue   = configengine.AutomationDeadlineNodePlannedDue
	automationDwellEventType           = configengine.AutomationDwellEventType
	automationDwellStatus              = configengine.AutomationDwellStatus
	automationDwellNode                = configengine.AutomationDwellNode
	automationCollectionEventType      = configengine.AutomationCollectionEventType
	automationRecurringScheduledEvent  = configengine.AutomationRecurringScheduledEvent
	automationCollectionDay            = configengine.AutomationCollectionDay
	automationCollectionWeek           = configengine.AutomationCollectionWeek
	automationCollectionMonth          = configengine.AutomationCollectionMonth
	automationTransitionStatus         = configengine.AutomationTransitionStatus
	automationSendChannelMessage       = configengine.AutomationSendChannelMessage
	automationSendMetricDigest         = configengine.AutomationSendMetricDigest
)

type AutomationTrigger = automationkit.AutomationTrigger

type AutomationDeadline = automationkit.AutomationDeadline

type AutomationDeadlineRecurrence = automationkit.AutomationDeadlineRecurrence

type AutomationDwell = automationkit.AutomationDwell

type AutomationCollectionSchedule = automationkit.AutomationCollectionSchedule

type AutomationSchedule = automationkit.AutomationSchedule

type AutomationCondition = automationkit.AutomationCondition

type AutomationAction = automationkit.AutomationAction

type AutomationRuleInput = automationkit.AutomationRuleInput

type AutomationRule = automationkit.AutomationRule

type automationRuleRevision = automationkit.AutomationRuleRevision

func validateAutomationDefinition(ctx context.Context, tx *sql.Tx, tenantID, projectID string, configRevision int64,
	trigger AutomationTrigger, conditions []AutomationCondition, action AutomationAction,
) error {
	return validateAutomationDefinitionFor(ctx, tx, tenantID, projectID, configRevision, trigger, conditions, action, false)
}

func validateAutomationExecutionDefinition(ctx context.Context, tx *sql.Tx, tenantID, projectID string, configRevision int64,
	trigger AutomationTrigger, conditions []AutomationCondition, action AutomationAction,
) error {
	return validateAutomationDefinitionFor(ctx, tx, tenantID, projectID, configRevision, trigger, conditions, action, true)
}

func validateAutomationDefinitionFor(ctx context.Context, tx *sql.Tx, tenantID, projectID string, configRevision int64,
	trigger AutomationTrigger, conditions []AutomationCondition, action AutomationAction, executing bool,
) error {
	if err := configengine.ValidateAutomationTriggerShape(trigger, conditions, action); err != nil {
		return err
	}
	if trigger.EventType == automationRecurringScheduledEvent {
		return nil
	}
	types, err := loadProjectTypes(ctx, tx, tenantID, projectID)
	if err != nil {
		return err
	}
	// Scheduled node, dwell and collection queries use the pinned workflow.
	// Node recipients also recheck the pinned source when resolving the event.
	checkWorkflow := !executing || (!automationkit.IsNodeDeadline(trigger) && trigger.EventType != automationDwellEventType &&
		trigger.EventType != automationCollectionEventType &&
		!(action.Kind == automationSendNotification && action.IncludesRecipient(automationNotificationTriggerNodeAssignees)))
	var definition *ProjectDefinition
	if action.Kind == "create_record" || (!executing && action.Kind == automationTransitionStatus) ||
		(action.Kind == automationSendNotification && action.IncludesRecipient(automationNotificationRoles)) || (checkWorkflow &&
		(trigger.StatusID != "" || trigger.NodeID != "" || trigger.NodeIDs != nil || trigger.WorkflowID != "" ||
			collectionFiltersNeedWorkflows(trigger.Collection))) {
		loaded, err := loadProjectDefinition(ctx, tx, tenantID, projectID, configRevision)
		if err != nil {
			return err
		}
		definition = &loaded
	}
	kinds := indexBy(types, func(kind Type) string { return kind.ID })
	if !executing {
		return configengine.ValidateAutomationReferences(kinds, definition, trigger, conditions, action)
	}
	return configengine.ValidateAutomationReferencesWithWorkflowCheck(kinds, definition, trigger, conditions, action, checkWorkflow)
}
