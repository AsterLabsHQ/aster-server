package schema_test

import (
	"os"
	"testing"

	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
)

func TestMain(m *testing.M) {
	os.Exit(pgfixture.Run(m))
}

func TestAttachmentFilestoreBaselineOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	var tables, binaries, keys int
	err := db.QueryRowContext(ctx, `SELECT
		count(DISTINCT table_name),
		count(*) FILTER (WHERE data_type='bytea' AND column_name<>'sha256'),
		count(*) FILTER (WHERE column_name='object_key' AND is_nullable='NO')
		FROM information_schema.columns WHERE table_schema=current_schema()
		AND table_name IN ('file_uploads','file_quotas','file_objects','record_file_bindings')`).
		Scan(&tables, &binaries, &keys)
	if err != nil || tables != 4 || binaries != 0 || keys != 1 {
		t.Fatalf("upload tables=%d binary columns=%d required keys=%d: %v", tables, binaries, keys, err)
	}
	var valid bool
	err = db.QueryRowContext(ctx, `SELECT to_regclass('project_attachments') IS NULL
		AND to_regclass('file_uploads_gc') IS NOT NULL
		AND to_regclass('record_files_by_field') IS NOT NULL
		AND EXISTS (SELECT FROM pg_constraint WHERE conrelid='record_file_bindings'::regclass
			AND confrelid='file_objects'::regclass AND array_length(conkey,1)=4)`).Scan(&valid)
	if err != nil || !valid {
		t.Fatalf("unexpected binding or cleanup schema: %v", err)
	}
}
