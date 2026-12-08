package store

import (
	"context"
	"database/sql"
	"net/http"
	"slices"
)

func normalizeRecordPlanDraftAssignees(ids []string) ([]string, error) {
	if !validDefinitionIDs(ids, maxRecordNodeAssignees) {
		return nil, invalid("invalid_plan_draft_assignees", "负责人须为至多 50 个不同的有效成员标识")
	}
	return sliceOrEmpty(slices.Sorted(slices.Values(ids))), nil
}

type draftManualNodeAssignees struct {
	record  Record
	node    ProjectWorkflowNode
	state   recordNodeState
	current int
	phase   string
	members []string
}

func (draft recordPlanDraftAccess) loadManualNodeAssignees(ctx context.Context, row RecordPlanRow) (draftManualNodeAssignees, error) {
	access := draft.access
	var result draftManualNodeAssignees
	if row.Kind != "node" || row.RecordID != draft.root.ID || row.IsMilestone || row.NodeID == "" {
		return result, invalidRecordPlanDraft()
	}
	if access.actor.IsApplication() {
		return result, applicationOperationForbidden()
	}
	actor, projectID := access.actor, access.projectID
	record, err := findRecord(ctx, access.tx, actor.TenantID, projectID, row.RecordID)
	if err != nil {
		return result, err
	}
	flow, state, err := loadRequiredRecordNodeFlow(ctx, access.tx, actor.TenantID, projectID, record.ID)
	if err != nil {
		return result, err
	}
	index := slices.IndexFunc(flow.NodeFlow.Nodes, func(node ProjectWorkflowNode) bool { return node.ID == row.NodeID })
	if index < 0 {
		return result, incompleteRecordPlanScheduleScope()
	}
	node := flow.NodeFlow.Nodes[index]
	current, hasAttempt := state.currentAttempts()[node.ID]
	phase := nodeInactive
	if hasAttempt {
		phase = state.Attempts[current].State
	}
	managesRestricted := access.admin
	if node.Restricted && !managesRestricted {
		managesRestricted, err = canManageRestrictedRecordNode(ctx, access, record)
		if err != nil {
			return result, err
		}
	}
	if node.Milestone || !editableRecordNodeAssignees(node, record, flow, phase, managesRestricted) {
		return result, &Error{Code: "node_assignees_edit_forbidden", Message: "当前节点不可单独设置负责人", Status: http.StatusForbidden}
	}
	sets, err := loadRecordNodeAssigneeSets(ctx, access.tx, actor.TenantID, projectID, record.ID)
	if err != nil {
		return result, err
	}
	return draftManualNodeAssignees{record: record, node: node, state: state, current: current, phase: phase, members: sliceOrEmpty(sets[node.ID])}, nil
}

// Drafts compare stored explicit membership. Role-linked or otherwise
// filtered projection can omit assignments that are still present in storage.
func (draft recordPlanDraftAccess) readDraftAssignees(ctx context.Context, row RecordPlanRow) ([]string, error) {
	if row.Kind == "task" {
		if draft.access.actor.IsApplication() {
			return nil, applicationOperationForbidden()
		}
		if !row.CanEditTaskDependencies {
			return nil, recordActionForbidden()
		}
		return sliceOrEmpty(slices.Sorted(slices.Values(row.AssigneeIDs))), nil
	}
	node, err := draft.loadManualNodeAssignees(ctx, row)
	return node.members, err
}

func (draft recordPlanDraftAccess) validateDraftAssignees(ctx context.Context, row RecordPlanRow, members []string) error {
	if row.Kind == "task" {
		if _, err := draft.readDraftAssignees(ctx, row); err != nil {
			return err
		}
		access := draft.access
		return validateAssignees(ctx, access.tx, access.actor.TenantID, access.projectID, members)
	}
	node, err := draft.loadManualNodeAssignees(ctx, row)
	if err != nil {
		return err
	}
	return validateRecordNodeAssigneeMembers(ctx, draft.access, node.record, node.node, members)
}

func validateAssignees(ctx context.Context, tx *sql.Tx, tenantID, projectID string, memberIDs []string) error {
	for _, memberID := range memberIDs {
		var found bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM project_members pm
			JOIN tenant_members m ON (m.tenant_id, m.id) = (pm.tenant_id, pm.member_id)
			WHERE pm.tenant_id = $1 AND pm.project_id = $2 AND pm.member_id = $3 AND m.disabled_at IS NULL)`,
			tenantID, projectID, memberID).Scan(&found); err != nil {
			return err
		}
		if !found {
			return invalid("invalid_assignee", "执行人员必须是当前项目的成员")
		}
	}
	return nil
}

func (draft recordPlanDraftAccess) applyDraftNodeAssignees(ctx context.Context, row RecordPlanRow, members []string) error {
	access := draft.access
	node, err := draft.loadManualNodeAssignees(ctx, row)
	if err != nil {
		return err
	}
	action, err := access.loadRecordActionAccess(ctx, node.record.ID)
	if err != nil {
		return err
	}
	if err := action.require(ctx, access, node.record, action.policy.Update, true); err != nil {
		return err
	}
	if err := requireRecordPlanLivePublication(ctx, access, node.record, draft.flow); err != nil {
		return err
	}
	if err := validateRecordNodeAssigneeMembers(ctx, access, node.record, node.node, members); err != nil {
		return err
	}
	if slices.Equal(node.members, members) {
		return nil
	}
	return writeRecordNodeAssignees(ctx, access, &node.record, node.node.ID, node.members, sliceOrEmpty(members), &node.state, node.current, node.phase)
}
