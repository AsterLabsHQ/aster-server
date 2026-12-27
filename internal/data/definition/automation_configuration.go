package definition

import (
	"context"
	"database/sql"
	"encoding/json"
	"slices"

	automationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/automation/model"
	definitionbiz "github.com/AsterLabsHQ/aster-server/internal/biz/definition"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configengine"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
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
	trigger automationmodel.AutomationTrigger, conditionMatch string, conditions []automationmodel.AutomationCondition, actions []automationmodel.AutomationAction,
) error {
	return validateAutomationDefinition(ctx, tx, tenantID, projectID, revision, trigger, conditionMatch, conditions, actions, false)
}

func ValidateAutomationExecutionDefinitionTx(ctx context.Context, tx *sql.Tx, tenantID, projectID string, revision int64,
	trigger automationmodel.AutomationTrigger, conditionMatch string, conditions []automationmodel.AutomationCondition, actions []automationmodel.AutomationAction,
) error {
	return validateAutomationDefinition(ctx, tx, tenantID, projectID, revision, trigger, conditionMatch, conditions, actions, true)
}

func validateAutomationDefinition(ctx context.Context, tx *sql.Tx, tenantID, projectID string, revision int64,
	trigger automationmodel.AutomationTrigger, conditionMatch string, conditions []automationmodel.AutomationCondition, actions []automationmodel.AutomationAction, executing bool,
) error {
	if err := configengine.ValidateAutomationRuleShape(trigger, conditionMatch, conditions, actions); err != nil {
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
		!configengine.AutomationActionsIncludeTriggerNodeRecipients(actions))
	var definition *definitionbiz.ProjectDefinition
	if configengine.AutomationActionsNeedDefinition(actions, executing) || (checkWorkflow &&
		(trigger.StatusID != "" || trigger.NodeID != "" || trigger.NodeIDs != nil || trigger.WorkflowID != "" ||
			configengine.AutomationConditionsNeedWorkflow(conditions) ||
			(trigger.Deadline != nil && trigger.Deadline.Recurrence != nil && configengine.AutomationConditionsNeedWorkflow(trigger.Deadline.Recurrence.StopWhen)) ||
			(trigger.Collection != nil && slices.ContainsFunc(trigger.Collection.Filters, configengine.AutomationCollectionFilterNeedsWorkflow)))) {
		loaded, err := loadProjectDefinition(ctx, tx, tenantID, projectID, revision)
		if err != nil {
			return err
		}
		definition = &loaded
	}
	kinds := indexBy(types, func(kind Type) string { return kind.ID })
	if !executing {
		return configengine.ValidateAutomationRuleReferences(kinds, definition, trigger, conditionMatch, conditions, actions)
	}
	return configengine.ValidateAutomationRuleReferencesWithWorkflowCheck(kinds, definition, trigger, conditionMatch, conditions, actions, checkWorkflow)
}

func ValidateAutomationRecurrenceConditionsTx(ctx context.Context, tx *sql.Tx, tenantID, projectID, typeID string, conditions []automationmodel.AutomationCondition) error {
	types, err := loadProjectTypes(ctx, tx, tenantID, projectID)
	if err != nil {
		return err
	}
	kinds := indexBy(types, func(kind Type) string { return kind.ID })
	return configengine.ValidateAutomationRecurrenceConditions(kinds, kinds[typeID], conditions)
}

// ExpandAutomationConditionOptionsTx expands parent option IDs in automation conditions
// once per evaluation using the project's current field_options hierarchy.
func ExpandAutomationConditionOptionsTx(ctx context.Context, tx *sql.Tx, tenantID, projectID, typeID string,
	predicates []automationmodel.AutomationCondition,
) ([]automationmodel.AutomationCondition, error) {
	if len(predicates) == 0 || typeID == "" {
		return predicates, nil
	}
	var fieldIDs []string
	for _, cond := range predicates {
		if cond.Property != "" || cond.FieldID == "" {
			continue
		}
		switch cond.Operator {
		case automationmodel.ConditionOperatorEquals, automationmodel.ConditionOperatorNotEquals,
			automationmodel.ConditionOperatorAnyOf, automationmodel.ConditionOperatorNoneOf:
			if !slices.Contains(fieldIDs, cond.FieldID) {
				fieldIDs = append(fieldIDs, cond.FieldID)
			}
		}
	}
	if len(fieldIDs) == 0 {
		return predicates, nil
	}
	rows, err := tx.QueryContext(ctx, `SELECT f.id, f.kind, o.id, COALESCE(o.parent_id, '')
		FROM field_defs f
		JOIN field_options o
		  ON (o.tenant_id, o.project_id, o.type_id, o.field_id) = (f.tenant_id, f.project_id, f.type_id, f.id)
		WHERE (f.tenant_id, f.project_id, f.type_id) = ($1, $2, $3)
		  AND f.id = ANY($4::text[])
		  AND f.kind IN ('select', 'multi_select')
		ORDER BY f.id, o.position, o.id`, tenantID, projectID, typeID, fieldIDs)
	type optionRow struct {
		fieldID, fieldKind, optionID, parentID string
	}
	loaded, err := querySpaceRows(rows, err, func(row scanner) (optionRow, error) {
		var item optionRow
		err := row.Scan(&item.fieldID, &item.fieldKind, &item.optionID, &item.parentID)
		return item, err
	})
	if err != nil {
		return nil, err
	}
	type fieldOptionsTree struct {
		kind    string
		options []string
		parents map[string]string
	}
	trees := make(map[string]*fieldOptionsTree)
	hasAnyParent := false
	for _, row := range loaded {
		tree := trees[row.fieldID]
		if tree == nil {
			tree = &fieldOptionsTree{kind: row.fieldKind}
			trees[row.fieldID] = tree
		}
		tree.options = append(tree.options, row.optionID)
		if row.parentID != "" {
			hasAnyParent = true
			if tree.parents == nil {
				tree.parents = make(map[string]string)
			}
			tree.parents[row.optionID] = row.parentID
		}
	}
	if !hasAnyParent {
		return predicates, nil
	}
	cloned := slices.Clone(predicates)
	for i := range cloned {
		cond := &cloned[i]
		if cond.Property != "" {
			continue
		}
		tree := trees[cond.FieldID]
		if tree == nil || len(tree.parents) == 0 {
			continue
		}
		op := cond.Operator
		operand := cond.Value
		switch op {
		case automationmodel.ConditionOperatorAnyOf, automationmodel.ConditionOperatorNoneOf:
			var ids []string
			if json.Unmarshal(operand, &ids) == nil {
				if expanded, added := configmodel.ExpandOptionIDsFromParents(tree.options, tree.parents, ids); added {
					raw, err := json.Marshal(expanded)
					if err != nil {
						return nil, err
					}
					cond.Value = raw
				}
			}
		case automationmodel.ConditionOperatorEquals, automationmodel.ConditionOperatorNotEquals:
			if tree.kind != "select" {
				continue
			}
			var id string
			if json.Unmarshal(operand, &id) == nil {
				if expanded, added := configmodel.ExpandOptionIDsFromParents(tree.options, tree.parents, []string{id}); added {
					raw, err := json.Marshal(expanded)
					if err != nil {
						return nil, err
					}
					cond.Value = raw
					if op == automationmodel.ConditionOperatorEquals {
						cond.Operator = automationmodel.ConditionOperatorAnyOf
					} else {
						cond.Operator = automationmodel.ConditionOperatorNotEquals
					}
				}
			}
		}
	}
	return cloned, nil
}
