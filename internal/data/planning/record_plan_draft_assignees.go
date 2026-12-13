package planning

import (
	"context"
	"database/sql"
	"net/http"
	"slices"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	planningbiz "github.com/AsterLabsHQ/aster-server/internal/biz/planning"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/authzsql"
)

const activeRecordNodeEditorSQL = `pm.role IN ('admin','editor') AND m.disabled_at IS NULL`

func normalizeRecordPlanDraftAssignees(ids []string) ([]string, error) {
	if !validDefinitionIDs(ids, workitemmodel.MaxRecordNodeAssignees) {
		return nil, planningbiz.Invalid("invalid_plan_draft_assignees", "负责人须为至多 50 个不同的有效成员标识")
	}
	return sliceOrEmpty(slices.Sorted(slices.Values(ids))), nil
}

type draftManualNodeAssignees struct {
	record  workitemmodel.Record
	node    configmodel.ProjectWorkflowNode
	state   workitemmodel.RecordNodeState
	current int
	phase   string
	members []string
}

func loadRecordNodeAssigneeSets(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID string) (map[string][]string, error) {
	type assignment struct{ nodeID, memberID string }
	qRows, qErr := tx.QueryContext(ctx, `SELECT owner.node_id,owner.member_id FROM record_node_assignees owner JOIN records r
		ON (r.tenant_id,r.project_id,r.id,r.type_id,r.flow_config_revision,r.flow_key)
		 = (owner.tenant_id,owner.project_id,owner.record_id,owner.type_id,owner.flow_config_revision,owner.flow_key)
		WHERE (r.tenant_id,r.project_id,r.id)=($1,$2,$3)`, tenantID, projectID, recordID)
	items, err := scanRows(qRows, qErr, func(row scanner) (assignment, error) {
		var entry assignment
		err := row.Scan(&entry.nodeID, &entry.memberID)
		return entry, err
	})
	if err != nil {
		return nil, err
	}
	sets := make(map[string][]string)
	for _, row := range items {
		sets[row.nodeID] = append(sets[row.nodeID], row.memberID)
	}
	for _, members := range sets {
		slices.Sort(members)
	}
	return sets, nil
}

func recordNodeAssignableEditors(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID string, memberIDs []string) ([]string, error) {
	qRows, qErr := tx.QueryContext(ctx, `SELECT pm.member_id FROM project_members pm
		JOIN tenant_members m ON (m.tenant_id,m.id)=(pm.tenant_id,pm.member_id)
		JOIN records r ON (r.tenant_id,r.project_id,r.id)=(pm.tenant_id,pm.project_id,$3)
		WHERE (pm.tenant_id,pm.project_id)=($1,$2) AND ($4::text[] IS NULL OR pm.member_id=ANY($4))
		AND `+activeRecordNodeEditorSQL+` AND `+authzsql.RowVisible(authzsql.Table("r"), authzsql.Ref("pm.member_id"), authzsql.Ref("pm.role='admin'"), authzsql.NotDeleted),
		tenantID, projectID, recordID, memberIDs)
	return scanRows(qRows, qErr, func(row scanner) (string, error) {
		var id string
		err := row.Scan(&id)
		return id, err
	})
}

func validateRecordNodeAssigneeMembers(ctx context.Context, access planAccess, record workitemmodel.Record, node configmodel.ProjectWorkflowNode, members []string) error {
	if len(members) == 0 {
		return nil
	}
	editors, err := recordNodeAssignableEditors(ctx, access.tx, access.tenantID(), access.projectID, record.ID, members)
	if err != nil {
		return err
	}
	if len(workitemmodel.AssignableRecordNodeMembers(node, record.RoleAssignments, editors)) != len(members) {
		return planningbiz.Invalid("invalid_node_assignee", "节点负责人须为分配范围内具有项目写权限的有效成员")
	}
	return nil
}

func (draft recordPlanDraftAccess) loadManualNodeAssignees(ctx context.Context, row planningbiz.RecordPlanRow) (draftManualNodeAssignees, error) {
	access := draft.access
	var result draftManualNodeAssignees
	if row.Kind != "node" || row.RecordID != draft.root.ID || row.IsMilestone || row.NodeID == "" {
		return result, planningbiz.InvalidRecordPlanDraft()
	}
	if access.actor.IsApplication() {
		return result, applicationOperationForbidden()
	}
	projectID := access.projectID
	record, err := findRecord(ctx, access.tx, access.tenantID(), projectID, row.RecordID)
	if err != nil {
		return result, err
	}
	reader, err := access.requireWorkItemNodeReads()
	if err != nil {
		return result, err
	}
	flow, state, err := reader.LoadRequiredRecordNodeFlowTx(ctx, access.tx, access.tenantID(), projectID, record.ID)
	if err != nil {
		return result, err
	}
	index := slices.IndexFunc(flow.NodeFlow.Nodes, func(node configmodel.ProjectWorkflowNode) bool { return node.ID == row.NodeID })
	if index < 0 {
		return result, incompleteRecordPlanScheduleScope()
	}
	node := flow.NodeFlow.Nodes[index]
	current, hasAttempt := state.CurrentAttempts()[node.ID]
	phase := workitemmodel.NodeInactive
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
	if node.Milestone || !workitemmodel.EditableRecordNodeAssignees(node, record, flow, phase, managesRestricted) {
		return result, &errs.Error{Code: "node_assignees_edit_forbidden", Message: "当前节点不可单独设置负责人", Status: http.StatusForbidden}
	}
	sets, err := loadRecordNodeAssigneeSets(ctx, access.tx, access.tenantID(), projectID, record.ID)
	if err != nil {
		return result, err
	}
	return draftManualNodeAssignees{record: record, node: node, state: state, current: current, phase: phase, members: sliceOrEmpty(sets[node.ID])}, nil
}

func (draft recordPlanDraftAccess) readDraftAssignees(ctx context.Context, row planningbiz.RecordPlanRow) ([]string, error) {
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

func (draft recordPlanDraftAccess) validateDraftAssignees(ctx context.Context, row planningbiz.RecordPlanRow, members []string) error {
	if row.Kind == "task" {
		if _, err := draft.readDraftAssignees(ctx, row); err != nil {
			return err
		}
		access := draft.access
		return validateAssignees(ctx, access.tx, access.tenantID(), access.projectID, members)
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
			return planningbiz.Invalid("invalid_assignee", "执行人员必须是当前项目的成员")
		}
	}
	return nil
}

func (draft recordPlanDraftAccess) applyDraftNodeAssignees(ctx context.Context, row planningbiz.RecordPlanRow, members []string) error {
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
	pipeline, err := access.requireWorkItemPipeline()
	if err != nil {
		return err
	}
	return pipeline.WriteRecordNodeAssigneesTx(ctx, access.tx, access.workItemAccess(), &node.record, node.node.ID, node.members, sliceOrEmpty(members), &node.state, node.current, node.phase)
}
