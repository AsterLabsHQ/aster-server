package workitem

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"strconv"
	"time"

	automationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/automation/model"
	crossspacemodel "github.com/AsterLabsHQ/aster-server/internal/biz/crossspace/model"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	automationtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/automation"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
)

const (
	recordNodeConfirmationOverrideEvent = workitemmodel.RecordNodeConfirmationOverrideEvent
	recordNodeConfirmedEvent            = workitemmodel.RecordNodeConfirmedEvent
	reviewIssuesOpenCode                = "review_issues_open"
	reviewIssuesBlockOpen               = "open_issues"
	planDeliverableConclusionUnmetCode  = "plan_deliverable_conclusion_unmet"

	recordNodeAssigneeRevision    recordNodeRevisionPurpose = "assignees"
	recordNodeReviewTrimRevision  recordNodeRevisionPurpose = "review_trim"
	recordNodeReviewAddRevision   recordNodeRevisionPurpose = "review_add"
	recordNodeReviewIssueRevision recordNodeRevisionPurpose = "review_issue"

	currentPlanDeliverableConclusionPinSQL = `g.conclusion_node_id <> ''
	AND (r.flow_key,r.flow_config_revision,` + workitemtx.RecordWorkflowEpochForRecordSQL + `)
		= (g.conclusion_workflow_id,g.conclusion_flow_config_revision,g.conclusion_workflow_epoch)`
)

func nodeAssigneeRevisionRequest(nodeID string, attempt int, roleID string, members []string) recordNodeRevisionRequest {
	return recordNodeRevisionRequest{recordNodeRevisionKey: recordNodeRevisionKey{
		NodeID: nodeID, Attempt: attempt, Purpose: recordNodeAssigneeRevision, RoleID: roleID,
	}, MemberIDs: normalizeRecordNodeRevisionIDs(members)}
}

func nodeReviewRevisionRequest(nodeID string, attempt int, purpose recordNodeRevisionPurpose) recordNodeRevisionRequest {
	return recordNodeRevisionRequest{recordNodeRevisionKey: recordNodeRevisionKey{
		NodeID: nodeID, Attempt: attempt, Purpose: purpose,
	}}
}

// RecordNodeSubmissionFlow returns the node-flow projection for one work item.
func (s *Service) RecordNodeSubmissionFlow(ctx context.Context, actor workitembiz.Actor, projectID, recordID string) (workitembiz.RecordNodeFlow, error) {
	if actor.IsApplication() {
		return workitembiz.RecordNodeFlow{}, applicationOperationForbidden()
	}
	var result workitembiz.RecordNodeFlow
	err := s.tx.ReadOnly(ctx, func(tx *sql.Tx) error {
		access, _, err := authorizeRecordResourceRead(ctx, tx, actor, projectID, "node_attempt.read")
		if err != nil {
			return err
		}
		if err := access.requireVisible(ctx, recordID); err != nil {
			return err
		}
		record, err := findFullRecordIncludingArchived(ctx, tx, actor.TenantID(), projectID, recordID)
		if err != nil {
			return err
		}
		flow, state, err := loadRequiredRecordNodeFlow(ctx, tx, actor.TenantID(), projectID, recordID)
		if err != nil {
			return err
		}
		result, err = s.projectNodeFlowForAccess(ctx, access, record, flow, state)
		if err != nil {
			return err
		}
		return projectRecordNodeLatestSubmissions(ctx, access, record.ID, &result)
	})
	if err != nil {
		return workitembiz.RecordNodeFlow{}, err
	}
	return result, nil
}

func (s *Service) projectNodeFlowForAccess(ctx context.Context, access recordAccess, record workitembiz.Record, flow recordFlowSnapshot, state recordNodeState) (workitembiz.RecordNodeFlow, error) {
	result, err := s.projectNodeFlowDetails(ctx, access, record, flow, state)
	if err != nil {
		return workitembiz.RecordNodeFlow{}, err
	}
	if err := projectRecordNodeSubmissions(ctx, access, record, flow, state, &result); err != nil {
		return workitembiz.RecordNodeFlow{}, err
	}
	return result, nil
}

func (s *Service) projectNodeFlowDetails(ctx context.Context, access recordAccess, record workitembiz.Record, flow recordFlowSnapshot,
	state recordNodeState,
) (workitembiz.RecordNodeFlow, error) {
	result := workitemmodel.ProjectRecordNodeFlow(record, flow, state)
	result.NodeFlow = *workitemmodel.WithoutNodeDeliverableGeneration(&result.NodeFlow)
	for id, form := range result.Forms {
		projected, err := access.projectFieldForm(ctx, record, form)
		if err != nil {
			return workitembiz.RecordNodeFlow{}, err
		}
		if projected == nil {
			delete(result.Forms, id)
		} else {
			result.Forms[id] = projected
		}
	}
	if err := s.projectRecordNodeAssignees(ctx, access, record, flow, &result); err != nil {
		return workitembiz.RecordNodeFlow{}, err
	}
	if err := projectRecordNodeLateMarkers(ctx, access, record.ID, state, result.Nodes); err != nil {
		return workitembiz.RecordNodeFlow{}, err
	}
	if err := projectRecordNodeMutationRevisions(ctx, access, record, flow, &result); err != nil {
		return workitembiz.RecordNodeFlow{}, err
	}
	return result, nil
}

func (s *Service) projectRecordNodeAssignees(ctx context.Context, access recordAccess, record workitembiz.Record, flow recordFlowSnapshot, result *workitembiz.RecordNodeFlow) error {
	if access.actor.IsApplication() {
		return nil
	}
	if !slices.ContainsFunc(flow.NodeFlow.Nodes, func(node configmodel.ProjectWorkflowNode) bool { return node.Completion != automaticNodeCompletion }) {
		return nil
	}
	var sets map[string][]string
	manual := slices.ContainsFunc(flow.NodeFlow.Nodes, func(node configmodel.ProjectWorkflowNode) bool {
		return node.AssigneeMode != nodeAssigneeModeRoleLinked
	})
	if manual {
		var err error
		sets, err = loadRecordNodeAssigneeSets(ctx, access.tx, access.actor.TenantID(), access.projectID, record.ID)
		if err != nil {
			return err
		}
	}
	var canEdit bool
	managesRestricted := access.admin
	if !managesRestricted && record.ArchivedAt == nil && slices.ContainsFunc(flow.NodeFlow.Nodes, func(node configmodel.ProjectWorkflowNode) bool { return node.Restricted }) {
		delegation, err := resolveBusinessLineNodeGrant(ctx, access, record)
		if err != nil {
			return err
		}
		managesRestricted = delegation == businessLineNodeSuperAdmin
	}
	if (manual || access.admin) && result.State == nodeActive && record.ArchivedAt == nil && record.Termination == nil && record.Freeze == nil && (access.admin || access.projectEditor) {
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
	if manual && canEdit && s.planningHooks.PlanDeliverableAndSchedule.RecordPlanDraftPermissions != nil {
		_, canPublish, err := s.planningHooks.PlanDeliverableAndSchedule.RecordPlanDraftPermissions(
			ctx, access.tx, access.actor, access.projectID, access.admin, access.projectEditor, access.writing, record, &flow)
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
			if definition.AssigneeMode == nodeAssigneeModeRoleLinked &&
				workitemmodel.RecordNodeAssigneePhaseEditable(definition, record, flow, node.State, managesRestricted) {
				node.EditableAssigneeRoleIDs = workitemmodel.ActiveNodeAssigneeRoles(definition, record)
				node.CanEditAssignees = len(node.EditableAssigneeRoleIDs) > 0
				canEditLinkedRoles = canEditLinkedRoles || node.CanEditAssignees
			}
		}
	}
	if canEditLinkedRoles || len(roleMembers) != 0 && slices.ContainsFunc(flow.NodeFlow.Nodes, func(node configmodel.ProjectWorkflowNode) bool {
		return node.Completion != automaticNodeCompletion && node.AssigneeMode == nodeAssigneeModeRoleLinked
	}) {
		selected := roleMembers
		if canEditLinkedRoles {
			selected = nil
		}
		var err error
		linkedEditors, err = recordNodeProjectEditors(ctx, access.tx, access.actor.TenantID(), access.projectID, selected)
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
		if canEdit && slices.ContainsFunc(flow.NodeFlow.Nodes, func(node configmodel.ProjectWorkflowNode) bool {
			return node.AssigneeMode == nodeAssigneeModeDirect
		}) {
			selected = nil
		}
		var err error
		manualEditors, err = recordNodeAssignableEditors(ctx, access.tx, access.actor.TenantID(), access.projectID, record.ID, selected)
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
		node.AssigneeMode = definition.AssigneeMode
		editors := manualEditors
		if node.AssigneeMode == nodeAssigneeModeRoleLinked {
			editors = linkedEditors
		}
		eligible := workitemmodel.RecordNodeAssigneesFromEditors(record.RoleAssignments, definition, sets[node.NodeID], editors)
		node.AssigneeIDs = slices.Sorted(maps.Keys(eligible))
		canReadNodeDetails := record.ArchivedAt == nil && (!definition.Restricted || managesRestricted || eligible[access.actor.MemberID()])
		node.CanReadPersonalPlan = !definition.Milestone && canReadNodeDetails
		node.CanReadNodeTasks = definition.Milestone && canReadNodeDetails
		if node.AssigneeMode == nodeAssigneeModeRoleLinked {
			if node.CanEditAssignees {
				node.AssignableMemberIDs = linkedEditors
			}
		} else if canEdit && (canPublishManual || definition.Milestone) &&
			editableRecordNodeAssignees(definition, record, flow, node.State, managesRestricted) {
			node.CanEditAssignees = true
			node.AssignableMemberIDs = workitemmodel.AssignableRecordNodeMembers(definition, record.RoleAssignments, editors)
		}
	}
	return nil
}

