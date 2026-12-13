package workitem

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"time"

	automationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/automation/model"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	eventmodel "github.com/AsterLabsHQ/aster-server/internal/biz/event"
	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/authzsql"
	automationtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/automation"
	planningtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/planning"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
)

const (
	nodeInactive                = "inactive"
	nodeWaiting                 = "waiting"
	nodeActive                  = "active"
	nodeCompleted               = "completed"
	nodeSkipped                 = "skipped"
	recordNodeAttemptPage       = 100
	maxRecordNodeAssignees      = 50
	nodeAssigneeDefaultsUnion   = "union"
	recordNodeOverrideAction    = workitemmodel.RecordNodeOverrideAction
	recordRolesChangedEvent     = eventmodel.RecordRolesChangedEvent
	recordRoleAppearanceEvent   = eventmodel.RecordRoleAppearanceChangedEvent
	recordNodeAssigneesEvent    = eventmodel.RecordNodeAssigneesChangedEvent
	recordAssigneesChangedEvent = eventmodel.RecordAssigneesChangedEvent
	recordBusinessLineEvent     = eventmodel.RecordBusinessLineChangedEvent
	recordDeletedEvent          = eventmodel.RecordDeletedEvent
	recordRecoveredEvent        = eventmodel.RecordRecoveredEvent
)

func statusCategory(workflow *configmodel.Workflow, id string) string {
	if workflow == nil {
		return ""
	}
	for _, status := range workflow.Statuses {
		if status.ID == id {
			return status.Category
		}
	}
	return ""
}

func statusArchivesOnEnter(workflow *configmodel.Workflow, statusID string) bool {
	if workflow == nil || statusID == workflow.InitialStatusID {
		return false
	}
	return slices.ContainsFunc(workflow.Statuses, func(status configmodel.WorkflowStatus) bool {
		return status.ID == statusID && status.Category == "done" && status.ArchiveOnEnter
	})
}

func enteredRecordDone(before, after workitembiz.Record) bool {
	return statusCategory(before.Workflow, before.Status) != "done" && statusCategory(after.Workflow, after.Status) == "done"
}

