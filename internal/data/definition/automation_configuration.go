package definition

import (
	"context"
	"database/sql"
	"slices"

	automationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/automation/model"
	definitionbiz "github.com/AsterLabsHQ/aster-server/internal/biz/definition"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configengine"
)

func AuthorizeAutomationConfigurationTx(ctx context.Context, tx *sql.Tx, actor automationmodel.Actor, projectID string, write bool) (int64, error) {
	if write && actor.IsApplication() {
		return 0, applicationOperationForbidden()
	}
	subject, err := actor.AuthorizationSubject()
	if err != nil {
		return 0, missing("project_not_found", "项目不存在或无法访问")
	}
	caller := definitionbiz.Actor{Subject: subject, RequestID: actor.RequestID}
	if !write {
		return requireConfigAdmin(ctx, tx, caller, projectID, false)
	}
	scope, err := projectAuthorizationContext(tx, caller, projectID, "automation_rule.manage")
	if err != nil {
		return 0, err
	}
	return requireConfigAdmin(ctx, scope.Transaction(), caller, scope.ProjectID(), true)
}

func LoadAutomationTemplatesTx(ctx context.Context, tx *sql.Tx, tenantID, projectID string, revision int64) ([]automationmodel.AutomationTemplate, error) {
	config, err := readConfig(ctx, tx, tenantID, projectID, revision)
	return config.AutomationTemplates, err
}

func ValidateAutomationDefinitionTx(ctx context.Context, tx *sql.Tx, tenantID, projectID string, revision int64,
	trigger automationmodel.AutomationTrigger, conditions []automationmodel.AutomationCondition, action automationmodel.AutomationAction,
) error {
	return validateAutomationDefinition(ctx, tx, tenantID, projectID, revision, trigger, conditions, action, false)
}

func ValidateAutomationExecutionDefinitionTx(ctx context.Context, tx *sql.Tx, tenantID, projectID string, revision int64,
	trigger automationmodel.AutomationTrigger, conditions []automationmodel.AutomationCondition, action automationmodel.AutomationAction,
) error {
	return validateAutomationDefinition(ctx, tx, tenantID, projectID, revision, trigger, conditions, action, true)
}

func validateAutomationDefinition(ctx context.Context, tx *sql.Tx, tenantID, projectID string, revision int64,
	trigger automationmodel.AutomationTrigger, conditions []automationmodel.AutomationCondition, action automationmodel.AutomationAction, executing bool,
) error {
	if err := configengine.ValidateAutomationTriggerShape(trigger, conditions, action); err != nil {
		return err
	}
	if trigger.EventType == configengine.AutomationRecurringScheduledEvent {
		return nil
	}
	types, err := loadProjectTypes(ctx, tx, tenantID, projectID)
	if err != nil {
		return err
	}
	// Scheduled node, dwell and collection queries check the pinned workflow.
	// Node recipients also recheck the pinned source when resolving the event.
	checkWorkflow := !executing || (!automationmodel.IsNodeDeadline(trigger) && trigger.EventType != configengine.AutomationDwellEventType &&
		trigger.EventType != configengine.AutomationCollectionEventType &&
		!(action.Kind == configengine.AutomationSendNotification && action.IncludesRecipient(configengine.AutomationNotificationTriggerNodeAssignees)))
	var definition *definitionbiz.ProjectDefinition
	if action.Kind == "create_record" || (!executing && action.Kind == configengine.AutomationTransitionStatus) ||
		(action.Kind == configengine.AutomationSendNotification && action.IncludesRecipient(configengine.AutomationNotificationRoles)) || (checkWorkflow &&
		(trigger.StatusID != "" || trigger.NodeID != "" || trigger.NodeIDs != nil || trigger.WorkflowID != "" ||
			(trigger.Collection != nil && slices.ContainsFunc(trigger.Collection.Filters, configengine.AutomationCollectionFilterNeedsWorkflow)))) {
		loaded, err := loadProjectDefinition(ctx, tx, tenantID, projectID, revision)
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

func ValidateAutomationRecurrenceConditionsTx(ctx context.Context, tx *sql.Tx, tenantID, projectID, typeID string, conditions []automationmodel.AutomationCondition) error {
	types, err := loadProjectTypes(ctx, tx, tenantID, projectID)
	if err != nil {
		return err
	}
	kind := indexBy(types, func(kind Type) string { return kind.ID })[typeID]
	return configengine.ValidateAutomationRecurrenceConditions(kind, conditions)
}