func projectRecordNodeLateMarkers(ctx context.Context, access recordAccess, recordID string, state recordNodeState, nodes []configmodel.RecordNode) error {
	if !slices.ContainsFunc(nodes, func(node configmodel.RecordNode) bool { return node.State == nodeCompleted }) {
		return nil
	}
	type scheduledNode struct {
		nodeID, zone string
		dueDate      time.Time
	}
	rows, err := access.tx.QueryContext(ctx, `SELECT plan.node_id, s.base_time_zone, plan.due_date FROM records item
		JOIN automation_record_node_dates plan ON
            (item.tenant_id, item.project_id, item.id, item.flow_key, item.flow_config_revision) =
            (plan.tenant_id, plan.project_id, plan.record_id, plan.flow_key, plan.flow_config_revision)
            AND plan.due_date IS NOT NULL
		JOIN projects p ON (p.tenant_id, p.id) = (item.tenant_id, item.project_id)
		JOIN spaces s ON (s.tenant_id, s.id) = (p.tenant_id, p.space_id)
		WHERE (item.tenant_id, item.project_id, item.id) = ($1, $2, $3) AND s.show_late_nodes`,
		access.actor.TenantID(), access.projectID, recordID)
	dates, err := scanRows(rows, err, func(row scanner) (scheduledNode, error) {
		var date scheduledNode
		err := row.Scan(&date.nodeID, &date.zone, &date.dueDate)
		return date, err
	})
	if err != nil || len(dates) == 0 {
		return err
	}
	location, err := time.LoadLocation(dates[0].zone)
	if err != nil {
		return err
	}
	schedules := indexBy(dates, func(item scheduledNode) string { return item.nodeID })
	attempts := state.CurrentAttempts()
	for i := range nodes {
		node := &nodes[i]
		if node.State != nodeCompleted {
			continue
		}
		index, hasAttempt := attempts[node.NodeID]
		scheduled, hasDate := schedules[node.NodeID]
		if hasAttempt && hasDate {
			completed := state.Attempts[index].ClosedAt
			node.FinishedLate = completed != nil && completed.In(location).Format(time.DateOnly) > scheduled.dueDate.Format(time.DateOnly)
		}
	}
	return nil
}

func projectRecordNodeMutationRevisions(ctx context.Context, access recordAccess, record workitembiz.Record, flow recordFlowSnapshot,
	result *workitembiz.RecordNodeFlow,
) error {
	byID := indexBy(flow.NodeFlow.Nodes, func(node configmodel.ProjectWorkflowNode) string { return node.ID })
	var mayMutateReviewElements bool
	if access.admin && !access.actor.IsApplication() && record.ArchivedAt == nil && record.Termination == nil && record.Freeze == nil && result.State == nodeActive {
		denied := recordLifecycleTopologyAuthorityRequired()
		err := requireCompleteProjectTenantAdmin(ctx, access.tx, access.actor, false, denied)
		if err != nil && !errors.Is(err, denied) {
			return err
		}
		mayMutateReviewElements = err == nil
	}
	var requests []recordNodeRevisionRequest
	for _, projected := range result.Nodes {
		node := byID[projected.NodeID]
		requests = append(requests, projectedReviewNodeRevisionRequests(access, record, node, projected, mayMutateReviewElements)...)
		if projected.CanEditAssignees {
			if projected.AssigneeMode != nodeAssigneeModeRoleLinked {
				requests = append(requests, nodeAssigneeRevisionRequest(projected.NodeID, projected.Attempt, "", projected.AssignableMemberIDs))
			}
			for _, roleID := range projected.EditableAssigneeRoleIDs {
				requests = append(requests, nodeAssigneeRevisionRequest(projected.NodeID, projected.Attempt, roleID, nil))
			}
		}
	}
	revisions, err := access.loadRecordNodeRevisions(ctx, record, requests)
	if err != nil {
		return err
	}
	for i := range result.Nodes {
		node := &result.Nodes[i]
		node.AssigneeRevision = revisions[recordNodeRevisionKey{NodeID: node.NodeID, Attempt: node.Attempt, Purpose: recordNodeAssigneeRevision}]
		node.TrimReviewElementRevision = revisions[nodeReviewRevisionRequest(node.NodeID, node.Attempt, recordNodeReviewTrimRevision).recordNodeRevisionKey]
		node.AddReviewElementRevision = revisions[nodeReviewRevisionRequest(node.NodeID, node.Attempt, recordNodeReviewAddRevision).recordNodeRevisionKey]
		node.RaiseReviewIssueRevision = revisions[nodeReviewRevisionRequest(node.NodeID, node.Attempt, recordNodeReviewIssueRevision).recordNodeRevisionKey]
		for _, roleID := range node.EditableAssigneeRoleIDs {
			revision := revisions[recordNodeRevisionKey{NodeID: node.NodeID, Attempt: node.Attempt, Purpose: recordNodeAssigneeRevision, RoleID: roleID}]
			if revision != "" {
				if node.LinkedRoleRevisions == nil {
					node.LinkedRoleRevisions = make(map[string]RecordNodeRevision)
				}
				node.LinkedRoleRevisions[roleID] = revision
			}
		}
	}
	return nil
}

