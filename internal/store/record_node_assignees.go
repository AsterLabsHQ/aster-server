package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"maps"
	"slices"

	"ones.local/backend/internal/authzsql"
	"ones.local/backend/internal/eventkit"
)

const recordNodeAssigneesChangedEvent = eventkit.RecordNodeAssigneesChangedEvent
const maxRecordNodeAssignees = 50
const activeRecordNodeEditorSQL = `pm.role IN ('admin','editor') AND m.disabled_at IS NULL`

func eligibleRecordNodeEditorSQL() string {
	return activeRecordNodeEditorSQL + ` AND ` + authzsql.RowVisible(authzsql.Table("r"), authzsql.Ref("pm.member_id"), authzsql.Ref("pm.role='admin'"), authzsql.NotDeleted)
}

type SetRecordNodeAssigneesInput struct {
	Revision  RecordNodeRevision `json:"revision"`
	MemberIDs []string           `json:"memberIds"`
	RoleID    string             `json:"roleId,omitempty"`
}

const currentRecordNodeAssignees = `FROM record_node_assignees owner JOIN records r
	ON (r.tenant_id,r.project_id,r.id,r.type_id,r.flow_config_revision,r.flow_key)
	 = (owner.tenant_id,owner.project_id,owner.record_id,owner.type_id,owner.flow_config_revision,owner.flow_key)
	WHERE (r.tenant_id,r.project_id,r.id)=($1,$2,$3)`

func loadRecordNodeAssigneeSets(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID string) (map[string][]string, error) {
	type assignment struct{ nodeID, memberID string }
	rows, err := queryRows(ctx, tx, func(row scanner) (assignment, error) {
		var entry assignment
		err := row.Scan(&entry.nodeID, &entry.memberID)
		return entry, err
	}, `SELECT owner.node_id,owner.member_id `+currentRecordNodeAssignees, tenantID, projectID, recordID)
	if err != nil {
		return nil, err
	}
	sets := make(map[string][]string)
	for _, row := range rows {
		sets[row.nodeID] = append(sets[row.nodeID], row.memberID)
	}
	for _, members := range sets {
		slices.Sort(members)
	}
	return sets, nil
}

func recordNodeProjectEditors(ctx context.Context, tx *sql.Tx, tenantID, projectID string, memberIDs []string) ([]string, error) {
	return queryRows(ctx, tx, func(row scanner) (string, error) {
		var id string
		err := row.Scan(&id)
		return id, err
	}, `SELECT pm.member_id FROM project_members pm
		JOIN tenant_members m ON (m.tenant_id,m.id)=(pm.tenant_id,pm.member_id)
		WHERE (pm.tenant_id,pm.project_id)=($1,$2) AND ($3::text[] IS NULL OR pm.member_id=ANY($3))
		AND `+activeRecordNodeEditorSQL, tenantID, projectID, memberIDs)
}

func recordNodeAssignableEditors(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID string, memberIDs []string) ([]string, error) {
	return queryRows(ctx, tx, func(row scanner) (string, error) {
		var id string
		err := row.Scan(&id)
		return id, err
	}, `SELECT pm.member_id FROM project_members pm
		JOIN tenant_members m ON (m.tenant_id,m.id)=(pm.tenant_id,pm.member_id)
		JOIN records r ON (r.tenant_id,r.project_id,r.id)=(pm.tenant_id,pm.project_id,$3)
		WHERE (pm.tenant_id,pm.project_id)=($1,$2) AND ($4::text[] IS NULL OR pm.member_id=ANY($4))
		AND `+eligibleRecordNodeEditorSQL(), tenantID, projectID, recordID, memberIDs)
}

