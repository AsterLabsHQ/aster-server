package crossspace

import (
	"context"
	"database/sql"
	"encoding/json"

	crossspacemodel "github.com/AsterLabsHQ/aster-server/internal/biz/crossspace/model"
	eventmodel "github.com/AsterLabsHQ/aster-server/internal/biz/event"
	"github.com/AsterLabsHQ/aster-server/internal/data/authzsql"
)

func enqueueCrossSpaceFlowOnArrival(ctx context.Context, tx *sql.Tx, tenantID, projectID, eventID string,
	resource eventmodel.ProjectEventResource, data any) error {
	if resource.Type != "work_item" || resource.Revision < 1 {
		return nil
	}
	raw, err := json.Marshal(data)
	if err != nil {
		return err
	}
	var event crossSpaceFlowEvent
	if err := json.Unmarshal(raw, &event); err != nil {
		return err
	}
	if !event.validFor(CrossSpaceFlowNodeActivated) {
		return nil
	}
	return enqueueCrossSpaceFlowTargetWake(ctx, tx, tenantID, projectID, resource.ID, eventID, "", event)
}

func enqueueCrossSpaceFlowOnLinkChange(ctx context.Context, tx *sql.Tx, tenantID, projectID, eventID string, data any) error {
	event, ok := data.(crossspacemodel.LinkEvent)
	if !ok {
		return nil
	}
	// A link changes the gates of the record that receives through it: the target for flows from
	// the source, and the source for flows from the target. A record is linked through one
	// relation per peer project, so the record's gates on every relation are rechecked.
	var recordID, side string
	switch projectID {
	case event.SourceProjectID:
		recordID, side = event.SourceRecordID, crossSpaceFlowReceiverSource
	case event.TargetProjectID:
		recordID, side = event.TargetRecordID, crossSpaceFlowReceiverTarget
	default:
		return nil
	}
	return enqueueCrossSpaceFlowTargetWake(ctx, tx, tenantID, projectID, recordID, eventID, side, crossSpaceFlowEvent{})
}

// Enqueue every eligible edge even when its origin is not ready. Each job
// acquires its origin project lock alongside the receiver. A source change
// which could not yet observe the receiver's activation will commit before
// that edge's target wake checks the full gate, or queue its own source wake.
// Receiver sides limit a wake to the gates a record holds as a relation's target or source.
const (
	crossSpaceFlowReceiverTarget = "target"
	crossSpaceFlowReceiverSource = "source"
)

// enqueueCrossSpaceFlowTargetWake queues gate checks for the record. An empty side checks the
// gates it holds on both sides.
func enqueueCrossSpaceFlowTargetWake(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID, eventID,
	side string, activation crossSpaceFlowEvent) error {
	_, err := tx.ExecContext(ctx, `WITH edges AS (
		SELECT id, relation_id, source_project_id AS origin_project_id, source_record_id AS origin_record_id, 'source_to_target' AS direction
		FROM cross_space_record_links WHERE (tenant_id,target_project_id,target_record_id)=($1,$2,$3)
		AND $5 IN ('', 'target')
		UNION ALL
		SELECT id, relation_id, target_project_id, target_record_id, 'target_to_source'
		FROM cross_space_record_links WHERE (tenant_id,source_project_id,source_record_id)=($1,$2,$3)
		AND $5 IN ('', 'source')
	)
	INSERT INTO cross_space_sync_jobs (tenant_id, target_event_id, relation_id, direction,
		grant_revision, rule_revision, source_definition_revision, target_definition_revision, edge_id, source_project_id,
		source_record_id, source_revision, target_project_id, target_record_id, target_revision,
		field_ids, workflow_rule_id, target_node_id, target_node_attempt)
	SELECT $1, $4, edge.relation_id, edge.direction, rule.grant_revision, rule.rule_revision,
		epoch.source_revision, epoch.target_revision,
		edge.id, origin.project_id, origin.id, origin.revision,
		receiver.project_id, receiver.id, receiver.revision,
		'{}'::text[], configured.item->>'id', receiver_attempt.current_node_id, receiver_attempt.attempt
	FROM edges edge
	JOIN cross_space_relations relation ON (relation.tenant_id,relation.id)=($1,edge.relation_id)
	JOIN cross_space_flow_directions rule ON (rule.tenant_id,rule.relation_id,rule.direction)=($1,edge.relation_id,edge.direction)
	JOIN records origin ON (origin.tenant_id,origin.project_id,origin.id)=($1,edge.origin_project_id,edge.origin_record_id)
	JOIN records receiver ON (receiver.tenant_id,receiver.project_id,receiver.id)=($1,$2,$3)
	JOIN active_projects origin_project ON (origin_project.tenant_id,origin_project.id)=($1,origin.project_id)
	JOIN active_projects receiver_project ON (receiver_project.tenant_id,receiver_project.id)=($1,receiver.project_id)
	JOIN project_record_flows receiver_pin ON (receiver_pin.tenant_id,receiver_pin.project_id,receiver_pin.config_revision,receiver_pin.type_id,receiver_pin.flow_key)
		=(receiver.tenant_id,receiver.project_id,receiver.flow_config_revision,receiver.type_id,receiver.flow_key)
	CROSS JOIN LATERAL jsonb_array_elements(rule.rules) configured(item)
	JOIN record_node_attempts receiver_attempt ON (receiver_attempt.tenant_id,receiver_attempt.project_id,receiver_attempt.record_id,receiver_attempt.current_node_id)
		=(receiver.tenant_id,receiver.project_id,receiver.id,configured.item#>>'{target,nodeId}')
		AND receiver_attempt.snapshot->>'state'='active' AND receiver_attempt.snapshot->>'archivedByWorkflowMigration' IS DISTINCT FROM 'true'
		AND COALESCE(NULLIF(receiver_attempt.snapshot->'votes','null'::jsonb),'[]'::jsonb)='[]'::jsonb `+crossSpaceSyncEpochSQL+`
	WHERE relation.state='active' AND rule.grant_enabled AND rule.rule_enabled AND rule.rule_grant_revision=rule.grant_revision
		AND origin.archived_at IS NULL AND receiver.archived_at IS NULL
		AND configured.item->>'mode'='prerequisite'
		AND origin.flow_key=ANY(rule.grant_workflow_ids) AND configured.item#>>'{source,workflowId}'=origin.flow_key
		AND configured.item#>>'{target,workflowId}'=receiver.flow_key
		AND ($7='' OR (receiver.flow_key,receiver_attempt.current_node_id,receiver_attempt.attempt)=($6,$7,$8))
		AND epoch.source_revision > 0 AND epoch.target_revision > 0
		AND `+crossSpaceFlowAutomaticTargetSQL+`
		AND (TRUE AND `+authzsql.RowVisible(authzsql.Table("origin"), authzsql.Ref("NULL::text"), authzsql.Ref("false"), authzsql.NotDeleted)+`)
		AND (TRUE AND `+authzsql.RowVisible(authzsql.Table("receiver"), authzsql.Ref("NULL::text"), authzsql.Ref("false"), authzsql.NotDeleted)+`)
	ON CONFLICT (tenant_id,target_event_id,edge_id,direction,workflow_rule_id,target_node_id,target_node_attempt)
		WHERE target_event_id IS NOT NULL DO NOTHING`, tenantID, projectID, recordID, eventID, side,
		activation.WorkflowID, activation.NodeID, activation.Attempt)
	return err
}
