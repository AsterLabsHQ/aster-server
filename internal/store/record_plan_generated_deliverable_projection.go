package store

import (
	"context"
	"encoding/json"
	"errors"

	"ones.local/backend/internal/authzsql"
)

type RecordPlanGeneratedDeliverable struct {
	BindingID            string `json:"bindingId"`
	SourceConfigRevision int64  `json:"sourceConfigRevision"`
	RecordID             string `json:"recordId"`
	TypeID               string `json:"typeId"`
	Title                string `json:"title"`
	Status               string `json:"status"`
	StatusName           string `json:"statusName,omitempty"`
	StatusCategory       string `json:"statusCategory,omitempty"`
	RequireCompletion    bool   `json:"requireCompletion,omitempty"`
	ElementKey           string `json:"elementKey,omitempty"`
	RequireConclusion    string `json:"requireConclusion,omitempty"`
	ConclusionNodeID     string `json:"conclusionNodeId,omitempty"`
	GateState            string `json:"gateState,omitempty"`
	// Archived marks an attached element that was archived. It still gates its node.
	Archived bool `json:"archived,omitempty"`
	// Conclusion is the current overall conclusion of the deliverable's configured conclusion node,
	// so a review node can read the conclusions of its generated review elements.
	Conclusion *RecordPlanDeliverableConclusion `json:"conclusion,omitempty"`
}

const (
	PlanDeliverableGateSatisfied = "satisfied"
	PlanDeliverableGatePending   = "pending"
	PlanDeliverableGateUnmet     = "unmet"
	PlanDeliverableGateTrimmed   = "trimmed"
)

type RecordPlanDeliverableConclusion struct {
	NodeID     string `json:"nodeId"`
	NodeName   string `json:"nodeName"`
	OptionID   string `json:"optionId"`
	OptionName string `json:"optionName"`
	Outcome    string `json:"outcome"`
	Blocked    bool   `json:"blocked,omitempty"`
}