func resolveRecordNodeAssignees(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID string, roles map[string][]string,
	node ProjectWorkflowNode, explicit []string) (map[string]bool, bool, error) {
	mode := effectiveNodeAssigneeMode(node)
	selected := explicit
	if mode == NodeAssigneeModeRoleLinked {
		selected = nil
		for _, role := range node.RoleIDs {
			selected = append(selected, roles[role]...)
		}
	}
	if node.Completion == automaticNodeCompletion || len(selected) == 0 {
		return nil, false, nil
	}
	var editors []string
	var err error
	if mode == NodeAssigneeModeRoleLinked {
		editors, err = recordNodeProjectEditors(ctx, tx, tenantID, projectID, selected)
	} else {
		editors, err = recordNodeAssignableEditors(ctx, tx, tenantID, projectID, recordID, selected)
	}
	if err != nil {
		return nil, false, err
	}
	eligible := recordNodeAssigneesFromEditors(roles, node, explicit, editors)
	return eligible, recordNodeAssigneesReady(node, roles, eligible), nil
}

func recordNodeAssigneesFromEditors(roles map[string][]string, node ProjectWorkflowNode, explicit, editors []string) map[string]bool {
	eligible := make(map[string]bool)
	mode := effectiveNodeAssigneeMode(node)
	for _, memberID := range editors {
		assigned := slices.Contains(explicit, memberID)
		if mode == NodeAssigneeModeRoleLinked {
			assigned = containsNodeRole(node.RoleIDs, roles, memberID)
		} else if mode == NodeAssigneeModeRoleScope {
			assigned = assigned && containsNodeRole(node.RoleIDs, roles, memberID)
		}
		if assigned {
			eligible[memberID] = true
		}
	}
	return eligible
}

func recordNodeAssigneesReady(node ProjectWorkflowNode, roles map[string][]string, eligible map[string]bool) bool {
	if len(eligible) == 0 {
		return false
	}
	if effectiveNodeAssigneeMode(node) != NodeAssigneeModeRoleLinked {
		return true
	}
	for _, role := range node.RoleIDs {
		if !slices.ContainsFunc(roles[role], func(memberID string) bool { return eligible[memberID] }) {
			return false
		}
	}
	return true
}

func editableRecordNodeAssignees(node ProjectWorkflowNode, record Record, flow recordFlowSnapshot, phase string, managesRestricted bool) bool {
	return effectiveNodeAssigneeMode(node) != NodeAssigneeModeRoleLinked &&
		recordNodeAssigneePhaseEditable(node, record, flow, phase, managesRestricted)
}

func recordNodeAssigneePhaseEditable(node ProjectWorkflowNode, record Record, flow recordFlowSnapshot, phase string, managesRestricted bool) bool {
	return record.ArchivedAt == nil && record.Status != flow.NodeFlow.CompletedStatusID &&
		node.Completion != automaticNodeCompletion &&
		phase != nodeCompleted && phase != nodeSkipped && (!node.Restricted || managesRestricted)
}

func activeNodeAssigneeRoles(node ProjectWorkflowNode, record Record) []string {
	var active []string
	for _, id := range node.RoleIDs {
		if slices.ContainsFunc(record.RoleDefinitions, func(role ProjectRoleDefinition) bool { return role.ID == id }) {
			active = append(active, id)
		}
	}
	return active
}

func assignableRecordNodeMembers(node ProjectWorkflowNode, roles map[string][]string, editors []string) []string {
	if effectiveNodeAssigneeMode(node) == NodeAssigneeModeDirect {
		return editors
	}
	var allowed []string
	for _, id := range editors {
		if containsNodeRole(node.RoleIDs, roles, id) {
			allowed = append(allowed, id)
		}
	}
	return allowed
}

func validateRecordNodeAssigneeMembers(ctx context.Context, access recordAccess, record Record, node ProjectWorkflowNode, members []string) error {
	if len(members) == 0 {
		return nil
	}
	editors, err := recordNodeAssignableEditors(ctx, access.tx, access.actor.TenantID, access.projectID, record.ID, members)
	if err != nil {
		return err
	}
	if len(assignableRecordNodeMembers(node, record.RoleAssignments, editors)) != len(members) {
		return invalid("invalid_node_assignee", "节点负责人须为分配范围内具有项目写权限的有效成员")
	}
	return nil
}

