package workitem

import (
	"context"
	"database/sql"
	"encoding/json"
	"math"
	"time"

	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/authzsql"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
)

// recordCommandWriter owns records row mutations executed inside the caller's
// write transaction by commands in other contexts.
type recordCommandWriter struct{ effects RecordWriteCollaborators }

func (writer recordCommandWriter) CreateRecordTx(ctx context.Context, tx *sql.Tx, row workitemtx.CreateRecordRow) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO records
		(tenant_id, project_id, id, type_id, title, status, attributes, config_revision,
		 planned_start_date, planned_due_date, estimate_minutes, flow_key, created_by_member_id, business_line_id, business_line_space_id, inactive_role_ids,
		 number_series_id, record_number, status_entered_at, status_entered_revision)
		VALUES ($1, $2, $3::uuid, $4, $5, $6, $7, $8, NULLIF($9, '')::date, NULLIF($10, '')::date, $11, $12,
			NULLIF($13, ''), NULLIF($14, ''), NULLIF($15, ''), $16, NULLIF($17, ''), $18, now(), 1)`,
		row.TenantID, row.ProjectID, row.ID, row.TypeID, row.Title, row.Status, row.Attributes, row.ConfigRevision,
		row.PlannedStartDate, row.PlannedDueDate, row.EstimateMinutes, row.FlowKey, row.CreatedByMemberID, row.BusinessLineID, row.BusinessLineSpaceID, row.InactiveRoleIDs,
		row.NumberSeriesID, row.RecordNumber)
	if err != nil || row.Attributes == "{}" {
		return err
	}
	if writer.effects.AutomationDates == nil {
		return errAutomationDatesRequired
	}
	return writer.effects.AutomationDates.InsertRecordDatesTx(ctx, tx, row.TenantID, row.ProjectID, row.ID)
}

func (writer recordCommandWriter) UpdateRecordTx(ctx context.Context, tx *sql.Tx, row workitemmodel.UpdateRecordRow) (int64, error) {
	var revision, flowConfigRev int64
	var statusChanged, datesChanged, archivedChanged, isActive bool
	var typeID, prevStatus, nextStatus, flowKey string
	err := tx.QueryRowContext(ctx, `UPDATE records r SET status = $4, title = $5, attributes = $6, revision = r.revision + 1,
		status_entered_at = CASE WHEN r.status <> $4 THEN clock_timestamp() ELSE r.status_entered_at END,
		status_entered_revision = CASE WHEN r.status <> $4 THEN r.revision + 1 ELSE r.status_entered_revision END,
		planned_start_date = NULLIF($8, '')::date, planned_due_date = NULLIF($9, '')::date, estimate_minutes = $10,
		business_line_id = CASE WHEN $11 THEN NULLIF($12, '') ELSE r.business_line_id END,
		business_line_space_id = CASE WHEN $11 THEN NULLIF($13, '') ELSE r.business_line_space_id END,
		inactive_role_ids = CASE WHEN $14 THEN $15::jsonb ELSE r.inactive_role_ids END, archived_at = $16
		FROM records previous
		WHERE (r.tenant_id, r.project_id, r.id, r.revision) = ($1, $2, $3, $7)
		  AND (previous.tenant_id, previous.project_id, previous.id) = (r.tenant_id, r.project_id, r.id)
		RETURNING r.revision, previous.status <> r.status,
			(previous.attributes, (previous.archived_at IS NULL AND previous.deleted_at IS NULL))
			IS DISTINCT FROM (r.attributes, (r.archived_at IS NULL AND r.deleted_at IS NULL)),
			r.type_id, previous.status, r.status, r.flow_config_revision, r.flow_key,
			(previous.archived_at IS NULL) <> (r.archived_at IS NULL),
			r.archived_at IS NULL AND r.deleted_at IS NULL`,
		row.TenantID, row.ProjectID, row.RecordID, row.Status, row.Title, row.Attributes, row.Revision,
		row.PlannedStartDate, row.PlannedDueDate, row.EstimateMinutes, row.BusinessLineChanged, row.BusinessLineID, row.BusinessLineSpaceID, row.RoleAppearanceChanged, row.InactiveRoleIDs,
		row.ArchivedAt).Scan(&revision, &statusChanged, &datesChanged, &typeID, &prevStatus, &nextStatus, &flowConfigRev, &flowKey, &archivedChanged, &isActive)
	if err != nil {
		return 0, err
	}
	if err := writer.effects.refreshRecordEffects(ctx, tx, row.TenantID, row.ProjectID, row.RecordID, statusChanged, datesChanged); err != nil {
		return 0, err
	}
	if statusChanged {
		if err := syncSprintScopeOnStatusChangeTx(ctx, tx, sprintStatusTransition{
			tenantID: row.TenantID, projectID: row.ProjectID, recordID: row.RecordID,
			prevTypeID: typeID, nextTypeID: typeID,
			prevStatus: prevStatus, nextStatus: nextStatus,
			prevFlowConfigRev: flowConfigRev, nextFlowConfigRev: flowConfigRev,
			prevFlowKey: flowKey, nextFlowKey: flowKey,
		}); err != nil {
			return 0, err
		}
	}
	if archivedChanged {
		if err := syncSprintScopeOnItemLifecycleTx(ctx, tx, row.TenantID, row.ProjectID, row.RecordID, typeID, isActive); err != nil {
			return 0, err
		}
	}
	return revision, nil
}

func (recordCommandWriter) BumpRecordRevisionTx(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID string, revision int64) (int64, error) {
	var next int64
	err := tx.QueryRowContext(ctx, `UPDATE records SET revision=revision+1
		WHERE (tenant_id,project_id,id,revision)=($1,$2,$3,$4) RETURNING revision`, tenantID, projectID, recordID, revision).Scan(&next)
	return next, err
}

func (recordCommandWriter) IncrementRecordRevisionTx(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID string) (int64, error) {
	var revision int64
	err := tx.QueryRowContext(ctx, `UPDATE records SET revision = revision + 1
		WHERE tenant_id = $1 AND project_id = $2 AND id = $3 RETURNING revision`,
		tenantID, projectID, recordID).Scan(&revision)
	return revision, err
}

func (recordCommandWriter) TouchRecordHeaderGenerationTx(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID string) (int64, error) {
	var revision int64
	err := tx.QueryRowContext(ctx, `UPDATE records
		SET revision = revision + 1,
			record_header_generation = record_header_generation + 1,
			record_header_changed_at = GREATEST(statement_timestamp(), record_header_changed_at, created_at)
		WHERE (tenant_id, project_id, id) = ($1, $2, $3)
		RETURNING revision`,
		tenantID, projectID, recordID).Scan(&revision)
	return revision, err
}

func (recordCommandWriter) TouchRecordRevisionTx(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID string) error {
	_, err := tx.ExecContext(ctx, `UPDATE records SET revision=revision+1 WHERE (tenant_id,project_id,id)=($1,$2,$3)`,
		tenantID, projectID, recordID)
	return err
}

func (writer recordCommandWriter) UpdateActiveRecordAttributesTx(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID, attributes string, revision int64) (int64, error) {
	var next int64
	var datesChanged bool
	err := tx.QueryRowContext(ctx, `UPDATE records r SET attributes=$4, revision=r.revision+1
		FROM records previous WHERE (r.tenant_id,r.project_id,r.id,r.revision)=($1,$2,$3,$5)
		  AND (previous.tenant_id,previous.project_id,previous.id)=(r.tenant_id,r.project_id,r.id)
		  AND r.archived_at IS NULL AND r.deleted_at IS NULL
		RETURNING r.revision, previous.attributes IS DISTINCT FROM r.attributes`,
		tenantID, projectID, recordID, attributes, revision).Scan(&next, &datesChanged)
	if err != nil {
		return 0, err
	}
	return next, writer.effects.refreshRecordEffects(ctx, tx, tenantID, projectID, recordID, false, datesChanged)
}

func (writer recordCommandWriter) UpdateRecordNodeOutcomeTx(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID, status, attributes string, revision int64) (int64, error) {
	var next int64
	var statusChanged, datesChanged bool
	err := tx.QueryRowContext(ctx, `UPDATE records r SET status = $4, attributes = $5, revision = r.revision + 1,
		status_entered_at = CASE WHEN r.status <> $4 THEN clock_timestamp() ELSE r.status_entered_at END,
		status_entered_revision = CASE WHEN r.status <> $4 THEN r.revision + 1 ELSE r.status_entered_revision END
		FROM records previous WHERE (r.tenant_id,r.project_id,r.id,r.revision)=($1,$2,$3,$6)
		  AND (previous.tenant_id,previous.project_id,previous.id)=(r.tenant_id,r.project_id,r.id) AND r.archived_at IS NULL
		RETURNING r.revision, previous.status <> r.status, previous.attributes IS DISTINCT FROM r.attributes`,
		tenantID, projectID, recordID, status, attributes, revision).Scan(&next, &statusChanged, &datesChanged)
	if err != nil {
		return 0, err
	}
	return next, writer.effects.refreshRecordEffects(ctx, tx, tenantID, projectID, recordID, statusChanged, datesChanged)
}

func (writer recordCommandWriter) UpdateDeliverableNodeStatusTx(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID, status string, revision int64, workflowID string) (int64, error) {
	var next int64
	var statusChanged bool
	err := tx.QueryRowContext(ctx, `UPDATE records r SET status=$4, revision=r.revision+1,
		status_entered_at = CASE WHEN r.status <> $4 THEN clock_timestamp() ELSE r.status_entered_at END,
		status_entered_revision = CASE WHEN r.status <> $4 THEN r.revision + 1 ELSE r.status_entered_revision END
		FROM records previous
		WHERE (r.tenant_id,r.project_id,r.id)=($1,$2,$3) AND (r.revision,r.flow_key)=($5,$6) AND `+
		authzsql.RecordLifecycle(authzsql.Table("r"), authzsql.Active)+`
		AND (previous.tenant_id,previous.project_id,previous.id)=(r.tenant_id,r.project_id,r.id)
		RETURNING r.revision, previous.status <> r.status`,
		tenantID, projectID, recordID, status, revision, workflowID).
		Scan(&next, &statusChanged)
	if err != nil {
		return 0, err
	}
	return next, writer.effects.refreshRecordEffects(ctx, tx, tenantID, projectID, recordID, statusChanged, false)
}

// recordLifecycleWriter owns archive, soft-delete, and recovery mutations.
type recordLifecycleWriter struct{ effects RecordWriteCollaborators }

func (writer recordLifecycleWriter) SetRecordArchivedAtTx(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID string, archivedAt *time.Time, revision int64) (int64, error) {
	var next int64
	var datesChanged, archivedChanged, isActive bool
	var typeID string
	err := tx.QueryRowContext(ctx, `UPDATE records r SET archived_at = $4, revision = r.revision + 1
		FROM records previous WHERE (r.tenant_id,r.project_id,r.id,r.revision)=($1,$2,$3,$5)
		  AND (previous.tenant_id,previous.project_id,previous.id)=(r.tenant_id,r.project_id,r.id)
		RETURNING r.revision, r.deleted_at IS NULL AND (previous.archived_at IS NULL) <> (r.archived_at IS NULL),
			r.type_id, (previous.archived_at IS NULL) <> (r.archived_at IS NULL), r.archived_at IS NULL AND r.deleted_at IS NULL`,
		tenantID, projectID, recordID, archivedAt, revision).Scan(&next, &datesChanged, &typeID, &archivedChanged, &isActive)
	if err != nil {
		return 0, err
	}
	if err := writer.effects.refreshRecordEffects(ctx, tx, tenantID, projectID, recordID, false, datesChanged); err != nil {
		return 0, err
	}
	if archivedChanged {
		if err := syncSprintScopeOnItemLifecycleTx(ctx, tx, tenantID, projectID, recordID, typeID, isActive); err != nil {
			return 0, err
		}
	}
	return next, nil
}

func (writer recordLifecycleWriter) SetRecordTerminatedTx(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID string, termination *workitemmodel.RecordTermination, revision int64) (int64, error) {
	var (
		at       *time.Time
		memberID string
		reasonID string
		note     string
	)
	if termination != nil {
		at = &termination.At
		memberID = termination.MemberID
		reasonID = termination.ReasonID
		note = termination.Note
	}
	var next, flowConfigRev int64
	var terminatedNow, datesChanged, termChanged, isTerminated, isLive bool
	var typeID, status, flowKey string
	err := tx.QueryRowContext(ctx, `UPDATE records r
		SET terminated_at = $4,
			terminated_by_member_id = NULLIF($5, ''),
			termination_reason_id = NULLIF($6, ''),
			termination_note = NULLIF($7, ''),
			revision = r.revision + 1
		FROM records previous
		WHERE (r.tenant_id, r.project_id, r.id, r.revision) = ($1, $2, $3, $8)
		  AND (previous.tenant_id, previous.project_id, previous.id) = (r.tenant_id, r.project_id, r.id)
		RETURNING r.revision,
			previous.terminated_at IS NULL AND r.terminated_at IS NOT NULL,
			r.archived_at IS NULL AND r.deleted_at IS NULL AND r.frozen_at IS NULL AND (previous.terminated_at IS NULL) <> (r.terminated_at IS NULL),
			(previous.terminated_at IS NULL) <> (r.terminated_at IS NULL),
			r.terminated_at IS NOT NULL,
			r.archived_at IS NULL AND r.deleted_at IS NULL,
			r.type_id, r.status, r.flow_config_revision, r.flow_key`,
		tenantID, projectID, recordID, at, memberID, reasonID, note, revision).Scan(
		&next, &terminatedNow, &datesChanged, &termChanged, &isTerminated, &isLive,
		&typeID, &status, &flowConfigRev, &flowKey)
	if err != nil {
		return 0, err
	}
	if err := writer.effects.refreshRecordEffects(ctx, tx, tenantID, projectID, recordID, terminatedNow, datesChanged); err != nil {
		return 0, err
	}
	if termChanged {
		if err := syncSprintScopeOnTerminationTx(ctx, tx, tenantID, projectID, recordID, typeID, status, flowConfigRev, flowKey, isTerminated, isLive); err != nil {
			return 0, err
		}
	}
	return next, nil
}

func (writer recordLifecycleWriter) SetRecordFrozenTx(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID string, freeze *workitemmodel.RecordFreeze, revision int64) (int64, error) {
	var (
		at       *time.Time
		memberID string
		note     string
	)
	if freeze != nil {
		at = &freeze.At
		memberID = freeze.MemberID
		note = freeze.Note
	}
	var next int64
	var datesChanged bool
	err := tx.QueryRowContext(ctx, `UPDATE records r
		SET frozen_at = $4,
			frozen_by_member_id = NULLIF($5, ''),
			freeze_note = NULLIF($6, ''),
			revision = r.revision + 1
		FROM records previous
		WHERE (r.tenant_id, r.project_id, r.id, r.revision) = ($1, $2, $3, $7)
		  AND (previous.tenant_id, previous.project_id, previous.id) = (r.tenant_id, r.project_id, r.id)
		RETURNING r.revision,
			r.archived_at IS NULL AND r.deleted_at IS NULL AND r.terminated_at IS NULL AND (previous.frozen_at IS NULL) <> (r.frozen_at IS NULL)`,
		tenantID, projectID, recordID, at, memberID, note, revision).Scan(&next, &datesChanged)
	if err != nil {
		return 0, err
	}
	return next, writer.effects.refreshRecordEffects(ctx, tx, tenantID, projectID, recordID, false, datesChanged)
}

func (writer recordLifecycleWriter) MarkRecordDeletedTx(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID string, revision int64, memberID string) (int64, time.Time, error) {
	var next int64
	var deletedAt time.Time
	var datesChanged bool
	var typeID string
	err := tx.QueryRowContext(ctx, `UPDATE records
		SET deleted_at=clock_timestamp(),deleted_by_member_id=$5,revision=revision+1
		WHERE (tenant_id,project_id,id,revision)=($1,$2,$3,$4) AND deleted_at IS NULL
		RETURNING revision,deleted_at,archived_at IS NULL,type_id`, tenantID, projectID, recordID, revision, memberID).
		Scan(&next, &deletedAt, &datesChanged, &typeID)
	if err != nil {
		return 0, time.Time{}, err
	}
	if err := writer.effects.refreshRecordEffects(ctx, tx, tenantID, projectID, recordID, false, datesChanged); err != nil {
		return 0, time.Time{}, err
	}
	if err := syncSprintScopeOnItemLifecycleTx(ctx, tx, tenantID, projectID, recordID, typeID, false); err != nil {
		return 0, time.Time{}, err
	}
	return next, deletedAt, nil
}

func (writer recordLifecycleWriter) MarkRecordRecoveredTx(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID string, revision int64) (int64, error) {
	var next int64
	var datesChanged bool
	var typeID string
	err := tx.QueryRowContext(ctx, `UPDATE records
		SET deleted_at=NULL,deleted_by_member_id=NULL,revision=revision+1,recovered_revision=revision+1
		WHERE (tenant_id,project_id,id,revision)=($1,$2,$3,$4) AND deleted_at IS NOT NULL
		RETURNING revision,archived_at IS NULL,type_id`, tenantID, projectID, recordID, revision).Scan(&next, &datesChanged, &typeID)
	if err != nil {
		return 0, err
	}
	if err := writer.effects.refreshRecordEffects(ctx, tx, tenantID, projectID, recordID, false, datesChanged); err != nil {
		return 0, err
	}
	if datesChanged {
		if err := syncSprintScopeOnItemLifecycleTx(ctx, tx, tenantID, projectID, recordID, typeID, true); err != nil {
			return 0, err
		}
	}
	return next, nil
}

// recordNumberingWriter owns project_record_number_series counter issuance.
type recordNumberingWriter struct{}

func (recordNumberingWriter) IssueRecordNumberTx(ctx context.Context, tx *sql.Tx, tenantID, projectID string, configRevision int64, typeID string) (workitemtx.RecordNumberIssue, error) {
	var result workitemtx.RecordNumberIssue
	// The maximum bigint is reserved as the exhausted counter value.
	err := tx.QueryRowContext(ctx, `WITH assignment AS (
		SELECT (SELECT series.item
			FROM jsonb_array_elements(COALESCE(NULLIF(snapshot->'recordNumberSeries', 'null'::jsonb), '[]'::jsonb)) series(item)
			WHERE (series.item->'typeIds') ? $4::text) AS definition
		FROM project_config_revisions
		WHERE (tenant_id, project_id, revision) = ($1, $2, $3)
	), issued AS (
		UPDATE project_record_number_series series SET next_number = series.next_number + 1
		FROM assignment
		WHERE (series.tenant_id, series.project_id, series.id, series.prefix) =
			($1, $2, assignment.definition->>'id', assignment.definition->>'prefix')
		  AND series.next_number < $5
		RETURNING series.next_number - 1 AS number
	)
	SELECT assignment.definition IS NOT NULL, COALESCE(assignment.definition->>'id', ''),
		COALESCE(assignment.definition->>'prefix', ''), (SELECT number FROM issued),
		EXISTS (SELECT 1 FROM project_record_number_series series
			WHERE (series.tenant_id, series.project_id, series.id, series.prefix) =
				($1, $2, assignment.definition->>'id', assignment.definition->>'prefix'))
	FROM assignment`, tenantID, projectID, configRevision, typeID, int64(math.MaxInt64)).
		Scan(&result.Assigned, &result.SeriesID, &result.Prefix, &result.Number, &result.Available)
	return result, err
}

// idempotencyReceiptWriter owns idempotency_keys receipts for legacy commands.
type idempotencyReceiptWriter struct{}

func (idempotencyReceiptWriter) LookupIdempotencyReceiptTx(ctx context.Context, tx *sql.Tx, scope workitemmodel.IdempotencyReceiptScope) (*workitemmodel.StoredIdempotencyReceipt, error) {
	receipt, err := lookupIdempotencyReceipt(ctx, tx, idempotencyReceiptScope{
		tenantID: scope.TenantID, projectID: scope.ProjectID, operation: scope.Operation, key: scope.Key,
		memberID: scope.MemberID, installationID: scope.InstallationID, recordID: scope.RecordID,
	})
	if err != nil || receipt == nil {
		return nil, err
	}
	return &workitemmodel.StoredIdempotencyReceipt{RequestHash: receipt.requestHash, Response: receipt.response}, nil
}

func (idempotencyReceiptWriter) SaveIdempotencyReceiptTx(ctx context.Context, tx *sql.Tx, receipt workitemmodel.IdempotencyReceipt) error {
	scope := idempotencyReceiptScope{
		tenantID: receipt.TenantID, projectID: receipt.ProjectID, operation: receipt.Operation, key: receipt.Key,
		memberID: receipt.MemberID, installationID: receipt.InstallationID, recordID: receipt.RecordID,
	}
	return saveIdempotencyReceipt(ctx, tx, scope, receipt.RequestHash, receipt.Response)
}

// recordAssignmentWriter owns record_assignees and record_role_assignments.
type recordAssignmentWriter struct{}

func (recordAssignmentWriter) ReplaceRecordAssigneesTx(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID string, memberIDs []string) error {
	_, err := tx.ExecContext(ctx, `WITH requested AS MATERIALIZED (
		SELECT member_id FROM unnest($4::text[]) AS assignment(member_id)
	), removed AS (
		DELETE FROM record_assignees current_assignment
		WHERE (current_assignment.tenant_id,current_assignment.project_id,current_assignment.record_id)=($1,$2,$3)
			AND NOT EXISTS (SELECT 1 FROM requested w WHERE w.member_id=current_assignment.member_id)
	)
	INSERT INTO record_assignees (tenant_id, project_id, record_id, member_id)
	SELECT $1, $2, $3, member_id FROM requested WHERE true
	ON CONFLICT (tenant_id, project_id, record_id, member_id) DO NOTHING`,
		tenantID, projectID, recordID, memberIDs)
	return err
}

func (recordAssignmentWriter) ReplaceRecordRoleAssignmentsTx(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID, roleID string, assignments map[string][]string) error {
	var roles, members []string
	for role, ids := range assignments {
		for _, id := range ids {
			roles, members = append(roles, role), append(members, id)
		}
	}
	_, err := tx.ExecContext(ctx, `WITH requested AS MATERIALIZED (
		SELECT role_id, member_id FROM unnest($5::text[], $6::text[]) AS assignment(role_id, member_id)
	), removed AS (
		DELETE FROM record_role_assignments current_assignment
		WHERE (current_assignment.tenant_id,current_assignment.project_id,current_assignment.record_id)=($1,$2,$3)
			AND ($4='' OR current_assignment.role_id=$4)
			AND NOT EXISTS (SELECT 1 FROM requested w
				WHERE (w.role_id,w.member_id)=(current_assignment.role_id,current_assignment.member_id))
	)
	INSERT INTO record_role_assignments (tenant_id, project_id, record_id, role_id, member_id)
	SELECT $1, $2, $3, role_id, member_id FROM requested WHERE true
	ON CONFLICT (tenant_id, project_id, record_id, role_id, member_id) DO NOTHING`,
		tenantID, projectID, recordID, roleID, roles, members)
	return err
}

func (recordAssignmentWriter) RemoveMemberRecordRolesTx(ctx context.Context, tx *sql.Tx, tenantID, projectID, memberID string) ([]workitemmodel.RecordRoleRemoval, error) {
	rows, err := tx.QueryContext(ctx, `WITH removed AS (
		DELETE FROM record_role_assignments WHERE tenant_id = $1 AND project_id = $2 AND member_id = $3
		RETURNING record_id, role_id
	) SELECT record_id, jsonb_agg(role_id ORDER BY role_id) FROM removed GROUP BY record_id ORDER BY record_id`,
		tenantID, projectID, memberID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	changes := make([]workitemmodel.RecordRoleRemoval, 0)
	for rows.Next() {
		var item workitemmodel.RecordRoleRemoval
		var roleIDs []byte
		if err := rows.Scan(&item.RecordID, &roleIDs); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(roleIDs, &item.RoleIDs); err != nil {
			return nil, err
		}
		changes = append(changes, item)
	}
	return changes, rows.Err()
}