func projectedReviewNodeRevisionRequests(access recordAccess, record workitembiz.Record, definition configmodel.ProjectWorkflowNode, node configmodel.RecordNode, mayMutateReviewElements bool) []recordNodeRevisionRequest {
	if record.ArchivedAt != nil || record.Termination != nil || record.Freeze != nil || node.State != nodeActive || access.actor.IsApplication() || (!access.admin && !access.projectEditor) {
		return nil
	}
	owner := access.admin || slices.Contains(node.AssigneeIDs, access.actor.MemberID())
	var requests []recordNodeRevisionRequest
	if mayMutateReviewElements {
		requests = append(requests,
			nodeReviewRevisionRequest(node.NodeID, node.Attempt, recordNodeReviewTrimRevision),
			nodeReviewRevisionRequest(node.NodeID, node.Attempt, recordNodeReviewAddRevision))
	}
	if owner && definition.Issues != nil {
		requests = append(requests, nodeReviewRevisionRequest(node.NodeID, node.Attempt, recordNodeReviewIssueRevision))
	}
	return requests
}

func recordNodeRevisionRosterCandidates(ctx context.Context, access recordAccess, record workitembiz.Record, node configmodel.ProjectWorkflowNode) ([]string, error) {
	var members []string
	if node.AssigneeMode == nodeAssigneeModeRoleScope {
		members = make([]string, 0)
		for _, roleID := range node.RoleIDs {
			members = append(members, record.RoleAssignments[roleID]...)
		}
	}
	editors, err := recordNodeAssignableEditors(ctx, access.tx, access.actor.TenantID(), access.projectID, record.ID, members)
	if err != nil {
		return nil, err
	}
	return workitemmodel.AssignableRecordNodeMembers(node, record.RoleAssignments, editors), nil
}

func projectRecordNodeSubmissions(ctx context.Context, access recordAccess, record workitembiz.Record, flow recordFlowSnapshot,
	state recordNodeState, result *workitembiz.RecordNodeFlow,
) error {
	profile, err := access.nodeSubmissionProfile(ctx, record.TypeID)
	if err != nil {
		return err
	}
	result.SubmissionProfile = profile
	if record.ArchivedAt != nil || record.Termination != nil || record.Freeze != nil || access.actor.IsApplication() || (!access.admin && !access.projectEditor) || result.State != nodeActive ||
		(profile == nodeSubmissionDirectAdministrator && !access.admin) {
		return nil
	}
	access.writing = false
	action, err := access.loadRecordActionAccess(ctx, record.ID)
	if err != nil {
		return err
	}
	allowed, err := action.allows(ctx, access, record, action.policy.Transition, false)
	if err != nil || !allowed {
		return err
	}
	delegationRole, err := resolveBusinessLineNodeGrant(ctx, access, record)
	if err != nil {
		return err
	}
	current := state.CurrentAttempts()
	var graph recordNodeGraph
	if delegationRole == businessLineNodeAdmin {
		graph = compileRecordNodeGraph(*flow.NodeFlow)
	}
	var requests []recordNodeRevisionRequest
	for i := range result.Nodes {
		node := &result.Nodes[i]
		definition := flow.NodeFlow.Nodes[i]
		index, exists := current[node.NodeID]
		if !exists || !workitemmodel.ActiveManualRecordNode(state.Attempts[index], definition.Completion) {
			continue
		}
		eligible := make(map[string]bool, len(node.AssigneeIDs))
		for _, id := range node.AssigneeIDs {
			eligible[id] = true
		}
		assigned := eligible[access.actor.MemberID()]
		node.CanSubmitOverride = canBusinessLineDelegateNodeAction(delegationRole, definition)
		if !assigned && !node.CanSubmitOverride {
			continue
		}
		// A recorded vote can block another confirmation without blocking a return.
		node.CanSubmit = workitemmodel.RecordNodeWaitsForMember(state.Attempts[index], definition, access.actor.MemberID(), eligible, record.RoleAssignments)
		node.ConclusionRequired = node.CanSubmit && definition.Conclusion != nil
		for _, target := range definition.ReturnToNodeIDs {
			if state.CanReturn(current, node.NodeID, target) &&
				(assigned || graph.DelegatedReturnAllowed(state, current, target, delegationRole)) {
				node.ReturnTargetNodeIDs = append(node.ReturnTargetNodeIDs, target)
			}
		}
		if !node.CanSubmit && !node.CanSubmitOverride && len(node.ReturnTargetNodeIDs) == 0 {
			continue
		}
		request, err := access.nodeSubmissionRevisionRequest(ctx, record, definition, node.Attempt, flow)
		if err != nil {
			return err
		}
		node.SubmitFieldIDs = request.FieldIDs
		requests = append(requests, request)
	}
	revisions, err := access.loadRecordNodeRevisions(ctx, record, requests)
	if err != nil {
		return err
	}
	for i := range result.Nodes {
		node := &result.Nodes[i]
		node.SubmissionRevision = revisions[recordNodeRevisionKey{NodeID: node.NodeID, Attempt: node.Attempt, Purpose: recordNodeSubmitRevision}]
	}
	return nil
}

// SetRecordNodeAssignees replaces one node's assignees or linked role members.
func (s *Service) SetRecordNodeAssignees(ctx context.Context, actor workitembiz.Actor, projectID, recordID, nodeID string,
	input workitembiz.SetRecordNodeAssigneesInput,
) (workitembiz.RecordNodeFlow, error) {
	if actor.IsApplication() {
		return workitembiz.RecordNodeFlow{}, applicationOperationForbidden()
	}
	if !input.Revision.Valid() || !workitembiz.ConfigIdentifier.MatchString(nodeID) || input.MemberIDs == nil || !validDefinitionIDs(input.MemberIDs, maxRecordNodeAssignees) ||
		(input.RoleID != "" && !workitembiz.ConfigIdentifier.MatchString(input.RoleID)) {
		return workitembiz.RecordNodeFlow{}, invalid("invalid_node_assignees", "请提供有效的工作项修订号、流程节点和最多 50 个不同的项目成员")
	}
	members := slices.Clone(input.MemberIDs)
	slices.Sort(members)
	var result workitembiz.RecordNodeFlow
	err := s.writeProjectWithTenantGuard(ctx, actor, projectID, "", true, func(tx *sql.Tx, configRevision int64) error {
		access, err := loadRecordWriteAccess(ctx, tx, actor, projectID)
		if err != nil {
			return err
		}
		if err := access.requireVisible(ctx, recordID); err != nil {
			return err
		}
		record, err := findFullRecord(ctx, tx, actor.TenantID(), projectID, recordID)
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
		if err := requireRecordMutable(record); err != nil {
			return err
		}
		flow, state, err := loadRequiredRecordNodeFlow(ctx, tx, actor.TenantID(), projectID, recordID)
		if err != nil {
			return err
		}
		i := slices.IndexFunc(flow.NodeFlow.Nodes, func(node configmodel.ProjectWorkflowNode) bool { return node.ID == nodeID })
		if i < 0 {
			return missing("node_not_found", "节点不存在")
		}
		node := flow.NodeFlow.Nodes[i]
		current, hasAttempt := state.CurrentAttempts()[nodeID]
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
			if node.AssigneeMode != nodeAssigneeModeRoleLinked {
				return invalid("invalid_linked_node_role", "仅与角色联动的节点可以按角色设置负责人")
			}
			if !access.admin {
				return forbidden("project_admin_required", "需要项目管理员权限")
			}
			if !workitemmodel.RecordNodeAssigneePhaseEditable(node, record, flow, phase, managesRestricted) {
				return forbidden("node_assignees_edit_forbidden", "当前节点不可设置负责人")
			}
			if !slices.Contains(workitemmodel.ActiveNodeAssigneeRoles(node, record), input.RoleID) {
				return invalid("invalid_linked_node_role", "请选择当前工作项在该节点启用的联动角色")
			}
			request := nodeAssigneeRevisionRequest(nodeID, attempt, input.RoleID, nil)
			if err := access.requireRecordNodeRevision(ctx, record, request, input.Revision); err != nil {
				return err
			}
			updated, err := s.updateRecordInTransaction(ctx, access, configRevision, record.ID, recordUpdate{
				UpdateRecordTxInput: workitemtx.UpdateRecordTxInput{
					Revision:              record.Revision,
					RoleAssignments:       map[string][]string{input.RoleID: members},
					RoleAssignmentPatchID: input.RoleID,
				},
				roleAssignmentPatchID: input.RoleID,
			}, false)
			if err != nil {
				return err
			}
			if updated.Revision != record.Revision {
				record, err = findFullRecord(ctx, tx, actor.TenantID(), projectID, recordID)
				if err != nil {
					return err
				}
				state, err = loadRecordNodeState(ctx, tx, actor.TenantID(), projectID, recordID, flow.NodeFlow.Nodes)
				if err != nil {
					return err
				}
			}
			result, err = s.projectNodeFlowForAccess(ctx, access, record, flow, state)
			if err != nil {
				return err
			}
			return projectRecordNodeLatestSubmissions(ctx, access, record.ID, &result)
		}
		if !editableRecordNodeAssignees(node, record, flow, phase, managesRestricted) {
			return forbidden("node_assignees_edit_forbidden", "当前节点不可单独设置负责人")
		}
		if err := validateRecordNodeAssigneeMembers(ctx, access, record, node, members); err != nil {
			return err
		}
		sets, err := loadRecordNodeAssigneeSets(ctx, tx, actor.TenantID(), projectID, recordID)
		if err != nil {
			return err
		}
		before := sets[nodeID]
		changed := !slices.Equal(before, members)
		if changed {
			if err := s.requireNodeAssigneePublication(ctx, access, record, flow, node); err != nil {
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
			if err := s.writeRecordNodeAssignees(ctx, access, &record, nodeID, before, members, &state, current, phase); err != nil {
				return err
			}
		}
		result, err = s.projectNodeFlowForAccess(ctx, access, record, flow, state)
		if err != nil {
			return err
		}
		return projectRecordNodeLatestSubmissions(ctx, access, record.ID, &result)
	})
	return result, err
}