func canManageRestrictedRecordNode(ctx context.Context, access recordAccess, record Record) (bool, error) {
	if access.admin {
		return true, nil
	}
	role, err := resolveBusinessLineNodeGrant(ctx, access, record)
	return role == businessLineNodeSuperAdmin, err
}

func projectRecordNodeAssignees(ctx context.Context, access recordAccess, record Record, flow recordFlowSnapshot, result *RecordNodeFlow) error {
	if access.actor.IsApplication() {
		return nil
	}
	if !slices.ContainsFunc(flow.NodeFlow.Nodes, func(node ProjectWorkflowNode) bool { return node.Completion != automaticNodeCompletion }) {
		return nil
	}
	var sets map[string][]string
	manual := slices.ContainsFunc(flow.NodeFlow.Nodes, func(node ProjectWorkflowNode) bool {
		return effectiveNodeAssigneeMode(node) != NodeAssigneeModeRoleLinked
	})
	if manual {
		var err error
		sets, err = loadRecordNodeAssigneeSets(ctx, access.tx, access.actor.TenantID, access.projectID, record.ID)
		if err != nil {
			return err
		}
	}
	var canEdit bool
	managesRestricted := access.admin
	if !managesRestricted && record.ArchivedAt == nil && slices.ContainsFunc(flow.NodeFlow.Nodes, func(node ProjectWorkflowNode) bool { return node.Restricted }) {
		delegation, err := resolveBusinessLineNodeGrant(ctx, access, record)
		if err != nil {
			return err
		}
		managesRestricted = delegation == businessLineNodeSuperAdmin
	}
	if (manual || access.admin) && result.State == nodeActive && record.ArchivedAt == nil && (access.admin || access.projectEditor) {
		access.writing = false
		action, err := access.loadRecordActionAccess(ctx, record.ID)
		if err != nil {
			return err
		}
		canEdit, err = action.allows(ctx, access, record, action.policy.Update, false)
		if err != nil {
			return err
		}
	}
	canPublishManual := true
	if manual && canEdit {
		_, canPublish, err := recordPlanDraftPermissions(ctx, access, record, &flow)
		if err != nil {
			return err
		}
		canPublishManual = canPublish
	}
	var roleMembers []string
	for _, members := range record.RoleAssignments {
		roleMembers = append(roleMembers, members...)
	}
	var linkedEditors, manualEditors []string
	var canEditLinkedRoles bool
	if access.admin && canEdit {
		for i, definition := range flow.NodeFlow.Nodes {
			node := &result.Nodes[i]
			if effectiveNodeAssigneeMode(definition) == NodeAssigneeModeRoleLinked &&
				recordNodeAssigneePhaseEditable(definition, record, flow, node.State, managesRestricted) {
				node.EditableAssigneeRoleIDs = activeNodeAssigneeRoles(definition, record)
				node.CanEditAssignees = len(node.EditableAssigneeRoleIDs) > 0
				canEditLinkedRoles = canEditLinkedRoles || node.CanEditAssignees
			}
		}
	}
	if canEditLinkedRoles || len(roleMembers) != 0 && slices.ContainsFunc(flow.NodeFlow.Nodes, func(node ProjectWorkflowNode) bool {
		return node.Completion != automaticNodeCompletion && effectiveNodeAssigneeMode(node) == NodeAssigneeModeRoleLinked
	}) {
		selected := roleMembers
		if canEditLinkedRoles {
			selected = nil
		}
		var err error
		linkedEditors, err = recordNodeProjectEditors(ctx, access.tx, access.actor.TenantID, access.projectID, selected)
		if err != nil {
			return err
		}
		slices.Sort(linkedEditors)
	}
	if manual {
		selected := append([]string{}, roleMembers...)
		for _, members := range sets {
			selected = append(selected, members...)
		}
		if canEdit && slices.ContainsFunc(flow.NodeFlow.Nodes, func(node ProjectWorkflowNode) bool {
			return effectiveNodeAssigneeMode(node) == NodeAssigneeModeDirect
		}) {
			selected = nil // Direct selection needs the full roster visible for this work item.
		}
		var err error
		manualEditors, err = recordNodeAssignableEditors(ctx, access.tx, access.actor.TenantID, access.projectID, record.ID, selected)
		if err != nil {
			return err
		}
		slices.Sort(manualEditors)
	}
	for i, definition := range flow.NodeFlow.Nodes {
		if definition.Completion == automaticNodeCompletion {
			continue
		}
		node := &result.Nodes[i]
		node.AssigneeMode = effectiveNodeAssigneeMode(definition)
		editors := manualEditors
		if node.AssigneeMode == NodeAssigneeModeRoleLinked {
			editors = linkedEditors
		}
		eligible := recordNodeAssigneesFromEditors(record.RoleAssignments, definition, sets[node.NodeID], editors)
		node.AssigneeIDs = slices.Sorted(maps.Keys(eligible))
		canReadNodeDetails := record.ArchivedAt == nil && (!definition.Restricted || managesRestricted || eligible[access.actor.MemberID])
		node.CanReadPersonalPlan = !definition.Milestone && canReadNodeDetails
		node.CanReadNodeTasks = definition.Milestone && canReadNodeDetails
		if node.AssigneeMode == NodeAssigneeModeRoleLinked {
			if node.CanEditAssignees {
				node.AssignableMemberIDs = linkedEditors
			}
		} else if canEdit && (canPublishManual || definition.Milestone) &&
			editableRecordNodeAssignees(definition, record, flow, node.State, managesRestricted) {
			node.CanEditAssignees = true
			node.AssignableMemberIDs = assignableRecordNodeMembers(definition, record.RoleAssignments, editors)
		}
	}
	return nil
}

