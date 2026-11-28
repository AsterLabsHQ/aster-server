package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"reflect"
	"slices"
)

type crossSpaceNodeSyncTrigger struct {
	recordRevision int64
	nodeID         string
	workflowID     string
	roleIDs        []string
	before         *Record
	planRevision   int64
}

func crossSpaceNodeSyncEvent(eventType string, resource eventResource, data any) crossSpaceNodeSyncTrigger {
	if resource.Revision < 1 {
		return crossSpaceNodeSyncTrigger{}
	}
	switch eventType {
	case recordNodeAssigneesChangedEvent:
		fields, _ := data.(map[string]any)
		nodeID, _ := fields["nodeId"].(string)
		workflowID, _ := fields["workflowId"].(string)
		if resource.Type == "work_item" && configIdentifier.MatchString(nodeID) && configIdentifier.MatchString(workflowID) {
			return crossSpaceNodeSyncTrigger{recordRevision: resource.Revision, nodeID: nodeID, workflowID: workflowID}
		}
	case recordRolesChangedEvent:
		if resource.Type != "work_item" {
			return crossSpaceNodeSyncTrigger{}
		}
		switch fields := data.(type) {
		case recordRolesChangedData:
			if len(fields.RoleIDs) > 0 {
				return crossSpaceNodeSyncTrigger{recordRevision: resource.Revision, roleIDs: fields.RoleIDs, before: fields.before}
			}
		case map[string][]string:
			if len(fields["roleIds"]) > 0 {
				return crossSpaceNodeSyncTrigger{recordRevision: resource.Revision, roleIDs: fields["roleIds"]}
			}
		}
	case "work_item.plan_updated":
		fields, _ := data.(map[string]any)
		revision, _ := fields["recordRevision"].(int64)
		if resource.Type == "work_item_plan" && revision > 0 {
			return crossSpaceNodeSyncTrigger{recordRevision: revision, planRevision: resource.Revision}
		}
	}
	return crossSpaceNodeSyncTrigger{}
}

type crossSpaceNodeSyncProductionScope struct {
	source, target CrossSpaceRelationEndpoint
	grant          CrossSpaceNodeSyncGrant
	rules          map[string]CrossSpaceNodeSyncRule
}

// The caller holds the source project lock through audit, outbox and job
// insertion. Receiver observations are rechecked under its lock by the worker.
func enqueueCrossSpaceNodeSync(ctx context.Context, tx *sql.Tx, actor Principal, projectID, eventType string,
	resource eventResource, eventID string, data any) error {
	if actor.crossSpaceSync != nil || actor.automation != nil || actor.crossProjectNodeStart || actor.deliverableAutomaticNode ||
		(actor.MemberID == "" && !actor.IsApplication()) {
		return nil
	}
	trigger := crossSpaceNodeSyncEvent(eventType, resource, data)
	if trigger.recordRevision < 1 {
		return nil
	}
	candidates, err := queryRows(ctx, tx, scanCrossSpaceSyncEnqueueCandidate, crossSpaceSyncEdgesSQL+`
		SELECT `+crossSpaceSyncCandidateColumnsSQL+`, '[]'::jsonb, configured.item->>'id', '', 0 `+crossSpaceSyncCandidateFromSQL+`
		JOIN cross_space_node_sync_directions rule ON (rule.tenant_id,rule.relation_id,rule.direction)=($1,edge.relation_id,edge.direction)
		CROSS JOIN LATERAL jsonb_array_elements(rule.rules) configured(item)
		WHERE relation.state='active' AND rule.grant_enabled AND rule.rule_enabled AND rule.rule_grant_revision=rule.grant_revision
		AND origin.revision=$4 AND origin.archived_at IS NULL AND receiver.archived_at IS NULL
		AND origin.flow_key=configured.item#>>'{source,workflowId}' AND receiver.flow_key=configured.item#>>'{target,workflowId}'
		AND ($5='' OR configured.item#>>'{source,nodeId}'=$5)
		AND (NOT $6 OR configured.item->>'mode'='assignees_and_schedule')
		AND epoch.left_revision > 0 AND epoch.right_revision > 0
		AND origin_project.current_config_revision > 0 AND receiver_project.current_config_revision > 0
		AND `+recordVisibilitySQL("origin", "NULL::text", "false")+`
		AND `+recordVisibilitySQL("receiver", "NULL::text", "false"),
		actor.TenantID, projectID, resource.ID, trigger.recordRevision, trigger.nodeID, trigger.planRevision > 0)
	if err != nil || len(candidates) == 0 {
		return err
	}
	var changedSchedules map[string]bool
	if trigger.planRevision > 0 {
		changedSchedules, err = changedCrossSpaceNodeSchedules(ctx, tx, actor.TenantID, projectID, resource.ID, trigger.planRevision)
		if err != nil || len(changedSchedules) == 0 {
			return err
		}
	}
	type directionKey struct{ relationID, direction string }
	scopes := make(map[directionKey]crossSpaceNodeSyncProductionScope)
	ready := candidates[:0]
	for _, candidate := range candidates {
		key := directionKey{candidate.RelationID, candidate.Direction}
		scope, found := scopes[key]
		if !found {
			scope, err = loadCrossSpaceNodeSyncProductionScope(ctx, tx, actor.TenantID, candidate)
			if err != nil {
				return err
			}
			scopes[key] = scope
		}
		rule, found := scope.rules[candidate.WorkflowRuleID]
		if !found || (trigger.nodeID != "" && trigger.workflowID != rule.Source.WorkflowID) ||
			(trigger.planRevision > 0 && !changedSchedules[rule.Source.NodeID]) {
			continue
		}
		snapshots, err := buildCrossSpaceNodeSyncCandidate(ctx, tx, actor.TenantID, projectID, resource.ID, trigger, scope, candidate, rule)
		if err != nil {
			return err
		}
		if snapshots != nil {
			candidate.NodeSync = snapshots
			ready = append(ready, candidate)
		}
	}
	return insertCrossSpaceSyncCandidates(ctx, tx, actor.TenantID, eventID, projectID, resource.ID, trigger.recordRevision, ready)
}