func (s *Service) requireNodeAssigneePublication(ctx context.Context, access recordAccess, record workitembiz.Record, flow recordFlowSnapshot, node configmodel.ProjectWorkflowNode) error {
	require := s.planningHooks.PlanDeliverableAndSchedule.RequireRecordPlanLivePublication
	if node.Milestone || require == nil {
		return nil
	}
	return require(ctx, access.tx, access.actor, access.projectID, access.admin, access.projectEditor, access.writing, record, &flow)
}

func validateRecordNodeAssigneeMembers(ctx context.Context, access recordAccess, record workitembiz.Record, node configmodel.ProjectWorkflowNode, members []string) error {
	if len(members) == 0 {
		return nil
	}
	editors, err := recordNodeAssignableEditors(ctx, access.tx, access.actor.TenantID(), access.projectID, record.ID, members)
	if err != nil {
		return err
	}
	if len(workitemmodel.AssignableRecordNodeMembers(node, record.RoleAssignments, editors)) != len(members) {
		return invalid("invalid_node_assignee", "节点负责人须为分配范围内具有项目写权限的有效成员")
	}
	return nil
}

func bumpRecordRevisionChecked(ctx context.Context, tx *sql.Tx, tenantID, projectID string, target *workitembiz.Record) error {
	var err error
	target.Revision, err = recordCommandWriter{}.BumpRecordRevisionTx(ctx, tx, tenantID, projectID, target.ID, target.Revision)
	if errors.Is(err, sql.ErrNoRows) {
		return conflict("stale_revision", "工作项已更新，请刷新后重试")
	}
	return err
}

func (s *Service) writeRecordNodeAssignees(ctx context.Context, access recordAccess, record *workitembiz.Record, nodeID string, before, members []string,
	state *recordNodeState, current int, phase string,
) error {
	return s.writeRecordNodeAssigneesWithAudit(ctx, access, record, nodeID, before, members, state, current, phase, nil)
}

func (s *Service) writeRecordNodeAssigneesWithAudit(ctx context.Context, access recordAccess, record *workitembiz.Record, nodeID string, before, members []string,
	state *recordNodeState, current int, phase string, receipt *crossSpaceNodeAssignmentAudit,
) error {
	tx, actor, projectID := access.tx, access.actor, access.projectID
	removed := slices.DeleteFunc(slices.Clone(before), func(memberID string) bool { return slices.Contains(members, memberID) })
	added := slices.DeleteFunc(slices.Clone(members), func(memberID string) bool { return slices.Contains(before, memberID) })
	if len(removed) > 0 {
		if err := (recordNodeWriter{}).DeleteRecordNodeAssigneesTx(ctx, tx, actor.TenantID(), projectID, record.ID, nodeID, removed); err != nil {
			return err
		}
	}
	if len(added) > 0 {
		if err := (recordNodeWriter{}).InsertRecordNodeAssigneeSetsTx(ctx, tx, actor.TenantID(), projectID, record.ID, map[string][]string{nodeID: added}); err != nil {
			return err
		}
	}
	if err := bumpRecordRevisionChecked(ctx, tx, actor.TenantID(), projectID, record); err != nil {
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
			if err := saveRecordNodeState(ctx, tx, s.recordWrites.NodeStarts, actor.TenantID(), projectID, record.ID, *state); err != nil {
				return err
			}
			revoked := []recordNodeAttemptRef{{NodeID: nodeID, Attempt: attempt.Attempt}}
			var audit workitemtx.CrossSpaceEventAudit
			if receipt != nil {
				receipt.revoked = revoked
				audit = receipt
			}
			if err := s.writeEvent(ctx, tx, actor, projectID, "work_item.node_confirmations_revoked",
				recordResource(*record), map[string][]recordNodeAttemptRef{"attempts": revoked}, nil, audit, writtenRecord(projectID, *record)); err != nil {
				return err
			}
		}
	}
	if err := access.requireRecordAudienceAfterWrite(ctx, record.ID); err != nil {
		return err
	}
	if receipt != nil {
		if err := s.writeEvent(ctx, tx, actor, projectID, recordNodeAssigneesEvent, recordResource(*record),
			workitemmodel.RecordNodeAssigneesChangedData(record.WorkflowID, nodeID, before, members), nil, receipt, writtenRecord(projectID, *record)); err != nil {
			return err
		}
	} else {
		if err := s.appendRecordNodeAssigneesChanged(ctx, tx, actor, projectID, *record, nodeID, before, members); err != nil {
			return err
		}
	}
	var removedAssignees []string
	for _, id := range before {
		if !slices.Contains(members, id) {
			revoked, err := revokeMemberPendingCosignIntentsTx(ctx, tx, actor.TenantID(), projectID, record.ID, nodeID, 0, id, "node_assignee_removed")
			if err != nil {
				return err
			}
			removedAssignees = append(removedAssignees, revoked...)
		}
	}
	if len(removedAssignees) > 0 {
		return writeRevokedConsentNotices(ctx, tx, s.notifications, actor.TenantID(), removedAssignees)
	}
	return nil
}

type preparedRecordNodeAction struct {
	before     workitembiz.Record
	flow       recordFlowSnapshot
	state      recordNodeState
	current    map[string]int
	mutation   recordNodeMutation
	confirming bool
}

type recordNodeMutation struct {
	record                 workitembiz.Record
	event                  string
	data                   map[string]any
	eventChanges           []RecordHistoryChange
	completionData         map[string]any
	completionChanges      []RecordHistoryChange
	openedFrom             int
	collectAutomationCause bool
	automationCause        automationmodel.Cause
	crossSpaceCompletion   *crossSpaceNodeCompletion
	admittedConsents       []recordNodeConsentEvent
}

