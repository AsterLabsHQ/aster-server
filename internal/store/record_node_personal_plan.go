package store

import (
	"context"
	"slices"

	"ones.local/backend/internal/definitionkit/configengine"
)

type recordManualNodeAccess struct {
	record   Record
	flow     *recordFlowSnapshot
	node     ProjectWorkflowNode
	eligible map[string]bool
}

// Personal plans and actual-time registration use the same current assignees
// and restricted-node boundary. The personal schedule itself is read separately.
func loadRecordManualNodeAccess(ctx context.Context, access recordAccess, recordID, nodeID string, includeArchived bool) (recordManualNodeAccess, error) {
	var result recordManualNodeAccess
	if err := access.requireRecordVisibility(ctx, recordID, !includeArchived); err != nil {
		return result, err
	}
	tx, tenantID, projectID := access.tx, access.actor.TenantID, access.projectID
	record, err := lookupRecord(ctx, tx, tenantID, projectID, recordID, includeArchived)
	if err != nil {
		return result, err
	}
	flow, err := recordNodeFlow(ctx, tx, tenantID, projectID, recordID)
	if err != nil {
		return result, err
	}
	if flow == nil || flow.NodeFlow == nil {
		return result, missing("record_node_flow_not_found", "当前工作项未使用节点流程")
	}
	index := slices.IndexFunc(flow.NodeFlow.Nodes, func(node ProjectWorkflowNode) bool { return node.ID == nodeID })
	if index < 0 || !recordNodeSupportsPersonalPlan(flow.NodeFlow.Nodes[index]) {
		return result, missing("node_personal_plan_not_found", "当前流程节点没有个人排期")
	}
	node := flow.NodeFlow.Nodes[index]
	var explicit []string
	if configengine.EffectiveNodeAssigneeMode(node) != NodeAssigneeModeRoleLinked {
		sets, err := loadRecordNodeAssigneeSets(ctx, tx, tenantID, projectID, recordID)
		if err != nil {
			return result, err
		}
		explicit = sets[nodeID]
	}
	eligible, _, err := resolveRecordNodeAssignees(ctx, tx, tenantID, projectID, recordID, record.RoleAssignments, node, explicit)
	if err != nil {
		return result, err
	}
	readable, err := canReadRecordManualNode(ctx, access, record, node, eligible[access.memberID()])
	if err != nil {
		return result, err
	}
	if !readable {
		return result, missing("node_personal_plan_not_found", "当前流程节点没有个人排期")
	}
	return recordManualNodeAccess{record: record, flow: flow, node: node, eligible: eligible}, nil
}

func recordNodeSupportsPersonalPlan(node ProjectWorkflowNode) bool {
	return node.Completion != automaticNodeCompletion && !node.Milestone
}

func canReadRecordManualNode(ctx context.Context, access recordAccess, record Record, node ProjectWorkflowNode, owner bool) (bool, error) {
	if !node.Restricted || owner || access.admin {
		return true, nil
	}
	delegation, err := resolveBusinessLineNodeGrant(ctx, access, record)
	return delegation == businessLineNodeSuperAdmin, err
}

// A record can leave and later return to the same published workflow. The
// migration revision prevents a prior visit's ledger from becoming current again.
const recordWorkflowEpochForRecordSQL = `COALESCE((SELECT migration.record_revision FROM record_workflow_migrations migration
	WHERE (migration.tenant_id,migration.project_id,migration.record_id)=(r.tenant_id,r.project_id,r.id)
	ORDER BY migration.record_revision DESC LIMIT 1),0)`

const recordNodePersonalPlanFlowMatch = `(p.tenant_id,p.project_id,p.record_id,p.flow_config_revision,p.flow_key)
	= (r.tenant_id,r.project_id,r.id,r.flow_config_revision,r.flow_key)`

const currentRecordNodePersonalPlan = recordNodePersonalPlanFlowMatch + ` AND p.workflow_epoch=` + recordWorkflowEpochForRecordSQL + ` AND p.node_id=$4`

func recordNodePlanBaseline(settings RecordPlanSettings, nodeID string) *Schedule {
	for i := range settings.NodeSchedules {
		if settings.NodeSchedules[i].NodeID == nodeID {
			return &settings.NodeSchedules[i].Schedule
		}
	}
	return nil
}

type recordNodePlanContribution struct {
	memberID string
	schedule Schedule
}

func loadRecordNodePlanContributions(ctx context.Context, access recordAccess, recordID, nodeID string, owners []string) ([]recordNodePlanContribution, error) {
	return queryRows(ctx, access.tx, func(row scanner) (recordNodePlanContribution, error) {
		var contribution recordNodePlanContribution
		err := row.Scan(&contribution.memberID, &contribution.schedule.StartDate, &contribution.schedule.DueDate, &contribution.schedule.EstimateMinutes)
		return contribution, err
	}, `SELECT owner.member_id, COALESCE(to_char(latest.start_date,'YYYY-MM-DD'),''),
		COALESCE(to_char(latest.due_date,'YYYY-MM-DD'),''),latest.estimate_minutes
		FROM records r CROSS JOIN unnest($5::text[]) owner(member_id)
		CROSS JOIN LATERAL (
			SELECT start_date,due_date,estimate_minutes FROM record_node_personal_plan_revisions p
			WHERE `+currentRecordNodePersonalPlan+` AND actor_member_id=owner.member_id AND change_kind='schedule'
			ORDER BY revision DESC LIMIT 1
		) latest
		WHERE (r.tenant_id,r.project_id,r.id)=($1,$2,$3)
		AND (latest.start_date IS NOT NULL OR latest.due_date IS NOT NULL OR latest.estimate_minutes IS NOT NULL)`,
		access.actor.TenantID, access.projectID, recordID, nodeID, owners)
}
