package store

import (
	"context"
	"database/sql"
	"errors"
	"maps"
	"reflect"
	"slices"
)

type crossSpaceNodeSyncWork struct {
	relation         CrossSpaceRelation
	rule             CrossSpaceNodeSyncRule
	sourceAssignment crossSpaceNodeSyncAssignment
}

func loadAuthorizedCrossSpaceNodeSync(ctx context.Context, tx *sql.Tx, job crossSpaceSyncJob) (crossSpaceNodeSyncWork, string, error) {
	var work crossSpaceNodeSyncWork
	relation, err := loadCrossSpaceRelation(ctx, tx, job.TenantID, job.RelationID, false)
	if crossSpaceSyncDomainStatus(err) == 404 || (err == nil && relation.State != crossSpaceRelationActive) {
		return work, "relation_unavailable", nil
	}
	if err != nil {
		return work, "", err
	}
	states, err := loadCrossSpaceNodeSyncDirections(ctx, tx, job.TenantID, job.RelationID)
	if err != nil {
		return work, "", err
	}
	state := states[job.Direction]
	if !state.Grant.Enabled || !state.Rule.Enabled ||
		state.Grant.Revision != job.GrantRevision || state.Rule.Revision != job.RuleRevision ||
		state.Rule.GrantRevision != state.Grant.Revision {
		return work, "authorization_changed", nil
	}
	index := slices.IndexFunc(state.Rule.Rules, func(rule CrossSpaceNodeSyncRule) bool { return rule.ID == job.WorkflowRuleID })
	if index < 0 {
		return work, "authorization_changed", nil
	}
	source, target := crossSpaceSyncEndpoints(relation, job.Direction)
	sourceCatalog, err := loadCrossSpaceNodeSyncCatalog(ctx, tx, job.TenantID, source)
	if err != nil {
		return work, "", err
	}
	targetCatalog, err := loadCrossSpaceNodeSyncCatalog(ctx, tx, job.TenantID, target)
	if err != nil {
		return work, "", err
	}
	if sourceCatalog.revision != job.SourceDefinitionRevision || targetCatalog.revision != job.TargetDefinitionRevision {
		return work, "definition_changed", nil
	}
	if !crossSpaceNodeSyncGrantCurrent(state.Grant, sourceCatalog) ||
		!crossSpaceNodeSyncRulesAllowed(state.Rule.Rules, state.Grant, targetCatalog) {
		return work, "definition_unavailable", nil
	}
	rule := state.Rule.Rules[index]
	work = crossSpaceNodeSyncWork{relation: relation, rule: rule, sourceAssignment: sourceCatalog.byRef[rule.Source].assignment}
	return work, "", nil
}

