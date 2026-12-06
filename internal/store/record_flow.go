package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"maps"
	"slices"
)

type RecordFlowTransition struct {
	From    string                `json:"from"`
	To      string                `json:"to"`
	RoleIDs []string              `json:"roleIds,omitempty"`
	Form    *RecordTransitionForm `json:"form,omitempty"`
}

type RecordTransitionForm struct {
	ID     string  `json:"id"`
	Name   string  `json:"name"`
	Fields []Field `json:"fields"`
}

// A type and selected workflow share one snapshot per project revision.
type recordFlowSnapshot struct {
	InitialStatusID string                           `json:"initialStatusId"`
	Statuses        []WorkflowStatus                 `json:"statuses"`
	Transitions     []ProjectWorkflowTransition      `json:"transitions"`
	Forms           map[string]*RecordTransitionForm `json:"forms,omitempty"`
	Roles           []ProjectRoleDefinition          `json:"roles,omitempty"`
	NodeFlow        *ProjectNodeFlow                 `json:"nodeFlow,omitempty"`
}

func (flow recordFlowSnapshot) apply(record *Record, workflowID string) {
	record.WorkflowID = workflowID
	record.RoleDefinitions = activeRecordRoles(flow.Roles, record.inactiveRoleIDs)
	record.HasNodeFlow = flow.NodeFlow != nil
	record.Workflow = &Workflow{
		InitialStatusID: flow.InitialStatusID, Statuses: flow.Statuses,
		Transitions: make([]WorkflowTransition, 0, len(flow.Transitions)),
	}
	record.FlowTransitions = make([]RecordFlowTransition, 0, len(flow.Transitions))
	for _, edge := range flow.Transitions {
		record.Workflow.Transitions = append(record.Workflow.Transitions, WorkflowTransition{From: edge.From, To: edge.To})
		record.FlowTransitions = append(record.FlowTransitions, RecordFlowTransition{
			From: edge.From, To: edge.To, RoleIDs: edge.RoleIDs, Form: flow.Forms[edge.FormID],
		})
	}
}

func projectWorkflowRoleDefinitions(config ProjectDefinition, kind ProjectWorkItemType) []ProjectRoleDefinition {
	roles := indexBy(config.Roles, func(role ProjectRoleDefinition) string { return role.ID })
	definitions := make([]ProjectRoleDefinition, 0, len(kind.RoleIDs))
	for _, id := range kind.RoleIDs {
		definitions = append(definitions, roles[id])
	}
	return definitions
}

func buildRecordFlow(config ProjectDefinition, kind ProjectWorkItemType, workflowID string, fallback *Workflow) (recordFlowSnapshot, error) {
	flow := recordFlowSnapshot{Roles: projectWorkflowRoleDefinitions(config, kind)}
	if workflowID == "" {
		flow.InitialStatusID, flow.Statuses = fallback.InitialStatusID, fallback.Statuses
		for _, edge := range fallback.Transitions {
			flow.Transitions = append(flow.Transitions, ProjectWorkflowTransition{From: edge.From, To: edge.To})
		}
		return flow, nil
	}
	index := slices.IndexFunc(config.Workflows, func(workflow ProjectWorkflow) bool { return workflow.ID == workflowID })
	if index < 0 || !slices.Contains(kind.WorkflowIDs, workflowID) {
		return recordFlowSnapshot{}, invalid("invalid_workflow", "请选择当前工作项类型已配置的流程")
	}
	// Compile only the selected workflow. The definition and its reusable
	// resources still store the authored references for future edits.
	config.Workflows = config.Workflows[index : index+1]
	compiled, err := expandProjectReviewElements(config)
	if err != nil {
		return recordFlowSnapshot{}, err
	}
	workflow := compiled.Workflows[0]
	flow.InitialStatusID, flow.Statuses, flow.Transitions = workflow.InitialStatusID, workflow.Statuses, workflow.Transitions
	flow.NodeFlow = withoutNodeResourceLinks(workflow.NodeFlow)
	forms := indexBy(config.Forms, func(form ProjectForm) string { return form.ID })
	fields := indexBy(config.Fields, func(field ProjectField) string { return field.ID })
	bindings := indexBy(kind.FieldBindings, func(binding ProjectFieldBinding) string { return binding.FieldID })
	flow.Forms = map[string]*RecordTransitionForm{}
	addForm := func(id string) {
		if id == "" || flow.Forms[id] != nil {
			return
		}
		definition := forms[id]
		form := &RecordTransitionForm{ID: definition.ID, Name: definition.Name, Fields: make([]Field, 0, len(definition.Fields))}
		for _, field := range definition.Fields {
			configured := bindings[field.FieldID].asProjectField(fields[field.FieldID])
			configured.Required = field.Required
			form.Fields = append(form.Fields, configured)
		}
		flow.Forms[id] = form
	}
	for _, edge := range workflow.Transitions {
		addForm(edge.FormID)
	}
	if flow.NodeFlow != nil {
		for _, node := range flow.NodeFlow.Nodes {
			addForm(node.FormID)
		}
	}
	return flow, nil
}

