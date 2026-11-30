package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
)

type taskTemplateApplicationReceipt struct {
	ApplyTaskTemplateResult
	OwnerNodeWorkflow *taskTemplateOwnerNodeWorkflow `json:"ownerNodeWorkflow,omitempty"`
	ScheduleRuleNodes []string                       `json:"scheduleRuleNodes,omitempty"`
}

type taskTemplateOwnerNodeWorkflow struct {
	ID       string `json:"id"`
	Revision int64  `json:"revision"`
	Epoch    int64  `json:"epoch"`
}

func invalidTaskTemplateOwnerNode() error {
	return invalid("invalid_task_template_owner_node", "模板子任务须归属父工作项所绑定流程中的人工节点")
}

func validateTaskTemplateOwnerNodes(template TaskTemplate, parent ProjectWorkItemType, workflows map[string]ProjectWorkflow) (TaskTemplateItem, error) {
	workflow := workflows[template.ParentWorkflowID]
	var humanNodes map[string]bool
	if workflow.NodeFlow != nil && slices.Contains(parent.WorkflowIDs, workflow.ID) {
		humanNodes = make(map[string]bool, len(workflow.NodeFlow.Nodes))
		for _, node := range workflow.NodeFlow.Nodes {
			humanNodes[node.ID] = node.Completion != automaticNodeCompletion
		}
	}
	for _, item := range template.Items {
		if item.OwnerNodeID != "" && !humanNodes[item.OwnerNodeID] {
			return item, invalidTaskTemplateOwnerNode()
		}
	}
	return TaskTemplateItem{}, nil
}

func validateTaskTemplateOwnerNodeAccess(ctx context.Context, access recordAccess, parent Record, template TaskTemplate) error {
	checked := make(map[string]bool)
	for _, item := range template.Items {
		nodeID := item.OwnerNodeID
		if nodeID == "" || checked[nodeID] {
			continue
		}
		if err := validateRecordTaskOwnerNode(ctx, access, parent, nodeID, true); err != nil {
			return err
		}
		checked[nodeID] = true
	}
	return nil
}

func loadTaskTemplateOwnerNodeWorkflow(ctx context.Context, access recordAccess, parentID string) (taskTemplateOwnerNodeWorkflow, error) {
	var pin taskTemplateOwnerNodeWorkflow
	err := access.tx.QueryRowContext(ctx, `SELECT COALESCE(r.flow_key,''),COALESCE(r.flow_config_revision,0),`+recordWorkflowEpochForRecordSQL+`
		FROM records r WHERE (r.tenant_id,r.project_id,r.id)=($1,$2,$3) AND r.archived_at IS NULL`,
		access.actor.TenantID, access.projectID, parentID).Scan(&pin.ID, &pin.Revision, &pin.Epoch)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && (pin.ID == "" || pin.Revision < 1)) {
		return taskTemplateOwnerNodeWorkflow{}, recordNodeTaskNotFound()
	}
	return pin, err
}

func checkTaskTemplateReplayNodeAccess(ctx context.Context, access recordAccess, parentID, templateID string, requireUpdate bool) error {
	// The recipe used by this application remains in its immutable config snapshot.
	// Checking today's template could authorize a different or newly unbound recipe.
	var rawNodes, rawScheduleRuleNodes, rawPin []byte
	err := access.tx.QueryRowContext(ctx, `SELECT jsonb_path_query_array(config.snapshot,
		'$.taskTemplates[*] ? (@.id == $templateID).items[*].ownerNodeId',jsonb_build_object('templateID',$4::text)),
		applied.response->'scheduleRuleNodes', applied.response->'ownerNodeWorkflow'
		FROM task_template_applications applied JOIN project_config_revisions config
		ON (config.tenant_id,config.project_id,config.revision)=(applied.tenant_id,applied.project_id,applied.config_revision)
		WHERE (applied.tenant_id,applied.project_id,applied.parent_id,applied.template_id)=($1,$2,$3,$4)`,
		access.actor.TenantID, access.projectID, parentID, templateID).Scan(&rawNodes, &rawScheduleRuleNodes, &rawPin)
	if errors.Is(err, sql.ErrNoRows) {
		return recordNodeTaskNotFound()
	}
	if err != nil {
		return err
	}
	var nodeIDs []string
	if err := json.Unmarshal(rawNodes, &nodeIDs); err != nil {
		return recordNodeTaskNotFound()
	}
	var scheduleRuleNodes []string
	if len(rawScheduleRuleNodes) != 0 {
		if err := json.Unmarshal(rawScheduleRuleNodes, &scheduleRuleNodes); err != nil {
			return recordNodeTaskNotFound()
		}
	}
	if len(nodeIDs) == 0 && len(scheduleRuleNodes) == 0 && len(rawPin) == 0 {
		return nil
	}
	var original taskTemplateOwnerNodeWorkflow
	if err := json.Unmarshal(rawPin, &original); err != nil || len(nodeIDs)+len(scheduleRuleNodes) == 0 || original.ID == "" || original.Revision < 1 {
		return recordNodeTaskNotFound()
	}
	current, err := loadTaskTemplateOwnerNodeWorkflow(ctx, access, parentID)
	if err != nil {
		return err
	}
	if current != original {
		return recordNodeTaskNotFound()
	}
	parent, err := findRecord(ctx, access.tx, access.actor.TenantID, access.projectID, parentID)
	if err != nil {
		return err
	}
	slices.Sort(nodeIDs)
	for _, nodeID := range slices.Compact(nodeIDs) {
		if err := validateRecordTaskOwnerNode(ctx, access, parent, nodeID, false); err != nil {
			return err
		}
	}
	if len(scheduleRuleNodes) != 0 {
		flow, err := recordNodeFlow(ctx, access.tx, access.actor.TenantID, access.projectID, parent.ID)
		if err != nil {
			return err
		}
		if flow == nil || flow.NodeFlow == nil {
			return recordNodeTaskNotFound()
		}
		nodes := indexBy(flow.NodeFlow.Nodes, func(node ProjectWorkflowNode) string { return node.ID })
		for _, nodeID := range scheduleRuleNodes {
			if nodes[nodeID].ID == "" {
				return recordNodeTaskNotFound()
			}
			if err := authorizeTaskTemplateScheduleRuleNode(ctx, access, parent, nodes[nodeID]); err != nil {
				return err
			}
		}
	}
	if requireUpdate {
		return requireRecordTaskNodeUpdate(ctx, access, parent)
	}
	return nil
}
