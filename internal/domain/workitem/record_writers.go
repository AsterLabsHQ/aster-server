package workitem

import (
	"context"
	"database/sql"
	"encoding/json"
	"math"
	"time"

	"ones.local/backend/internal/authzsql"
	"ones.local/backend/internal/workitemkit"
)

// recordCommandWriter owns records row mutations executed inside the caller's
// write transaction by legacy Store commands and cross-domain collaborators.
type recordCommandWriter struct{}

func (recordCommandWriter) CreateRecordTx(ctx context.Context, tx *sql.Tx, row workitemkit.CreateRecordRow) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO records
		(tenant_id, project_id, id, type_id, title, status, attributes, config_revision,
		 planned_start_date, planned_due_date, estimate_minutes, flow_key, created_by_member_id, business_line_id, business_line_space_id, inactive_role_ids,
		 number_series_id, record_number)
		VALUES ($1, $2, $3::uuid, $4, $5, $6, $7, $8, NULLIF($9, '')::date, NULLIF($10, '')::date, $11, $12,
			NULLIF($13, ''), NULLIF($14, ''), NULLIF($15, ''), $16, NULLIF($17, ''), $18)`,
		row.TenantID, row.ProjectID, row.ID, row.TypeID, row.Title, row.Status, row.Attributes, row.ConfigRevision,
		row.PlannedStartDate, row.PlannedDueDate, row.EstimateMinutes, row.FlowKey, row.CreatedByMemberID, row.BusinessLineID, row.BusinessLineSpaceID, row.InactiveRoleIDs,
		row.NumberSeriesID, row.RecordNumber)
	return err
}

func (recordCommandWriter) UpdateRecordTx(ctx context.Context, tx *sql.Tx, row workitemkit.UpdateRecordRow) (int64, error) {
	var revision int64
	err := tx.QueryRowContext(ctx, `UPDATE records SET status = $4, title = $5, attributes = $6, revision = revision + 1,
		planned_start_date = NULLIF($8, '')::date, planned_due_date = NULLIF($9, '')::date, estimate_minutes = $10,
		business_line_id = CASE WHEN $11 THEN NULLIF($12, '') ELSE business_line_id END,
		business_line_space_id = CASE WHEN $11 THEN NULLIF($13, '') ELSE business_line_space_id END,
		inactive_role_ids = CASE WHEN $14 THEN $15::jsonb ELSE inactive_role_ids END, archived_at = $16
		WHERE tenant_id = $1 AND project_id = $2 AND id = $3 AND revision = $7 RETURNING revision`,
		row.TenantID, row.ProjectID, row.RecordID, row.Status, row.Title, row.Attributes, row.Revision,
		row.PlannedStartDate, row.PlannedDueDate, row.EstimateMinutes, row.BusinessLineChanged, row.BusinessLineID, row.BusinessLineSpaceID, row.RoleAppearanceChanged, row.InactiveRoleIDs,
		row.ArchivedAt).Scan(&revision)
	return revision, err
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

func (recordCommandWriter) TouchRecordRevisionTx(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID string) error {
	_, err := tx.ExecContext(ctx, `UPDATE records SET revision=revision+1 WHERE (tenant_id,project_id,id)=($1,$2,$3)`,
		tenantID, projectID, recordID)
	return err
}

func (recordCommandWriter) UpdateActiveRecordAttributesTx(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID, attributes string, revision int64) (int64, error) {
	var next int64
	err := tx.QueryRowContext(ctx, `UPDATE records SET attributes=$4, revision=revision+1
		WHERE (tenant_id,project_id,id,revision)=($1,$2,$3,$5) AND archived_at IS NULL AND deleted_at IS NULL
		RETURNING revision`, tenantID, projectID, recordID, attributes, revision).Scan(&next)
	return next, err
}

func (recordCommandWriter) UpdateRecordNodeOutcomeTx(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID, status, attributes string, revision int64) (int64, error) {
	var next int64
	err := tx.QueryRowContext(ctx, `UPDATE records SET status = $4, attributes = $5, revision = revision + 1
		WHERE tenant_id = $1 AND project_id = $2 AND id = $3 AND revision = $6 AND archived_at IS NULL RETURNING revision`,
		tenantID, projectID, recordID, status, attributes, revision).Scan(&next)
	return next, err
}

func (recordCommandWriter) UpdateDeliverableNodeStatusTx(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID, status string, revision int64, workflowID string) (int64, error) {
	var next int64
	err := tx.QueryRowContext(ctx, `UPDATE records r SET status=$4, revision=revision+1
		WHERE (r.tenant_id,r.project_id,r.id)=($1,$2,$3) AND (r.revision,r.flow_key)=($5,$6) AND `+
		authzsql.RecordLifecycle(authzsql.Table("r"), authzsql.Active)+` RETURNING r.revision`,
		tenantID, projectID, recordID, status, revision, workflowID).
		Scan(&next)
	return next, err
}

// recordLifecycleWriter owns archive, soft-delete, and recovery mutations.
type recordLifecycleWriter struct{}

func (recordLifecycleWriter) SetRecordArchivedAtTx(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID string, archivedAt *time.Time, revision int64) (int64, error) {
	var next int64
	err := tx.QueryRowContext(ctx, `UPDATE records SET archived_at = $4, revision = revision + 1
		WHERE tenant_id = $1 AND project_id = $2 AND id = $3 AND revision = $5 RETURNING revision`,
		tenantID, projectID, recordID, archivedAt, revision).Scan(&next)
	return next, err
}

func (recordLifecycleWriter) MarkRecordDeletedTx(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID string, revision int64, memberID string) (int64, time.Time, error) {
	var next int64
	var deletedAt time.Time
	err := tx.QueryRowContext(ctx, `UPDATE records
		SET deleted_at=clock_timestamp(),deleted_by_member_id=$5,revision=revision+1
		WHERE (tenant_id,project_id,id,revision)=($1,$2,$3,$4) AND deleted_at IS NULL
		RETURNING revision,deleted_at`, tenantID, projectID, recordID, revision, memberID).
		Scan(&next, &deletedAt)
	return next, deletedAt, err
}

func (recordLifecycleWriter) MarkRecordRecoveredTx(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID string, revision int64) (int64, error) {
	var next int64
	err := tx.QueryRowContext(ctx, `UPDATE records
		SET deleted_at=NULL,deleted_by_member_id=NULL,revision=revision+1,recovered_revision=revision+1
		WHERE (tenant_id,project_id,id,revision)=($1,$2,$3,$4) AND deleted_at IS NOT NULL RETURNING revision`,
		tenantID, projectID, recordID, revision).Scan(&next)
	return next, err
}

// recordNumberingWriter owns project_record_number_series counter issuance.
type recordNumberingWriter struct{}

func (recordNumberingWriter) IssueRecordNumberTx(ctx context.Context, tx *sql.Tx, tenantID, projectID string, configRevision int64, typeID string) (workitemkit.RecordNumberIssue, error) {
	var result workitemkit.RecordNumberIssue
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

func (idempotencyReceiptWriter) LookupIdempotencyReceiptTx(ctx context.Context, tx *sql.Tx, scope workitemkit.IdempotencyReceiptScope) (*workitemkit.StoredIdempotencyReceipt, error) {
	receipt, err := lookupIdempotencyReceipt(ctx, tx, idempotencyReceiptScope{
		tenantID: scope.TenantID, projectID: scope.ProjectID, operation: scope.Operation, key: scope.Key,
		memberID: scope.MemberID, installationID: scope.InstallationID, recordID: scope.RecordID,
	})
	if err != nil || receipt == nil {
		return nil, err
	}
	return &workitemkit.StoredIdempotencyReceipt{RequestHash: receipt.requestHash, Response: receipt.response}, nil
}

func (idempotencyReceiptWriter) SaveIdempotencyReceiptTx(ctx context.Context, tx *sql.Tx, receipt workitemkit.IdempotencyReceipt) error {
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

func (recordAssignmentWriter) RemoveMemberRecordRolesTx(ctx context.Context, tx *sql.Tx, tenantID, projectID, memberID string) ([]workitemkit.RecordRoleRemoval, error) {
	rows, err := tx.QueryContext(ctx, `WITH removed AS (
		DELETE FROM record_role_assignments WHERE tenant_id = $1 AND project_id = $2 AND member_id = $3
		RETURNING record_id, role_id
	) SELECT record_id, jsonb_agg(role_id ORDER BY role_id) FROM removed GROUP BY record_id ORDER BY record_id`,
		tenantID, projectID, memberID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	changes := make([]workitemkit.RecordRoleRemoval, 0)
	for rows.Next() {
		var item workitemkit.RecordRoleRemoval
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