func (mutation *recordNodeMutation) captureCompletion(attempt *configmodel.RecordNodeAttempt, overriding bool) {
	mutation.completionData = map[string]any{
		"nodeId": attempt.NodeID, "attempt": attempt.Attempt, "workflowId": mutation.record.WorkflowID,
		"selectedSuccessorIds": attempt.SelectedSuccessorIDs,
	}
	if overriding {
		mutation.completionData["confirmationOverridden"] = true
	}
	if conclusion := attempt.Conclusion; conclusion != nil {
		mutation.completionData["conclusionId"] = conclusion.OptionID
		mutation.completionData["conclusionOutcome"] = conclusion.Outcome
		mutation.completionData["conclusionSource"] = conclusion.Source
	}
}

type recordNodeReviewOpinion struct {
	ConclusionID string `json:"conclusionId"`
	Comment      string `json:"comment,omitempty"`
}

func recordNodeReviewOpinionChange(attempt configmodel.RecordNodeAttempt, memberID string, input workitembiz.RecordNodeActionInput) RecordHistoryChange {
	change := RecordHistoryChange{Field: nodeReviewOpinionHistoryField}
	for _, vote := range attempt.Votes {
		if vote.MemberID == memberID && vote.RevokedAt == nil && vote.ConclusionID != "" {
			change.Before, _ = json.Marshal(recordNodeReviewOpinion{ConclusionID: vote.ConclusionID, Comment: vote.Comment})
			break
		}
	}
	change.After, _ = json.Marshal(recordNodeReviewOpinion{ConclusionID: input.ConclusionID, Comment: input.Comment})
	return change
}

func (s *Service) prepareAdmittedRecordNodeAction(ctx context.Context, access recordAccess, configRevision int64, admission *recordNodeActionAdmission,
) (*preparedRecordNodeAction, error) {
	tx, actor, projectID := access.tx, access.actor, access.projectID
	if admission == nil || admission.tx != tx || admission.tenantID != actor.TenantID() ||
		admission.projectID != projectID || admission.memberID != actor.MemberID() {
		return nil, errors.New("node action admission does not match transaction scope")
	}
	input, batch := admission.input, admission.batch
	before, flow, state, current := admission.record, admission.flow, admission.state, admission.current
	node, index, eligible := admission.node, admission.index, admission.eligible
	allRolesAssigned, delegationRole := admission.allRolesAssigned, admission.delegationRole
	overriding := input.Action == recordNodeOverrideAction
	graph := compileRecordNodeGraph(*flow.NodeFlow)
	mutation := recordNodeMutation{
		record: before, openedFrom: len(state.Attempts),
		data: map[string]any{"nodeId": node.ID, "attempt": input.Attempt, "workflowId": before.WorkflowID},
	}
	if delegationRole != "" {
		mutation.data["businessLineId"] = before.BusinessLineID
		mutation.data["delegationRole"] = delegationRole
	}
	confirming := input.Action != "return"
	if confirming && batch && node.Conclusion != nil {
		return nil, invalid("node_conclusion_batch_unsupported", "配置了完成结论的节点须逐条确认")
	}
	if confirming {
		form := flow.Forms[node.FormID]
		if err := access.checkPinnedFieldWrites(ctx, before, form, input.Values); err != nil {
			return nil, err
		}
		if !overriding && node.Completion == "all" && !allRolesAssigned {
			return nil, workitemmodel.RecordNodeOwnerUnassigned(node)
		}
		if err := s.validateRecordNodeCompletionStart(ctx, access, before); err != nil {
			return nil, err
		}
		if err := s.confirmRecordNodeMutation(ctx, access, configRevision, &mutation, input, form, node,
			eligible, graph, &state, current, index); err != nil {
			return nil, err
		}
	} else {
		if delegationRole != "" {
			mutation.data["delegated"] = true
		}
		if err := s.returnRecordNodeMutation(ctx, access, &mutation, input, node, graph, delegationRole, &state, current, index); err != nil {
			return nil, err
		}
	}
	return &preparedRecordNodeAction{
		before: before, flow: flow, state: state, current: current, mutation: mutation, confirming: confirming,
	}, nil
}

func (s *Service) applyPreparedRecordNodeAction(ctx context.Context, access recordAccess, prepared *preparedRecordNodeAction) (bool, error) {
	if err := s.commitRecordNodeMutation(ctx, access, prepared.before, prepared.flow, prepared.state, prepared.current, &prepared.mutation, prepared.confirming); err != nil {
		return false, err
	}
	changed, err := s.reconcileDeliverableAutomaticNodes(ctx, access.tx, access.actor, access.projectID, prepared.before.ID)
	return len(changed) > 0, err
}

func (s *Service) previewPreparedRecordNodeAction(ctx context.Context, access recordAccess, prepared *preparedRecordNodeAction,
	attachmentClaims map[string]string,
) error {
	before, mutation := prepared.before, &prepared.mutation
	mutation.record.Status = prepared.state.Status(prepared.flow, prepared.current)
	if _, err := s.checkRecordNodeMutationFinish(ctx, access, before, *mutation, prepared.confirming); err != nil {
		return err
	}
	if recordNodeMutationFinishesActivity(before, *mutation) {
		if err := s.checkRecordNodeActivityFinishCandidate(ctx, access, before.ID, prepared.state, prepared.current); err != nil {
			return err
		}
	}
	// Target discovery never submits fields or changes the audience.
	if access.actionRead == nil {
		if err := access.checkProspectiveRecordAudience(ctx, mutation.record); err != nil {
			return err
		}
	}
	fieldIDs := changedRecordFields(before.Values, mutation.record.Values)
	if len(fieldIDs) > 0 {
		if _, err := planRecordNodeAssigneeRefillsWithState(ctx, access, before, mutation.record, "", "", &prepared.state); err != nil {
			return err
		}
	}
	return updateRecordAttachmentClaims(ctx, access.tx, access.actor, access.projectID, mutation.record, fieldIDs, true, attachmentClaims)
}

func (s *Service) checkRecordNodeActivityFinishCandidate(ctx context.Context, access recordAccess, recordID string, state recordNodeState, current map[string]int) error {
	if s.planningHooks.PlanDeliverableAndSchedule.CheckPlanActivityPredecessorsWithLocalNodes == nil {
		return nil
	}
	completed := make([]string, 0, len(current))
	for nodeID, index := range current {
		if state.Attempts[index].State == nodeCompleted {
			completed = append(completed, nodeID)
		}
	}
	_, err := s.planningHooks.PlanDeliverableAndSchedule.CheckPlanActivityPredecessorsWithLocalNodes(
		ctx, access.tx, access.actor.TenantID(), access.projectID, recordID, "", false, true, false, completed)
	return err
}

func (s *Service) validateRecordNodeCompletionStart(ctx context.Context, access recordAccess, before workitembiz.Record) error {
	_, err := s.checkRecordNodeCompletionStart(ctx, access, before, false)
	return err
}

func (s *Service) checkRecordNodeCompletionStart(ctx context.Context, access recordAccess, before workitembiz.Record, collectCause bool) (automationmodel.Cause, error) {
	var taskCause, activityCause automationmodel.Cause
	if s.planningHooks.PlanDeliverableAndSchedule.CheckTaskPredecessors != nil {
		c, err := s.planningHooks.PlanDeliverableAndSchedule.CheckTaskPredecessors(ctx, access.tx, access.actor.TenantID(), access.projectID, before, true, false, collectCause)
		if err != nil {
			return automationmodel.Cause{}, err
		}
		taskCause = automationmodel.Cause{ProjectID: c.ProjectID, RunID: c.RunID}
	}
	if s.planningHooks.PlanDeliverableAndSchedule.CheckPlanActivityPredecessors != nil {
		c, err := s.planningHooks.PlanDeliverableAndSchedule.CheckPlanActivityPredecessors(
			ctx, access.tx, access.actor.TenantID(), access.projectID, before.ID, "", statusCategory(before.Workflow, before.Status) == "todo", false, collectCause)
		if err != nil {
			return automationmodel.Cause{}, err
		}
		activityCause = automationmodel.Cause{ProjectID: c.ProjectID, RunID: c.RunID}
	}
	return automationmodel.MergeCause(taskCause, activityCause), nil
}

