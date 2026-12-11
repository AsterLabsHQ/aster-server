package schema_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"

	"ones.local/backend/internal/platform/schema"
	"ones.local/backend/internal/testworld/pgfixture"
)

func TestMain(m *testing.M) {
	os.Exit(pgfixture.Run(m))
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func TestAttachmentFilestoreMigrationPreservesLegacyBodiesAndRetriesOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	identifier := pgx.Identifier{"ones_file_upgrade_" + strings.ReplaceAll(uuid.NewString(), "-", "")}.Sanitize()
	_, err := db.ExecContext(ctx, "CREATE SCHEMA "+identifier)
	must(t, err)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		_, err := db.ExecContext(ctx, "DROP SCHEMA "+identifier+" CASCADE")
		must(t, err)
	})
	config := pgfixture.ConnectionConfig(t, db)
	config.RuntimeParams["search_path"] = identifier
	legacy := stdlib.OpenDB(*config)
	t.Cleanup(func() { must(t, legacy.Close()) })
	migrationSQL := func(name string) []byte {
		t.Helper()
		body, err := os.ReadFile("migrations/" + name)
		must(t, err)
		return body
	}
	_, err = legacy.ExecContext(ctx, `CREATE TABLE schema_migrations (
		name text PRIMARY KEY, checksum text NOT NULL, applied_at timestamptz NOT NULL DEFAULT now()
	)`)
	must(t, err)
	for _, name := range []string{"0001_baseline.sql", "0002_event_stream.sql", "0003_jobs_runtime.sql"} {
		migration := migrationSQL(name)
		_, err := legacy.ExecContext(ctx, string(migration))
		must(t, err)
		_, err = legacy.ExecContext(ctx, `INSERT INTO schema_migrations (name, checksum) VALUES ($1, $2)`,
			name, fmt.Sprintf("%x", sha256.Sum256(migration)))
		must(t, err)
	}
	must(t, schema.SeedDemo(ctx, legacy))
	const boundRecordID = "019b76da-a800-7e34-a779-9aa59db4f3b1"
	const recycledRecordID = "019b76da-a800-7943-939f-c3f841111e4d"
	_, err = legacy.ExecContext(ctx, `UPDATE records SET attributes = attributes || '{"retired-attachments":["a-bound"]}'
		WHERE (tenant_id, project_id, id) = ($1, $2, $3)`, schema.DemoTenantID, schema.DemoProjectID, boundRecordID)
	must(t, err)
	_, err = legacy.ExecContext(ctx, `UPDATE records SET attributes = attributes || '{"attachments":["d-recycled"]}',
		deleted_at = statement_timestamp(), deleted_by_member_id = $4
		WHERE (tenant_id, project_id, id) = ($1, $2, $3)`, schema.DemoTenantID, schema.DemoProjectID, recycledRecordID, schema.DemoMemberID)
	must(t, err)
	uploadedAt := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	expiresAt := uploadedAt.Add(24 * time.Hour)
	items := []struct {
		id       string
		body     string
		recordID string
		fieldID  string
		detached bool
	}{
		{"a-bound", "bound file body", boundRecordID, "retired-attachments", false},
		{"b-pending", "pending file body", "", "", false},
		{"c-detached", "detached file body", boundRecordID, "retired-attachments", true},
		{"d-recycled", "recycled record's file body", recycledRecordID, "attachments", false},
	}
	for _, item := range items {
		body := []byte(item.body)
		digest := sha256.Sum256(body)
		_, err := legacy.ExecContext(ctx, `INSERT INTO project_attachments
			(tenant_id, project_id, id, file_name, size_bytes, sha256, content,
				uploader_member_id, uploaded_at, expires_at, record_id, field_id)
			VALUES ($1, $2, $3, $3 || '.txt', $4, $5, $6, $7, $8, $9, NULLIF($10, '')::uuid, NULLIF($11, ''))`,
			schema.DemoTenantID, schema.DemoProjectID, item.id, len(item.body), digest[:],
			body, schema.DemoMemberID, uploadedAt, expiresAt, item.recordID, item.fieldID)
		must(t, err)
	}
	assertLegacyBodyPreserved := func() {
		t.Helper()
		var count int
		must(t, legacy.QueryRowContext(ctx, `SELECT count(*) FROM schema_migrations`).Scan(&count))
		if count != 3 {
			t.Fatalf("legacy ledger count = %d, want 3 after failed upgrade", count)
		}
		var body []byte
		must(t, legacy.QueryRowContext(ctx, `SELECT content FROM project_attachments WHERE id = 'a-bound'`).Scan(&body))
		if string(body) != "bound file body" {
			t.Fatalf("legacy attachment body = %q, want unchanged", body)
		}
	}
	tx, err := legacy.BeginTx(ctx, nil)
	must(t, err)
	defer tx.Rollback()
	_, err = tx.ExecContext(ctx, string(migrationSQL("0004_attachment_metadata.sql")))
	must(t, err)
	if _, err := tx.ExecContext(ctx, string(migrationSQL("0005_attachment_filestore.sql"))); err == nil ||
		!strings.Contains(err.Error(), "require verified external storage") {
		t.Fatalf("schema-only attachment upgrade error = %v, want verification failure", err)
	}
	must(t, tx.Rollback())
	assertLegacyBodyPreserved()
	if err := schema.Migrate(ctx, legacy); err == nil || !strings.Contains(err.Error(), "require a configured external attachment store") {
		t.Fatalf("upgrade without attachment store error = %v, want explicit configuration failure", err)
	}
	assertLegacyBodyPreserved()
	if err := schema.CheckRuntimeSchema(ctx, legacy); !errors.Is(err, schema.RuntimeSchemaBehind) {
		t.Fatalf("pre-migration schema readiness = %v, want behind", err)
	}

	type object struct {
		metadata schema.LegacyAttachment
		body     []byte
	}
	objects := make(map[string]object)
	reused := 0
	failPending := true
	storageFailure := errors.New("storage verification unavailable")
	importAttachment := func(_ context.Context, metadata schema.LegacyAttachment, reader io.Reader) error {
		body, err := io.ReadAll(reader)
		if err != nil {
			return err
		}
		if metadata.SizeBytes != int64(len(body)) || metadata.SHA256 != fmt.Sprintf("%x", sha256.Sum256(body)) ||
			metadata.ContentType != "application/octet-stream" {
			return errors.New("invalid object metadata")
		}
		if failPending && string(body) == "pending file body" {
			return storageFailure
		}
		if previous, exists := objects[metadata.Key]; exists {
			if previous.metadata != metadata || !bytes.Equal(previous.body, body) {
				return errors.New("retry attempted to overwrite existing object")
			}
			reused++
			return nil
		}
		objects[metadata.Key] = object{metadata: metadata, body: body}
		return nil
	}
	if err := schema.MigrateWithAttachmentStore(ctx, legacy, importAttachment); !errors.Is(err, storageFailure) {
		t.Fatalf("interrupted attachment upgrade error = %v, want storage failure", err)
	}
	assertLegacyBodyPreserved()
	if len(objects) != 1 {
		t.Fatalf("external objects after interrupted migration = %d, want 1 verified copy", len(objects))
	}
	failPending = false
	must(t, schema.MigrateWithAttachmentStore(ctx, legacy, importAttachment))
	must(t, schema.MigrateWithAttachmentStore(ctx, legacy, importAttachment))
	must(t, schema.CheckRuntimeSchema(ctx, legacy))
	if len(objects) != len(items) || reused != 1 {
		t.Fatalf("external retry state = %d objects and %d reused, want %d and 1", len(objects), reused, len(items))
	}
	var bodyColumnCount int
	must(t, legacy.QueryRowContext(ctx, `SELECT count(*) FROM information_schema.columns
		WHERE table_schema = current_schema() AND table_name = 'project_attachments' AND column_name = 'content'`).Scan(&bodyColumnCount))
	if bodyColumnCount != 0 {
		t.Fatal("migration retained the PostgreSQL attachment body column")
	}
	for _, item := range items {
		var key, contentType, fileName, uploader string
		var confirmed, uploadExpiry, storedExpiry time.Time
		var recordID, fieldID sql.NullString
		var detached, recycle sql.NullTime
		must(t, legacy.QueryRowContext(ctx, `SELECT external_file_id, content_type, file_name, uploader_member_id, confirmed_at,
			upload_expires_at, expires_at, record_id, field_id, detached_at, recycle_at FROM project_attachments WHERE id = $1`, item.id).
			Scan(&key, &contentType, &fileName, &uploader, &confirmed, &uploadExpiry, &storedExpiry, &recordID, &fieldID, &detached, &recycle))
		stored := objects[key]
		if stored.metadata.Key == "" || string(stored.body) != item.body || contentType != stored.metadata.ContentType ||
			fileName != item.id+".txt" || uploader != schema.DemoMemberID || !confirmed.Equal(uploadedAt) ||
			!storedExpiry.Equal(expiresAt) || !uploadExpiry.Equal(expiresAt) {
			t.Fatalf("attachment %s did not retain its metadata or external object", item.id)
		}
		if recordID.String != item.recordID || recordID.Valid != (item.recordID != "") ||
			fieldID.String != item.fieldID || fieldID.Valid != (item.fieldID != "") {
			t.Fatalf("attachment %s lost its original field binding", item.id)
		}
		switch {
		case item.detached:
			if !detached.Valid || !recycle.Valid || !recycle.Time.Equal(detached.Time.Add(time.Minute)) {
				t.Fatalf("removed attachment %s did not receive its recycling deadline", item.id)
			}
		case item.recordID == "":
			if detached.Valid || !recycle.Valid || !recycle.Time.Equal(expiresAt) {
				t.Fatalf("unbound attachment %s did not retain its original expiry", item.id)
			}
		default:
			if detached.Valid || recycle.Valid {
				t.Fatalf("attachment %s still referenced by its field was marked for recycling", item.id)
			}
		}
	}
}
