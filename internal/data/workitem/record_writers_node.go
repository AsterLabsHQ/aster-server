package workitem

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	planningtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/planning"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
)

// recordNodeWriter owns record_node_attempts snapshots and
// record_node_assignees sets.
type recordNodeWriter struct{ nodeStarts planningtx.NodeStartWriter }

// The locked project serializes node commands. Only changed attempts are rewritten;
// inserting a later attempt never removes or reorders the earlier ones.
func (writer recordNodeWriter) SaveRecordNodeAttemptsTx(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID, attempts string) error {
	rows, err := tx.QueryContext(ctx, `WITH supplied AS MATERIALIZED (
		SELECT entry->>'nodeId' AS node_id, (entry->>'attempt')::integer AS attempt, entry, position
		FROM jsonb_array_elements($4::jsonb) WITH ORDINALITY AS items(entry, position)
	), existing AS MATERIALIZED (
		SELECT prior.node_id, prior.attempt, prior.current_node_id, prior.snapshot
		FROM record_node_attempts prior JOIN supplied USING (node_id, attempt)
		WHERE (prior.tenant_id, prior.project_id, prior.record_id) = ($1, $2, $3)
	), changed AS (
		UPDATE record_node_attempts prior SET snapshot = supplied.entry,
			dwell_opened_at = automation_active_node_dwell_opened_at(supplied.entry)
		FROM supplied JOIN existing USING (node_id, attempt)
		WHERE prior.tenant_id = $1 AND prior.project_id = $2 AND prior.record_id = $3
		AND (prior.node_id, prior.attempt) = (supplied.node_id, supplied.attempt)
		AND prior.snapshot IS DISTINCT FROM supplied.entry
		RETURNING prior.current_node_id, prior.snapshot->>'state' AS state,
			existing.current_node_id = prior.current_node_id
				AND existing.snapshot->>'state' = 'completed' AS already_completed
	), inserted AS (
		INSERT INTO record_node_attempts (tenant_id, project_id, record_id, node_id, attempt, snapshot, dwell_opened_at)
		SELECT $1, $2, $3, supplied.node_id, supplied.attempt, supplied.entry,
			automation_active_node_dwell_opened_at(supplied.entry)
		FROM supplied
		WHERE NOT EXISTS (SELECT 1 FROM existing WHERE (existing.node_id, existing.attempt) = (supplied.node_id, supplied.attempt))
		ORDER BY supplied.position
		RETURNING current_node_id, snapshot->>'state' AS state
	)
	SELECT current_node_id FROM changed
	WHERE current_node_id IS NOT NULL AND state = 'completed' AND already_completed IS NOT TRUE
	UNION ALL
	SELECT current_node_id FROM inserted WHERE current_node_id IS NOT NULL AND state = 'completed'`,
		tenantID, projectID, recordID, attempts)
	completed, err := scanRows(rows, err, func(row scanner) (string, error) {
		var nodeID string
		err := row.Scan(&nodeID)
		return nodeID, err
	})
	if err != nil {
		return err
	}
	for _, nodeID := range completed {
		if err := enqueueDependentNodeStarts(ctx, writer.nodeStarts, tx, tenantID, projectID, recordID, nodeID); err != nil {
			return err
		}
	}
	return nil
}