func projectGeneratedPlanDeliverables(ctx context.Context, access recordAccess, root Record, flow *recordFlowSnapshot, rows []RecordPlanRow) error {
	var definitions map[string]ProjectWorkflowNode
	if flow != nil && flow.NodeFlow != nil {
		definitions = indexBy(flow.NodeFlow.Nodes, func(node ProjectWorkflowNode) string { return node.ID })
	}
	rowIndexes := make(map[planActivityEndpoint]int)
	sourceIDs := make([]string, 0, len(rows))
	nodeIDs := make([]string, 0, len(rows))
	for i, row := range rows {
		if row.Kind != "task" && row.Kind != "node" {
			continue
		}
		if row.Kind == "node" && definitions[row.NodeID].Restricted && !access.admin {
			if err := validateRecordTaskOwnerNode(ctx, access, root, row.NodeID, false); err != nil {
				var domain *Error
				if errors.As(err, &domain) && domain.Code == "record_node_task_not_found" {
					continue
				}
				return err
			}
		}
		rowIndexes[planActivityEndpoint{recordID: row.RecordID, nodeID: row.NodeID}] = i
		sourceIDs = append(sourceIDs, row.RecordID)
		nodeIDs = append(nodeIDs, row.NodeID)
	}
	if len(sourceIDs) == 0 {
		return nil
	}
	type entry struct {
		planActivityEndpoint
		RecordPlanGeneratedDeliverable
		trimmed             bool
		visible             bool
		conclusionCompleted bool
		restrictedNode      []byte
	}
	items, err := queryRows(ctx, access.tx, func(row scanner) (entry, error) {
		var item entry
		var conclusion RecordPlanDeliverableConclusion
		var concluded bool
		err := row.Scan(&item.recordID, &item.nodeID, &item.BindingID, &item.SourceConfigRevision,
			&item.RecordID, &item.TypeID, &item.Title, &item.Status, &item.StatusName, &item.StatusCategory, &item.RequireCompletion,
			&item.ElementKey, &item.RequireConclusion, &item.ConclusionNodeID, &item.trimmed, &item.visible, &item.Archived, &item.restrictedNode,
			&concluded, &item.conclusionCompleted, &conclusion.NodeID, &conclusion.NodeName, &conclusion.OptionID, &conclusion.OptionName,
			&conclusion.Outcome, &conclusion.Blocked)
		if concluded {
			item.Conclusion = &conclusion
		}
		return item, err
	}, `SELECT source.id, g.source_node_id, g.binding_id, g.source_config_revision,
			r.id, r.type_id, r.title, r.status, COALESCE(status_definition->>'name', ''), COALESCE(status_definition->>'category', ''), g.requires_completion,
			g.element_key, g.require_conclusion, g.conclusion_node_id, g.binding_state='trimmed',
			CASE WHEN g.binding_state='trimmed' THEN `+authzsql.RecordLifecycle(authzsql.Table("r"), authzsql.Deleted)+`
				ELSE `+authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(5), authzsql.Param(6), authzsql.NotDeleted)+` END,
			g.binding_state='attached' AND r.archived_at IS NOT NULL,
		CASE WHEN element_node.definition->>'restricted'='true' THEN element_node.definition END,
			element.node_id IS NOT NULL, COALESCE(element.completed, false), COALESCE(element.node_id, ''), COALESCE(element_node.definition->>'name', ''),
			COALESCE(element.conclusion->>'optionId', ''), COALESCE(element_option.definition->>'name', ''),
			COALESCE(element.conclusion->>'outcome', ''), COALESCE((element.conclusion->>'blocked')::boolean, false)
		FROM (SELECT r.tenant_id, r.project_id, r.id, selected.node_id, r.config_revision, r.flow_config_revision, r.flow_key,
			`+recordWorkflowEpochForRecordSQL+` AS workflow_epoch
			FROM records r JOIN unnest($3::uuid[],$4::text[]) AS selected(record_id,node_id) ON selected.record_id=r.id
			WHERE (r.tenant_id,r.project_id)=($1,$2)) source
		JOIN record_plan_generated_deliverables g ON (g.tenant_id,g.project_id,g.source_id,g.source_node_id)
			= (source.tenant_id,source.project_id,source.id,source.node_id)
		JOIN records r ON (r.tenant_id,r.project_id,r.id) = (g.tenant_id,g.project_id,g.deliverable_id)
		JOIN project_record_flows flow ON (flow.tenant_id,flow.project_id,flow.config_revision,flow.type_id,flow.flow_key)
			= (r.tenant_id,r.project_id,r.flow_config_revision,r.type_id,r.flow_key)
		LEFT JOIN project_record_flows conclusion_flow
			ON (conclusion_flow.tenant_id,conclusion_flow.project_id,conclusion_flow.config_revision,conclusion_flow.type_id,conclusion_flow.flow_key)
			= (r.tenant_id,r.project_id,g.conclusion_flow_config_revision,r.type_id,g.conclusion_workflow_id)
		LEFT JOIN LATERAL (
			SELECT status_definition FROM jsonb_array_elements(flow.snapshot->'statuses') AS status_definition
			WHERE status_definition->>'id'=r.status LIMIT 1
		) status ON true
		LEFT JOIN LATERAL (
			SELECT attempt.node_id, attempt.snapshot->'conclusion' AS conclusion, attempt.snapshot->>'state'='completed' AS completed
			FROM record_node_attempts attempt
			WHERE (attempt.tenant_id,attempt.project_id,attempt.record_id,attempt.current_node_id)
					= (r.tenant_id,r.project_id,r.id,g.conclusion_node_id)
				AND `+currentPlanDeliverableConclusionPinSQL+`
				AND jsonb_typeof(attempt.snapshot->'conclusion') = 'object'
		) element ON true
		LEFT JOIN LATERAL (
			SELECT definition FROM jsonb_array_elements(COALESCE(conclusion_flow.snapshot->'nodeFlow'->'nodes', '[]'::jsonb)) AS node(definition)
			WHERE definition->>'id' = g.conclusion_node_id LIMIT 1
		) element_node ON true
		LEFT JOIN LATERAL (
			SELECT definition FROM jsonb_array_elements(COALESCE(element_node.definition->'conclusion'->'options', '[]'::jsonb)) AS option(definition)
			WHERE definition->>'id' = element.conclusion->>'optionId' LIMIT 1
		) element_option ON true
		WHERE g.binding_state IN ('attached','trimmed')
			AND ((g.source_node_id='' AND g.source_config_revision=source.config_revision)
				OR (g.source_node_id<>'' AND (g.source_config_revision,g.source_workflow_id,g.source_workflow_epoch)
					=(source.flow_config_revision,source.flow_key,source.workflow_epoch)))
		ORDER BY source.id, g.source_node_id, g.binding_id`, access.actor.TenantID, access.projectID,
		sourceIDs, nodeIDs, access.memberID(), access.admin)
	if err != nil {
		return err
	}
	for _, item := range items {
		index, eligible := rowIndexes[item.planActivityEndpoint]
		if !eligible {
			continue
		}
		row := &rows[index]
		if item.visible && item.trimmed {
			var err error
			item.visible, err = followerRecycleLinkVisible(ctx, access, item.RecordID)
			if err != nil {
				return err
			}
		}
		if !item.visible {
			continue
		}
		// Check the pinned node definition even when there is no current decision.
		// Otherwise the redaction itself would reveal that a decision was recorded.
		canReadConclusion := true
		if len(item.restrictedNode) > 0 && !access.admin {
			if item.trimmed || item.Archived {
				canReadConclusion = false
			} else {
				var node ProjectWorkflowNode
				if err := json.Unmarshal(item.restrictedNode, &node); err != nil {
					return err
				}
				var err error
				canReadConclusion, err = memberNotificationNodeLinkVisible(ctx, access, item.RecordID, node)
				if err != nil {
					return err
				}
			}
		}
		// The public lifecycle states determine these gates without the pinned
		// conclusion. Active elements cannot disclose its protected requirement.
		if canReadConclusion || item.trimmed || item.Archived {
			item.GateState = generatedPlanDeliverableGateState(item.RecordPlanGeneratedDeliverable, item.trimmed, item.conclusionCompleted)
		}
		if !canReadConclusion {
			item.Conclusion, item.RequireConclusion, item.ConclusionNodeID = nil, "", ""
		}
		row.GeneratedDeliverables = append(row.GeneratedDeliverables, item.RecordPlanGeneratedDeliverable)
	}
	for entry, index := range rowIndexes {
		row := &rows[index]
		if row.Kind != "node" {
			continue
		}
		node := definitions[entry.nodeID]
		// A configured readable node has counts even with no visible elements.
		if len(row.GeneratedDeliverables) > 0 || planDeliverableGenerationCount(node.PlanDeliverables) > 0 {
			summarizeGeneratedPlanDeliverables(row)
		}
	}
	return nil
}