func (s *Service) requireRecordNodeCompletionRequirements(ctx context.Context, access recordAccess,
	record workitembiz.Record, node configmodel.ProjectWorkflowNode, attempt int,
) error {
	if _, err := checkCrossSpaceFlowPrerequisites(ctx, access, record.ID, crossspacemodel.CrossSpaceFlowTarget{NodeID: node.ID}, false); err != nil {
		return err
	}
	if s.planningHooks.PlanDeliverableAndSchedule.RequirePlanDeliverablesCompleted != nil {
		if err := s.planningHooks.PlanDeliverableAndSchedule.RequirePlanDeliverablesCompleted(
			ctx, access.tx, access.actor.TenantID(), access.projectID, record, node.ID, node.PlanDeliverables); err != nil {
			return err
		}
	}
	if err := s.requireReviewIssuesClosed(ctx, access, record.ID, node, attempt); err != nil {
		return err
	}
	return access.requireRecordNodeWorkTime(ctx, record.ID, node, attempt)
}

func (s *Service) requireReviewIssuesClosed(ctx context.Context, access recordAccess, sourceID string, node configmodel.ProjectWorkflowNode, attempt int) error {
	if node.Issues == nil || node.Issues.BlockCompletion != reviewIssuesBlockOpen {
		return nil
	}
	return s.requireNoOpenReviewIssues(ctx, access, sourceID, node.ID, attempt)
}

func (s *Service) requireNoOpenReviewIssues(ctx context.Context, access recordAccess, sourceID, nodeID string, attempt int) error {
	if access.actionRead != nil {
		if access.actionRead.nodes[sourceID].requirements[nodeID].openIssues {
			return conflict(reviewIssuesOpenCode, "请先关闭节点中尚未处理完的评审问题")
		}
		return nil
	}
	query := s.reviewWriterFor(ctx).HasOpenReviewIssues
	if query == nil {
		var hasRows bool
		if err := access.tx.QueryRowContext(ctx, `SELECT EXISTS (
			SELECT 1 FROM record_review_issues WHERE (tenant_id,project_id,source_record_id)=($1,$2,$3)
		)`, access.actor.TenantID(), access.projectID, sourceID).Scan(&hasRows); err != nil {
			return err
		}
		if hasRows {
			return errMissingReviewWriter
		}
		return nil
	}
	blocked, err := query(ctx, access.tx, access.actor.TenantID(), access.projectID, sourceID, nodeID, attempt)
	if err != nil {
		return err
	}
	if blocked {
		return conflict(reviewIssuesOpenCode, "请先关闭节点中尚未处理完的评审问题")
	}
	return nil
}

func (access recordAccess) requireRecordNodeWorkTime(ctx context.Context, recordID string, node configmodel.ProjectWorkflowNode, attempt int) error {
	if !node.RequireActualWorkTime {
		return nil
	}
	if access.actionRead != nil {
		if !access.actionRead.nodes[recordID].requirements[node.ID].workTime {
			return workitemmodel.RecordNodeWorkTimeRequired()
		}
		return nil
	}
	var exists bool
	err := access.tx.QueryRowContext(ctx, `SELECT EXISTS (
		SELECT 1 FROM records r JOIN work_time_entries e ON `+workitemtx.WorkTimeEntryRecordMatch+`
		WHERE (r.tenant_id,r.project_id,r.id,e.node_id,e.node_attempt)=($1,$2,$3,$4,$5)
		AND e.voided_at IS NULL AND e.node_attempt=`+workitemtx.ActiveRecordNodeWorkTimeSQL+`$4)
		AND (e.workflow_config_revision,e.workflow_type_id,e.workflow_id,e.workflow_epoch)=
			(r.flow_config_revision,r.type_id,r.flow_key,`+workitemtx.RecordWorkflowEpochForRecordSQL+`)
	)`, access.actor.TenantID(), access.projectID, recordID, node.ID, attempt).Scan(&exists)
	if err != nil {
		return err
	}
	if !exists {
		return workitemmodel.RecordNodeWorkTimeRequired()
	}
	return nil
}

func (access recordAccess) loadRecordNodeConclusionEvidence(ctx context.Context, recordID string,
	node configmodel.ProjectWorkflowNode,
) (workitemmodel.RecordNodeConclusionEvidence, error) {
	var evidence workitemmodel.RecordNodeConclusionEvidence
	if !node.Conclusion.HasElementRules() {
		return evidence, nil
	}
	type element struct {
		required bool
		outcome  string
	}
	rows, err := access.tx.QueryContext(ctx, `WITH source AS (
		SELECT r.tenant_id,r.project_id,r.id,r.flow_config_revision,r.flow_key,
			`+workitemtx.RecordWorkflowEpochForRecordSQL+` AS workflow_epoch
		FROM records r WHERE (r.tenant_id,r.project_id,r.id)=($1,$2,$3) AND r.deleted_at IS NULL
	)
	SELECT g.requires_completion, COALESCE(attempt.snapshot->'conclusion'->>'outcome','')
	FROM source
	JOIN record_plan_generated_deliverables g
		ON (g.tenant_id,g.project_id,g.source_id,g.source_node_id,g.source_config_revision,g.source_workflow_id,g.source_workflow_epoch)
			=(source.tenant_id,source.project_id,source.id,$4,source.flow_config_revision,source.flow_key,source.workflow_epoch)
	LEFT JOIN records r ON (r.tenant_id,r.project_id,r.id)=(g.tenant_id,g.project_id,g.deliverable_id)
	LEFT JOIN record_node_attempts attempt
		ON (attempt.tenant_id,attempt.project_id,attempt.record_id,attempt.current_node_id)
			=(r.tenant_id,r.project_id,r.id,g.conclusion_node_id)
		AND `+currentPlanDeliverableConclusionPinSQL+`
		AND (attempt.snapshot->>'state'='completed' OR (attempt.snapshot->>'state'='active'
			AND attempt.snapshot->'conclusion'->>'blocked'='true' AND attempt.snapshot->'conclusion'->>'outcome'='failed'))
	WHERE g.binding_state='attached' AND g.conclusion_node_id<>''
	ORDER BY g.binding_id`, access.actor.TenantID(), access.projectID, recordID, node.ID)
	items, err := scanRows(rows, err, func(row scanner) (element, error) {
		var item element
		err := row.Scan(&item.required, &item.outcome)
		return item, err
	})
	if err != nil {
		return evidence, err
	}
	for _, item := range items {
		evidence.AddElementOutcome(item.outcome, item.required)
	}
	return evidence, nil
}