// The queue holds both project rows and rolls back writes on any nonsuccess result.
func applyCrossSpaceNodeSyncJob(ctx context.Context, tx *sql.Tx, job crossSpaceSyncJob) (status, code string, err error) {
	work, code, err := loadAuthorizedCrossSpaceNodeSync(ctx, tx, job)
	if err != nil {
		return "", "", err
	}
	if code != "" {
		return crossSpaceSyncSkipped, code, nil
	}
	linked, err := crossSpaceSyncEdgeExists(ctx, tx, job)
	if err != nil {
		return "", "", err
	}
	if !linked {
		return crossSpaceSyncSkipped, "link_unavailable", nil
	}
	sourceDefinition, targetDefinition := crossSpaceSyncEndpoints(work.relation, job.Direction)
	actor := Principal{TenantID: job.TenantID}
	sourceAccess := newCrossSpaceSyncAccess(tx, actor, job.SourceProjectID, false)
	targetAccess := newCrossSpaceSyncAccess(tx, actor, job.TargetProjectID, true)
	sourceRecord, err := loadCrossSpaceSyncRecord(ctx, sourceAccess, job.SourceRecordID, sourceDefinition, false)
	if err != nil {
		return nodeSyncEndpointOutcome(err)
	}
	targetRecord, err := loadCrossSpaceSyncRecord(ctx, targetAccess, job.TargetRecordID, targetDefinition, false)
	if err != nil {
		return nodeSyncEndpointOutcome(err)
	}
	if sourceRecord.link.flowKey != work.rule.Source.WorkflowID || targetRecord.link.flowKey != work.rule.Target.WorkflowID {
		return crossSpaceSyncSkipped, "workflow_not_authorized", nil
	}
	action, err := targetAccess.loadRecordActionAccess(ctx, job.TargetRecordID)
	if err != nil {
		return nodeSyncEndpointOutcome(err)
	}
	allowed, err := action.allows(ctx, targetAccess, Record{ID: job.TargetRecordID}, action.policy.Update, false)
	if err != nil {
		return "", "", err
	}
	if !allowed {
		return crossSpaceSyncSkipped, "target_action_denied", nil
	}
	includeSchedule := work.rule.Mode == CrossSpaceNodeSyncAssigneesAndSchedule
	source, err := captureCrossSpaceNodeSyncSnapshot(ctx, tx, job.TenantID, job.SourceProjectID, job.SourceRecordID, work.rule.Source, "", includeSchedule, false)
	if err != nil {
		return nodeSyncEndpointOutcome(err)
	}
	target, err := captureCrossSpaceNodeSyncSnapshot(ctx, tx, job.TenantID, job.TargetProjectID, job.TargetRecordID, work.rule.Target, work.rule.TargetRoleID, includeSchedule, true)
	if err != nil {
		if crossSpaceSyncDomainStatus(err) == 404 && target.FlowRevision == job.NodeSync.Target.FlowRevision &&
			(target.Phase != job.NodeSync.Target.Phase || target.Attempt != job.NodeSync.Target.Attempt) {
			return crossSpaceSyncSkipped, "target_node_attempt_changed", nil
		}
		return nodeSyncEndpointOutcome(err)
	}
	if !reflect.DeepEqual(source.Assignment, work.sourceAssignment) || !reflect.DeepEqual(target.Assignment, work.rule.targetAssignment) {
		return crossSpaceSyncSkipped, "workflow_not_authorized", nil
	}
	origin, err := matchesCrossSpaceNodeSyncOrigin(ctx, tx, job, work.rule, source.Assignment)
	if err != nil {
		return "", "", err
	}
	if !origin {
		return crossSpaceSyncSkipped, "source_event_unavailable", nil
	}
	code, err = crossSpaceNodeSyncChangesSinceEnqueue(ctx, tx, job, work.rule, source, target)
	if err != nil {
		return "", "", err
	}
	if code != "" {
		return crossSpaceSyncSkipped, code, nil
	}
	return writeCrossSpaceNodeSyncTarget(ctx, targetAccess, job, work.rule, source, target)
}

func nodeSyncEndpointOutcome(err error) (status, code string, result error) {
	if crossSpaceSyncDomainStatus(err) == 404 {
		return crossSpaceSyncSkipped, "endpoint_unavailable", nil
	}
	return "", "", err
}

func nodeSyncAssignmentRoleIDs(assignment crossSpaceNodeSyncAssignment) []string {
	roles := make([]string, 0, len(assignment.Roles))
	for _, role := range assignment.Roles {
		roles = append(roles, role.ID)
	}
	return roles
}

func matchesCrossSpaceNodeSyncOrigin(ctx context.Context, tx *sql.Tx, job crossSpaceSyncJob, rule CrossSpaceNodeSyncRule,
	assignment crossSpaceNodeSyncAssignment) (bool, error) {
	var eventType string
	err := tx.QueryRowContext(ctx, `SELECT origin.event_type FROM audit_events origin
		WHERE (origin.tenant_id,origin.project_id,origin.resource_id,origin.id)=($1,$2,$3,$4)
		AND (origin.actor_member_id IS NOT NULL OR origin.actor_application_id IS NOT NULL)
		AND origin.actor_automation_run_id IS NULL AND origin.actor_cross_space_sync_job_id IS NULL
		AND ((origin.resource_type='work_item' AND origin.resource_revision=$5 AND (
			(origin.event_type='work_item.node_assignees_changed' AND $8 <> 'role_linked'
				AND origin.details->>'nodeId'=$6 AND origin.details->>'workflowId'=$7)
			OR (origin.event_type='work_item.roles_changed' AND $8 IN ('role_linked','role_scope')
				AND origin.details->'roleIds' ?| $9::text[])))
		OR ($10 AND origin.resource_type='work_item_plan' AND origin.event_type='work_item.plan_updated'
			AND origin.resource_revision=$11 AND origin.details->'recordRevision'=to_jsonb($5::bigint)))`,
		job.TenantID, job.SourceProjectID, job.SourceRecordID, job.SourceEventID, job.SourceRevision,
		rule.Source.NodeID, rule.Source.WorkflowID, assignment.Mode, nodeSyncAssignmentRoleIDs(assignment),
		rule.Mode == CrossSpaceNodeSyncAssigneesAndSchedule, job.NodeSync.Source.PlanRevision).Scan(&eventType)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if eventType == "work_item.plan_updated" {
		nodes, err := changedCrossSpaceNodeSchedules(ctx, tx, job.TenantID, job.SourceProjectID, job.SourceRecordID, job.NodeSync.Source.PlanRevision)
		return nodes[rule.Source.NodeID], err
	}
	return true, nil
}