func (recordNodeWriter) InsertRecordNodeAssigneeSetsTx(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID string, sets map[string][]string) error {
	raw, err := json.Marshal(sets)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO record_node_assignees
		(tenant_id,project_id,record_id,type_id,flow_config_revision,flow_key,node_id,member_id)
		SELECT r.tenant_id,r.project_id,r.id,r.type_id,r.flow_config_revision,r.flow_key,node.id,member.id
		FROM records r CROSS JOIN jsonb_each($4::jsonb) node(id,members)
		CROSS JOIN LATERAL jsonb_array_elements_text(node.members) member(id)
		WHERE (r.tenant_id,r.project_id,r.id)=($1,$2,$3)`, tenantID, projectID, recordID, string(raw))
	return err
}

func (recordNodeWriter) DeleteRecordNodeAssigneesTx(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID, nodeID string, memberIDs []string) error {
	_, err := tx.ExecContext(ctx, `DELETE FROM record_node_assignees owner USING records r
		WHERE (r.tenant_id,r.project_id,r.id,owner.node_id)=($1,$2,$3,$4)
		AND (owner.tenant_id,owner.project_id,owner.record_id,owner.flow_config_revision,owner.flow_key)
		 = (r.tenant_id,r.project_id,r.id,r.flow_config_revision,r.flow_key) AND owner.member_id=ANY($5::text[])`,
		tenantID, projectID, recordID, nodeID, memberIDs)
	return err
}

// Independent assignees must be selected again for a migrated node. Remove
// the old sets so migrating back to the same pin cannot revive them.
func (recordNodeWriter) ClearRecordNodeAssigneesTx(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID string) error {
	_, err := tx.ExecContext(ctx, `DELETE FROM record_node_assignees
		WHERE (tenant_id,project_id,record_id)=($1,$2,$3)`, tenantID, projectID, recordID)
	return err
}

// recordNodeIntentWriter owns the record_node_intents queue and its
// record_node_intent_items payload.
type recordNodeIntentWriter struct{}

func (recordNodeIntentWriter) InsertNodeIntentTx(ctx context.Context, tx *sql.Tx, row workitemtx.NodeIntentRow) (time.Time, time.Time, error) {
	var acceptedAt time.Time
	var expiresAt sql.NullTime
	err := tx.QueryRowContext(ctx, `WITH admission AS (SELECT clock_timestamp() accepted_at)
        INSERT INTO record_node_intents (tenant_id,project_id,id,actor_member_id,operation,idempotency_key,request_digest,
            project_config_revision,member_fence,item_count,accepted_at,expires_at,next_attempt_at)
        SELECT $1,$2,$3,$4,$5,$6,$7,$8,$9,$10,accepted_at,
            CASE WHEN $12::boolean THEN 'infinity'::timestamptz
                 ELSE LEAST(accepted_at + interval '30 minutes', $11::timestamptz) END,
            accepted_at
        FROM admission WHERE $11::timestamptz IS NULL OR $11 > accepted_at
        RETURNING accepted_at,NULLIF(expires_at,'infinity'::timestamptz)`, row.TenantID, row.ProjectID, row.ID, row.ActorMemberID, row.Operation, row.IdempotencyKey,
		row.RequestDigest, row.ProjectConfigRevision, row.MemberFence, row.ItemCount, row.ExpiresAt, row.Cosign).Scan(&acceptedAt, &expiresAt)
	return acceptedAt, expiresAt.Time, err
}

// revokePendingCosignIntentsTx eagerly invalidates pending single-item cosign
// confirmations for a work item (optionally scoped to one node/attempt) and
// returns the distinct submitter member IDs whose confirmations were revoked.
func revokePendingCosignIntentsTx(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID, nodeID string, attempt int, diagnosticCode string) ([]string, error) {
	return revokeMemberPendingCosignIntentsTx(ctx, tx, tenantID, projectID, recordID, nodeID, attempt, "", diagnosticCode)
}

func revokeMemberPendingCosignIntentsTx(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID, nodeID string, attempt int, memberID, diagnosticCode string) ([]string, error) {
	rows, err := tx.QueryContext(ctx, `WITH revoked AS (
		UPDATE record_node_intents intent
		SET state = 'revoked', next_attempt_at = NULL, finished_at = clock_timestamp(), diagnostic_code = $7
		FROM record_node_intent_items item
		WHERE (item.tenant_id, item.project_id, item.intent_id) = (intent.tenant_id, intent.project_id, intent.id)
			AND (item.tenant_id, item.project_id) = ($1, $2)
			AND ($3 = '' OR item.record_id = NULLIF($3, '')::uuid)
			AND ($4 = '' OR item.node_id = $4)
			AND ($5 = 0 OR item.attempt = $5)
			AND ($6 = '' OR intent.actor_member_id = $6)
			AND intent.operation IN ('node_action', 'notification_node_action')
			AND intent.state = 'pending' AND intent.expires_at = 'infinity'::timestamptz
			AND item.input->>'action' = 'confirm'
			AND ($7 <> 'node_returned' OR NOT EXISTS (
				SELECT 1 FROM record_node_attempts live
				WHERE (live.tenant_id, live.project_id, live.record_id, live.node_id, live.attempt) =
					(item.tenant_id, item.project_id, item.record_id, item.node_id, item.attempt)
				AND live.current_node_id IS NOT NULL AND live.snapshot->>'state' = 'active'
			))
		RETURNING intent.id, intent.actor_member_id
	), cleared AS (
		UPDATE record_node_intent_items
		SET input = jsonb_build_object('action', input->>'action', 'attempt', attempt)
		WHERE (tenant_id, project_id) = ($1, $2) AND intent_id IN (SELECT id FROM revoked)
	)
	SELECT DISTINCT actor_member_id FROM revoked ORDER BY actor_member_id`,
		tenantID, projectID, recordID, nodeID, attempt, memberID, diagnosticCode)
	return scanRows(rows, err, func(row scanner) (string, error) {
		var id string
		err := row.Scan(&id)
		return id, err
	})
}

func (recordNodeIntentWriter) InsertNodeIntentItemsTx(ctx context.Context, tx *sql.Tx, tenantID, projectID, intentID string, items []byte) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO record_node_intent_items
            (tenant_id,project_id,intent_id,record_id,node_id,attempt,authorization_fence,input)
        SELECT $1,$2,$3,item.record_id,item.node_id,item.attempt,decode(item.fence,'hex'),item.input
        FROM jsonb_to_recordset($4::jsonb) AS item(record_id uuid,node_id text,attempt integer,fence text,input jsonb)`,
		tenantID, projectID, intentID, string(items))
	return err
}

