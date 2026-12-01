package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
)

func projectRecordReviewElementHistory(ctx context.Context, access recordAccess, source Record, entry *RecordHistoryEntry) error {
	var data struct {
		WorkflowID    string `json:"workflowId"`
		NodeID        string `json:"nodeId"`
		DeliverableID string `json:"deliverableId,omitempty"`
	}
	if json.Unmarshal(entry.Data, &data) != nil || !ValidWorkItemID(data.DeliverableID) ||
		!configIdentifier.MatchString(data.WorkflowID) || !configIdentifier.MatchString(data.NodeID) {
		entry.Data = json.RawMessage("{}")
		return nil
	}
	var pinnedNode, currentNode []byte
	var deleted bool
	err := access.tx.QueryRowContext(ctx, `SELECT origin_node.item, current_node.item, child.deleted_at IS NOT NULL
		FROM record_plan_generated_deliverables binding
		JOIN records source ON (source.tenant_id,source.project_id,source.id)=(binding.tenant_id,binding.project_id,binding.source_id)
		JOIN records child ON (child.tenant_id,child.project_id,child.id)=(binding.tenant_id,binding.project_id,binding.deliverable_id)
		JOIN project_record_flows origin ON (origin.tenant_id,origin.project_id,origin.type_id,origin.config_revision,origin.flow_key)
			=(source.tenant_id,source.project_id,source.type_id,binding.source_config_revision,binding.source_workflow_id)
		JOIN LATERAL (SELECT item FROM jsonb_array_elements(origin.snapshot #> '{nodeFlow,nodes}') AS node(item)
			WHERE item->>'id'=binding.source_node_id) origin_node ON true
		LEFT JOIN project_record_flows current_flow ON (current_flow.tenant_id,current_flow.project_id,current_flow.type_id,current_flow.config_revision,current_flow.flow_key)
			=(source.tenant_id,source.project_id,source.type_id,source.flow_config_revision,source.flow_key)
			AND current_flow.flow_key=binding.source_workflow_id
		LEFT JOIN LATERAL (SELECT item FROM jsonb_array_elements(current_flow.snapshot #> '{nodeFlow,nodes}') AS node(item)
			WHERE item->>'id'=binding.source_node_id) current_node ON true
		WHERE (binding.tenant_id,binding.project_id,binding.source_id,binding.deliverable_id,binding.source_workflow_id,binding.source_node_id)
			=($1,$2,$3,$4,$5,$6) AND binding.element_key<>''`, access.actor.TenantID, access.projectID, source.ID,
		data.DeliverableID, data.WorkflowID, data.NodeID).Scan(&pinnedNode, &currentNode, &deleted)
	if errors.Is(err, sql.ErrNoRows) {
		entry.Data = json.RawMessage("{}")
		return nil
	}
	if err != nil {
		return err
	}
	for _, raw := range [][]byte{pinnedNode, currentNode} {
		if len(raw) == 0 {
			continue
		}
		var node ProjectWorkflowNode
		if err := json.Unmarshal(raw, &node); err != nil {
			return err
		}
		visible, err := memberNotificationNodeLinkVisible(ctx, access, source.ID, node)
		var problem *Error
		if errors.As(err, &problem) && problem.Code == "record_not_found" {
			visible, err = false, nil
		}
		if err != nil {
			return err
		}
		if !visible {
			entry.Data = json.RawMessage("{}")
			return nil
		}
	}
	if deleted {
		visible, err := followerRecycleLinkVisible(ctx, access, data.DeliverableID)
		if err != nil {
			return err
		}
		if !visible {
			data.DeliverableID = ""
		}
	} else if err := access.checkRecordVisibility(ctx, data.DeliverableID, false); err != nil {
		var problem *Error
		if !errors.As(err, &problem) || problem.Code != "record_not_found" {
			return err
		}
		data.DeliverableID = ""
	}
	entry.Data, err = json.Marshal(data)
	return err
}
