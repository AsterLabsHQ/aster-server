package store

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"slices"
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
}

func projectGeneratedPlanDeliverables(ctx context.Context, access recordAccess, root Record, flow *recordFlowSnapshot, rows []RecordPlanRow) error {
	rowIndexes := make(map[planActivityEndpoint]int)
	sourceIDs := make(map[string]struct{})
	for i, row := range rows {
		if row.Kind == "task" || row.Kind == "node" {
			rowIndexes[planActivityEndpoint{recordID: row.RecordID, nodeID: row.NodeID}] = i
			sourceIDs[row.RecordID] = struct{}{}
		}
	}
	if len(sourceIDs) == 0 {
		return nil
	}
	type entry struct {
		planActivityEndpoint
		RecordPlanGeneratedDeliverable
	}
	defaults, err := json.Marshal(defaultWorkflow().Statuses)
	if err != nil {
		return err
	}
	items, err := queryRows(ctx, access.tx, func(row scanner) (entry, error) {
		var item entry
		err := row.Scan(&item.recordID, &item.nodeID, &item.BindingID, &item.SourceConfigRevision,
			&item.RecordID, &item.TypeID, &item.Title, &item.Status, &item.StatusName, &item.StatusCategory, &item.RequireCompletion)
		return item, err
	}, `SELECT source.id, g.source_node_id, g.binding_id, g.source_config_revision,
			r.id, r.type_id, r.title, r.status, COALESCE(status_definition->>'name', ''), COALESCE(status_definition->>'category', ''), g.requires_completion
		FROM (SELECT r.tenant_id, r.project_id, r.id, r.flow_config_revision, r.flow_key,
			`+recordWorkflowEpochForRecordSQL+` AS workflow_epoch
			FROM records r WHERE (r.tenant_id,r.project_id)=($1,$2) AND r.id=ANY($3::uuid[])) source
		JOIN record_plan_generated_deliverables g ON (g.tenant_id,g.project_id,g.source_id) = (source.tenant_id,source.project_id,source.id)
		JOIN records r ON (r.tenant_id,r.project_id,r.id) = (g.tenant_id,g.project_id,g.deliverable_id)
		JOIN project_config_revisions config ON (config.tenant_id,config.project_id,config.revision) = (r.tenant_id,r.project_id,r.config_revision)
		LEFT JOIN project_record_flows flow ON (flow.tenant_id,flow.project_id,flow.config_revision,flow.type_id,flow.flow_key)
			= (r.tenant_id,r.project_id,r.flow_config_revision,r.type_id,r.flow_key)
		LEFT JOIN LATERAL (
			SELECT status_definition FROM jsonb_array_elements(`+pinnedRecordStatusesSQL("$6")+`) AS status_definition
			WHERE status_definition->>'id'=r.status LIMIT 1
		) status ON true
		WHERE r.archived_at IS NULL
			AND (g.source_node_id='' OR (g.source_config_revision,g.source_workflow_id,g.source_workflow_epoch)
				=(source.flow_config_revision,source.flow_key,source.workflow_epoch))
			AND `+recordVisibilitySQL("r", "$4", "$5")+`
		ORDER BY source.id, g.source_node_id, g.binding_id`, access.actor.TenantID, access.projectID,
		slices.Collect(maps.Keys(sourceIDs)), access.memberID(), access.admin, string(defaults))
	if err != nil {
		return err
	}
	var definitions map[string]SpaceWorkflowNode
	if flow != nil && flow.NodeFlow != nil {
		definitions = indexBy(flow.NodeFlow.Nodes, func(node SpaceWorkflowNode) string { return node.ID })
	}
	nodeAllowed := make(map[string]bool)
	for _, item := range items {
		index, visible := rowIndexes[item.planActivityEndpoint]
		if !visible {
			continue
		}
		if definitions[item.nodeID].Restricted && !access.admin {
			allowed, checked := nodeAllowed[item.nodeID]
			if !checked {
				err := validateRecordTaskOwnerNode(ctx, access, root, item.nodeID, false)
				var domain *Error
				if err != nil && !(errors.As(err, &domain) && domain.Code == "record_node_task_not_found") {
					return err
				}
				allowed = err == nil
				nodeAllowed[item.nodeID] = allowed
			}
			if !allowed {
				continue
			}
		}
		rows[index].GeneratedDeliverables = append(rows[index].GeneratedDeliverables, item.RecordPlanGeneratedDeliverable)
	}
	return nil
}
