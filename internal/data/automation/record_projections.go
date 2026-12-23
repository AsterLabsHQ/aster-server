package automation

import (
	"context"
	"database/sql"

	automationtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/automation"
)

type dateProjectionWriter struct{}

// Writer exposes the automation date projection commands.
func Writer() automationtx.Writer { return dateProjectionWriter{} }

// RefreshRecordDatesTx replaces the date-field projection after a work-item
// mutation. The mutation already holds the row locks of the work items.
func (writer dateProjectionWriter) RefreshRecordDatesTx(ctx context.Context, tx *sql.Tx, tenantID, projectID string, recordIDs ...string) error {
	if _, err := tx.ExecContext(ctx, `DELETE FROM automation_record_date_values
		WHERE (tenant_id, project_id) = ($1, $2) AND record_id = ANY($3::uuid[])`, tenantID, projectID, recordIDs); err != nil {
		return err
	}
	return writer.InsertRecordDatesTx(ctx, tx, tenantID, projectID, recordIDs...)
}

// InsertRecordDatesTx builds the initial projection for newly inserted items.
func (dateProjectionWriter) InsertRecordDatesTx(ctx context.Context, tx *sql.Tx, tenantID, projectID string, recordIDs ...string) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO automation_record_date_values
		(tenant_id, project_id, type_id, record_id, field_id, value_date)
		SELECT r.tenant_id, r.project_id, r.type_id, r.id, dates.field_id, dates.value_date
		FROM records r CROSS JOIN LATERAL automation_extract_iso_date_attributes(r.attributes) dates
		WHERE (r.tenant_id, r.project_id) = ($1, $2) AND r.id = ANY($3::uuid[])
		  AND r.archived_at IS NULL AND r.deleted_at IS NULL AND r.attributes <> '{}'::jsonb`,
		tenantID, projectID, recordIDs)
	return err
}

// RefreshPlanNodeDatesTx projects the newest plan revision. The record lock
// also orders projection refreshes when a plan writer holds an older revision.
func (dateProjectionWriter) RefreshPlanNodeDatesTx(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID string, revision int64) error {
	var locked int
	if err := tx.QueryRowContext(ctx, `SELECT 1 FROM records
		WHERE (tenant_id, project_id, id) = ($1, $2, $3) FOR NO KEY UPDATE`,
		tenantID, projectID, recordID).Scan(&locked); err != nil {
		return err
	}
	var newer bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS (
		SELECT 1 FROM record_plan_revisions
		WHERE (tenant_id, project_id, record_id) = ($1, $2, $3) AND revision > $4
	)`, tenantID, projectID, recordID, revision).Scan(&newer); err != nil || newer {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM automation_record_node_dates
		WHERE (tenant_id, project_id, record_id) = ($1, $2, $3)`, tenantID, projectID, recordID); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO automation_record_node_dates
		(tenant_id, project_id, record_id, plan_revision, flow_config_revision, flow_key, node_id, start_date, due_date)
		SELECT p.tenant_id, p.project_id, p.record_id, p.revision, p.flow_config_revision, p.flow_key,
			dates.node_id, dates.start_date, dates.due_date
		FROM record_plan_revisions p CROSS JOIN LATERAL automation_extract_node_plan_dates(p.node_schedules) dates
		WHERE (p.tenant_id, p.project_id, p.record_id, p.revision) = ($1, $2, $3, $4)
		  AND p.flow_config_revision > 0 AND p.flow_key COLLATE "C" ~ '^[A-Za-z0-9_.-]{1,128}$'`,
		tenantID, projectID, recordID, revision)
	return err
}
