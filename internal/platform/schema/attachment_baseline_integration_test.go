package schema_test

import (
	"os"
	"testing"

	"ones.local/backend/internal/testworld/pgfixture"
)

func TestMain(m *testing.M) {
	os.Exit(pgfixture.Run(m))
}

func TestAttachmentFilestoreBaselineOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	var binaryColumns, metadataColumns, requiredMetadataColumns int
	err := db.QueryRowContext(ctx, `SELECT
		count(*) FILTER (WHERE column_name = 'content' OR (column_name <> 'sha256' AND data_type = 'bytea')),
		count(*) FILTER (WHERE column_name IN ('external_file_id', 'content_type',
			'upload_expires_at', 'confirmed_at', 'detached_at', 'recycle_at')),
		count(*) FILTER (WHERE column_name IN ('external_file_id', 'content_type',
			'upload_expires_at') AND is_nullable = 'NO')
		FROM information_schema.columns
		WHERE table_schema = current_schema() AND table_name = 'project_attachments'`).
		Scan(&binaryColumns, &metadataColumns, &requiredMetadataColumns)
	if err != nil {
		t.Fatal(err)
	}
	if binaryColumns != 0 || metadataColumns != 6 || requiredMetadataColumns != 3 {
		t.Fatalf("unexpected attachment storage columns: binary body columns %d, filestore metadata %d, required metadata %d",
			binaryColumns, metadataColumns, requiredMetadataColumns)
	}

	var primaryKey, externalIDUnique, activeBindingIndex, dueRecycleIndex bool
	err = db.QueryRowContext(ctx, `SELECT
		COALESCE(bool_or(indisprimary AND pg_get_indexdef(indexrelid) LIKE '% (tenant_id, project_id, id)'), false),
		COALESCE(bool_or(indisunique AND pg_get_indexdef(indexrelid) LIKE '% (external_file_id)'), false),
		COALESCE(bool_or(pg_get_indexdef(indexrelid) LIKE '% (tenant_id, project_id, record_id, field_id) WHERE %'
			AND pg_get_expr(indpred, indrelid) LIKE '%record_id IS NOT NULL%detached_at IS NULL%'), false),
		COALESCE(bool_or(pg_get_indexdef(indexrelid) LIKE '% (recycle_at, tenant_id, project_id, id) WHERE %'
			AND pg_get_expr(indpred, indrelid) LIKE '%recycle_at IS NOT NULL%'), false)
		FROM pg_index WHERE indrelid = 'project_attachments'::regclass`).
		Scan(&primaryKey, &externalIDUnique, &activeBindingIndex, &dueRecycleIndex)
	if err != nil {
		t.Fatal(err)
	}
	if !primaryKey || !externalIDUnique || !activeBindingIndex || !dueRecycleIndex {
		t.Fatalf("unexpected attachment indexes: scoped primary key %t, unique external ID %t, active binding %t, recycle due %t",
			primaryKey, externalIDUnique, activeBindingIndex, dueRecycleIndex)
	}
}