func generatedPlanDeliverableGateState(item RecordPlanGeneratedDeliverable, trimmed, conclusionCompleted bool) string {
	if trimmed {
		return PlanDeliverableGateTrimmed
	}
	// Completion never accepts an archived child, so it cannot satisfy the gate.
	if item.Archived {
		return PlanDeliverableGateUnmet
	}
	if item.StatusCategory != "done" {
		return PlanDeliverableGatePending
	}
	if item.RequireConclusion == "" {
		return PlanDeliverableGateSatisfied
	}
	if !conclusionCompleted || item.Conclusion == nil || item.Conclusion.Outcome == "" {
		return PlanDeliverableGatePending
	}
	if planDeliverableConclusionAccepts(item.RequireConclusion, item.Conclusion.Outcome) {
		return PlanDeliverableGateSatisfied
	}
	return PlanDeliverableGateUnmet
}

func summarizeGeneratedPlanDeliverables(row *RecordPlanRow) {
	total, satisfied, blocking := len(row.GeneratedDeliverables), 0, 0
	for _, item := range row.GeneratedDeliverables {
		switch item.GateState {
		case PlanDeliverableGateSatisfied:
			satisfied++
		case PlanDeliverableGatePending, PlanDeliverableGateUnmet:
			if item.RequireCompletion {
				blocking++
			}
		}
	}
	row.ElementsTotal, row.ElementsSatisfied, row.ElementsBlocking = &total, &satisfied, &blocking
}