func loadCrossSpaceNodeSyncProductionScope(ctx context.Context, tx *sql.Tx, tenantID string,
	candidate crossSpaceSyncEnqueueCandidate) (crossSpaceNodeSyncProductionScope, error) {
	var scope crossSpaceNodeSyncProductionScope
	relation, err := loadCrossSpaceRelation(ctx, tx, tenantID, candidate.RelationID, false)
	if crossSpaceSyncDomainStatus(err) == 404 || (err == nil && relation.State != crossSpaceRelationActive) {
		return scope, nil
	}
	if err != nil {
		return scope, err
	}
	states, err := loadCrossSpaceNodeSyncDirections(ctx, tx, tenantID, relation.ID)
	if err != nil {
		return scope, err
	}
	state := states[candidate.Direction]
	if !state.Grant.Enabled || !state.Rule.Enabled || state.Grant.Revision != candidate.GrantRevision ||
		state.Rule.Revision != candidate.RuleRevision || state.Rule.GrantRevision != state.Grant.Revision {
		return scope, nil
	}
	scope.source, scope.target = crossSpaceSyncEndpoints(relation, candidate.Direction)
	sourceCatalog, err := loadCrossSpaceNodeSyncCatalog(ctx, tx, tenantID, scope.source)
	if err != nil || sourceCatalog.revision != candidate.SourceDefinitionRevision || !crossSpaceNodeSyncGrantCurrent(state.Grant, sourceCatalog) {
		return scope, err
	}
	targetCatalog, err := loadCrossSpaceNodeSyncCatalog(ctx, tx, tenantID, scope.target)
	if err != nil || targetCatalog.revision != candidate.TargetDefinitionRevision ||
		!crossSpaceNodeSyncRulesAllowed(state.Rule.Rules, state.Grant, targetCatalog) {
		return scope, err
	}
	scope.grant = state.Grant
	scope.rules = indexBy(state.Rule.Rules, func(rule CrossSpaceNodeSyncRule) string { return rule.ID })
	return scope, nil
}

