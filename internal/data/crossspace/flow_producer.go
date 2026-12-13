package crossspace

import (
	"context"
	"database/sql"
	"encoding/json"

	crossspacemodel "github.com/AsterLabsHQ/aster-server/internal/biz/crossspace/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/authzsql"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
)

type crossSpaceFlowEvent struct {
	PreviousStatus string `json:"previousStatus"`
	Status         string `json:"status"`
	WorkflowID     string `json:"workflowId"`
	NodeID         string `json:"nodeId"`
	Attempt        int    `json:"attempt"`
}

const crossSpaceFlowAutomaticTargetSQL = `EXISTS (
	SELECT 1 FROM jsonb_array_elements(receiver_pin.snapshot#>'{nodeFlow,nodes}') target_node(item)
	WHERE target_node.item->>'id'=configured.item#>>'{target,nodeId}' AND target_node.item->>'completion'='automatic'
	AND COALESCE(target_node.item->>'assigneeMode','') IN ('','role_linked')
	AND COALESCE(NULLIF(target_node.item->'roleIds','null'::jsonb),'[]'::jsonb)='[]'::jsonb
	AND COALESCE(target_node.item->>'restricted','false')='false'
	AND COALESCE(target_node.item->>'formId','')='' AND COALESCE(target_node.item->>'resourceId','')='')`

func crossSpaceFlowEventKind(eventType string) string {
	switch eventType {
	case "work_item.status_changed":
		return CrossSpaceFlowStatusTransition
	case "work_item.node_activated":
		return CrossSpaceFlowNodeActivated
	case "work_item.node_completed":
		return CrossSpaceFlowNodeCompleted
	default:
		return ""
	}
}

func (event crossSpaceFlowEvent) validFor(kind string) bool {
	if kind == CrossSpaceFlowStatusTransition {
		return crossspacemodel.ValidIdentifier(event.PreviousStatus) && crossspacemodel.ValidIdentifier(event.Status) &&
			event.PreviousStatus != event.Status
	}
	return crossspacemodel.ValidIdentifier(event.WorkflowID) && crossspacemodel.ValidIdentifier(event.NodeID) && event.Attempt > 0
}