func (s *Store) SetRecordNodeAssignees(ctx context.Context, actor Principal, projectID, recordID, nodeID string,
	input SetRecordNodeAssigneesInput) (RecordNodeFlow, error) {
	ctx = s.withNotificationWriter(ctx)
	if actor.IsApplication() {
		return RecordNodeFlow{}, applicationOperationForbidden()
	}
	if !input.Revision.Valid() || !configIdentifier.MatchString(nodeID) || input.MemberIDs == nil || !validDefinitionIDs(input.MemberIDs, maxRecordNodeAssignees) ||
		(input.RoleID != "" && !configIdentifier.MatchString(input.RoleID)) {
		return RecordNodeFlow{}, invalid("invalid_node_assignees", "请提供有效的工作项修订号、流程节点和最多 50 个不同的项目成员")
	}
	members := slices.Clone(input.MemberIDs)
	slices.Sort(members)
	var result RecordNodeFlow
	err := s.writeProjectWithTenantGuard(ctx, actor, projectID, "", true, func(tx *sql.Tx, configRevision int64) error {
		access, err := loadRecordWriteAccess(ctx, tx, actor, projectID)
		if err != nil {
			return err
		}
		if err := access.requireVisible(ctx, recordID); err != nil {
			return err
		}
		record, err := findRecord(ctx, tx, actor.TenantID, projectID, recordID)
		if err != nil {
			return err
		}
		action, err := access.loadRecordActionAccess(ctx, recordID)
		if err != nil {
			return err
		}
		if err := action.require(ctx, access, record, action.policy.Update, true); err != nil {
			return err
		}
		flow, state, err := loadRequiredRecordNodeFlow(ctx, tx, actor.TenantID, projectID, recordID)
		if err != nil {
			return err
		}
		i := slices.IndexFunc(flow.NodeFlow.Nodes, func(node ProjectWorkflowNode) bool { return node.ID == nodeID })
		if i < 0 {
			return missing("node_not_found", "节点不存在")
		}
		node := flow.NodeFlow.Nodes[i]
		current, hasAttempt := state.currentAttempts()[nodeID]
		phase, attempt := nodeInactive, 0
		if hasAttempt {
			phase, attempt = state.Attempts[current].State, state.Attempts[current].Attempt
		}
		managesRestricted := access.admin
		if node.Restricted && !managesRestricted {
			managesRestricted, err = canManageRestrictedRecordNode(ctx, access, record)
			if err != nil {
				return err
			}
		}
		if input.RoleID != "" {
			if effectiveNodeAssigneeMode(node) != NodeAssigneeModeRoleLinked {
				return invalid("invalid_linked_node_role", "仅与角色联动的节点可以按角色设置负责人")
			}
			if !access.admin {
				return &Error{Code: "project_admin_required", Message: "需要项目管理员权限", Status: 403}
			}
			if !recordNodeAssigneePhaseEditable(node, record, flow, phase, managesRestricted) {
				return &Error{Code: "node_assignees_edit_forbidden", Message: "当前节点不可设置负责人", Status: 403}
			}
			if !slices.Contains(activeNodeAssigneeRoles(node, record), input.RoleID) {
				return invalid("invalid_linked_node_role", "请选择当前工作项在该节点启用的联动角色")
			}
			request := nodeAssigneeRevisionRequest(nodeID, attempt, input.RoleID, nil)
			if err := access.requireRecordNodeRevision(ctx, record, request, input.Revision); err != nil {
				return err
			}
			update := recordUpdate{UpdateRecordInput: UpdateRecordInput{
				Revision: record.Revision, RoleAssignments: map[string][]string{input.RoleID: members},
			}, roleAssignmentPatchID: input.RoleID}
			updated, err := updateRecordInTransaction(ctx, access, configRevision, record.ID, update, false)
			if err != nil {
				return err
			}
			if updated.Revision != record.Revision {
				record, err = findRecord(ctx, tx, actor.TenantID, projectID, recordID)
				if err != nil {
					return err
				}
				state, err = loadRecordNodeState(ctx, tx, actor.TenantID, projectID, recordID, flow.NodeFlow.Nodes)
				if err != nil {
					return err
				}
			}
			result, err = projectNodeFlowForAccess(ctx, access, record, flow, state)
			return err
		}
		if !editableRecordNodeAssignees(node, record, flow, phase, managesRestricted) {
			return &Error{Code: "node_assignees_edit_forbidden", Message: "当前节点不可单独设置负责人", Status: 403}
		}
		if err := validateRecordNodeAssigneeMembers(ctx, access, record, node, members); err != nil {
			return err
		}
		sets, err := loadRecordNodeAssigneeSets(ctx, tx, actor.TenantID, projectID, recordID)
		if err != nil {
			return err
		}
		before := sets[nodeID]
		changed := !slices.Equal(before, members)
		if changed && !node.Milestone {
			if err := requireRecordPlanLivePublication(ctx, access, record, &flow); err != nil {
				return err
			}
		}
		candidates, err := recordNodeRevisionRosterCandidates(ctx, access, record, node)
		if err != nil {
			return err
		}
		if err := access.requireRecordNodeRevision(ctx, record, nodeAssigneeRevisionRequest(nodeID, attempt, "", candidates), input.Revision); err != nil {
			return err
		}
		if changed {
			if err := writeRecordNodeAssignees(ctx, access, &record, nodeID, before, members, &state, current, phase); err != nil {
				return err
			}
		}
		result, err = projectNodeFlowForAccess(ctx, access, record, flow, state)
		return err
	})
	return result, err
}

