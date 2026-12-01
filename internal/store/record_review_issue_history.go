package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
)

func projectRecordReviewIssueHistory(ctx context.Context, access recordAccess, source Record, entry *RecordHistoryEntry) error {
	var data recordReviewIssueEventData
	if json.Unmarshal(entry.Data, &data) != nil || !ValidWorkItemID(data.IssueRecordID) ||
		!configIdentifier.MatchString(data.WorkflowID) || !configIdentifier.MatchString(data.NodeID) {
		entry.Data = json.RawMessage("{}")
		return nil
	}
	var pinnedNode, currentNode []byte
	var deleted bool
	err := access.tx.QueryRowContext(ctx, `SELECT origin_node.item, current_node.item, issue.deleted_at IS NOT NULL
		FROM record_review_issues binding
		JOIN records source ON (source.tenant_id,source.project_id,source.id)=(binding.tenant_id,binding.project_id,binding.source_record_id)
		JOIN records issue ON (issue.tenant_id,issue.project_id,issue.id)=(binding.tenant_id,binding.project_id,binding.issue_record_id)
		JOIN project_record_flows origin ON (origin.tenant_id,origin.project_id,origin.type_id,origin.config_revision,origin.flow_key)
			=(source.tenant_id,source.project_id,source.type_id,binding.source_flow_config_revision,binding.source_workflow_id)
		JOIN LATERAL (SELECT item FROM jsonb_array_elements(origin.snapshot #> '{nodeFlow,nodes}') AS node(item)
			WHERE item->>'id'=binding.source_node_id) origin_node ON true
		LEFT JOIN project_record_flows current_flow ON (current_flow.tenant_id,current_flow.project_id,current_flow.type_id,current_flow.config_revision,current_flow.flow_key)
			=(source.tenant_id,source.project_id,source.type_id,source.flow_config_revision,source.flow_key)
			AND current_flow.flow_key=binding.source_workflow_id
		LEFT JOIN LATERAL (SELECT item FROM jsonb_array_elements(current_flow.snapshot #> '{nodeFlow,nodes}') AS node(item)
			WHERE item->>'id'=binding.source_node_id) current_node ON true
		WHERE (binding.tenant_id,binding.project_id,binding.source_record_id,binding.issue_record_id,binding.source_workflow_id,binding.source_node_id)
			=($1,$2,$3,$4,$5,$6)`, access.actor.TenantID, access.projectID, source.ID,
		data.IssueRecordID, data.WorkflowID, data.NodeID).Scan(&pinnedNode, &currentNode, &deleted)
	if errors.Is(err, sql.ErrNoRows) {
		entry.Data = json.RawMessage("{}")
		return nil
	}
	if err != nil {
		return err
	}
	visible, err := canReadReviewHistoryNodes(ctx, access, source.ID, pinnedNode, currentNode)
	if err != nil {
		return err
	}
	if !visible {
		entry.Data = json.RawMessage("{}")
		return nil
	}
	visible, err = canReadReviewHistoryRecord(ctx, access, data.IssueRecordID, deleted)
	if err != nil {
		return err
	}
	if !visible {
		entry.Data, err = json.Marshal(map[string]string{"workflowId": data.WorkflowID, "nodeId": data.NodeID})
		return err
	}
	entry.Data, err = json.Marshal(data)
	return err
}
