package crossspace

import (
	"context"
	"database/sql"
	"errors"
	"slices"

	automationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/automation/model"
	crossspacebiz "github.com/AsterLabsHQ/aster-server/internal/biz/crossspace"
	crossspacemodel "github.com/AsterLabsHQ/aster-server/internal/biz/crossspace/model"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	automationtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/automation"
)

type crossSpaceFlowWork struct {
	relation crossspacebiz.CrossSpaceRelation
	rule     CrossSpaceFlowRule
}

func (s *Service) loadAuthorizedCrossSpaceFlow(ctx context.Context, tx *sql.Tx, job crossSpaceSyncJob) (crossSpaceFlowWork, string, error) {
	var work crossSpaceFlowWork
	relation, err := loadCrossSpaceRelation(ctx, tx, job.TenantID, job.RelationID, false)
	if crossSpaceSyncDomainStatus(err) == 404 || (err == nil && relation.State != crossSpaceRelationActive) {
		return work, "relation_unavailable", nil
	}
	if err != nil {
		return work, "", err
	}
	states, err := loadCrossSpaceFlowDirections(ctx, tx, job.TenantID, job.RelationID)
	if err != nil {
		return work, "", err
	}
	state := states[job.Direction]
	grant, ruleSet := state.Grant, state.Rule
	if !grant.Enabled || !ruleSet.Enabled || grant.Revision != job.GrantRevision ||
		ruleSet.Revision != job.RuleRevision || ruleSet.GrantRevision != grant.Revision {
		return work, "authorization_changed", nil
	}
	index := slices.IndexFunc(ruleSet.Rules, func(rule CrossSpaceFlowRule) bool { return rule.ID == job.WorkflowRuleID })
	if index < 0 {
		return work, "authorization_changed", nil
	}
	rule := ruleSet.Rules[index]
	if rule.Mode == CrossSpaceFlowPrerequisite && rule.Target.NodeID == "" {
		return work, "authorization_changed", nil
	}
	source, target := crossSpaceSyncEndpoints(relation, job.Direction)
	sourceCatalog, err := s.collaborators.Sync.LoadFlowCatalog(ctx, tx, job.TenantID, source)
	if err != nil {
		return work, "", err
	}
	targetCatalog, err := s.collaborators.Sync.LoadFlowCatalog(ctx, tx, job.TenantID, target)
	if err != nil {
		return work, "", err
	}
	if sourceCatalog.Revision != job.SourceDefinitionRevision || targetCatalog.Revision != job.TargetDefinitionRevision {
		return work, "definition_changed", nil
	}
	if !crossspacemodel.CrossSpaceFlowRuleValid(rule, grant, sourceCatalog, targetCatalog) {
		return work, "definition_unavailable", nil
	}
	return crossSpaceFlowWork{relation: relation, rule: rule}, "", nil
}