func writeRecordNodeAssignees(ctx context.Context, access recordAccess, record *Record, nodeID string, before, members []string,
	state *recordNodeState, current int, phase string) error {
	return writeRecordNodeAssigneesWithAudit(ctx, access, record, nodeID, before, members, state, current, phase, nil)
}

func writeRecordNodeAssigneesWithAudit(ctx context.Context, access recordAccess, record *Record, nodeID string, before, members []string,
	state *recordNodeState, current int, phase string, receipt *crossSpaceNodeAssignmentAudit,
) error {
	tx, actor, projectID := access.tx, access.actor, access.projectID
	removed := slices.DeleteFunc(slices.Clone(before), func(memberID string) bool { return slices.Contains(members, memberID) })
	added := slices.DeleteFunc(slices.Clone(members), func(memberID string) bool { return slices.Contains(before, memberID) })
	if len(removed) > 0 {
		if _, err := tx.ExecContext(ctx, `DELETE FROM record_node_assignees owner USING records r
			WHERE (r.tenant_id,r.project_id,r.id,owner.node_id)=($1,$2,$3,$4)
			AND (owner.tenant_id,owner.project_id,owner.record_id,owner.flow_config_revision,owner.flow_key)
			 = (r.tenant_id,r.project_id,r.id,r.flow_config_revision,r.flow_key) AND owner.member_id=ANY($5::text[])`,
			actor.TenantID, projectID, record.ID, nodeID, removed); err != nil {
			return err
		}
	}
	if len(added) > 0 {
		if err := insertRecordNodeAssigneeSets(ctx, tx, actor.TenantID, projectID, record.ID, map[string][]string{nodeID: added}); err != nil {
			return err
		}
	}
	if err := bumpPlanDependencyRevision(ctx, tx, actor.TenantID, projectID, record); err != nil {
		return err
	}
	if phase == nodeActive {
		attempt := &state.Attempts[current]
		changed := false
		for _, id := range before {
			if !slices.Contains(members, id) {
				changed = invalidateRecordNodeAttemptVotes(attempt, id) || changed
			}
		}
		if changed {
			if err := saveRecordNodeState(ctx, tx, actor.TenantID, projectID, record.ID, *state); err != nil {
				return err
			}
			revoked := []recordNodeAttemptRef{{NodeID: nodeID, Attempt: attempt.Attempt}}
			var audit crossSpaceEventAudit
			if receipt != nil {
				receipt.revoked = revoked
				audit = receipt
			}
			if err := appendProjectEventWithChanges(ctx, tx, actor, projectID, "work_item.node_confirmations_revoked",
				recordResource(*record), map[string][]recordNodeAttemptRef{"attempts": revoked}, nil, audit); err != nil {
				return err
			}
		}
	}
	if err := access.requireRecordAudienceAfterWrite(ctx, record.ID); err != nil {
		return err
	}
	if receipt != nil {
		return receipt.append(ctx, actor, recordNodeAssigneesChangedEvent, recordResource(*record),
			recordNodeAssigneesChangedData(record.WorkflowID, nodeID, before, members))
	}
	return appendRecordNodeAssigneesChanged(ctx, tx, actor, projectID, *record, nodeID, before, members)
}

