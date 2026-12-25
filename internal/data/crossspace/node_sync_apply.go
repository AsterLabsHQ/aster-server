package crossspace

import (
	"context"
	"database/sql"
	"reflect"
	"slices"

	crossspacebiz "github.com/AsterLabsHQ/aster-server/internal/biz/crossspace"
	crossspacemodel "github.com/AsterLabsHQ/aster-server/internal/biz/crossspace/model"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
)

type crossSpaceNodeSyncWork struct {
	relation         crossspacebiz.CrossSpaceRelation
	rule             CrossSpaceNodeSyncRule
	sourceAssignment CrossSpaceNodeSyncAssignment
}

func (s *Service) loadAuthorizedCrossSpaceNodeSync(ctx context.Context, tx *sql.Tx, job crossSpaceSyncJob) (crossSpaceNodeSyncWork, string, error) {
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
	sourceCatalog, err := s.collaborators.Sync.LoadNodeSyncCatalog(ctx, tx, job.TenantID, source)
	if err != nil {
		return work, "", err
	}
	targetCatalog, err := s.collaborators.Sync.LoadNodeSyncCatalog(ctx, tx, job.TenantID, target)
	if err != nil {
		return work, "", err
	}
	if sourceCatalog.Revision != job.SourceDefinitionRevision || targetCatalog.Revision != job.TargetDefinitionRevision {
		return work, "definition_changed", nil
	}
	if !crossspacemodel.CrossSpaceNodeSyncGrantCurrent(state.Grant, sourceCatalog) ||
		!crossspacemodel.CrossSpaceNodeSyncRulesAllowed(state.Rule.Rules, state.Grant, targetCatalog) {
		return work, "definition_unavailable", nil
	}
	rule := state.Rule.Rules[index]
	work = crossSpaceNodeSyncWork{relation: relation, rule: rule, sourceAssignment: sourceCatalog.ByRef[rule.Source].Assignment}
	return work, "", nil
}

func (s *Service) applyCrossSpaceNodeSyncJob(ctx context.Context, tx *sql.Tx, job crossSpaceSyncJob) (status, code string, err error) {
	work, code, err := s.loadAuthorizedCrossSpaceNodeSync(ctx, tx, job)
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
	sourceRecord, err := s.collaborators.Worker.LoadSyncRecord(ctx, tx, job.TenantID, job.SourceProjectID, job.SourceRecordID, sourceDefinition, false, false)
	if err != nil {
		return nodeSyncEndpointOutcome(err)
	}
	targetRecord, err := s.collaborators.Worker.LoadSyncRecord(ctx, tx, job.TenantID, job.TargetProjectID, job.TargetRecordID, targetDefinition, false, true)
	if err != nil {
		return nodeSyncEndpointOutcome(err)
	}
	if sourceRecord.WorkflowID != work.rule.Source.WorkflowID || targetRecord.WorkflowID != work.rule.Target.WorkflowID {
		return crossSpaceSyncSkipped, "workflow_not_authorized", nil
	}
	checkAction, err := s.collaborators.Worker.TargetActionCheck(ctx, tx, job, false)
	if err != nil {
		return nodeSyncEndpointOutcome(err)
	}
	allowed, err := checkAction(ctx)
	if err != nil {
		return "", "", err
	}
	if !allowed {
		return crossSpaceSyncSkipped, "target_action_denied", nil
	}
	includeSchedule := work.rule.Mode == CrossSpaceNodeSyncAssigneesAndSchedule
	source, err := s.collaborators.Worker.CaptureNodeSnapshot(ctx, tx, job.TenantID, job.SourceProjectID, job.SourceRecordID, work.rule.Source, "", includeSchedule, false)
	if err != nil {
		return nodeSyncEndpointOutcome(err)
	}
	target, err := s.collaborators.Worker.CaptureNodeSnapshot(ctx, tx, job.TenantID, job.TargetProjectID, job.TargetRecordID, work.rule.Target, work.rule.TargetRoleID, includeSchedule, true)
	if err != nil {
		if crossSpaceSyncDomainStatus(err) == 404 && target.FlowRevision == job.NodeSync.Target.FlowRevision &&
			(target.Phase != job.NodeSync.Target.Phase || target.Attempt != job.NodeSync.Target.Attempt) {
			return crossSpaceSyncSkipped, "target_node_attempt_changed", nil
		}
		return nodeSyncEndpointOutcome(err)
	}
	if !reflect.DeepEqual(source.Assignment, work.sourceAssignment) || !reflect.DeepEqual(target.Assignment, work.rule.TargetAssignment) {
		return crossSpaceSyncSkipped, "workflow_not_authorized", nil
	}
	origin, err := s.collaborators.Worker.MatchNodeSyncOrigin(ctx, tx, job, work.rule, source.Assignment)
	if err != nil {
		return "", "", err
	}
	if !origin {
		return crossSpaceSyncSkipped, "source_event_unavailable", nil
	}
	code, err = s.crossSpaceNodeSyncChangesSinceEnqueue(ctx, tx, job, work.rule, source.NodeSyncSnapshot, target.NodeSyncSnapshot)
	if err != nil {
		return "", "", err
	}
	if code != "" {
		return crossSpaceSyncSkipped, code, nil
	}
	if includeSchedule && source.Assignment.Milestone != target.Assignment.Milestone {
		return crossSpaceSyncFailed, "target_node_rejected", nil
	}
	membersChanged := !slices.Equal(source.MemberIDs, target.MemberIDs)
	scheduleChanged := includeSchedule && !source.Schedule.Equal(target.Schedule)
	if !membersChanged && !scheduleChanged {
		return crossSpaceSyncSkipped, "unchanged", nil
	}
	return s.collaborators.Worker.WriteNodeAssignments(ctx, tx, job, work.rule, source.NodeSyncSnapshot, target.NodeSyncSnapshot, membersChanged, scheduleChanged)
}

func nodeSyncEndpointOutcome(err error) (status, code string, result error) {
	if errs.HasCode(err, "record_terminated") {
		return crossSpaceSyncSkipped, "record_terminated", nil
	}
	if errs.HasCode(err, "record_frozen") {
		return crossSpaceSyncSkipped, "record_frozen", nil
	}
	if crossSpaceSyncDomainStatus(err) == 404 {
		return crossSpaceSyncSkipped, "endpoint_unavailable", nil
	}
	return "", "", err
}

func (s *Service) crossSpaceNodeSyncChangesSinceEnqueue(ctx context.Context, tx *sql.Tx, job crossSpaceSyncJob,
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
	changed, err := s.collaborators.Worker.TargetNodeHistoryChanged(ctx, tx, job, rule, saved.Target, target)
	if changed || err != nil {
		return "target_node_values_changed", err
	}
	return "", nil
}