// A newly accepted opinion supersedes this member's earlier single
// opinion as part of the same admission. Replays cannot reverse it.
func (recordNodeIntentWriter) SupersedeSingleNodeConsentTx(ctx context.Context, tx *sql.Tx, input workitemmodel.NodeConsentSupersession) error {
	_, err := tx.ExecContext(ctx, `WITH superseded AS (
        UPDATE record_node_intents intent SET state='revoked',next_attempt_at=NULL,
            finished_at=clock_timestamp(),diagnostic_code='superseded'
        FROM record_node_intent_items prior
        WHERE (prior.tenant_id,prior.project_id,prior.intent_id)=(intent.tenant_id,intent.project_id,intent.id)
            AND (prior.tenant_id,prior.project_id,prior.record_id,prior.node_id,prior.attempt)=($1,$2,$3,$4,$5)
            AND intent.actor_member_id=$6 AND intent.id<>$7 AND intent.operation IN ('node_action','notification_node_action')
            AND intent.state='pending' AND prior.input->>'action'='confirm'
        RETURNING intent.id
    )
    UPDATE record_node_intent_items
    SET input = jsonb_build_object('action', input->>'action', 'attempt', attempt)
    WHERE (tenant_id,project_id)=($1,$2) AND intent_id IN (SELECT id FROM superseded)`,
		input.TenantID, input.ProjectID, input.RecordID, input.NodeID, input.Attempt, input.ActorMemberID, input.IntentID)
	return err
}

func (recordNodeIntentWriter) WithdrawNodeIntentTx(ctx context.Context, tx *sql.Tx, tenantID, projectID, intentID string) (int64, error) {
	result, err := tx.ExecContext(ctx, `UPDATE record_node_intents
        SET state='revoked',next_attempt_at=NULL,finished_at=clock_timestamp(),diagnostic_code='withdrawn'
        WHERE (tenant_id,project_id,id)=($1,$2,$3) AND state='pending'`, tenantID, projectID, intentID)
	if err != nil {
		return 0, err
	}
	return result.RowsAffected()
}

// ClearNodeIntentPayloadTx strips form values, comments, and reasons after an intent
// leaves pending while retaining the (record, node, attempt, action) link for outcome reads.
func (recordNodeIntentWriter) ClearNodeIntentPayloadTx(ctx context.Context, tx *sql.Tx, tenantID, projectID, intentID string) error {
	_, err := tx.ExecContext(ctx, `UPDATE record_node_intent_items
        SET input = jsonb_build_object('action', input->>'action', 'attempt', attempt)
        WHERE (tenant_id,project_id,intent_id)=($1,$2,$3)`, tenantID, projectID, intentID)
	return err
}