func insertRecordNodeAssigneeSets(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID string, sets map[string][]string) error {
	if len(sets) == 0 {
		return nil
	}
	raw, err := json.Marshal(sets)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO record_node_assignees
		(tenant_id,project_id,record_id,type_id,flow_config_revision,flow_key,node_id,member_id)
		SELECT r.tenant_id,r.project_id,r.id,r.type_id,r.flow_config_revision,r.flow_key,node.id,member.id
		FROM records r CROSS JOIN jsonb_each($4::jsonb) node(id,members)
		CROSS JOIN LATERAL jsonb_array_elements_text(node.members) member(id)
		WHERE (r.tenant_id,r.project_id,r.id)=($1,$2,$3)`, tenantID, projectID, recordID, string(raw))
	return err
}

func appendRecordNodeAssigneesChanged(ctx context.Context, tx *sql.Tx, actor Principal, projectID string, record Record, nodeID string, before, members []string) error {
	return appendEvent(ctx, tx, actor, projectID, recordNodeAssigneesChangedEvent, recordResource(record),
		recordNodeAssigneesChangedData(record.WorkflowID, nodeID, before, members))
}

func recordNodeAssigneesChangedData(workflowID, nodeID string, before, members []string) map[string]any {
	return map[string]any{
		"nodeId": nodeID, "workflowId": workflowID, "previousMemberIds": sliceOrEmpty(before), "memberIds": members,
	}
}

func appendRecordNodeAssigneeRefillEvents(ctx context.Context, tx *sql.Tx, actor Principal, projectID string, record Record, refills map[string][]string) error {
	for _, nodeID := range slices.Sorted(maps.Keys(refills)) {
		members := refills[nodeID]
		if err := appendRecordNodeAssigneesChanged(ctx, tx, actor, projectID, record, nodeID, nil, members); err != nil {
			return err
		}
	}
	return nil
}
