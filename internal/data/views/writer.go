package views

import (
	"context"
	"database/sql"
	"errors"

	viewstx "github.com/AsterLabsHQ/aster-server/internal/data/tx/views"
)

type viewsWriter struct{}

// Writer returns the transaction-bound viewstx.Writer implementation that
// handles definition-publication writes to project_views and
// project_type_detail_chart_ids in the caller's transaction.
func Writer() viewstx.Writer {
	return viewsWriter{}
}

func (viewsWriter) PersistProjectDetailMetricChartIDs(ctx context.Context, tx *sql.Tx, tenantID, projectID string, entries []DetailMetricChartIDEntry) error {
	if len(entries) == 0 {
		return nil
	}
	types := make([]string, len(entries))
	keys := make([]string, len(entries))
	ids := make([]string, len(entries))
	for i, entry := range entries {
		types[i], keys[i], ids[i] = entry.TypeID, entry.ChartKey, entry.ID
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO project_type_detail_chart_ids (tenant_id,project_id,type_id,chart_key,id)
		SELECT $1,$2,chart.type_id,chart.chart_key,chart.id
		FROM unnest($3::text[],$4::text[],$5::uuid[]) AS chart(type_id,chart_key,id)
		ON CONFLICT (tenant_id,project_id,type_id,chart_key) DO NOTHING`,
		tenantID, projectID, types, keys, ids)
	return err
}

func (viewsWriter) InsertSharedProjectView(ctx context.Context, tx *sql.Tx, tenantID, projectID, viewID, actorMemberID, settingsJSON string) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO project_views (tenant_id,project_id,id,created_by_member_id,visibility,revision,settings)
		VALUES ($1,$2,$3,$4,'shared',1,$5)`,
		tenantID, projectID, viewID, actorMemberID, settingsJSON)
	return err
}

func (viewsWriter) UpdateSharedProjectView(ctx context.Context, tx *sql.Tx, tenantID, projectID, viewID, settingsJSON string, revision int64) error {
	_, err := tx.ExecContext(ctx, `UPDATE project_views SET settings=$4, revision=$5,
		search_metadata_changed_at=CASE WHEN settings->>'name' IS DISTINCT FROM $4::jsonb->>'name'
			THEN `+searchMetadataChangeClockSQL+` ELSE search_metadata_changed_at END
		WHERE (tenant_id,project_id,id)=($1,$2,$3)`,
		tenantID, projectID, viewID, settingsJSON, revision)
	return err
}

func (viewsWriter) MarkProjectViewDeleted(ctx context.Context, tx *sql.Tx, tenantID, projectID, viewID, actorMemberID string, expectedRevision int64) (int64, error) {
	var nextRevision int64
	err := tx.QueryRowContext(ctx, `UPDATE project_views SET deleted_at=clock_timestamp(),deleted_by_member_id=$5,revision=revision+1,
		search_metadata_changed_at=`+searchMetadataChangeClockSQL+`
		WHERE (tenant_id,project_id,id,revision)=($1,$2,$3,$4) AND deleted_at IS NULL RETURNING revision`,
		tenantID, projectID, viewID, expectedRevision, actorMemberID).Scan(&nextRevision)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, conflict("stale_view_revision", "视图已更改，请刷新后重试")
	}
	return nextRevision, err
}

// The catalog clock never moves backward, including when creation uses a later timestamp.
const searchMetadataChangeClockSQL = `GREATEST(statement_timestamp(), search_metadata_changed_at, created_at)`
