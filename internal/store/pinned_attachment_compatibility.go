package store

import (
	"context"
	"database/sql"
	"encoding/json"
)

// On adoption, check the retiring field against active records. On restore,
// check that record against all missing or retyped attachment fields.
func (scope configScope) checkPinnedAttachmentForms(ctx context.Context, typeID, retiringFieldID, restoringRecordID string) error {
	rows, err := scope.tx.QueryContext(ctx, `SELECT flow.snapshot, r.status, blocked.forms,
		COALESCE((SELECT jsonb_agg(jsonb_build_object('nodeId', attempt.node_id, 'state', attempt.snapshot->'state',
			'selectedSuccessorIds', attempt.snapshot->'selectedSuccessorIds')) FROM record_node_attempts attempt
			WHERE (attempt.tenant_id, attempt.project_id, attempt.record_id) = (r.tenant_id, r.project_id, r.id)
			AND attempt.current_node_id IS NOT NULL AND flow.snapshot ? 'nodeFlow'), '[]'::jsonb)
	FROM records r JOIN project_record_flows flow ON (flow.tenant_id, flow.project_id, flow.config_revision, flow.type_id, flow.flow_key)
		= (r.tenant_id, r.project_id, r.flow_config_revision, r.type_id, r.flow_key)
	JOIN LATERAL (
		SELECT jsonb_agg(DISTINCT form.id) AS forms
		FROM jsonb_each(COALESCE(flow.snapshot->'forms', '{}'::jsonb)) AS form(id, definition)
		CROSS JOIN LATERAL jsonb_array_elements(form.definition->'fields') AS field(definition)
		CROSS JOIN LATERAL (SELECT r.attributes->(field.definition->>'id') AS ids) prefill
		WHERE field.definition->>'kind' = $6 AND field.definition->'required' = 'true'::jsonb
		AND (CASE WHEN $4 <> '' THEN field.definition->>'id' = $4 ELSE NOT EXISTS (
			SELECT 1 FROM field_defs current_field WHERE (current_field.tenant_id, current_field.project_id, current_field.type_id, current_field.id)
				= (r.tenant_id, r.project_id, r.type_id, field.definition->>'id') AND current_field.kind = $6) END)
		AND NOT (CASE WHEN jsonb_typeof(prefill.ids) = 'array' THEN
			jsonb_array_length(prefill.ids) BETWEEN 1 AND $7
			AND jsonb_array_length(prefill.ids) = (SELECT count(*) FROM project_attachments a
				WHERE (a.tenant_id, a.project_id, a.record_id, a.field_id) = (r.tenant_id, r.project_id, r.id, field.definition->>'id')
				AND prefill.ids ? a.id)
			ELSE false END)
	) blocked ON blocked.forms IS NOT NULL
	WHERE (r.tenant_id, r.project_id, r.type_id) = ($1, $2, $3)
		AND (CASE WHEN $5::uuid IS NULL THEN r.archived_at IS NULL AND r.deleted_at IS NULL ELSE r.id = $5 END)`,
		scope.tenant, scope.project, typeID, retiringFieldID,
		sql.NullString{String: restoringRecordID, Valid: restoringRecordID != ""}, attachmentFieldKind, maxRecordAttachments)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var rawFlow, rawForms, rawAttempts []byte
		var status string
		if err := rows.Scan(&rawFlow, &status, &rawForms, &rawAttempts); err != nil {
			return err
		}
		var flow recordFlowSnapshot
		var forms []string
		var attempts []RecordNodeAttempt
		if err := json.Unmarshal(rawFlow, &flow); err != nil {
			return err
		}
		if err := json.Unmarshal(rawForms, &forms); err != nil {
			return err
		}
		if err := json.Unmarshal(rawAttempts, &attempts); err != nil {
			return err
		}
		blocked := make(map[string]bool, len(forms))
		for _, form := range forms {
			blocked[form] = true
		}
		if pinnedAttachmentFormReachable(flow, status, recordNodeState{Attempts: attempts}, blocked) {
			return conflict("pinned_attachment_field_in_use", "工作项的固定流程仍需要当前附件字段。请保留字段或完成该流程后再修改配置或恢复工作项")
		}
	}
	return rows.Err()
}

func pinnedAttachmentFormReachable(flow recordFlowSnapshot, status string, state recordNodeState, blocked map[string]bool) bool {
	if flow.NodeFlow != nil {
		return pinnedNodeAttachmentFormReachable(*flow.NodeFlow, state, blocked)
	}
	seen := map[string]bool{status: true}
	queue := []string{status}
	for i := 0; i < len(queue); i++ {
		for _, transition := range flow.Transitions {
			if transition.From != queue[i] {
				continue
			}
			if blocked[transition.FormID] {
				return true
			}
			if !seen[transition.To] {
				seen[transition.To] = true
				queue = append(queue, transition.To)
			}
		}
	}
	return false
}

func pinnedNodeAttachmentFormReachable(flow ProjectNodeFlow, state recordNodeState, blocked map[string]bool) bool {
	graph := compileRecordNodeGraph(flow)
	nodes := indexBy(flow.Nodes, func(node ProjectWorkflowNode) string { return node.ID })
	retained := state.CurrentAttempts()
	for {
		possible := make(map[string]bool, len(nodes))
		returnTargets := make(map[string]bool)
		for _, nodeID := range graph.Ordered {
			index, started := retained[nodeID]
			if started && state.Attempts[index].State != nodeActive ||
				!started && !possible[nodeID] && graph.NextState(state, retained, nodeID) != nodeActive {
				continue
			}
			node := nodes[nodeID]
			if blocked[node.FormID] {
				return true
			}
			for _, edge := range graph.Outgoing[nodeID] {
				possible[edge.To] = true
			}
			for _, target := range node.ReturnToNodeIDs {
				targetIndex, exists := retained[target]
				if !exists || state.Attempts[targetIndex].State != nodeCompleted {
					continue
				}
				if started && state.CanReturn(retained, nodeID, target) ||
					!started && pinnedNodeCanReachFuture(graph, state, retained, target, nodeID) {
					returnTargets[target] = true
				}
			}
		}
		if len(returnTargets) == 0 {
			return false
		}
		// Each pass relaxes at least one retained completed attempt. Reuse the
		// runtime's invalidation range and keep unrelated branch selections fixed.
		for target := range returnTargets {
			for nodeID := range graph.ReturnPath(target) {
				delete(retained, nodeID)
			}
		}
	}
}

// A future join can have a selected path from another branch's completed node
// even when the still-active branch that opens the join never passed that node.
func pinnedNodeCanReachFuture(graph recordNodeGraph, state recordNodeState, current map[string]int, target, futureNode string) bool {
	seen := map[string]bool{target: true}
	queue := []string{target}
	appendNode := func(id string) {
		if !seen[id] {
			seen[id] = true
			queue = append(queue, id)
		}
	}
	for i := 0; i < len(queue); i++ {
		id := queue[i]
		if id == futureNode {
			return true
		}
		if index, exists := current[id]; exists {
			attempt := state.Attempts[index]
			if attempt.State == nodeCompleted {
				for _, successor := range attempt.SelectedSuccessorIDs {
					appendNode(successor)
				}
				continue
			}
			if attempt.State == nodeSkipped {
				continue
			}
		}
		for _, edge := range graph.Outgoing[id] {
			appendNode(edge.To)
		}
	}
	return false
}
