package crossspace

import (
	"context"
	"database/sql"
	"reflect"
	"slices"

	crossspacemodel "github.com/AsterLabsHQ/aster-server/internal/biz/crossspace/model"
	eventmodel "github.com/AsterLabsHQ/aster-server/internal/biz/event"
	"github.com/AsterLabsHQ/aster-server/internal/data/authzsql"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
)

type crossSpaceNodeSyncTrigger struct {
	recordRevision   int64
	nodeID           string
	workflowID       string
	roleIDs          []string
	previousRoles    map[string][]string
	hasPreviousRoles bool
	planRevision     int64
}

func crossSpaceNodeSyncEvent(event crossspacemodel.Event) crossSpaceNodeSyncTrigger {
	resource := event.Resource
	if resource.Revision < 1 {
		return crossSpaceNodeSyncTrigger{}
	}
	switch event.Type {
	case eventmodel.RecordNodeAssigneesChangedEvent:
		fields, _ := event.Data.(map[string]any)
		nodeID, _ := fields["nodeId"].(string)
		workflowID, _ := fields["workflowId"].(string)
		if resource.Type == "work_item" && crossspacemodel.ValidIdentifier(nodeID) && crossspacemodel.ValidIdentifier(workflowID) {
			return crossSpaceNodeSyncTrigger{recordRevision: resource.Revision, nodeID: nodeID, workflowID: workflowID}
		}
	case eventmodel.RecordRolesChangedEvent:
		if resource.Type != "work_item" {
			return crossSpaceNodeSyncTrigger{}
		}
		if len(event.ChangedRoleIDs) != 0 {
			return crossSpaceNodeSyncTrigger{
				recordRevision: resource.Revision, roleIDs: event.ChangedRoleIDs,
				previousRoles: event.PreviousRoleAssignments, hasPreviousRoles: event.HasPreviousRoleAssignments,
			}
		}
	case "work_item.plan_updated":
		fields, _ := event.Data.(map[string]any)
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
func (s *Service) enqueueCrossSpaceNodeSync(ctx context.Context, tx *sql.Tx, event crossspacemodel.Event) error {
	actor, tenantID, projectID, resource := event.Actor, event.TenantID, event.ProjectID, event.Resource
	if actor.Kind == "system" || actor.AutomationRunID != "" || (actor.MemberID == "" && actor.InstallationID == "") {
		return nil
	}
	trigger := crossSpaceNodeSyncEvent(event)
	if trigger.recordRevision < 1 {
		return nil
	}
	rows, err := tx.QueryContext(ctx, crossSpaceSyncEdgesSQL+`
		SELECT `+crossSpaceSyncCandidateColumnsSQL+`, '[]'::jsonb, configured.item->>'id', '', 0 `+crossSpaceSyncCandidateFromSQL+`
		JOIN cross_space_node_sync_directions rule ON (rule.tenant_id,rule.relation_id,rule.direction)=($1,edge.relation_id,edge.direction)
		CROSS JOIN LATERAL jsonb_array_elements(rule.rules) configured(item)
		WHERE relation.state='active' AND rule.grant_enabled AND rule.rule_enabled AND rule.rule_grant_revision=rule.grant_revision
		AND origin.revision=$4 AND origin.archived_at IS NULL AND receiver.archived_at IS NULL
		AND origin.flow_key=configured.item#>>'{source,workflowId}' AND receiver.flow_key=configured.item#>>'{target,workflowId}'
		AND ($5='' OR configured.item#>>'{source,nodeId}'=$5)
		AND (NOT $6 OR configured.item->>'mode'='assignees_and_schedule')
		AND epoch.source_revision > 0 AND epoch.target_revision > 0
		AND `+authzsql.RowVisible(authzsql.Table("origin"), authzsql.Ref("NULL::text"), authzsql.Ref("false"), authzsql.NotDeleted)+`
		AND `+authzsql.RowVisible(authzsql.Table("receiver"), authzsql.Ref("NULL::text"), authzsql.Ref("false"), authzsql.NotDeleted),
		tenantID, projectID, resource.ID, trigger.recordRevision, trigger.nodeID, trigger.planRevision > 0)
	if err != nil {
		return err
	}
	candidates, err := platformdb.ScanRows(rows, scanCrossSpaceSyncEnqueueCandidate)
	if err != nil || len(candidates) == 0 {
		return err
	}
	var changedSchedules map[string]bool
	if trigger.planRevision > 0 {
		changedSchedules, err = s.collaborators.Worker.ChangedNodeSchedules(ctx, tx, tenantID, projectID, resource.ID, trigger.planRevision)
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
			scope, err = s.loadCrossSpaceNodeSyncProductionScope(ctx, tx, tenantID, candidate)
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
		snapshots, err := s.buildCrossSpaceNodeSyncCandidate(ctx, tx, tenantID, projectID, resource.ID, trigger, scope, candidate, rule)
		if err != nil {
			return err
		}
		if snapshots != nil {
			candidate.NodeSync = snapshots
			ready = append(ready, candidate)
		}
	}
	return insertCrossSpaceSyncCandidates(ctx, tx, tenantID, event.EventID, projectID, resource.ID, trigger.recordRevision, ready)
}

func (s *Service) loadCrossSpaceNodeSyncProductionScope(ctx context.Context, tx *sql.Tx, tenantID string,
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
	sourceCatalog, err := s.collaborators.Sync.LoadNodeSyncCatalog(ctx, tx, tenantID, scope.source)
	if err != nil || sourceCatalog.Revision != candidate.SourceDefinitionRevision || !crossspacemodel.CrossSpaceNodeSyncGrantCurrent(state.Grant, sourceCatalog) {
		return scope, err
	}
	targetCatalog, err := s.collaborators.Sync.LoadNodeSyncCatalog(ctx, tx, tenantID, scope.target)
	if err != nil || targetCatalog.Revision != candidate.TargetDefinitionRevision ||
		!crossspacemodel.CrossSpaceNodeSyncRulesAllowed(state.Rule.Rules, state.Grant, targetCatalog) {
		return scope, err
	}
	scope.grant = state.Grant
	scope.rules = indexDirectionRows(state.Rule.Rules, func(rule CrossSpaceNodeSyncRule) string { return rule.ID })
	return scope, nil
}

func (s *Service) buildCrossSpaceNodeSyncCandidate(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID string,
	trigger crossSpaceNodeSyncTrigger, scope crossSpaceNodeSyncProductionScope, candidate crossSpaceSyncEnqueueCandidate,
	rule CrossSpaceNodeSyncRule) (*crossSpaceNodeSyncJobData, error) {
	source, err := s.collaborators.Worker.LoadSyncRecord(ctx, tx, tenantID, projectID, recordID, scope.source, false, false)
	if crossSpaceSyncDomainStatus(err) == 404 {
		return nil, nil
	}
	if err != nil || source.Revision != trigger.recordRevision {
		return nil, err
	}
	target, err := s.collaborators.Worker.LoadSyncRecord(ctx, tx, tenantID, candidate.TargetProjectID, candidate.TargetRecordID, scope.target, false, false)
	if crossSpaceSyncDomainStatus(err) == 404 {
		return nil, nil
	}
	if err != nil || target.Revision != candidate.TargetRevision {
		return nil, err
	}
	combined := rule.Mode == CrossSpaceNodeSyncAssigneesAndSchedule
	sourceSnapshot, err := s.collaborators.Worker.CaptureNodeSnapshot(ctx, tx, tenantID, projectID, recordID, rule.Source, "", combined, false)
	if crossSpaceSyncDomainStatus(err) == 404 {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if trigger.planRevision > 0 && sourceSnapshot.PlanRevision != trigger.planRevision {
		return nil, nil
	}
	if len(trigger.roleIDs) > 0 && !slices.ContainsFunc(sourceSnapshot.Assignment.Roles, func(role crossspacemodel.CrossSpaceNodeSyncAssignmentRole) bool {
		return slices.Contains(trigger.roleIDs, role.ID)
	}) {
		return nil, nil
	}
	if !slices.ContainsFunc(scope.grant.Scopes, func(grant crossspacemodel.CrossSpaceNodeSyncGrantScope) bool {
		return grant.CrossSpaceNodeSyncNodeRef == rule.Source && reflect.DeepEqual(grant.Assignment, sourceSnapshot.Assignment)
	}) {
		return nil, nil
	}
	if trigger.hasPreviousRoles {
		matched, err := sourceSnapshot.PreviousMembersMatch(ctx, trigger.previousRoles)
		if err != nil || matched {
			return nil, err
		}
	}
	targetSnapshot, err := s.collaborators.Worker.CaptureNodeSnapshot(ctx, tx, tenantID, candidate.TargetProjectID,
		candidate.TargetRecordID, rule.Target, rule.TargetRoleID, combined, true)
	if crossSpaceSyncDomainStatus(err) == 404 {
		return nil, nil
	}
	if err != nil || targetSnapshot.RecordRevision != candidate.TargetRevision ||
		!reflect.DeepEqual(rule.TargetAssignment, targetSnapshot.Assignment) {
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
	return &crossSpaceNodeSyncJobData{Source: sourceSnapshot.NodeSyncSnapshot, Target: targetSnapshot.NodeSyncSnapshot}, nil
}