func buildRecordFlow(config configmodel.ProjectDefinition, kind configmodel.ProjectWorkItemType, workflowID string, fallback *configmodel.Workflow) (recordFlowSnapshot, error) {
	flow := recordFlowSnapshot{Roles: projectWorkflowRoleDefinitions(config, kind)}
	if workflowID == "" {
		flow.InitialStatusID, flow.Statuses = fallback.InitialStatusID, fallback.Statuses
		for _, edge := range fallback.Transitions {
			flow.Transitions = append(flow.Transitions, configmodel.ProjectWorkflowTransition{From: edge.From, To: edge.To})
		}
		return flow, nil
	}
	index := slices.IndexFunc(config.Workflows, func(workflow configmodel.ProjectWorkflow) bool { return workflow.ID == workflowID })
	if index < 0 || !slices.Contains(kind.WorkflowIDs, workflowID) {
		return recordFlowSnapshot{}, invalid("invalid_workflow", "请选择当前工作项类型已配置的流程")
	}
	workflow := expandRecordWorkflowReviewElements(config, config.Workflows[index])
	flow.InitialStatusID, flow.Statuses, flow.Transitions = workflow.InitialStatusID, workflow.Statuses, workflow.Transitions
	flow.NodeFlow = withoutNodeResourceLinks(workflow.NodeFlow)
	forms := indexBy(config.Forms, func(form configmodel.ProjectForm) string { return form.ID })
	fields := indexBy(config.Fields, func(field configmodel.ProjectField) string { return field.ID })
	bindings := indexBy(kind.FieldBindings, func(binding configmodel.ProjectFieldBinding) string { return binding.FieldID })
	flow.Forms = map[string]*configmodel.RecordTransitionForm{}
	addForm := func(id string) {
		if id == "" || flow.Forms[id] != nil {
			return
		}
		definition := forms[id]
		form := &configmodel.RecordTransitionForm{ID: definition.ID, Name: definition.Name, Fields: make([]configmodel.Field, 0, len(definition.Fields))}
		for _, field := range definition.Fields {
			configured := bindings[field.FieldID].AsProjectField(fields[field.FieldID])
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

func expandRecordWorkflowReviewElements(config configmodel.ProjectDefinition, workflow configmodel.ProjectWorkflow) configmodel.ProjectWorkflow {
	if workflow.NodeFlow == nil {
		return workflow
	}
	resources := indexBy(config.NodeResources, func(resource configmodel.ProjectNodeResource) string { return resource.ID })
	elements := indexBy(config.ReviewElements, func(element configmodel.ProjectReviewElementDefinition) string { return element.Key })
	flow := *workflow.NodeFlow
	flow.Nodes = slices.Clone(flow.Nodes)
	changed := false
	for i := range flow.Nodes {
		node := &flow.Nodes[i]
		resourcePlan := resources[node.ResourceID].PlanDeliverables
		if resourcePlan == nil && (node.PlanDeliverables == nil || !slices.ContainsFunc(node.PlanDeliverables.Generate, func(entry configmodel.ProjectPlanDeliverableGeneration) bool {
			return entry.ElementKey != ""
		})) {
			continue
		}
		var result configmodel.ProjectPlanDeliverables
		if node.PlanDeliverables != nil {
			result = *node.PlanDeliverables
			result.Generate = nil
		}
		if resourcePlan != nil {
			result.Generate = slices.Clone(resourcePlan.Generate)
		}
		if node.PlanDeliverables != nil {
			result.Generate = append(result.Generate, node.PlanDeliverables.Generate...)
		}
		for j, authored := range result.Generate {
			if authored.ElementKey == "" {
				continue
			}
			entry := elements[authored.ElementKey].Generation(authored.ID)
			if overrides := authored.Overrides; overrides != nil {
				if overrides.Conditions != nil {
					entry.Conditions = *overrides.Conditions
				}
				if overrides.RequireCompletion != nil {
					entry.RequireCompletion = *overrides.RequireCompletion
				}
			}
			if len(entry.Values) == 0 {
				entry.Values = nil
			}
			if len(entry.Conditions) == 0 {
				entry.Conditions = nil
			} else {
				entry.Conditions = slices.Clone(entry.Conditions)
			}
			result.Generate[j] = entry
		}
		node.PlanDeliverables = &result
		changed = true
	}
	if changed {
		workflow.NodeFlow = &flow
	}
	return workflow
}

func (s *Service) pinRecordFlow(ctx context.Context, tx *sql.Tx, tenantID, projectID string, configRevision int64, record workitembiz.Record, flow recordFlowSnapshot) error {
	raw, err := json.Marshal(flow)
	if err != nil {
		return err
	}
	return s.pinRecordFlowTx(ctx, tx, tenantID, projectID, configRevision, record.TypeID, record.WorkflowID, raw)
}

func normalizeRecordRoles(assignments map[string][]string) (map[string][]string, error) {
	if assignments == nil {
		return nil, nil
	}
	if len(assignments) > 40 {
		return nil, invalid("invalid_role_assignments", "单条工作项最多分配 40 个角色")
	}
	result := make(map[string][]string, len(assignments))
	for roleID, members := range assignments {
		if !workitembiz.ConfigIdentifier.MatchString(roleID) {
			return nil, invalid("invalid_role_assignments", "工作项角色标识无效")
		}
		normalized, err := workitemmodel.NormalizeAssignees(members)
		if err != nil {
			return nil, err
		}
		result[roleID] = normalized
	}
	return result, nil
}

func validateRecordRoles(ctx context.Context, tx *sql.Tx, actor workitembiz.Actor, projectID string, definitions []configmodel.ProjectRoleDefinition, assignments map[string][]string) (map[string][]string, error) {
	return validateRecordRoleAssignments(ctx, tx, actor, projectID, definitions, assignments, nil, false)
}

func validateRecordRoleAssignments(ctx context.Context, tx *sql.Tx, actor workitembiz.Actor, projectID string, definitions []configmodel.ProjectRoleDefinition,
	input, retained map[string][]string, requireEditor bool,
) (map[string][]string, error) {
	if _, err := requireConfigAdmin(ctx, tx, actor, projectID, true); err != nil {
		return nil, err
	}
	return checkRecordRoleAssignments(ctx, tx, actor.TenantID(), projectID, definitions, input, retained, requireEditor)
}

func checkRecordRoleAssignments(ctx context.Context, tx *sql.Tx, tenantID, projectID string, definitions []configmodel.ProjectRoleDefinition,
	input, retained map[string][]string, requireEditor bool,
) (map[string][]string, error) {
	byID := indexBy(definitions, func(role configmodel.ProjectRoleDefinition) string { return role.ID })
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

func changedRecordRoles(before, after map[string][]string) []string {
	ids := make([]string, 0)
	for roleID, members := range before {
		if !slices.Equal(members, after[roleID]) {
			ids = append(ids, roleID)
		}
	}
	for roleID := range after {
		if _, exists := before[roleID]; !exists {
			ids = append(ids, roleID)
		}
	}
	slices.Sort(ids)
	return ids
}

func authorizeRecordTransition(actor workitembiz.Actor, record workitembiz.Record, status string) (*configmodel.RecordTransitionForm, error) {
	if !slices.ContainsFunc(record.Workflow.Transitions, func(edge configmodel.WorkflowTransition) bool {
		return edge.From == record.Status && edge.To == status
	}) {
		return nil, conflict("invalid_transition", "当前状态无法直接流转至所选状态")
	}
	for _, edge := range record.FlowTransitions {
		if edge.From != record.Status || edge.To != status {
			continue
		}
		if len(edge.RoleIDs) > 0 && !slices.ContainsFunc(edge.RoleIDs, func(id string) bool {
			return slices.Contains(record.RoleAssignments[id], actor.MemberID())
		}) {
			return nil, forbidden("transition_role_required", "当前成员需分配到允许执行此流转的角色")
		}
		return edge.Form, nil
	}
	return nil, nil
}

func invalidRecordRoleAppearanceOverride() error {
	return invalid("invalid_role_appearance_override", "只能手动调整当前工作项类型允许增删的角色")
}

func roleAppearsByDefault(policy configmodel.RoleAppearancePolicy, businessLineKey string, values map[string]json.RawMessage) bool {
	switch policy.Mode {
	case roleAppearanceManual:
		return false
	case roleAppearanceConditional:
		return slices.ContainsFunc(policy.Groups, func(group configmodel.RoleAppearanceGroup) bool {
			return recordCreationRuleMatches(group.Conditions, group.BusinessLineKey, businessLineKey, values)
		})
	default:
		return true
	}
}

func effectiveInactiveRecordRoleIDs(kind configmodel.ProjectWorkItemType, overrides map[string]bool, businessLineKey string, values map[string]json.RawMessage) ([]string, error) {
	if len(overrides) > 80 {
		return nil, invalidRecordRoleAppearanceOverride()
	}
	for roleID := range overrides {
		policy, configured := kind.RoleAppearancePolicies[roleID]
		if !configured || !slices.Contains(kind.RoleIDs, roleID) || !canOverrideRecordRoleAppearance(policy) {
			return nil, invalidRecordRoleAppearanceOverride()
		}
	}
	var inactive []string
	for _, id := range kind.RoleIDs {
		if active, supplied := overrides[id]; supplied {
			if !active {
				inactive = append(inactive, id)
			}
		} else if !roleAppearsByDefault(kind.RoleAppearancePolicies[id], businessLineKey, values) {
			inactive = append(inactive, id)
		}
	}
	return inactive, nil
}

func applyRecordRoleAppearance(ctx context.Context, access recordAccess, record *workitembiz.Record, overrides map[string]bool) (activated, deactivated []string, err error) {
	if len(overrides) == 0 {
		return nil, nil, nil
	}
	roles, policies, err := loadRecordRoleAppearanceDefinition(ctx, access, *record)
	if err != nil {
		return nil, nil, err
	}
	roleByID := indexBy(roles, func(role configmodel.ProjectRoleDefinition) string { return role.ID })
	inactive := make(map[string]bool, len(record.InactiveRoleIDs()))
	for _, id := range record.InactiveRoleIDs() {
		inactive[id] = true
	}
	for _, id := range slices.Sorted(maps.Keys(overrides)) {
		if roleByID[id].ID == "" || !canOverrideRecordRoleAppearance(policies[id]) {
			return nil, nil, invalidRecordRoleAppearanceOverride()
		}
		switch {
		case overrides[id] && inactive[id]:
			delete(inactive, id)
			activated = append(activated, id)
		case !overrides[id] && !inactive[id]:
			inactive[id] = true
			deactivated = append(deactivated, id)
		}
	}
	if len(activated)+len(deactivated) != 0 {
		nextInactive := slices.Sorted(maps.Keys(inactive))
		record.SetInactiveRoleIDs(nextInactive)
		record.RoleDefinitions = activeRecordRoles(roles, nextInactive)
	}
	if len(deactivated) != 0 && len(record.RoleAssignments) != 0 {
		record.RoleAssignments = maps.Clone(record.RoleAssignments)
		for _, id := range deactivated {
			delete(record.RoleAssignments, id)
		}
	}
	return activated, deactivated, nil
}

func validateInactiveRoleAssignments(assignments map[string][]string, inactive []string) error {
	for _, id := range inactive {
		if len(assignments[id]) > 0 {
			return invalid("inactive_record_role", "请先启用角色，再为其分配人员")
		}
	}
	return nil
}

func recordInactiveRoleIDsColumn(ids []string) (any, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	encoded, err := json.Marshal(ids)
	return string(encoded), err
}

func (s *Service) appendRecordRoleAppearanceChanged(ctx context.Context, tx *sql.Tx, actor workitembiz.Actor, projectID string, record workitembiz.Record, activated, deactivated []string) error {
	if len(activated)+len(deactivated) == 0 {
		return nil
	}
	if activated == nil {
		activated = []string{}
	}
	if deactivated == nil {
		deactivated = []string{}
	}
	return s.appendProjectEvent(ctx, tx, actor, projectID, recordRoleAppearanceEvent, recordResource(record),
		map[string][]string{"activatedRoleIds": activated, "deactivatedRoleIds": deactivated})
}

func (s *Service) appendRecordRolesChangedFrom(ctx context.Context, tx *sql.Tx, actor workitembiz.Actor, projectID string, before, record workitembiz.Record, roleIDs []string) error {
	snapshot := before
	data := workitemmodel.RecordRolesChangedEventData{RoleIDs: roleIDs, Before: &snapshot}
	if err := s.appendProjectEvent(ctx, tx, actor, projectID, recordRolesChangedEvent, recordResource(record), data); err != nil {
		return err
	}
	var removedRoleMembers []string
	for _, roleID := range roleIDs {
		afterMembers := record.RoleAssignments[roleID]
		for _, prevMember := range before.RoleAssignments[roleID] {
			if !slices.Contains(afterMembers, prevMember) && !slices.Contains(removedRoleMembers, prevMember) {
				revoked, err := revokeMemberPendingCosignIntentsTx(ctx, tx, actor.TenantID(), projectID, record.ID, "", 0, prevMember, "role_removed")
				if err != nil {
					return err
				}
				removedRoleMembers = append(removedRoleMembers, revoked...)
			}
		}
	}
	if len(removedRoleMembers) > 0 {
		return writeRevokedConsentNotices(ctx, tx, s.notifications, actor.TenantID(), removedRoleMembers)
	}
	return nil
}

type recordNodeState = workitemmodel.RecordNodeState

func nodeActionTime() time.Time { return workitemmodel.NodeActionTime() }

func newRecordNodeState(flow configmodel.ProjectNodeFlow) recordNodeState {
	return workitemmodel.NewRecordNodeState(flow)
}

type recordNodeGraph = workitemmodel.RecordNodeGraph

func compileRecordNodeGraph(flow configmodel.ProjectNodeFlow) recordNodeGraph {
	return workitemmodel.CompileRecordNodeGraph(flow)
}

const pinnedRecordNodeFlowSQL = `FROM records r JOIN project_record_flows f
	ON (f.tenant_id, f.project_id, f.config_revision, f.type_id, f.flow_key)
	 = (r.tenant_id, r.project_id, r.flow_config_revision, r.type_id, r.flow_key)
	WHERE r.tenant_id = $1 AND r.project_id = $2 AND r.id = $3 AND f.snapshot ? 'nodeFlow'`

func recordNodeFlow(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID string) (*recordFlowSnapshot, error) {
	var raw []byte
	err := tx.QueryRowContext(ctx, `SELECT f.snapshot `+pinnedRecordNodeFlowSQL, tenantID, projectID, recordID).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var flow recordFlowSnapshot
	if err := json.Unmarshal(raw, &flow); err != nil {
		return nil, err
	}
	return &flow, nil
}

func loadRecordNodeState(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID string, nodes []configmodel.ProjectWorkflowNode) (recordNodeState, error) {
	nodeIDs := make([]string, 0, len(nodes))
	for _, node := range nodes {
		nodeIDs = append(nodeIDs, node.ID)
	}
	rows, err := tx.QueryContext(ctx, `SELECT DISTINCT ON (position) snapshot FROM (
		SELECT latest.position, latest.snapshot
		FROM unnest($4::text[]) AS node(id)
		CROSS JOIN LATERAL (
			SELECT position, snapshot FROM record_node_attempts
			WHERE tenant_id = $1 AND project_id = $2 AND record_id = $3 AND node_id = node.id
			ORDER BY attempt DESC LIMIT 1
		) latest
		UNION ALL
		(SELECT position, snapshot FROM record_node_attempts
		 WHERE tenant_id = $1 AND project_id = $2 AND record_id = $3
		 ORDER BY position DESC LIMIT $5)
	) attempts ORDER BY position`, tenantID, projectID, recordID, nodeIDs, recordNodeAttemptPage+1)
	return scanRecordNodeAttempts(rows, err)
}

func loadActiveRecordNodeAttempts(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID string) (recordNodeState, error) {
	rows, err := tx.QueryContext(ctx, `SELECT snapshot FROM record_node_attempts
		WHERE tenant_id = $1 AND project_id = $2 AND record_id = $3
		AND current_node_id IS NOT NULL AND snapshot->>'state' = 'active'
		ORDER BY position`, tenantID, projectID, recordID)
	return scanRecordNodeAttempts(rows, err)
}

func scanRecordNodeAttempts(rows *sql.Rows, err error) (recordNodeState, error) {
	attempts, err := scanRows(rows, err, func(row scanner) (configmodel.RecordNodeAttempt, error) {
		var raw []byte
		if err := row.Scan(&raw); err != nil {
			return configmodel.RecordNodeAttempt{}, err
		}
		var attempt configmodel.RecordNodeAttempt
		err := json.Unmarshal(raw, &attempt)
		return attempt, err
	})
	return recordNodeState{Attempts: attempts}, err
}

func saveRecordNodeState(ctx context.Context, tx *sql.Tx, nodeStarts planningtx.NodeStartWriter, tenantID, projectID, recordID string, state recordNodeState) error {
	if len(state.Attempts) == 0 {
		return nil
	}
	raw, err := json.Marshal(state.Attempts)
	if err != nil {
		return err
	}
	return (recordNodeWriter{nodeStarts: nodeStarts}).SaveRecordNodeAttemptsTx(ctx, tx, tenantID, projectID, recordID, string(raw))
}

func invalidateRecordNodeAttemptVotes(attempt *configmodel.RecordNodeAttempt, memberID string) bool {
	if attempt.State != nodeActive || attempt.InvalidatedAt != nil {
		return false
	}
	for i := range attempt.Votes {
		vote := &attempt.Votes[i]
		if vote.MemberID == memberID && vote.RevokedAt == nil {
			now := nodeActionTime()
			vote.RevokedAt = &now
			attempt.Conclusion = nil
			return true
		}
	}
	return false
}

type recordNodeAttemptRef = workitemmodel.RecordNodeAttemptRef

func invalidateRecordNodeRoleVotes(ctx context.Context, tx *sql.Tx, nodeStarts planningtx.NodeStartWriter, tenantID, projectID, recordID string, before, after map[string][]string) ([]recordNodeAttemptRef, error) {
	state, err := loadActiveRecordNodeAttempts(ctx, tx, tenantID, projectID, recordID)
	if err != nil || len(state.Attempts) == 0 {
		return nil, err
	}
	flow, err := recordNodeFlow(ctx, tx, tenantID, projectID, recordID)
	if err != nil {
		return nil, err
	}
	if flow == nil || flow.NodeFlow == nil {
		return nil, errors.New("node attempt has no pinned node workflow")
	}
	nodes := indexBy(flow.NodeFlow.Nodes, func(node configmodel.ProjectWorkflowNode) string { return node.ID })
	var refs []recordNodeAttemptRef
	for i := range state.Attempts {
		attempt := &state.Attempts[i]
		roles := nodes[attempt.NodeID].RoleIDs
		changed := false
		for _, vote := range attempt.Votes {
			if vote.RevokedAt == nil && containsNodeRole(roles, before, vote.MemberID) && !containsNodeRole(roles, after, vote.MemberID) {
				changed = invalidateRecordNodeAttemptVotes(attempt, vote.MemberID) || changed
			}
		}
		if changed {
			refs = append(refs, recordNodeAttemptRef{NodeID: attempt.NodeID, Attempt: attempt.Attempt})
		}
	}
	if len(refs) == 0 {
		return nil, nil
	}
	return refs, saveRecordNodeState(ctx, tx, nodeStarts, tenantID, projectID, recordID, state)
}

func invalidateRecordNodeMemberVotes(ctx context.Context, tx *sql.Tx, nodeStarts planningtx.NodeStartWriter, tenantID, projectID, recordID, memberID string) ([]recordNodeAttemptRef, error) {
	state, err := loadActiveRecordNodeAttempts(ctx, tx, tenantID, projectID, recordID)
	if err != nil {
		return nil, err
	}
	var refs []recordNodeAttemptRef
	for i := range state.Attempts {
		attempt := &state.Attempts[i]
		if invalidateRecordNodeAttemptVotes(attempt, memberID) {
			refs = append(refs, recordNodeAttemptRef{NodeID: attempt.NodeID, Attempt: attempt.Attempt})
		}
	}
	if len(refs) == 0 {
		return nil, nil
	}
	return refs, saveRecordNodeState(ctx, tx, nodeStarts, tenantID, projectID, recordID, state)
}

func (s *Service) appendRecordNodeActivated(ctx context.Context, tx *sql.Tx, actor workitembiz.Actor, projectID string, record workitembiz.Record, attempt configmodel.RecordNodeAttempt) error {
	if workitemtx.DeliverableNodeActivationInheritsCause(ctx, tx, actor.TenantID(), actor.MemberID(), actor.IsApplication(), projectID, record, attempt) {
		cause := automationmodel.MergeCause(automationtx.CauseFrom(ctx, tx, actor.TenantID()), attempt.AutomationCause)
		ctx = automationtx.WithCause(ctx, tx, actor.TenantID(), cause)
	}
	data := map[string]any{"nodeId": attempt.NodeID, "attempt": attempt.Attempt, "workflowId": record.WorkflowID}
	return s.appendProjectEvent(ctx, tx, actor, projectID, "work_item.node_activated", recordResource(record), data)
}

func (s *Service) appendRecordNodeConfirmationsRevoked(ctx context.Context, tx *sql.Tx, actor workitembiz.Actor, projectID string, record workitembiz.Record, attempts []recordNodeAttemptRef) error {
	if len(attempts) == 0 {
		return nil
	}
	return s.appendProjectEvent(ctx, tx, actor, projectID, "work_item.node_confirmations_revoked", recordResource(record),
		map[string][]recordNodeAttemptRef{"attempts": attempts})
}

func (s *Service) appendRecordNodeAssigneesChanged(ctx context.Context, tx *sql.Tx, actor workitembiz.Actor, projectID string, record workitembiz.Record, nodeID string, previous, current []string) error {
	return s.appendProjectEvent(ctx, tx, actor, projectID, recordNodeAssigneesEvent, recordResource(record), map[string]any{
		"nodeId": nodeID, "workflowId": record.WorkflowID,
		"previousMemberIds": sliceOrEmpty(previous), "memberIds": sliceOrEmpty(current),
	})
}

func (s *Service) appendRecordNodeAssigneeRefillEvents(ctx context.Context, tx *sql.Tx, actor workitembiz.Actor, projectID string, record workitembiz.Record, refills map[string][]string) error {
	for _, nodeID := range slices.Sorted(maps.Keys(refills)) {
		if len(refills[nodeID]) == 0 {
			continue
		}
		if err := s.appendRecordNodeAssigneesChanged(ctx, tx, actor, projectID, record, nodeID, nil, refills[nodeID]); err != nil {
			return err
		}
	}
	return nil
}

func recordNodeAssignableEditors(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID string, memberIDs []string) ([]string, error) {
	rows, err := tx.QueryContext(ctx, `SELECT pm.member_id FROM project_members pm
		JOIN tenant_members m ON (m.tenant_id,m.id)=(pm.tenant_id,pm.member_id)
		JOIN records r ON (r.tenant_id,r.project_id,r.id)=(pm.tenant_id,pm.project_id,$3)
		WHERE (pm.tenant_id,pm.project_id)=($1,$2) AND ($4::text[] IS NULL OR pm.member_id=ANY($4))
		AND `+activeRecordNodeEditorSQL+` AND `+authzsql.RowVisible(authzsql.Table("r"), authzsql.Ref("pm.member_id"), authzsql.Ref("pm.role='admin'"), authzsql.NotDeleted),
		tenantID, projectID, recordID, memberIDs)
	return scanRows(rows, err, func(row scanner) (string, error) {
		var id string
		err := row.Scan(&id)
		return id, err
	})
}

func resolveNodeAssigneeDefaults(node configmodel.ProjectWorkflowNode, record workitembiz.Record, businessLineKey string, bindings map[string][]string) ([]string, error) {
	mode := effectiveNodeAssigneeMode(node)
	defaults := node.AssigneeDefaults
	if defaults == nil || node.Completion == automaticNodeCompletion || (mode != nodeAssigneeModeDirect && mode != nodeAssigneeModeRoleScope) {
		return nil, nil
	}
	selected := make(map[string]struct{})
	addMembers := func(bindingKey string, roleIDs []string) {
		if mode == nodeAssigneeModeDirect {
			for _, member := range bindings[bindingKey] {
				selected[member] = struct{}{}
			}
			return
		}
		for _, role := range roleIDs {
			if slices.Contains(node.RoleIDs, role) {
				for _, member := range record.RoleAssignments[role] {
					selected[member] = struct{}{}
				}
			}
		}
	}
	matched := false
	for _, rule := range defaults.Rules {
		if !recordCreationRuleMatches(rule.Conditions, rule.BusinessLineKey, businessLineKey, record.Values) {
			continue
		}
		matched = true
		addMembers(rule.BindingKey, rule.RoleIDs)
		if defaults.Mode != nodeAssigneeDefaultsUnion {
			break
		}
	}
	if !matched && defaults.Fallback != nil {
		addMembers(defaults.Fallback.BindingKey, defaults.Fallback.RoleIDs)
	}
	if len(selected) > maxRecordNodeAssignees {
		return nil, invalid("node_assignee_default_limit", "节点默认负责人不能超过 50 人")
	}
	return slices.Sorted(maps.Keys(selected)), nil
}

func (access recordAccess) planRecordNodeAssigneeDefaults(ctx context.Context, flow recordFlowSnapshot, record workitembiz.Record, businessLineKey string) (map[string][]string, error) {
	if flow.NodeFlow == nil {
		return nil, nil
	}
	var bindings map[string][]string
	if slices.ContainsFunc(flow.NodeFlow.Nodes, func(node configmodel.ProjectWorkflowNode) bool {
		return node.AssigneeDefaults != nil && effectiveNodeAssigneeMode(node) == nodeAssigneeModeDirect
	}) {
		snapshot, err := access.loadRecordRoleDefaults(ctx)
		if err != nil {
			return nil, err
		}
		bindings = snapshot.bindings
	}
	var planned map[string][]string
	for _, node := range flow.NodeFlow.Nodes {
		members, err := resolveNodeAssigneeDefaults(node, record, businessLineKey, bindings)
		if err != nil {
			return nil, err
		}
		if len(members) > 0 {
			if planned == nil {
				planned = make(map[string][]string)
			}
			planned[node.ID] = members
		}
	}
	return planned, nil
}

func initializeRecordNodeAssignees(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID string, planned map[string][]string) (map[string][]string, error) {
	if len(planned) == 0 {
		return nil, nil
	}
	candidates := make(map[string]struct{})
	for _, members := range planned {
		for _, member := range members {
			candidates[member] = struct{}{}
		}
	}
	editors, err := recordNodeAssignableEditors(ctx, tx, tenantID, projectID, recordID, slices.Collect(maps.Keys(candidates)))
	if err != nil {
		return nil, err
	}
	eligible := make(map[string]struct{}, len(editors))
	for _, editor := range editors {
		eligible[editor] = struct{}{}
	}
	filtered := make(map[string][]string)
	for nodeID, members := range planned {
		for _, member := range members {
			if _, visible := eligible[member]; visible {
				filtered[nodeID] = append(filtered[nodeID], member)
			}
		}
	}
	if len(filtered) == 0 {
		return filtered, nil
	}
	return filtered, recordNodeWriter{}.InsertRecordNodeAssigneeSetsTx(ctx, tx, tenantID, projectID, recordID, filtered)
}

func editableRecordNodeAssignees(node configmodel.ProjectWorkflowNode, record workitembiz.Record, flow recordFlowSnapshot, phase string, managesRestricted bool) bool {
	return effectiveNodeAssigneeMode(node) != nodeAssigneeModeRoleLinked &&
		record.ArchivedAt == nil && record.Status != flow.NodeFlow.CompletedStatusID &&
		node.Completion != automaticNodeCompletion &&
		phase != nodeCompleted && phase != nodeSkipped && (!node.Restricted || managesRestricted)
}

func refillRecordNodeAssigneeDefaults(ctx context.Context, access recordAccess, before, after workitembiz.Record,
	beforeLineKey, afterLineKey string,
) (map[string][]string, error) {
	planned, err := planRecordNodeAssigneeRefills(ctx, access, before, after, beforeLineKey, afterLineKey)
	if err != nil {
		return nil, err
	}
	return initializeRecordNodeAssignees(ctx, access.tx, access.actor.TenantID(), access.projectID, after.ID, planned)
}

func planRecordNodeAssigneeRefills(ctx context.Context, access recordAccess, before, after workitembiz.Record,
	beforeLineKey, afterLineKey string,
) (map[string][]string, error) {
	return planRecordNodeAssigneeRefillsWithState(ctx, access, before, after, beforeLineKey, afterLineKey, nil)
}

func planRecordNodeAssigneeRefillsWithState(ctx context.Context, access recordAccess, before, after workitembiz.Record,
	beforeLineKey, afterLineKey string, candidateState *recordNodeState,
) (map[string][]string, error) {
	if !after.HasNodeFlow || after.ArchivedAt != nil ||
		(beforeLineKey == afterLineKey && maps.EqualFunc(before.Values, after.Values, jsonValuesEqual) &&
			maps.EqualFunc(before.RoleAssignments, after.RoleAssignments, slices.Equal[[]string])) {
		return nil, nil
	}
	tx, tenantID, projectID := access.tx, access.actor.TenantID(), access.projectID
	flow, err := recordNodeFlow(ctx, tx, tenantID, projectID, after.ID)
	if err != nil || flow == nil || flow.NodeFlow == nil || after.Status == flow.NodeFlow.CompletedStatusID {
		return nil, err
	}
	var candidates []configmodel.ProjectWorkflowNode
	for _, node := range flow.NodeFlow.Nodes {
		if node.AssigneeDefaults != nil && editableRecordNodeAssignees(node, after, *flow, nodeInactive, true) &&
			nodeAssigneeDefaultInputsChanged(node, before, after, beforeLineKey, afterLineKey) {
			candidates = append(candidates, node)
		}
	}
	if len(candidates) == 0 {
		return nil, nil
	}
	stored, err := loadRecordNodeAssigneeSets(ctx, tx, tenantID, projectID, after.ID)
	if err != nil {
		return nil, err
	}
	candidates = slices.DeleteFunc(candidates, func(node configmodel.ProjectWorkflowNode) bool { return len(stored[node.ID]) != 0 })
	if len(candidates) == 0 {
		return nil, nil
	}
	if candidateState == nil {
		state, err := loadRecordNodeState(ctx, tx, tenantID, projectID, after.ID, candidates)
		if err != nil {
			return nil, err
		}
		candidateState = &state
	}
	current := candidateState.CurrentAttempts()
	candidates = slices.DeleteFunc(candidates, func(node configmodel.ProjectWorkflowNode) bool {
		index, exists := current[node.ID]
		return exists && !editableRecordNodeAssignees(node, after, *flow, candidateState.Attempts[index].State, true)
	})
	if slices.ContainsFunc(candidates, nodeAssigneeDefaultsUseConditionFields) {
		fields, err := access.fieldPolicies(ctx, after.TypeID)
		if err != nil {
			return nil, err
		}
		candidates = slices.DeleteFunc(candidates, func(node configmodel.ProjectWorkflowNode) bool {
			return nodeAssigneeDefaultsUseRestrictedField(node, fields)
		})
	}
	if beforeLineKey == "" && afterLineKey == "" && before.BusinessLineID == after.BusinessLineID && after.BusinessLineID != "" &&
		slices.ContainsFunc(candidates, nodeAssigneeDefaultsUseBusinessLine) {
		afterLineKey, err = readHistoricalRecordBusinessLineRoutingKey(ctx, tx, tenantID, projectID, after.ID)
		if err != nil {
			return nil, err
		}
	}
	var bindings map[string][]string
	if slices.ContainsFunc(candidates, func(node configmodel.ProjectWorkflowNode) bool {
		return effectiveNodeAssigneeMode(node) == nodeAssigneeModeDirect
	}) {
		snapshot, err := access.loadRecordRoleDefaults(ctx)
		if err != nil {
			return nil, err
		}
		bindings = snapshot.bindings
	}
	planned := make(map[string][]string)
	for _, node := range candidates {
		members, err := resolveNodeAssigneeDefaults(node, after, afterLineKey, bindings)
		if err != nil {
			return nil, err
		}
		if len(members) != 0 {
			planned[node.ID] = members
		}
	}
	return planned, nil
}

func nodeAssigneeDefaultInputsChanged(node configmodel.ProjectWorkflowNode, before, after workitembiz.Record, beforeLineKey, afterLineKey string) bool {
	if beforeLineKey != afterLineKey && nodeAssigneeDefaultsUseBusinessLine(node) {
		return true
	}
	usesRoleScope := effectiveNodeAssigneeMode(node) == nodeAssigneeModeRoleScope
	roleMembersChanged := func(roleID string) bool {
		previous, current := before.RoleAssignments[roleID], after.RoleAssignments[roleID]
		return !slices.Equal(previous, current) &&
			!slices.Equal(slices.Sorted(slices.Values(previous)), slices.Sorted(slices.Values(current)))
	}
	for _, rule := range node.AssigneeDefaults.Rules {
		for _, condition := range rule.Conditions {
			previous, current := before.Values[condition.FieldID], after.Values[condition.FieldID]
			if !bytes.Equal(previous, current) && nodeAssigneeConditionValue(previous) != nodeAssigneeConditionValue(current) {
				return true
			}
		}
		if usesRoleScope && slices.ContainsFunc(rule.RoleIDs, roleMembersChanged) {
			return true
		}
	}
	fallback := node.AssigneeDefaults.Fallback
	return usesRoleScope && fallback != nil && slices.ContainsFunc(fallback.RoleIDs, roleMembersChanged)
}

func nodeAssigneeDefaultsUseBusinessLine(node configmodel.ProjectWorkflowNode) bool {
	return slices.ContainsFunc(node.AssigneeDefaults.Rules, func(rule configmodel.NodeAssigneeDefaultRule) bool {
		return rule.BusinessLineKey != ""
	})
}

func nodeAssigneeDefaultsUseConditionFields(node configmodel.ProjectWorkflowNode) bool {
	return slices.ContainsFunc(node.AssigneeDefaults.Rules, func(rule configmodel.NodeAssigneeDefaultRule) bool {
		return len(rule.Conditions) != 0
	})
}

func nodeAssigneeDefaultsUseRestrictedField(node configmodel.ProjectWorkflowNode, fields map[string]recordFieldAccess) bool {
	for _, rule := range node.AssigneeDefaults.Rules {
		for _, condition := range rule.Conditions {
			field, exists := fields[condition.FieldID]
			if !exists || len(field.read.roles) != 0 || len(field.read.groups) != 0 {
				return true
			}
		}
	}
	return false
}

func nodeAssigneeConditionValue(raw json.RawMessage) any {
	var value any
	if err := json.Unmarshal(raw, &value); err != nil {
		return nil
	}
	switch value.(type) {
	case bool, string:
		return value
	default:
		return nil
	}
}