// The event caller holds the source project lock and has stored an audit and
// a public outbox projection. Capture rules and receiver baselines together;
// the receiver project is deliberately left unlocked in the source command.
func (s *Service) enqueueCrossSpaceFlow(ctx context.Context, tx *sql.Tx, envelope crossspacemodel.Event) error {
	kind := crossSpaceFlowEventKind(envelope.Type)
	actor, tenantID, projectID, resource := envelope.Actor, envelope.TenantID, envelope.ProjectID, envelope.Resource
	// Internal progress can wake prerequisite checks for an active node. It must
	// not replay event-driven actions or create another node attempt.
	internalOrigin := actor.Kind == "system" || actor.AutomationRunID != ""
	if kind == "" || resource.Type != "work_item" || resource.Revision < 1 ||
		(!internalOrigin && actor.MemberID == "" && actor.InstallationID == "") {
		return nil
	}
	raw, err := json.Marshal(envelope.Data)
	if err != nil {
		return err
	}
	var event crossSpaceFlowEvent
	if err := json.Unmarshal(raw, &event); err != nil {
		return err
	}
	if !event.validFor(kind) {
		return nil
	}
	rows, err := tx.QueryContext(ctx, crossSpaceSyncEdgesSQL+`
		SELECT `+crossSpaceSyncCandidateColumnsSQL+`, '[]'::jsonb, configured.item->>'id',
			COALESCE(configured.item#>>'{target,nodeId}',''), COALESCE(receiver_attempt.attempt,0) `+crossSpaceSyncCandidateFromSQL+`
		JOIN cross_space_flow_directions rule ON (rule.tenant_id,rule.relation_id,rule.direction)=($1,edge.relation_id,edge.direction)
		JOIN project_record_flows receiver_pin ON (receiver_pin.tenant_id,receiver_pin.project_id,receiver_pin.config_revision,receiver_pin.type_id,receiver_pin.flow_key)
			=(receiver.tenant_id,receiver.project_id,receiver.flow_config_revision,receiver.type_id,receiver.flow_key)
		CROSS JOIN LATERAL jsonb_array_elements(rule.rules) configured(item)
		LEFT JOIN record_node_attempts receiver_attempt ON (receiver_attempt.tenant_id,receiver_attempt.project_id,receiver_attempt.record_id,receiver_attempt.current_node_id)
			=(receiver.tenant_id,receiver.project_id,receiver.id,configured.item#>>'{target,nodeId}')
			AND receiver_attempt.snapshot->>'state'='active' AND receiver_attempt.snapshot->>'archivedByWorkflowMigration' IS DISTINCT FROM 'true'
			AND COALESCE(NULLIF(receiver_attempt.snapshot->'votes','null'::jsonb),'[]'::jsonb)='[]'::jsonb `+crossSpaceSyncCandidateWhereSQL+`
		AND configured.item#>>'{source,kind}'=$5 AND configured.item#>>'{source,workflowId}'=origin.flow_key
		AND configured.item#>>'{target,workflowId}'=receiver.flow_key
		AND (NOT $11 OR (configured.item->>'mode'='prerequisite' AND receiver_attempt.attempt IS NOT NULL))
		AND ((COALESCE(configured.item->>'mode','')='' AND COALESCE(configured.item#>>'{target,nodeId}','')=''
			AND configured.item#>>'{target,fromStatusId}'=receiver.status
			AND NOT (receiver_pin.snapshot ? 'nodeFlow')
			AND EXISTS (SELECT 1 FROM jsonb_array_elements(receiver_pin.snapshot->'transitions') target_edge(item)
				WHERE target_edge.item->>'from'=receiver.status AND target_edge.item->>'to'=configured.item#>>'{target,toStatusId}'
				AND COALESCE(target_edge.item->'roleIds','[]'::jsonb)='[]'::jsonb AND COALESCE(target_edge.item->>'formId','')=''))
			OR (receiver_attempt.attempt IS NOT NULL AND `+crossSpaceFlowAutomaticTargetSQL+`))
		AND (($5=$6 AND configured.item#>>'{source,fromStatusId}'=$7 AND configured.item#>>'{source,toStatusId}'=$8
			AND origin.status=$8 AND origin.status_entered_revision=$4)
			OR ($5<>$6 AND origin.flow_key=$9 AND configured.item#>>'{source,nodeId}'=$10))
		AND `+authzsql.RowVisible(authzsql.Table("origin"), authzsql.Ref("NULL::text"), authzsql.Ref("false"), authzsql.NotDeleted)+`
		AND `+authzsql.RowVisible(authzsql.Table("receiver"), authzsql.Ref("NULL::text"), authzsql.Ref("false"), authzsql.NotDeleted), tenantID, projectID, resource.ID,
		resource.Revision, kind, CrossSpaceFlowStatusTransition, event.PreviousStatus, event.Status, event.WorkflowID, event.NodeID, internalOrigin)
	if err != nil {
		return err
	}
	candidates, err := platformdb.ScanRows(rows, scanCrossSpaceSyncEnqueueCandidate)
	if err != nil || len(candidates) == 0 {
		return err
	}
	pinned, err := s.collaborators.Worker.LoadPinnedWorkflow(ctx, tx, tenantID, projectID, resource.ID, event.WorkflowID, event.NodeID)
	if err != nil || !pinned.Present {
		return err
	}
	type ruleKey struct{ relationID, direction, ruleID string }
	eligible := make(map[ruleKey]bool)
	ready := candidates[:0]
	for _, candidate := range candidates {
		key := ruleKey{candidate.RelationID, candidate.Direction, candidate.WorkflowRuleID}
		allowed, found := eligible[key]
		if !found {
			job := crossSpaceSyncJob{TenantID: tenantID, RelationID: candidate.RelationID, Direction: candidate.Direction,
				WorkflowRuleID: candidate.WorkflowRuleID, GrantRevision: candidate.GrantRevision, RuleRevision: candidate.RuleRevision,
				SourceDefinitionRevision: candidate.SourceDefinitionRevision, TargetDefinitionRevision: candidate.TargetDefinitionRevision}
			work, code, err := s.loadAuthorizedCrossSpaceFlow(ctx, tx, job)
			if err != nil {
				return err
			}
			if code == "" {
				source := work.rule.Source
				workflow := pinned.Source
				workflow.ID = source.WorkflowID
				allowed = crossspacemodel.CrossSpaceFlowRuleSourceAllowed(work.rule, []CrossSpaceFlowWorkflow{workflow})
			}
			eligible[key] = allowed
		}
		if allowed {
			ready = append(ready, candidate)
		}
	}
	return insertCrossSpaceSyncCandidates(ctx, tx, tenantID, envelope.EventID, projectID, resource.ID, resource.Revision, ready)
}