func (s *Service) applyCrossSpaceFlowJob(ctx context.Context, tx *sql.Tx, job crossSpaceSyncJob) (status, code string, err error) {
	work, code, err := s.loadAuthorizedCrossSpaceFlow(ctx, tx, job)
	if err != nil {
		return "", "", err
	}
	if code != "" {
		return crossSpaceSyncSkipped, code, nil
	}
	if work.rule.Target.NodeID != job.TargetNodeID || (job.TargetNodeID == "") != (job.TargetNodeAttempt == 0) {
		return crossSpaceSyncSkipped, "authorization_changed", nil
	}
	linked, err := crossSpaceSyncEdgeExists(ctx, tx, job)
	if err != nil {
		return "", "", err
	}
	if !linked {
		return crossSpaceSyncSkipped, "link_unavailable", nil
	}
	sourceDefinition, targetDefinition := crossSpaceSyncEndpoints(work.relation, job.Direction)
	source, err := s.collaborators.Worker.LoadSyncRecord(ctx, tx, job.TenantID, job.SourceProjectID, job.SourceRecordID, sourceDefinition, false, false)
	if crossSpaceSyncDomainStatus(err) == 404 {
		return crossSpaceSyncSkipped, "endpoint_unavailable", nil
	}
	if err != nil {
		return "", "", err
	}
	target, err := s.collaborators.Worker.LoadSyncRecord(ctx, tx, job.TenantID, job.TargetProjectID, job.TargetRecordID, targetDefinition, false, true)
	if crossSpaceSyncDomainStatus(err) == 404 {
		return crossSpaceSyncSkipped, "endpoint_unavailable", nil
	}
	if err != nil {
		return "", "", err
	}
	targetAdopted := target.AdoptedTarget
	if work.rule.Mode == CrossSpaceFlowPrerequisite {
		targetAdopted = target.AdoptedPrerequisite
	}
	if !crossspacemodel.CrossSpaceFlowRuleSourceAllowed(work.rule, []CrossSpaceFlowWorkflow{source.AdoptedSource}) ||
		!crossspacemodel.CrossSpaceFlowTargetAllowed(work.rule.Target, []CrossSpaceFlowWorkflow{targetAdopted}) {
		return crossSpaceSyncSkipped, "workflow_not_authorized", nil
	}
	sourcePin, err := s.collaborators.Worker.LoadPinnedWorkflow(ctx, tx, job.TenantID, job.SourceProjectID, job.SourceRecordID, source.WorkflowID, "")
	if err != nil {
		return "", "", err
	}
	targetPin, err := s.collaborators.Worker.LoadPinnedWorkflow(ctx, tx, job.TenantID, job.TargetProjectID, job.TargetRecordID, target.WorkflowID, job.TargetNodeID)
	if err != nil {
		return "", "", err
	}
	targetPinned := targetPin.Target
	if work.rule.Mode == CrossSpaceFlowPrerequisite {
		targetPinned = targetPin.PrerequisiteTarget
	}
	if !crossspacemodel.CrossSpaceFlowRuleSourceAllowed(work.rule, []CrossSpaceFlowWorkflow{sourcePin.Source}) ||
		!crossspacemodel.CrossSpaceFlowTargetAllowed(work.rule.Target, []CrossSpaceFlowWorkflow{targetPinned}) {
		return crossSpaceSyncSkipped, "workflow_not_authorized", nil
	}
	deliverableWake := work.rule.Mode == CrossSpaceFlowPrerequisite && targetPin.DeliverableNode
	// A prerequisite wake delegates no transition authority. The published
	// deliverable mode itself permits the system to recheck the exact attempt.
	if !deliverableWake {
		checkAction, err := s.collaborators.Worker.TargetActionCheck(ctx, tx, job, true)
		if err != nil {
			return "", "", err
		}
		allowed, err := checkAction(ctx)
		if err != nil {
			return "", "", err
		}
		if !allowed {
			return crossSpaceSyncSkipped, "target_action_denied", nil
		}
	}
	var matches bool
	var cause automationmodel.Cause
	if job.TargetEventID == "" {
		matches, cause, err = s.collaborators.Worker.MatchFlowOrigin(ctx, tx, job, work.rule)
	} else if work.rule.Mode == CrossSpaceFlowPrerequisite && job.TargetNodeID != "" {
		matches, cause, err = s.collaborators.Worker.MatchFlowTargetWake(ctx, tx, job, work.rule.Target)
	}
	if err != nil {
		return "", "", err
	}
	if !matches {
		if job.TargetEventID != "" {
			return crossSpaceSyncSkipped, "target_node_attempt_changed", nil
		}
		return crossSpaceSyncSkipped, "source_process_superseded", nil
	}
	if job.TargetNodeID != "" {
		if deliverableWake {
			return s.wakeCrossSpaceDeliverableAutomaticNode(ctx, tx, job)
		}
		return s.completeCrossSpaceFlowTarget(ctx, tx, job, work.rule.Target, target, cause)
	}
	return s.transitionCrossSpaceFlowTarget(ctx, tx, job, work.rule.Target, target, cause)
}

func (s *Service) wakeCrossSpaceDeliverableAutomaticNode(ctx context.Context, tx *sql.Tx, job crossSpaceSyncJob) (string, string, error) {
	current, completed, err := s.collaborators.Worker.EvaluateDeliverableWake(ctx, tx, job)
	if err != nil {
		return "", "", err
	}
	if !current {
		return crossSpaceSyncSkipped, "target_node_attempt_changed", nil
	}
	if completed {
		return crossSpaceSyncSucceeded, "applied", nil
	}
	return crossSpaceSyncSkipped, "unchanged", nil
}