func pinRecordFlow(ctx context.Context, tx *sql.Tx, tenantID, projectID string, configRevision int64, record Record, flow recordFlowSnapshot) error {
	encoded, err := json.Marshal(flow)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO project_record_flows (tenant_id, project_id, config_revision, type_id, flow_key, snapshot)
		VALUES ($1, $2, $3, $4, $5, $6) ON CONFLICT (tenant_id, project_id, config_revision, type_id, flow_key) DO NOTHING`,
		tenantID, projectID, configRevision, record.TypeID, record.WorkflowID, string(encoded))
	return err
}

func normalizeRecordRoles(input map[string][]string) (map[string][]string, error) {
	if input == nil {
		return nil, nil
	}
	assignments := make(map[string][]string, len(input))
	if len(input) > 80 {
		return nil, invalid("invalid_role_assignments", "每条工作项最多可分配 80 种流程角色")
	}
	for roleID, members := range input {
		if !configIdentifier.MatchString(roleID) || members == nil {
			return nil, invalid("invalid_role_assignments", "流程角色标识或人员列表无效")
		}
		for _, member := range members {
			if !configIdentifier.MatchString(member) {
				return nil, invalid("invalid_role_assignments", "流程角色人员标识无效")
			}
		}
		ids, err := normalizeAssignees(members)
		if err != nil {
			return nil, err
		}
		assignments[roleID] = ids
	}
	return assignments, nil
}

func validateRecordRoles(ctx context.Context, tx *sql.Tx, actor Principal, projectID string, definitions []ProjectRoleDefinition, input map[string][]string) (map[string][]string, error) {
	return validateRecordRoleAssignments(ctx, tx, actor, projectID, definitions, input, nil, false)
}

func validateRecordRoleAssignments(ctx context.Context, tx *sql.Tx, actor Principal, projectID string, definitions []ProjectRoleDefinition,
	input, retained map[string][]string, requireEditor bool) (map[string][]string, error) {
	if _, err := requireConfigAdmin(ctx, tx, actor, projectID, true); err != nil {
		return nil, err
	}
	return checkRecordRoleAssignments(ctx, tx, actor.TenantID, projectID, definitions, input, retained, requireEditor)
}

func checkRecordRoleAssignments(ctx context.Context, tx *sql.Tx, tenantID, projectID string, definitions []ProjectRoleDefinition,
	input, retained map[string][]string, requireEditor bool) (map[string][]string, error) {
	byID := indexBy(definitions, func(role ProjectRoleDefinition) string { return role.ID })
	assignments := make(map[string][]string, len(input))
	memberSet := map[string]bool{}
	for roleID, memberIDs := range input {
		role, ok := byID[roleID]
		if !ok {
			return nil, invalid("invalid_record_role", "请选择工作项允许分配的流程角色")
		}
		if !role.Multiple && len(memberIDs) > 1 {
			return nil, invalid("invalid_role_cardinality", "单人流程角色只能分配给一名项目成员")
		}
		if len(memberIDs) > 0 {
			assignments[roleID] = memberIDs
		}
		for _, id := range memberIDs {
			if !slices.Contains(retained[roleID], id) {
				memberSet[id] = true
			}
		}
	}
	if len(memberSet) > 0 {
		var found int
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM project_members pm
			JOIN tenant_members m ON (m.tenant_id, m.id) = (pm.tenant_id, pm.member_id)
			WHERE pm.tenant_id = $1 AND pm.project_id = $2 AND pm.member_id = ANY($3::text[]) AND m.disabled_at IS NULL
			AND (NOT $4 OR pm.role IN ('admin','editor'))`,
			tenantID, projectID, slices.AppendSeq([]string{}, maps.Keys(memberSet)), requireEditor).Scan(&found); err != nil {
			return nil, err
		}
		if found != len(memberSet) {
			if requireEditor {
				return nil, invalid("invalid_node_assignee", "新增节点负责人须为具有项目写权限的有效成员")
			}
			return nil, invalid("invalid_role_member", "流程角色须分配给当前项目成员")
		}
	}
	return assignments, nil
}

func replaceRecordRoles(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID string, assignments map[string][]string) error {
	return replaceRecordRoleAssignments(ctx, tx, tenantID, projectID, recordID, "", assignments)
}