func crossSpaceNodeSyncChangesSinceEnqueue(ctx context.Context, tx *sql.Tx, job crossSpaceSyncJob,
	rule CrossSpaceNodeSyncRule, source, target crossSpaceNodeSyncSnapshot) (string, error) {
	saved := job.NodeSync
	if source.FlowRevision != saved.Source.FlowRevision || target.FlowRevision != saved.Target.FlowRevision {
		return "definition_changed", nil
	}
	if target.Phase != saved.Target.Phase || target.Attempt != saved.Target.Attempt {
		return "target_node_attempt_changed", nil
	}
	if source.MemberDigest != saved.Source.MemberDigest || source.ScheduleDigest != saved.Source.ScheduleDigest {
		return "source_node_values_superseded", nil
	}
	if target.MemberDigest != saved.Target.MemberDigest || target.ScheduleDigest != saved.Target.ScheduleDigest {
		return "target_node_values_changed", nil
	}
	changed, err := crossSpaceNodeSyncTargetHistoryChanged(ctx, tx, job, rule, saved.Target, target)
	if changed || err != nil {
		return "target_node_values_changed", err
	}
	return "", nil
}

// Source digests describe the desired current values. Target history also
// protects edits that returned to the captured values after enqueueing.
func crossSpaceNodeSyncTargetHistoryChanged(ctx context.Context, tx *sql.Tx, job crossSpaceSyncJob,
	rule CrossSpaceNodeSyncRule, before, after crossSpaceNodeSyncSnapshot) (bool, error) {
	roles := nodeSyncAssignmentRoleIDs(after.Assignment)
	if rule.TargetRoleID != "" {
		roles = []string{rule.TargetRoleID}
	}
	var changed bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM audit_events
		WHERE (tenant_id,project_id,resource_id)=($1,$2,$3) AND resource_type='work_item' AND resource_revision>$4
		AND (event_type='work_item.workflow_migrated'
			OR (event_type='work_item.node_assignees_changed' AND $6 <> 'role_linked' AND details->>'nodeId'=$5)
			OR (event_type='work_item.roles_changed' AND details->'roleIds' ?| $7::text[])
			OR (event_type='work_item.role_appearance_changed' AND
				(details->'activatedRoleIds' ?| $7::text[] OR details->'deactivatedRoleIds' ?| $7::text[]))))`,
		job.TenantID, job.TargetProjectID, job.TargetRecordID, job.TargetRevision, rule.Target.NodeID, after.Assignment.Mode, roles).Scan(&changed)
	if err != nil || changed || rule.Mode != CrossSpaceNodeSyncAssigneesAndSchedule || after.PlanRevision == before.PlanRevision {
		return changed, err
	}
	err = tx.QueryRowContext(ctx, `WITH baseline AS (
		SELECT entry->'schedule' AS schedule
		FROM record_plan_revisions p CROSS JOIN LATERAL jsonb_array_elements(p.node_schedules) entry
		WHERE (p.tenant_id,p.project_id,p.record_id,p.revision,p.flow_config_revision,p.flow_key)=($1,$2,$3,$4,$5,$6)
		AND entry->>'nodeId'=$7)
		SELECT EXISTS (SELECT 1 FROM record_plan_revisions p
		WHERE (p.tenant_id,p.project_id,p.record_id)=($1,$2,$3) AND p.revision>$4
		AND (SELECT entry->'schedule'
			FROM jsonb_array_elements(CASE WHEN (p.flow_config_revision,p.flow_key)=($5,$6)
				THEN p.node_schedules ELSE '[]'::jsonb END) entry
			WHERE entry->>'nodeId'=$7) IS DISTINCT FROM (SELECT schedule FROM baseline))`,
		job.TenantID, job.TargetProjectID, job.TargetRecordID, before.PlanRevision, before.FlowRevision, rule.Target.WorkflowID, rule.Target.NodeID).Scan(&changed)
	return changed, err
}

func writeCrossSpaceNodeSyncTarget(ctx context.Context, access recordAccess, job crossSpaceSyncJob, rule CrossSpaceNodeSyncRule,
	source, target crossSpaceNodeSyncSnapshot) (status, code string, err error) {
	if rule.Mode == CrossSpaceNodeSyncAssigneesAndSchedule && source.Assignment.Milestone != target.Assignment.Milestone {
		return crossSpaceSyncFailed, "target_node_rejected", nil
	}
	membersChanged := !slices.Equal(source.MemberIDs, target.MemberIDs)
	scheduleChanged := rule.Mode == CrossSpaceNodeSyncAssigneesAndSchedule && !source.Schedule.equal(target.Schedule)
	if !membersChanged && !scheduleChanged {
		return crossSpaceSyncSkipped, "unchanged", nil
	}
	record, err := findRecord(ctx, access.tx, job.TenantID, job.TargetProjectID, job.TargetRecordID)
	if err != nil {
		return nodeSyncEndpointOutcome(err)
	}
	// A combined update still authorizes the whole desired roster if only the
	// schedule changes. Stored assignments can outlive member eligibility.
	flow, err := validateCrossSpaceNodeSyncMembers(ctx, access, record, rule, source.MemberIDs, target.Phase)
	if err != nil {
		return nodeSyncMemberOutcome(err)
	}
	command, err := newCrossSpaceNodeAssignmentWrite(access, job, rule, source, target, record, membersChanged, scheduleChanged)
	if err != nil {
		return nodeSyncMemberOutcome(err)
	}
	if membersChanged {
		if err := command.applyMembers(ctx, access, &record, flow); err != nil {
			return nodeSyncMemberOutcome(err)
		}
	}
	if scheduleChanged {
		if err := command.applySchedule(ctx, access, record); err != nil {
			if domain := crossSpaceSyncDomainStatus(err); domain >= 400 && domain < 500 {
				return crossSpaceSyncFailed, "target_node_rejected", nil
			}
			return "", "", err
		}
	}
	return crossSpaceSyncSucceeded, "applied", nil
}

func nodeSyncMemberOutcome(err error) (status, code string, result error) {
	switch domain := crossSpaceSyncDomainStatus(err); {
	case domain == 403:
		return crossSpaceSyncSkipped, "target_assignees_unavailable", nil
	case domain == 404:
		return crossSpaceSyncSkipped, "endpoint_unavailable", nil
	case domain >= 400 && domain < 500:
		return crossSpaceSyncFailed, "target_node_rejected", nil
	default:
		return "", "", err
	}
}

func validateCrossSpaceNodeSyncMembers(ctx context.Context, access recordAccess, record Record, rule CrossSpaceNodeSyncRule,
	members []string, phase string) (*recordFlowSnapshot, error) {
	tx, actor, projectID := access.tx, access.actor, access.projectID
	unavailable := &Error{Code: "target_assignees_unavailable", Message: "部分人员不能在目标节点担任负责人", Status: 403}
	if !validDefinitionIDs(members, maxRecordNodeAssignees) {
		return nil, unavailable
	}
	if len(members) > 0 {
		editors, err := recordNodeAssignableEditors(ctx, tx, actor.TenantID, projectID, record.ID, members)
		if err != nil {
			return nil, err
		}
		if len(editors) != len(members) {
			return nil, unavailable
		}
	}
	if rule.TargetRoleID != "" {
		index := slices.IndexFunc(record.RoleDefinitions, func(role ProjectRoleDefinition) bool { return role.ID == rule.TargetRoleID })
		if index < 0 || (!record.RoleDefinitions[index].Multiple && len(members) > 1) {
			return nil, unavailable
		}
		return nil, nil
	}
	flow, err := recordNodeFlow(ctx, tx, actor.TenantID, projectID, record.ID)
	if err != nil {
		return nil, err
	}
	if flow == nil || flow.NodeFlow == nil {
		return nil, invisibleRecord()
	}
	index := slices.IndexFunc(flow.NodeFlow.Nodes, func(node ProjectWorkflowNode) bool { return node.ID == rule.Target.NodeID })
	if index < 0 {
		return nil, invisibleRecord()
	}
	node := flow.NodeFlow.Nodes[index]
	if !editableRecordNodeAssignees(node, record, *flow, phase, false) ||
		len(assignableRecordNodeMembers(node, record.RoleAssignments, members)) != len(members) {
		return nil, unavailable
	}
	return flow, nil
}

func (command crossSpaceNodeAssignmentWrite) applyMembers(ctx context.Context, access recordAccess, record *Record, flow *recordFlowSnapshot) error {
	if !command.matches(access, *record, command.initialRecordRevision) || !command.membersChanged {
		return crossSpaceSyncWriteDenied()
	}
	if command.roleID != "" {
		return command.applyRole(ctx, access, record)
	}
	if flow == nil || flow.NodeFlow == nil {
		return invisibleRecord()
	}
	tx, actor, projectID := access.tx, access.actor, access.projectID
	state, err := loadRecordNodeState(ctx, tx, actor.TenantID, projectID, record.ID, flow.NodeFlow.Nodes)
	if err != nil {
		return err
	}
	activeIndex, hasAttempt := state.currentAttempts()[command.nodeID]
	if command.phase == nodeActive {
		if !hasAttempt || state.Attempts[activeIndex].Attempt != command.attempt || state.Attempts[activeIndex].State != nodeActive {
			return conflict("node_attempt_conflict", "目标节点轮次已更新")
		}
	}
	receipt := command.audit()
	return writeRecordNodeAssigneesWithAudit(ctx, access, record, command.nodeID, command.before, command.members,
		&state, activeIndex, command.phase, &receipt)
}

func (command crossSpaceNodeAssignmentWrite) applyRole(ctx context.Context, access recordAccess, record *Record) error {
	tx, actor, projectID := access.tx, access.actor, access.projectID
	roleID, members := command.roleID, command.members
	before := *record
	assignments := make(map[string][]string, len(before.RoleAssignments)+1)
	maps.Copy(assignments, before.RoleAssignments)
	if len(members) == 0 {
		delete(assignments, roleID)
	} else {
		assignments[roleID] = members
	}
	record.RoleAssignments = assignments
	planned, err := planRecordNodeAssigneeRefills(ctx, access, before, *record, "", "")
	if err != nil {
		return err
	}
	revoked, err := invalidateRecordNodeRoleVotes(ctx, tx, actor.TenantID, projectID, record.ID, before.RoleAssignments, assignments)
	if err != nil {
		return err
	}
	if err := replaceRecordRoleAssignments(ctx, tx, actor.TenantID, projectID, record.ID, roleID, map[string][]string{roleID: members}); err != nil {
		return err
	}
	if err := bumpPlanDependencyRevision(ctx, tx, actor.TenantID, projectID, record); err != nil {
		return err
	}
	if err := access.requireRecordAudienceAfterWrite(ctx, record.ID); err != nil {
		return err
	}
	receipt := command.audit()
	resource := recordResource(*record)
	if err := receipt.append(ctx, actor, recordRolesChangedEvent, resource, map[string][]string{"roleIds": {roleID}}); err != nil {
		return err
	}
	if len(revoked) != 0 {
		receipt.revoked = revoked
		if err := receipt.append(ctx, actor, "work_item.node_confirmations_revoked", resource,
			map[string][]recordNodeAttemptRef{"attempts": revoked}); err != nil {
			return err
		}
	}
	refills, err := initializeRecordNodeAssignees(ctx, tx, actor.TenantID, projectID, record.ID, planned)
	if err != nil {
		return err
	}
	for _, nodeID := range slices.Sorted(maps.Keys(refills)) {
		members := refills[nodeID]
		receipt.refill = &crossSpaceAssigneeRefill{nodeID: nodeID, workflowID: record.WorkflowID, revision: record.Revision, memberIDs: members}
		if err := receipt.append(ctx, actor, recordNodeAssigneesChangedEvent, resource,
			recordNodeAssigneesChangedData(record.WorkflowID, nodeID, nil, members)); err != nil {
			return err
		}
	}
	return nil
}

func (command crossSpaceNodeAssignmentWrite) applySchedule(ctx context.Context, access recordAccess, record Record) error {
	receipt := command.audit()
	if !command.matches(access, record, receipt.recordRevision) || command.planRevision == 0 {
		return crossSpaceSyncWriteDenied()
	}
	tx, actor, projectID := access.tx, access.actor, access.projectID
	nodeID, schedule := command.nodeID, command.schedule
	settings, err := loadRecordPlanSettings(ctx, tx, actor.TenantID, projectID, record.ID)
	if err != nil {
		return err
	}
	if settings.Revision+1 != command.planRevision {
		return conflict("stale_plan_revision", "项目排期已变更，请刷新后再编辑")
	}
	settings.NodeSchedules = slices.DeleteFunc(settings.NodeSchedules, func(entry RecordPlanNodeSchedule) bool { return entry.NodeID == nodeID })
	if schedule != nil {
		settings.NodeSchedules = append(settings.NodeSchedules, RecordPlanNodeSchedule{NodeID: nodeID, Schedule: *schedule})
	}
	settings, err = normalizeRecordPlanSettings(settings)
	if err != nil {
		return err
	}
	settings.Revision++
	if err := insertRecordPlanRevision(ctx, tx, actor.TenantID, projectID, record, settings); err != nil {
		return err
	}
	return receipt.append(ctx, actor, "work_item.plan_updated",
		eventResource{Type: "work_item_plan", ID: record.ID, Revision: settings.Revision},
		map[string]any{"planRevision": settings.Revision, "recordRevision": record.Revision})
}
