package notification

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"

	"ones.local/backend/internal/authz"
	platformid "ones.local/backend/internal/platform/id"
)

func openNotificationTestDB(t *testing.T) *sql.DB {
	t.Helper()
	dsn := os.Getenv("ONES_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set ONES_TEST_DATABASE_URL to enable Notification PostgreSQL integration tests")
	}
	ctx := t.Context()
	cfg, err := pgx.ParseConfig(dsn)
	mustNotification(t, err)

	admin := stdlib.OpenDB(*cfg.Copy())
	t.Cleanup(func() { _ = admin.Close() })
	id, err := platformid.NewString()
	mustNotification(t, err)
	schema := pgx.Identifier{"ones_notification_" + strings.ReplaceAll(id, "-", "")}.Sanitize()
	execNotification(t, admin, `CREATE SCHEMA `+schema)
	t.Cleanup(func() {
		cleanupCtx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		if _, err := admin.ExecContext(cleanupCtx, `DROP SCHEMA `+schema+` CASCADE`); err != nil {
			t.Errorf("drop isolated notification schema: %v", err)
		}
	})
	if cfg.RuntimeParams == nil {
		cfg.RuntimeParams = make(map[string]string)
	}
	cfg.RuntimeParams["search_path"] = schema + ",extensions,public"
	db := stdlib.OpenDB(*cfg)
	t.Cleanup(func() { _ = db.Close() })

	ddl, err := os.ReadFile(filepath.Join("..", "..", "platform", "schema", "migrations", "0001_baseline.sql"))
	mustNotification(t, err)
	tx, err := db.BeginTx(ctx, nil)
	mustNotification(t, err)
	defer tx.Rollback()
	// The migration lock serializes extension setup for tests sharing the database.
	_, err = tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(49464612282)`)
	mustNotification(t, err)
	_, err = tx.ExecContext(ctx, `CREATE TABLE schema_migrations (
		name text PRIMARY KEY, checksum text NOT NULL, applied_at timestamptz NOT NULL DEFAULT now()
	)`)
	mustNotification(t, err)
	_, err = tx.ExecContext(ctx, string(ddl))
	mustNotification(t, err)
	checksum := sha256.Sum256(ddl)
	_, err = tx.ExecContext(ctx, `INSERT INTO schema_migrations (name,checksum) VALUES ($1,$2)`, "0001_baseline.sql", hex.EncodeToString(checksum[:]))
	mustNotification(t, err)
	mustNotification(t, tx.Commit())
	return db
}

func mustNotification(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func execNotification(t *testing.T, db *sql.DB, query string, args ...any) {
	t.Helper()
	_, err := db.ExecContext(t.Context(), query, args...)
	mustNotification(t, err)
}

func seedNotificationMember(t *testing.T, db *sql.DB, tenant, member string) authz.Subject {
	t.Helper()
	userID, err := platformid.NewString()
	mustNotification(t, err)
	execNotification(t, db, `INSERT INTO users (id,name) VALUES ($1,$2)`, userID, member)
	execNotification(t, db, `INSERT INTO tenant_members (tenant_id,id,user_id,name) VALUES ($1,$2,$3,$2)`, tenant, member, userID)
	subject, err := authz.NewMemberSubject(tenant, member)
	mustNotification(t, err)
	return subject
}