func (writer recordNodeIntentWriter) PersistNodeIntentOutcomeTx(ctx context.Context, tx *sql.Tx, outcome workitemmodel.NodeIntentOutcome) error {
	result, err := tx.ExecContext(ctx, `UPDATE record_node_intents
        SET state=$4, diagnostic_code=NULLIF($5,''), failures=$6,
            next_attempt_at=CASE WHEN $4='pending' THEN LEAST(expires_at,clock_timestamp()+make_interval(secs=>$7)) END,
            finished_at=CASE WHEN $4<>'pending' THEN clock_timestamp() END
        WHERE (tenant_id,project_id,id)=($1,$2,$3) AND state='pending'`,
		outcome.TenantID, outcome.ProjectID, outcome.ID, outcome.State, outcome.Diagnostic, outcome.Failures, outcome.DelaySeconds)
	if err != nil {
		return err
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if affected != 1 {
		return errors.New("node intent lost its claimed row")
	}
	if outcome.State != "pending" {
		return writer.ClearNodeIntentPayloadTx(ctx, tx, outcome.TenantID, outcome.ProjectID, outcome.ID)
	}
	return nil
}

// recordWorkflowMigrationWriter owns records workflow re-pins and the
// record_workflow_migrations receipts.
type recordWorkflowMigrationWriter struct{ effects RecordWriteCollaborators }

func (writer recordWorkflowMigrationWriter) RepinRecordWorkflowTx(ctx context.Context, tx *sql.Tx, row workitemmodel.RecordWorkflowMigrationRow) (string, error) {
	var sourceWorkflowID, typeID, prevStatus, nextStatus, nextFlowKey string
	var prevFlowRev, nextFlowRev int64
	var pinChanged bool
	result := tx.QueryRowContext(ctx, `WITH previous AS MATERIALIZED (
		SELECT type_id, status, flow_key, flow_config_revision FROM records
		WHERE (tenant_id, project_id, id, revision) = ($1, $2, $3, $7)
	), changed AS (
		UPDATE records SET flow_key = $4, flow_revision_override = $5, status = $6, inactive_role_ids = $9, revision = revision + 1,
			status_entered_at = CASE WHEN (status, flow_key, flow_config_revision) IS DISTINCT FROM ($6::text, $4::text, $5::bigint)
				THEN clock_timestamp() ELSE status_entered_at END,
			status_entered_revision = CASE WHEN (status, flow_key, flow_config_revision) IS DISTINCT FROM ($6::text, $4::text, $5::bigint)
				THEN revision + 1 ELSE status_entered_revision END
		WHERE (tenant_id, project_id, id, revision) = ($1, $2, $3, $7) AND archived_at IS NULL
		RETURNING revision, status, flow_key, flow_config_revision
	)
	SELECT previous.flow_key, (previous.status, previous.flow_key, previous.flow_config_revision)
		IS DISTINCT FROM (changed.status, changed.flow_key, changed.flow_config_revision),
		previous.type_id, previous.status, previous.flow_config_revision,
		changed.status, changed.flow_config_revision, changed.flow_key
	FROM previous CROSS JOIN changed WHERE changed.revision = $8`,
		row.TenantID, row.ProjectID, row.RecordID, row.TargetWorkflowID, row.TargetConfigRevision, row.TargetStatusID, row.ExpectedRevision, row.RecordRevision, row.InactiveRoleIDs)
	if err := result.Scan(&sourceWorkflowID, &pinChanged, &typeID, &prevStatus, &prevFlowRev, &nextStatus, &nextFlowRev, &nextFlowKey); err != nil {
		return "", err
	}
	if err := writer.effects.refreshRecordEffects(ctx, tx, row.TenantID, row.ProjectID, row.RecordID, pinChanged, false); err != nil {
		return "", err
	}
	if pinChanged {
		if err := syncSprintScopeOnStatusChangeTx(ctx, tx, sprintStatusTransition{
			tenantID: row.TenantID, projectID: row.ProjectID, recordID: row.RecordID,
			prevTypeID: typeID, nextTypeID: typeID,
			prevStatus: prevStatus, nextStatus: nextStatus,
			prevFlowConfigRev: prevFlowRev, nextFlowConfigRev: nextFlowRev,
			prevFlowKey: sourceWorkflowID, nextFlowKey: nextFlowKey,
		}); err != nil {
			return "", err
		}
	}
	return sourceWorkflowID, nil
}

func (recordWorkflowMigrationWriter) InsertRecordWorkflowMigrationTx(ctx context.Context, tx *sql.Tx, row workitemmodel.RecordWorkflowMigrationRow, sourceWorkflowID string) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO record_workflow_migrations
		(tenant_id, project_id, record_id, id, type_id, record_revision, source_config_revision, target_config_revision,
		 source_workflow_id, target_workflow_id, source_status_id, target_status_id, actor_member_id, details)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14)`,
		row.TenantID, row.ProjectID, row.RecordID, row.MigrationID, row.TypeID, row.RecordRevision, row.SourceConfigRevision, row.TargetConfigRevision,
		sourceWorkflowID, row.TargetWorkflowID, row.SourceStatusID, row.TargetStatusID, row.ActorMemberID, row.Details)
	return err
}

func (writer recordWorkflowMigrationWriter) ChangeRecordTypeTx(ctx context.Context, tx *sql.Tx, row workitemmodel.RecordTypeChangeRow) error {
	var revision, prevFlowRev, nextFlowRev int64
	var prevTypeID, prevStatus, prevFlowKey, nextTypeID, nextStatus, nextFlowKey string
	err := tx.QueryRowContext(ctx, `WITH previous AS MATERIALIZED (
		SELECT type_id, status, flow_key, flow_config_revision FROM records
		WHERE (tenant_id, project_id, id, revision) = ($1, $2, $3, $13)
		  AND archived_at IS NULL AND deleted_at IS NULL
	), changed AS (
		UPDATE records
		SET type_id = $4, flow_key = $5, config_revision = $6, flow_revision_override = NULL,
			status = $7, attributes = $8,
			business_line_id = CASE WHEN $9 THEN NULLIF($10, '') ELSE business_line_id END,
			business_line_space_id = CASE WHEN $9 THEN NULLIF($11, '') ELSE business_line_space_id END,
			inactive_role_ids = $12, revision = revision + 1,
			status_entered_at = clock_timestamp(),
			status_entered_revision = revision + 1
		WHERE (tenant_id, project_id, id, revision) = ($1, $2, $3, $13)
		  AND archived_at IS NULL AND deleted_at IS NULL
		RETURNING revision, type_id, status, flow_key, flow_config_revision
	)
	SELECT changed.revision,
		previous.type_id, previous.status, previous.flow_config_revision, previous.flow_key,
		changed.type_id, changed.status, changed.flow_config_revision, changed.flow_key
	FROM previous CROSS JOIN changed`,
		row.TenantID, row.ProjectID, row.RecordID, row.TargetTypeID, row.TargetWorkflowID, row.TargetConfigRevision,
		row.TargetStatusID, row.Attributes, row.BusinessLineChanged, row.BusinessLineID, row.BusinessLineSpaceID,
		row.InactiveRoleIDs, row.ExpectedRevision).Scan(
		&revision, &prevTypeID, &prevStatus, &prevFlowRev, &prevFlowKey,
		&nextTypeID, &nextStatus, &nextFlowRev, &nextFlowKey)
	if err != nil {
		return err
	}
	if revision != row.RecordRevision {
		return sql.ErrNoRows
	}
	if err := writer.effects.refreshRecordEffects(ctx, tx, row.TenantID, row.ProjectID, row.RecordID, true, true); err != nil {
		return err
	}
	return syncSprintScopeOnStatusChangeTx(ctx, tx, sprintStatusTransition{
		tenantID: row.TenantID, projectID: row.ProjectID, recordID: row.RecordID,
		prevTypeID: prevTypeID, nextTypeID: nextTypeID,
		prevStatus: prevStatus, nextStatus: nextStatus,
		prevFlowConfigRev: prevFlowRev, nextFlowConfigRev: nextFlowRev,
		prevFlowKey: prevFlowKey, nextFlowKey: nextFlowKey,
	})
}

// recordNodeReader exposes transaction-bound reads of pinned node flows,
// attempts, assignees, role defaults, and business-line node grants owned by workitem.
type recordNodeReader struct{ nodeStarts planningtx.NodeStartWriter }

// NodeReader exposes transaction-bound node state reads and scoped persistence.
func NodeReader(nodeStarts planningtx.NodeStartWriter) workitemtx.RecordNodeReader {
	return recordNodeReader{nodeStarts: nodeStarts}
}

func (recordNodeReader) RecordNodeFlowTx(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID string) (*workitemmodel.RecordFlowSnapshot, error) {
	return recordNodeFlow(ctx, tx, tenantID, projectID, recordID)
}

func (recordNodeReader) LoadRequiredRecordNodeFlowTx(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID string) (workitemmodel.RecordFlowSnapshot, workitemmodel.RecordNodeState, error) {
	return loadRequiredRecordNodeFlow(ctx, tx, tenantID, projectID, recordID)
}

func (recordNodeReader) LoadRecordNodeStateTx(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID string, nodes []configmodel.ProjectWorkflowNode) (workitemmodel.RecordNodeState, error) {
	return loadRecordNodeState(ctx, tx, tenantID, projectID, recordID, nodes)
}

func (recordNodeReader) LoadActiveRecordNodeAttemptsTx(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID string) (workitemmodel.RecordNodeState, error) {
	return loadActiveRecordNodeAttempts(ctx, tx, tenantID, projectID, recordID)
}

func (reader recordNodeReader) SaveRecordNodeStateTx(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID string, state workitemmodel.RecordNodeState) error {
	return saveRecordNodeState(ctx, tx, reader.nodeStarts, tenantID, projectID, recordID, state)
}

func (recordNodeReader) LoadRecordNodeAssigneeSetsTx(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID string) (map[string][]string, error) {
	return loadRecordNodeAssigneeSets(ctx, tx, tenantID, projectID, recordID)
}

func (recordNodeReader) RecordNodeProjectEditorsTx(ctx context.Context, tx *sql.Tx, tenantID, projectID string, memberIDs []string) ([]string, error) {
	return recordNodeProjectEditors(ctx, tx, tenantID, projectID, memberIDs)
}

func (recordNodeReader) RecordNodeAssignableEditorsTx(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID string, memberIDs []string) ([]string, error) {
	return recordNodeAssignableEditors(ctx, tx, tenantID, projectID, recordID, memberIDs)
}

func (recordNodeReader) ResolveRecordNodeAssigneesTx(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID string, roles map[string][]string, node configmodel.ProjectWorkflowNode, explicit []string) (map[string]bool, bool, error) {
	return resolveRecordNodeAssigneesWithReady(ctx, tx, tenantID, projectID, recordID, roles, node, explicit)
}

func (recordNodeReader) RecordWorkflowMigrationOriginTx(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID string) (int64, *workitemmodel.RecordFlowSnapshot, error) {
	return recordWorkflowMigrationOrigin(ctx, tx, tenantID, projectID, recordID)
}

func (recordNodeReader) ReadHistoricalRecordBusinessLineRoutingKeyTx(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID string) (string, error) {
	return readHistoricalRecordBusinessLineRoutingKey(ctx, tx, tenantID, projectID, recordID)
}

func (recordNodeReader) LoadProjectRoleDefaultBindingsTx(ctx context.Context, tx *sql.Tx, tenantID, projectID string) (workitemmodel.ProjectRoleDefaultBindings, error) {
	return loadProjectRoleDefaultBindings(ctx, tx, tenantID, projectID)
}

func (recordNodeReader) ValidateNewFieldMembersTx(ctx context.Context, tx *sql.Tx, tenantID, projectID string, members map[string]struct{}) error {
	return (*recordFacts)(nil).validateNewFieldMembers(ctx, tx, tenantID, projectID, members)
}

func (recordNodeReader) ResolveBusinessLineNodeGrantTx(ctx context.Context, tx *sql.Tx, access workitemmodel.AccessContext, record workitemmodel.Record) (string, error) {
	return resolveBusinessLineNodeGrant(ctx, recordAccessFromContext(tx, access), record)
}