func replaceRecordRoleAssignments(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID string, roleID string, assignments map[string][]string) error {
	var roles, members []string
	for role, ids := range assignments {
		for _, id := range ids {
			roles, members = append(roles, role), append(members, id)
		}
	}
	_, err := tx.ExecContext(ctx, `WITH requested AS MATERIALIZED (
		SELECT role_id, member_id FROM unnest($5::text[], $6::text[]) AS assignment(role_id, member_id)
	), removed AS (
		DELETE FROM record_role_assignments current_assignment
		WHERE (current_assignment.tenant_id,current_assignment.project_id,current_assignment.record_id)=($1,$2,$3)
			AND ($4='' OR current_assignment.role_id=$4)
			AND NOT EXISTS (SELECT 1 FROM requested w
				WHERE (w.role_id,w.member_id)=(current_assignment.role_id,current_assignment.member_id))
	)
	INSERT INTO record_role_assignments (tenant_id, project_id, record_id, role_id, member_id)
	SELECT $1, $2, $3, role_id, member_id FROM requested WHERE true
	ON CONFLICT (tenant_id, project_id, record_id, role_id, member_id) DO NOTHING`,
		tenantID, projectID, recordID, roleID, roles, members)
	return err
}

func changedRecordRoles(before, after map[string][]string) []string {
	var ids []string
	for id, members := range before {
		if !slices.Equal(members, after[id]) {
			ids = append(ids, id)
		}
	}
	for id := range after {
		if _, exists := before[id]; !exists {
			ids = append(ids, id)
		}
	}
	slices.Sort(ids)
	return ids
}

func appendRecordRolesChanged(ctx context.Context, tx *sql.Tx, actor Principal, projectID string, record Record, changedRoleIDs []string) error {
	return appendEvent(ctx, tx, actor, projectID, recordRolesChangedEvent, recordResource(record), map[string][]string{"roleIds": changedRoleIDs})
}

type recordRolesChangedData struct {
	RoleIDs []string `json:"roleIds"`
	before  *Record
}

func roleChangeEventData(data any) recordRolesChangedData {
	switch fields := data.(type) {
	case recordRolesChangedData:
		return fields
	case map[string][]string:
		return recordRolesChangedData{RoleIDs: fields["roleIds"]}
	default:
		return recordRolesChangedData{}
	}
}

func appendRecordRolesChangedFrom(ctx context.Context, tx *sql.Tx, actor Principal, projectID string, before, record Record, roleIDs []string) error {
	data := recordRolesChangedData{RoleIDs: roleIDs, before: &before}
	return appendEvent(ctx, tx, actor, projectID, recordRolesChangedEvent, recordResource(record), data)
}

func clearMemberRecordRoles(ctx context.Context, tx *sql.Tx, actor Principal, projectID, memberID string) error {
	type roleChange struct {
		recordID string
		roleIDs  []string
	}
	changes, err := queryRows(ctx, tx, func(row scanner) (roleChange, error) {
		var item roleChange
		var roleIDs []byte
		if err := row.Scan(&item.recordID, &roleIDs); err != nil {
			return roleChange{}, err
		}
		err := json.Unmarshal(roleIDs, &item.roleIDs)
		return item, err
	}, `WITH removed AS (
		DELETE FROM record_role_assignments WHERE tenant_id = $1 AND project_id = $2 AND member_id = $3
		RETURNING record_id, role_id
	) SELECT record_id, jsonb_agg(role_id ORDER BY role_id) FROM removed GROUP BY record_id ORDER BY record_id`,
		actor.TenantID, projectID, memberID)
	if err != nil {
		return err
	}
	for _, item := range changes {
		record := Record{ID: item.recordID}
		attempts, err := invalidateRecordNodeMemberVotes(ctx, tx, actor.TenantID, projectID, record.ID, memberID)
		if err != nil {
			return err
		}
		if err := tx.QueryRowContext(ctx, `UPDATE records SET revision = revision + 1
			WHERE tenant_id = $1 AND project_id = $2 AND id = $3 RETURNING revision`,
			actor.TenantID, projectID, record.ID).Scan(&record.Revision); err != nil {
			return err
		}
		if err := appendRecordRolesChanged(ctx, tx, actor, projectID, record, item.roleIDs); err != nil {
			return err
		}
		if err := appendRecordNodeConfirmationsRevoked(ctx, tx, actor, projectID, record, attempts); err != nil {
			return err
		}
	}
	return nil
}

func authorizeRecordTransition(actor Principal, record Record, status string) (*RecordTransitionForm, error) {
	if !slices.ContainsFunc(record.Workflow.Transitions, func(edge WorkflowTransition) bool {
		return edge.From == record.Status && edge.To == status
	}) {
		return nil, conflict("invalid_transition", "当前状态无法直接流转至所选状态")
	}
	for _, edge := range record.FlowTransitions {
		if edge.From != record.Status || edge.To != status {
			continue
		}
		if len(edge.RoleIDs) > 0 && !slices.ContainsFunc(edge.RoleIDs, func(id string) bool {
			return slices.Contains(record.RoleAssignments[id], actor.MemberID)
		}) {
			return nil, &Error{Code: "transition_role_required", Message: "当前成员需分配到允许执行此流转的角色", Status: 403}
		}
		return edge.Form, nil
	}
	return nil, nil
}