func buildCrossSpaceNodeSyncCandidate(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID string,
	trigger crossSpaceNodeSyncTrigger, scope crossSpaceNodeSyncProductionScope, candidate crossSpaceSyncEnqueueCandidate,
	rule CrossSpaceNodeSyncRule) (*crossSpaceNodeSyncJobData, error) {
	actor := Principal{TenantID: tenantID}
	sourceAccess := newCrossSpaceSyncAccess(tx, actor, projectID, false)
	source, err := loadCrossSpaceSyncRecord(ctx, sourceAccess, recordID, scope.source, false)
	if crossSpaceSyncDomainStatus(err) == 404 {
		return nil, nil
	}
	if err != nil || source.projectRevision != candidate.SourceProjectRevision || source.link.Revision != trigger.recordRevision {
		return nil, err
	}
	targetAccess := newCrossSpaceSyncAccess(tx, actor, candidate.TargetProjectID, false)
	target, err := loadCrossSpaceSyncRecord(ctx, targetAccess, candidate.TargetRecordID, scope.target, false)
	if crossSpaceSyncDomainStatus(err) == 404 {
		return nil, nil
	}
	if err != nil || target.projectRevision != candidate.TargetProjectRevision || target.link.Revision != candidate.TargetRevision {
		return nil, err
	}
	combined := rule.Mode == CrossSpaceNodeSyncAssigneesAndSchedule
	sourceSnapshot, err := captureCrossSpaceNodeSyncSnapshot(ctx, tx, tenantID, projectID, recordID, rule.Source, "", combined, false)
	if crossSpaceSyncDomainStatus(err) == 404 {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if trigger.planRevision > 0 && sourceSnapshot.PlanRevision != trigger.planRevision {
		return nil, nil
	}
	if len(trigger.roleIDs) > 0 && !slices.ContainsFunc(sourceSnapshot.Assignment.Roles, func(role crossSpaceNodeSyncAssignmentRole) bool {
		return slices.Contains(trigger.roleIDs, role.ID)
	}) {
		return nil, nil
	}
	if !slices.ContainsFunc(scope.grant.scopes, func(grant crossSpaceNodeSyncGrantScope) bool {
		return grant.CrossSpaceNodeSyncNodeRef == rule.Source && reflect.DeepEqual(grant.Assignment, sourceSnapshot.Assignment)
	}) {
		return nil, nil
	}
	if trigger.before != nil {
		before, _, err := resolveRecordNodeAssignees(ctx, tx, tenantID, projectID, recordID,
			trigger.before.RoleAssignments, sourceSnapshot.sourceNode, sourceSnapshot.explicitMembers)
		if err != nil {
			return nil, err
		}
		if len(before) == len(sourceSnapshot.MemberIDs) && !slices.ContainsFunc(sourceSnapshot.MemberIDs, func(memberID string) bool {
			return !before[memberID]
		}) {
			return nil, nil
		}
	}
	targetSnapshot, err := captureCrossSpaceNodeSyncSnapshot(ctx, tx, tenantID, candidate.TargetProjectID,
		candidate.TargetRecordID, rule.Target, rule.TargetRoleID, combined, true)
	if crossSpaceSyncDomainStatus(err) == 404 {
		return nil, nil
	}
	if err != nil || targetSnapshot.RecordRevision != candidate.TargetRevision ||
		!reflect.DeepEqual(rule.targetAssignment, targetSnapshot.Assignment) {
		return nil, err
	}
	// Do not combine a receiver's original revision with values from a
	// concurrent update seen during the unlocked snapshot reads.
	var current bool
	err = tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM records WHERE
		(tenant_id,project_id,id,revision)=($1,$2,$3,$4) AND archived_at IS NULL)`,
		tenantID, candidate.TargetProjectID, candidate.TargetRecordID, candidate.TargetRevision).Scan(&current)
	if err != nil || !current {
		return nil, err
	}
	return &crossSpaceNodeSyncJobData{Source: sourceSnapshot, Target: targetSnapshot}, nil
}

func changedCrossSpaceNodeSchedules(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID string,
	revision int64) (map[string]bool, error) {
	type planPin struct {
		revision int64
		nodes    []RecordPlanNodeSchedule
	}
	pins, err := queryRows(ctx, tx, func(row scanner) (planPin, error) {
		var pin planPin
		var raw []byte
		if err := row.Scan(&pin.revision, &raw); err != nil {
			return pin, err
		}
		err := json.Unmarshal(raw, &pin.nodes)
		return pin, err
	}, `SELECT p.revision, CASE WHEN p.flow_config_revision=r.flow_config_revision AND p.flow_key=r.flow_key
		THEN p.node_schedules ELSE '[]'::jsonb END
		FROM record_plan_revisions p JOIN records r
			ON (r.tenant_id,r.project_id,r.id)=(p.tenant_id,p.project_id,p.record_id)
		WHERE (p.tenant_id,p.project_id,p.record_id)=($1,$2,$3) AND p.revision<=$4
		ORDER BY p.revision DESC LIMIT 2`, tenantID, projectID, recordID, revision)
	if err != nil || len(pins) == 0 || pins[0].revision != revision {
		return nil, err
	}
	var previous []RecordPlanNodeSchedule
	if len(pins) > 1 {
		previous = pins[1].nodes
	}
	current := pins[0].nodes
	changed := make(map[string]bool)
	for _, node := range current {
		if !node.Schedule.equal(crossSpaceNodeSyncReadSchedule(previous, node.NodeID)) {
			changed[node.NodeID] = true
		}
	}
	for _, node := range previous {
		if crossSpaceNodeSyncReadSchedule(current, node.NodeID) == nil {
			changed[node.NodeID] = true
		}
	}
	return changed, nil
}
