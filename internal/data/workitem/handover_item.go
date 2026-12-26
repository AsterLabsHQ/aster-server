package workitem

import (
	"context"
	"slices"

	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
)

// The group holds the project lock and has checked the previewed revisions.
func (s *Service) handoverItem(ctx context.Context, access recordAccess, revision int64, id string, input workitembiz.MemberHandoverInput) error {
	if err := access.requireVisible(ctx, id); err != nil {
		return err
	}
	record, err := access.fullRecord(ctx, id)
	if err != nil {
		return err
	}
	assignees, roles := workitembiz.HandoverAssignments(input, record)
	changed := assignees != nil || roles != nil
	if changed {
		update, err := normalizeRecordUpdate(access.actor, workitemtx.UpdateRecordTxInput{
			Revision: record.Revision, AssigneeIDs: assignees, RoleAssignments: roles,
		})
		if err != nil {
			return err
		}
		update.batch = true
		// A handover cannot fill previously empty nodes from role defaults.
		update.preserveNodeAssignees = true
		record, err = s.updateRecordInTransaction(ctx, access, revision, id, update, false)
		if err != nil {
			return err
		}
	} else if err := access.requireBatchUpdateActions(ctx, record); err != nil {
		return err
	}
	if record.HasNodeFlow && slices.Contains(input.Kinds, workitemmodel.HandoverNodeOwners) {
		nodesChanged, err := s.handoverNodeOwners(ctx, access, record, input)
		if err != nil {
			return err
		}
		changed = changed || nodesChanged
	}
	if !changed {
		return conflict("stale_revision", "工作项已更新，请刷新后重试")
	}
	return nil
}

func (s *Service) handoverNodeOwners(ctx context.Context, access recordAccess, record workitembiz.Record, input workitembiz.MemberHandoverInput) (bool, error) {
	tenantID := access.actor.TenantID()
	sets, err := loadRecordNodeAssigneeSets(ctx, access.tx, tenantID, access.projectID, record.ID)
	if err != nil || len(sets) == 0 {
		return false, err
	}
	// Role changes can revoke votes and change who may own a node.
	flow, state, err := loadRequiredRecordNodeFlow(ctx, access.tx, tenantID, access.projectID, record.ID)
	if err != nil {
		return false, err
	}
	changed := false
	current := state.CurrentAttempts()
	workflowComplete := record.Status == flow.NodeFlow.CompletedStatusID
	for _, node := range flow.NodeFlow.Nodes {
		index, ok := current[node.ID]
		phase := nodeInactive
		if ok {
			phase = state.Attempts[index].State
		}
		before := sets[node.ID]
		members := workitembiz.HandoverNodeMembers(input, phase, workflowComplete, before)
		if members == nil {
			continue
		}
		if !editableRecordNodeAssignees(node, record, flow, phase, access.admin) {
			return false, forbidden("node_assignees_edit_forbidden", "当前节点不可单独设置负责人")
		}
		if !validDefinitionIDs(members, maxRecordNodeAssignees) {
			return false, invalid("invalid_node_assignees", "请提供有效的工作项修订号、流程节点和最多 50 个不同的项目成员")
		}
		if err := validateRecordNodeAssigneeMembers(ctx, access, record, node, members); err != nil {
			return false, err
		}
		if err := s.requireNodeAssigneePublication(ctx, access, record, flow, node); err != nil {
			return false, err
		}
		if err := s.writeRecordNodeAssignees(ctx, access, &record, node.ID, before, members, &state, index, phase); err != nil {
			return false, err
		}
		changed = true
	}
	return changed, nil
}
