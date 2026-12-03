package store

import (
	"context"
	"database/sql"
	"slices"
)

func (template TaskTemplate) matchesParentWorkflow(workflowID string) bool {
	return template.ParentWorkflowID == "" || template.ParentWorkflowID == workflowID
}

func (template TaskTemplate) targetsParentNode() bool {
	return slices.ContainsFunc(template.NodeDependencies, func(edge TaskTemplateNodeDependency) bool {
		return edge.Direction == taskTemplateTaskBeforeNode
	})
}

func (template TaskTemplate) changesParentPlan() bool {
	return len(template.NodeDependencies) != 0 || len(template.ScheduleRules) != 0
}

func (template TaskTemplate) holdsParentNodeStart(startNodeID string) bool {
	return slices.ContainsFunc(template.NodeDependencies, func(edge TaskTemplateNodeDependency) bool {
		return edge.Direction == taskTemplateTaskBeforeNode && edge.NodeID == startNodeID && edge.Kind == taskDependencyFinishToStart
	})
}

func validateTaskTemplateParentWorkflow(ctx context.Context, access recordAccess, parent Record, template TaskTemplate, requireUpdate bool) error {
	if !template.matchesParentWorkflow(parent.WorkflowID) {
		return conflict("task_template_parent_workflow_mismatch", "此任务模板不适用于父工作项实际采用的流程")
	}
	if requireUpdate && (template.targetsParentNode() || len(template.ScheduleRules) > 0) {
		action, err := access.loadRecordActionAccess(ctx, parent.ID)
		if err != nil {
			return err
		}
		if err := action.require(ctx, access, parent, action.policy.Update, access.writing); err != nil {
			return err
		}
	}
	dateRuleNodes := taskTemplateScheduleRuleNodeIDs(template.ScheduleRules)
	if len(template.NodeDependencies) == 0 && len(dateRuleNodes) == 0 {
		return nil
	}
	flow, err := recordNodeFlow(ctx, access.tx, access.actor.TenantID, access.projectID, parent.ID)
	if err != nil {
		return err
	}
	if flow == nil || flow.NodeFlow == nil {
		return conflict("task_template_parent_workflow_mismatch", "父工作项实际采用的版本不包含任务模板所需的节点流程")
	}
	nodes := indexBy(flow.NodeFlow.Nodes, func(node ProjectWorkflowNode) string { return node.ID })
	for _, edge := range template.NodeDependencies {
		if _, exists := nodes[edge.NodeID]; !exists {
			return conflict("task_template_parent_node_not_found", "父工作项实际采用的流程版本缺少任务模板所需的节点")
		}
	}
	for _, nodeID := range dateRuleNodes {
		node, exists := nodes[nodeID]
		if !exists {
			return conflict("task_template_parent_node_not_found", "父工作项实际采用的流程版本缺少任务模板所需的节点")
		}
		if err := authorizeTaskTemplateScheduleRuleNode(ctx, access, parent, node); err != nil {
			return err
		}
	}
	return nil
}

func authorizeTaskTemplateScheduleRuleNode(ctx context.Context, access recordAccess, parent Record, node ProjectWorkflowNode) error {
	if node.Restricted && node.Completion != automaticNodeCompletion {
		return validateRecordTaskOwnerNode(ctx, access, parent, node.ID, false)
	}
	return nil
}

func insertTaskTemplateNodeDependencies(ctx context.Context, tx *sql.Tx, tenantID, projectID string, parent Record, template TaskTemplate, children []Record, newParent bool) error {
	if len(template.NodeDependencies) == 0 {
		return nil
	}
	byItemID := make(map[string]Record, len(children))
	for index, item := range template.Items {
		byItemID[item.ID] = children[index]
	}
	for _, rule := range template.NodeDependencies {
		child, ok := byItemID[rule.TaskItemID]
		if !ok {
			return invalid("invalid_task_template_node_dependency", "节点依赖所引用的模板子任务不存在")
		}
		node := planActivityEndpoint{recordID: parent.ID, nodeID: rule.NodeID}
		task := planActivityEndpoint{recordID: child.ID}
		target, predecessor, dependent := task, node, child
		if rule.Direction == taskTemplateTaskBeforeNode {
			target, predecessor, dependent = node, task, parent
		}
		// For a new parent the published template validated the complete graph.
		// The parent and every generated child are new to this transaction.
		if !newParent {
			cycle, err := planDependencyCycle(ctx, tx, tenantID, projectID, target, []planActivityEndpoint{predecessor})
			if err != nil {
				return err
			}
			if cycle {
				return conflict("plan_activity_dependency_cycle", "任务模板依赖与当前计划会形成循环")
			}
		}
		if err := validatePlanActivityBoundaries(ctx, tx, tenantID, projectID, dependent, target.nodeID,
			[]planActivityEdge{{predecessor: predecessor, kind: rule.Kind}}); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO record_plan_activity_dependencies
			(tenant_id, project_id, root_record_id, target_record_id, target_node_id, predecessor_record_id, predecessor_node_id, kind, schedule_linked)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)`, tenantID, projectID, parent.ID,
			target.recordID, target.nodeID, predecessor.recordID, predecessor.nodeID, rule.Kind, scheduleLinkEnabled(rule.ScheduleLinked)); err != nil {
			return err
		}
	}
	return nil
}
