package workitem

import (
	"context"
	"database/sql"
	"maps"
	"slices"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configengine"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	planningmodel "github.com/AsterLabsHQ/aster-server/internal/biz/planning/model"
	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/authzsql"
)

type recordManualNodeAccess struct {
	record   workitembiz.Record
	flow     *recordFlowSnapshot
	node     configmodel.ProjectWorkflowNode
	eligible map[string]bool
}

// Personal plans and work-time registration share the same pinned workflow,
// current node roster and restricted-node authority.
func loadRecordManualNodeAccess(ctx context.Context, access recordAccess, recordID, nodeID string, includeArchived bool) (recordManualNodeAccess, error) {
	if err := access.requireRecordVisibility(ctx, recordID, !includeArchived); err != nil {
		return recordManualNodeAccess{}, err
	}
	tx, tenantID, projectID := access.tx, access.actor.TenantID(), access.projectID
	record, err := lookupFullRecord(ctx, tx, tenantID, projectID, recordID, includeArchived)
	if err != nil {
		return recordManualNodeAccess{}, err
	}
	flow, err := recordNodeFlow(ctx, tx, tenantID, projectID, recordID)
	if err != nil {
		return recordManualNodeAccess{}, err
	}
	if flow == nil || flow.NodeFlow == nil {
		return recordManualNodeAccess{}, missing("record_node_flow_not_found", "当前工作项未使用节点流程")
	}
	index := slices.IndexFunc(flow.NodeFlow.Nodes, func(node configmodel.ProjectWorkflowNode) bool { return node.ID == nodeID })
	if index < 0 || flow.NodeFlow.Nodes[index].Completion == automaticNodeCompletion || flow.NodeFlow.Nodes[index].Milestone {
		return recordManualNodeAccess{}, missing("node_personal_plan_not_found", "当前流程节点没有个人排期")
	}
	node := flow.NodeFlow.Nodes[index]
	var explicit []string
	if configengine.EffectiveNodeAssigneeMode(node) != nodeAssigneeModeRoleLinked {
		sets, err := loadRecordNodeAssigneeSets(ctx, tx, tenantID, projectID, recordID)
		if err != nil {
			return recordManualNodeAccess{}, err
		}
		explicit = sets[nodeID]
	}
	eligible, _, err := resolveRecordNodeAssigneesWithReady(ctx, tx, tenantID, projectID, recordID, record.RoleAssignments, node, explicit)
	if err != nil {
		return recordManualNodeAccess{}, err
	}
	if node.Restricted && !eligible[access.memberID()] && !access.admin {
		delegation, err := resolveBusinessLineNodeGrant(ctx, access, record)
		if err != nil {
			return recordManualNodeAccess{}, err
		}
		if delegation != businessLineNodeSuperAdmin {
			return recordManualNodeAccess{}, missing("node_personal_plan_not_found", "当前流程节点没有个人排期")
		}
	}
	return recordManualNodeAccess{record: record, flow: flow, node: node, eligible: eligible}, nil
}

// AuthorizeRecordNodePersonalPlanTx projects the work-item authority and
// returns a transaction-bound check of the runtime phase for editing.
func AuthorizeRecordNodePersonalPlanTx(ctx context.Context, tx *sql.Tx, actor planningmodel.Actor, projectID, recordID, nodeID string, write bool) (planningmodel.PersonalPlanAuthority, error) {
	principal := workitembiz.Actor{Subject: actor.Subject, Bearer: actor.Bearer, RequestID: actor.RequestID, SystemTenantID: actor.SystemTenantID}
	var access recordAccess
	var err error
	if write {
		access, err = loadRecordWriteAccess(ctx, tx, principal, projectID)
	} else {
		var revision int64
		access, revision, err = authorizeRecordResourceRead(ctx, tx, principal, projectID, "record_node_personal_plan.read")
		if err == nil && revision == 0 {
			err = conflict("project_unpublished", "项目尚未发布工作项配置")
		}
	}
	if err != nil {
		return planningmodel.PersonalPlanAuthority{}, err
	}
	scope, err := loadRecordManualNodeAccess(ctx, access, recordID, nodeID, false)
	if err != nil {
		return planningmodel.PersonalPlanAuthority{}, err
	}
	record, flow, node := scope.record, scope.flow, scope.node
	if write {
		if err := requireRecordMutable(record); err != nil {
			return planningmodel.PersonalPlanAuthority{}, err
		}
	}
	isOwner := scope.eligible[access.memberID()]
	revision, err := access.workItemRevision(ctx, recordID, authzsql.Active)
	if err != nil {
		return planningmodel.PersonalPlanAuthority{}, err
	}
	return planningmodel.PersonalPlanAuthority{
		ConfiguredMode:   configengine.EffectiveNodeScheduleMode(node),
		RecordRevision:   record.Revision,
		WorkItemRevision: planningmodel.WorkItemRevision(revision),
		Owners:           slices.Sorted(maps.Keys(scope.eligible)),
		IsOwner:          isOwner,
		ProjectAdmin:     access.admin,
		CanChangeMode: func(ctx context.Context, phase string) (bool, error) {
			if access.actor.IsApplication() || (!access.admin && !access.projectEditor) || (!access.admin && !isOwner) ||
				record.Termination != nil || record.Freeze != nil ||
				!workitemmodel.RecordNodeAssigneePhaseEditable(node, record, *flow, phase, true) {
				return false, nil
			}
			action, err := access.loadRecordActionAccess(ctx, recordID)
			if err != nil {
				return false, err
			}
			return action.allows(ctx, access, record, action.policy.Update, access.writing)
		},
	}, nil
}