func (s *Service) confirmRecordNodeMutation(ctx context.Context, access recordAccess, configRevision int64,
	mutation *recordNodeMutation, input workitembiz.RecordNodeActionInput, form *configmodel.RecordTransitionForm,
	node configmodel.ProjectWorkflowNode, eligible map[string]bool, graph recordNodeGraph,
	state *recordNodeState, current map[string]int, index int,
) error {
	tx, actor, projectID := access.tx, access.actor, access.projectID
	attempt := &state.Attempts[index]
	overriding := input.Action == recordNodeOverrideAction
	now := nodeActionTime()
	var evidence workitemmodel.RecordNodeConclusionEvidence
	if !overriding && node.Conclusion.HasElementRules() {
		if _, votesComplete := workitemmodel.RecordNodeConfirmation(*attempt, actor.MemberID(), node.Completion, eligible); votesComplete {
			var err error
			evidence, err = access.loadRecordNodeConclusionEvidence(ctx, mutation.record.ID, node)
			if err != nil {
				return err
			}
		}
	}
	alreadyConfirmed, complete, conclusion, err := workitemmodel.CheckRecordNodeConfirmation(*attempt, node, actor.MemberID(), eligible, input, overriding, now, evidence)
	if err != nil {
		return err
	}
	branchValues := mutation.record.Values
	if complete {
		if s.planningHooks.PlanDeliverableAndSchedule.CheckPlanActivityPredecessors != nil {
			if _, err := s.planningHooks.PlanDeliverableAndSchedule.CheckPlanActivityPredecessors(
				ctx, tx, actor.TenantID(), projectID, mutation.record.ID, node.ID, false, true, false); err != nil {
				return err
			}
		}
		values, historical, err := prepareRecordValues(ctx, tx, actor.TenantID(), projectID, configRevision,
			actor.MemberID(), mutation.record, recordUpdate{actionRead: access.actionRead, UpdateRecordTxInput: workitemtx.UpdateRecordTxInput{TransitionValues: input.Values}}, form, nil, access.projectDefinitions)
		if err != nil {
			return access.describeFieldError(ctx, mutation.record, form, err)
		}
		if err := s.requireRecordNodeCompletionRequirements(ctx, access, mutation.record, node, attempt.Attempt); err != nil {
			return err
		}
		mutation.record.Values = values
		mutation.completionChanges = historical
		branchValues = workitemmodel.RecordTransitionBranchValues(values, historical)
	}
	if overriding {
		attempt.Conclusion = conclusion
		workitemmodel.FinishRecordNodeAttempt(attempt, graph.Outgoing[node.ID], branchValues, now)
		mutation.event = recordNodeConfirmationOverrideEvent
		reason, _ := json.Marshal(input.Reason)
		mutation.eventChanges = []RecordHistoryChange{{Field: nodeConfirmationOverrideReasonField, After: reason}}
	} else {
		if node.Conclusion != nil {
			mutation.eventChanges = []RecordHistoryChange{recordNodeReviewOpinionChange(*attempt, actor.MemberID(), input)}
		}
		workitemmodel.ConfirmRecordNodeAttempt(attempt, actor.MemberID(), alreadyConfirmed, complete, input, conclusion, graph.Outgoing[node.ID], branchValues, now)
		if !alreadyConfirmed || node.Conclusion != nil {
			mutation.event = recordNodeConfirmedEvent
			mutation.data["completed"] = complete
		}
		if node.Conclusion != nil {
			mutation.data["conclusionId"] = input.ConclusionID
			if alreadyConfirmed {
				mutation.data["conclusionRevised"] = true
			}
			if conclusion != nil && conclusion.Blocked {
				mutation.data["conclusionBlocked"] = true
			}
		}
	}
	if complete {
		mutation.captureCompletion(attempt, overriding)
		return s.advanceRecordNodeStarts(ctx, tx, actor.TenantID(), projectID, mutation.record.ID, graph, state, current, now, false)
	}
	return nil
}

func (s *Service) returnRecordNodeMutation(ctx context.Context, access recordAccess, mutation *recordNodeMutation,
	input workitembiz.RecordNodeActionInput, node configmodel.ProjectWorkflowNode, graph recordNodeGraph,
	delegationRole string, state *recordNodeState, current map[string]int, index int,
) error {
	if err := graph.MarkReturn(state, current, index, node, access.actor.MemberID(), input); err != nil {
		return err
	}
	if !graph.DelegatedReturnAllowed(*state, current, input.TargetNodeID, delegationRole) {
		return forbidden("business_line_node_return_forbidden", "此退回影响限制节点，须具有业务线超级管理员权限")
	}
	now := nodeActionTime()
	graph.InvalidateReturnPath(state, current, input.TargetNodeID, now)
	mutation.event = "work_item.node_returned"
	mutation.data["targetNodeId"] = input.TargetNodeID
	mutation.data["targetAttempt"] = state.NextAttempt(input.TargetNodeID)
	reason, _ := json.Marshal(input.Reason)
	mutation.eventChanges = []RecordHistoryChange{{Field: "node_return_reason", After: reason}}
	return s.advanceRecordNodeStarts(ctx, access.tx, access.actor.TenantID(), access.projectID, mutation.record.ID, graph, state, current, now, false)
}

func (s *Service) advanceRecordNodeStarts(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID string, graph recordNodeGraph,
	state *recordNodeState, current map[string]int, now time.Time, collectCause bool,
) error {
	if s.planningHooks.PlanDeliverableAndSchedule.AdvanceRecordNodeStartsWithCauses != nil {
		return s.planningHooks.PlanDeliverableAndSchedule.AdvanceRecordNodeStartsWithCauses(
			ctx, tx, tenantID, projectID, recordID, graph, state, current, now, collectCause)
	}
	graph.AdvanceWithStartGate(state, current, now, nil)
	return nil
}

func (s *Service) commitRecordNodeMutation(ctx context.Context, access recordAccess, before workitembiz.Record, flow recordFlowSnapshot,
	state recordNodeState, current map[string]int, mutation *recordNodeMutation, confirming bool,
) error {
	tx, actor, projectID := access.tx, access.actor, access.projectID
	mutation.record.Status = state.Status(flow, current)
	cause, err := s.checkRecordNodeMutationFinish(ctx, access, before, *mutation, confirming)
	if err != nil {
		return err
	}
	ctx = automationtx.WithCause(ctx, tx, actor.TenantID(), automationmodel.MergeCause(automationtx.CauseFrom(ctx, tx, actor.TenantID()), cause))
	wakeActor := actor
	internalWake := false
	if mutation.crossSpaceCompletion != nil {
		wakeActor = workitembiz.Actor{SystemTenantID: actor.TenantID()}
		internalWake = true
	}
	if err := s.persistRecordNodeMutation(ctx, access, before, state, mutation); err != nil {
		return err
	}
	if err := access.requireRecordAudienceAfterWrite(ctx, before.ID); err != nil {
		return err
	}
	if internalWake {
		ctx = automationtx.WithCause(ctx, tx, wakeActor.TenantID(), mutation.automationCause)
	}
	if s.planningHooks.PlanDeliverableAndSchedule.WakePlanNodeStartsForCompletedTask != nil {
		return s.planningHooks.PlanDeliverableAndSchedule.WakePlanNodeStartsForCompletedTask(
			ctx, tx, wakeActor, projectID, before, mutation.record, mutation.collectAutomationCause, internalWake)
	}
	return nil
}

func (s *Service) checkRecordNodeMutationFinish(ctx context.Context, access recordAccess, before workitembiz.Record, mutation recordNodeMutation,
	confirming bool,
) (automationmodel.Cause, error) {
	if !enteredRecordDone(before, mutation.record) {
		return automationmodel.Cause{}, nil
	}
	tx, actor, projectID := access.tx, access.actor, access.projectID
	var predecessorCause automationmodel.Cause
	if confirming && s.planningHooks.PlanDeliverableAndSchedule.CheckTaskPredecessors != nil {
		c, err := s.planningHooks.PlanDeliverableAndSchedule.CheckTaskPredecessors(ctx, tx, actor.TenantID(), projectID, before, false, true, mutation.collectAutomationCause)
		if err != nil {
			return automationmodel.Cause{}, err
		}
		predecessorCause = automationmodel.Cause{ProjectID: c.ProjectID, RunID: c.RunID}
	}
	var deliverableCause automationmodel.Cause
	if s.planningHooks.PlanDeliverableAndSchedule.CheckTaskPlanDeliverablesCompleted != nil {
		c, err := s.planningHooks.PlanDeliverableAndSchedule.CheckTaskPlanDeliverablesCompleted(ctx, tx, actor.TenantID(), projectID, before, mutation.collectAutomationCause)
		if err != nil {
			return automationmodel.Cause{}, err
		}
		deliverableCause = automationmodel.Cause{ProjectID: c.ProjectID, RunID: c.RunID}
	}
	return automationmodel.MergeCause(predecessorCause, deliverableCause), nil
}