func (s *Service) completeCrossSpaceFlowTarget(ctx context.Context, tx *sql.Tx, job crossSpaceSyncJob, target CrossSpaceFlowTarget,
	record crossspacemodel.SyncRecord, cause automationmodel.Cause) (status, code string, err error) {
	migrated, err := s.collaborators.Worker.TargetWorkflowMigrated(ctx, tx, job)
	if err != nil {
		return "", "", err
	}
	if migrated {
		return crossSpaceSyncSkipped, "target_node_attempt_changed", nil
	}
	complete, err := s.collaborators.Worker.PrepareNodeCompletion(ctx, tx, job, target, record, cause)
	if err != nil {
		return "", "", err
	}
	completed, err := complete(automationtx.WithCause(ctx, tx, job.TenantID, cause))
	if err == nil {
		if !completed {
			return crossSpaceSyncSkipped, "unchanged", nil
		}
		return crossSpaceSyncSucceeded, "applied", nil
	}
	var domain *errs.Error
	if !errors.As(err, &domain) {
		return "", "", err
	}
	switch domain.Code {
	case "record_terminated":
		return crossSpaceSyncSkipped, "record_terminated", nil
	case "record_frozen":
		return crossSpaceSyncSkipped, "record_frozen", nil
	case "cross_space_flow_prerequisite_unmet":
		return crossSpaceSyncSkipped, "prerequisite_unmet", nil
	case "node_attempt_conflict", "node_not_active":
		return crossSpaceSyncSkipped, "target_node_attempt_changed", nil
	case "task_predecessors_incomplete", "task_predecessors_incomplete_for_finish",
		"plan_activity_predecessors_incomplete_for_start", "plan_activity_predecessors_incomplete_for_finish":
		return crossSpaceSyncSkipped, "target_node_dependency_blocked", nil
	case "review_issues_open":
		return crossSpaceSyncSkipped, "target_review_issues_open", nil
	}
	switch {
	case domain.Status == 403:
		return crossSpaceSyncSkipped, "target_action_denied", nil
	case domain.Status == 404:
		return crossSpaceSyncSkipped, "endpoint_unavailable", nil
	case domain.Status >= 400 && domain.Status < 500:
		return crossSpaceSyncFailed, "target_node_rejected", nil
	default:
		return "", "", err
	}
}

func (s *Service) transitionCrossSpaceFlowTarget(ctx context.Context, tx *sql.Tx, job crossSpaceSyncJob, transition CrossSpaceFlowTarget,
	target crossspacemodel.SyncRecord, cause automationmodel.Cause) (status, code string, err error) {
	if target.Status == transition.ToStatusID {
		return crossSpaceSyncSkipped, "unchanged", nil
	}
	unchanged, err := s.collaborators.Worker.TargetStatusCurrent(ctx, tx, job, transition)
	if err != nil {
		return "", "", err
	}
	if !unchanged {
		return crossSpaceSyncSkipped, "target_status_changed", nil
	}
	write, err := s.collaborators.Worker.PrepareStatusTransition(ctx, tx, job, transition, target, cause)
	if err != nil {
		return "", "", err
	}
	if err := write(automationtx.WithCause(ctx, tx, job.TenantID, cause)); err != nil {
		if errs.HasCode(err, "record_terminated") {
			return crossSpaceSyncSkipped, "record_terminated", nil
		}
		if errs.HasCode(err, "record_frozen") {
			return crossSpaceSyncSkipped, "record_frozen", nil
		}
		if errs.HasCode(err, "cross_space_flow_prerequisite_unmet") {
			return crossSpaceSyncSkipped, "prerequisite_unmet", nil
		}
		switch status := crossSpaceSyncDomainStatus(err); {
		case status == 403:
			return crossSpaceSyncSkipped, "target_action_denied", nil
		case status == 404:
			return crossSpaceSyncSkipped, "endpoint_unavailable", nil
		case status >= 400 && status < 500:
			return crossSpaceSyncFailed, "target_transition_rejected", nil
		default:
			return "", "", err
		}
	}
	return crossSpaceSyncSucceeded, "applied", nil
}
