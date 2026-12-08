package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"

	"ones.local/backend/internal/workitemkit"
)

// A retired source epoch cannot read the child conclusion again. The current
// source binding remains authoritative even while its source is archived.
func hasCurrentReviewElementConclusionBinding(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID string) (bool, error) {
	var pinned bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS (
		SELECT 1 FROM record_plan_generated_deliverables g
		JOIN records r ON (r.tenant_id,r.project_id,r.id)=(g.tenant_id,g.project_id,g.source_id)
		WHERE (g.tenant_id,g.project_id,g.deliverable_id)=($1,$2,$3)
		AND g.binding_state='attached' AND g.conclusion_node_id<>''
		AND ((g.source_node_id='' AND g.source_config_revision=r.config_revision)
			OR (g.source_node_id<>'' AND (g.source_config_revision,g.source_workflow_id,g.source_workflow_epoch)
				=(r.flow_config_revision,r.flow_key,`+recordWorkflowEpochForRecordSQL+`)))
	)`, tenantID, projectID, recordID).Scan(&pinned)
	return pinned, err
}

// recordWorkflowMigrationOrigin returns the work item's pinned workflow revision and snapshot.
func recordWorkflowMigrationOrigin(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID string) (int64, *recordFlowSnapshot, error) {
	var revision int64
	var snapshot []byte
	err := tx.QueryRowContext(ctx, `SELECT r.flow_config_revision, flow.snapshot
		FROM records r JOIN project_record_flows flow
		  ON (flow.tenant_id, flow.project_id, flow.config_revision, flow.type_id, flow.flow_key)
		   = (r.tenant_id, r.project_id, r.flow_config_revision, r.type_id, r.flow_key)
		WHERE (r.tenant_id, r.project_id, r.id) = ($1, $2, $3)`, tenantID, projectID, recordID).Scan(&revision, &snapshot)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil, missing("record_not_found", "工作项不存在或无法访问")
	}
	if err != nil {
		return 0, nil, err
	}
	var flow recordFlowSnapshot
	if err := json.Unmarshal(snapshot, &flow); err != nil {
		return 0, nil, err
	}
	return revision, &flow, nil
}

// The caller holds the project lock and commits the receipt, outbox, and role changes together.
func persistRecordWorkflowMigration(ctx context.Context, tx *sql.Tx, actor Principal, projectID, migrationID string, before, after Record,
	sourceRevision, targetRevision int64, targetFlow recordFlowSnapshot, state recordNodeState, details json.RawMessage) error {
	if err := pinRecordFlow(ctx, tx, actor.TenantID, projectID, targetRevision, after, targetFlow); err != nil {
		return err
	}
	inactive, err := recordInactiveRoleIDsColumn(after.inactiveRoleIDs)
	if err != nil {
		return err
	}
	migrationWriter, err := recordWorkflowMigrationWriterFrom(ctx)
	if err != nil {
		return err
	}
	nodeWriter, err := recordNodeWriterFrom(ctx)
	if err != nil {
		return err
	}
	row := workitemkit.RecordWorkflowMigrationRow{
		TenantID:             actor.TenantID,
		ProjectID:            projectID,
		RecordID:             before.ID,
		MigrationID:          migrationID,
		TypeID:               before.TypeID,
		ExpectedRevision:     before.Revision,
		RecordRevision:       after.Revision,
		SourceConfigRevision: sourceRevision,
		TargetConfigRevision: targetRevision,
		TargetWorkflowID:     after.WorkflowID,
		SourceStatusID:       before.Status,
		TargetStatusID:       after.Status,
		InactiveRoleIDs:      inactive,
		ActorMemberID:        actor.MemberID,
		Details:              string(details),
	}
	sourceWorkflowID, err := migrationWriter.RepinRecordWorkflowTx(ctx, tx, row)
	if errors.Is(err, sql.ErrNoRows) {
		return conflict("stale_revision", "工作项已更新，请刷新后重试")
	} else if err != nil {
		return err
	}
	// Independent assignees must be selected again for a migrated node. Remove
	// the old sets so migrating back to the same pin cannot revive them.
	if err := nodeWriter.ClearRecordNodeAssigneesTx(ctx, tx, actor.TenantID, projectID, before.ID); err != nil {
		return err
	}
	if err := saveRecordNodeState(ctx, tx, actor.TenantID, projectID, before.ID, state); err != nil {
		return err
	}
	if targetFlow.NodeFlow != nil {
		if err := insertRecordNodePresets(ctx, tx, actor.TenantID, projectID, before.ID, *targetFlow.NodeFlow); err != nil {
			return err
		}
	}
	return migrationWriter.InsertRecordWorkflowMigrationTx(ctx, tx, row, sourceWorkflowID)
}