func recordNodeMutationFinishesActivity(before workitembiz.Record, mutation recordNodeMutation) bool {
	return mutation.completionData != nil && enteredRecordDone(before, mutation.record)
}

func (s *Service) persistRecordNodeMutation(ctx context.Context, access recordAccess, before workitembiz.Record,
	state recordNodeState, mutation *recordNodeMutation,
) error {
	tx, actor, projectID := access.tx, access.actor, access.projectID
	record := &mutation.record
	attributes, err := json.Marshal(record.Values)
	if err != nil {
		return err
	}
	record.Revision, err = (recordCommandWriter{effects: s.recordWrites}).UpdateRecordNodeOutcomeTx(ctx, tx, actor.TenantID(), projectID, record.ID, record.Status, string(attributes), before.Revision)
	if errors.Is(err, sql.ErrNoRows) {
		return conflict("stale_revision", "工作项已更新，请刷新后重试")
	}
	if err != nil {
		return err
	}
	fieldIDs := changedRecordFields(before.Values, record.Values)
	if err := s.syncRecordSearchText(ctx, tx, actor.TenantID(), projectID, *record, false, fieldIDs); err != nil {
		return err
	}
	if err := claimRecordAttachments(ctx, tx, actor, projectID, *record, fieldIDs); err != nil {
		return err
	}
	return s.persistRecordNodeLedgerAndEvents(ctx, access, before, state, mutation, fieldIDs)
}

func (s *Service) persistRecordNodeLedgerAndEvents(ctx context.Context, access recordAccess, before workitembiz.Record,
	state recordNodeState, mutation *recordNodeMutation, fieldIDs []string,
) error {
	tx, actor, projectID := access.tx, access.actor, access.projectID
	record := &mutation.record
	if err := saveRecordNodeState(ctx, tx, s.recordWrites.NodeStarts, actor.TenantID(), projectID, record.ID, state); err != nil {
		return err
	}
	eventCause := automationtx.CauseFrom(ctx, tx, actor.TenantID())
	if recordNodeMutationFinishesActivity(before, *mutation) && s.planningHooks.PlanDeliverableAndSchedule.CheckPlanActivityPredecessors != nil {
		c, err := s.planningHooks.PlanDeliverableAndSchedule.CheckPlanActivityPredecessors(
			ctx, tx, actor.TenantID(), projectID, record.ID, "", false, true, mutation.collectAutomationCause)
		if err != nil {
			return err
		}
		eventCause = automationmodel.MergeCause(eventCause, automationmodel.Cause{ProjectID: c.ProjectID, RunID: c.RunID})
	}
	mutation.automationCause = eventCause
	rows := writtenRecord(projectID, *record)
	if command := mutation.crossSpaceCompletion; command != nil {
		if mutation.event != "" || len(fieldIDs) != 0 || len(mutation.completionChanges) != 0 {
			return crossSpaceSyncWriteDenied()
		}
		receipt, err := command.completionAudit(before, *record, state, *mutation)
		if err != nil {
			return err
		}
		return s.appendCrossSpaceNodeCompletionEvents(automationtx.WithCause(ctx, tx, actor.TenantID(), eventCause), actor, receipt, rows, state.Attempts[mutation.openedFrom:], mutation.completionData)
	}
	resource := recordResource(*record)
	if len(mutation.admittedConsents) != 0 {
		if mutation.completionData == nil {
			return errors.New("cannot persist private node consents without a completed node")
		}
		consentContext := automationtx.WithCause(ctx, tx, actor.TenantID(), automationmodel.Cause{})
		for _, consent := range mutation.admittedConsents {
			if err := s.writeEvent(consentContext, tx, consent.actor, projectID, recordNodeConfirmedEvent, resource, consent.data, consent.changes, nil, rows); err != nil {
				return err
			}
		}
	}
	ctx = automationtx.WithCause(ctx, tx, actor.TenantID(), eventCause)
	if mutation.event != "" {
		if err := s.writeEvent(ctx, tx, actor, projectID, mutation.event, resource, mutation.data, mutation.eventChanges, nil, rows); err != nil {
			return err
		}
		if mutation.event == "work_item.node_returned" {
			revoked, err := revokePendingCosignIntentsTx(ctx, tx, actor.TenantID(), projectID, record.ID, "", 0, "node_returned")
			if err != nil {
				return err
			}
			if err := writeRevokedConsentNotices(ctx, tx, s.notifications, actor.TenantID(), revoked); err != nil {
				return err
			}
		}
	}
	if mutation.completionData != nil {
		if err := s.writeEvent(ctx, tx, actor, projectID, "work_item.node_completed", resource,
			mutation.completionData, mutation.completionChanges, nil, rows); err != nil {
			return err
		}
	}
	if err := s.appendRecordNodeStarts(ctx, tx, actor, projectID, *record, state.Attempts[mutation.openedFrom:]); err != nil {
		return err
	}
	if len(fieldIDs) > 0 {
		if err := s.writeEvent(ctx, tx, actor, projectID, "work_item.updated", resource,
			map[string]any{"titleChanged": false, "fieldIds": fieldIDs}, workitemmodel.RecordContentChanges(before, *record, fieldIDs), nil, rows); err != nil {
			return err
		}
	}
	if before.Status != record.Status {
		statusData := map[string]any{"previousStatus": before.Status, "status": record.Status}
		if category := statusCategory(record.Workflow, record.Status); category != "" {
			statusData["statusCategory"] = category
		}
		if err := s.writeEvent(ctx, tx, actor, projectID, "work_item.status_changed", resource,
			statusData, nil, nil, rows); err != nil {
			return err
		}
	}
	if len(fieldIDs) == 0 {
		return nil
	}
	refills, err := refillRecordNodeAssigneeDefaults(ctx, access, before, *record, "", "")
	if err != nil {
		return err
	}
	return s.appendRecordNodeAssigneeRefillEvents(ctx, tx, actor, projectID, *record, refills)
}

func (s *Service) appendRecordNodeStarts(ctx context.Context, tx *sql.Tx, actor workitembiz.Actor, projectID string, record workitembiz.Record, attempts []configmodel.RecordNodeAttempt) error {
	for _, attempt := range attempts {
		if attempt.State == nodeActive {
			if err := s.appendRecordNodeActivated(ctx, tx, actor, projectID, record, attempt, false); err != nil {
				return err
			}
		}
	}
	return nil
}

func recordNodeActivationAutomationCause(ctx context.Context, tx *sql.Tx, tenantID, projectID string,
	record workitembiz.Record, attempt configmodel.RecordNodeAttempt,
) (automationmodel.Cause, error) {
	var cause automationmodel.Cause
	err := tx.QueryRowContext(ctx, `SELECT COALESCE(caused_by_automation_project_id, project_id),
		COALESCE(caused_by_automation_run_id, actor_automation_run_id, '')
		FROM audit_events WHERE (tenant_id,project_id,resource_id)=($1,$2,$3)
			AND resource_type='work_item' AND event_type='work_item.node_activated'
			AND details->>'workflowId'=$4 AND details->>'nodeId'=$5 AND details->>'attempt'=$6
		ORDER BY resource_revision DESC, id DESC LIMIT 1`, tenantID, projectID, record.ID, record.WorkflowID,
		attempt.NodeID, strconv.Itoa(attempt.Attempt)).Scan(&cause.ProjectID, &cause.RunID)
	if errors.Is(err, sql.ErrNoRows) {
		return automationmodel.Cause{}, nil
	}
	return cause, err
}
