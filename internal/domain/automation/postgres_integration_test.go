package automation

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

func openAutomationTestDB(t *testing.T) *sql.DB {
	t.Helper()
	dsn := os.Getenv("ONES_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set ONES_TEST_DATABASE_URL to enable Automation PostgreSQL integration tests")
	}
	ctx := t.Context()
	cfg, err := pgx.ParseConfig(dsn)
	mustAutomation(t, err)

	admin := stdlib.OpenDB(*cfg.Copy())
	t.Cleanup(func() { _ = admin.Close() })
	id, err := platformid.NewString()
	mustAutomation(t, err)
	schema := pgx.Identifier{"ones_automation_" + strings.ReplaceAll(id, "-", "")}.Sanitize()
	execAutomation(t, admin, `CREATE SCHEMA `+schema)
	t.Cleanup(func() {
		cleanupCtx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		if _, err := admin.ExecContext(cleanupCtx, `DROP SCHEMA `+schema+` CASCADE`); err != nil {
			t.Errorf("drop isolated automation schema: %v", err)
		}
	})
	if cfg.RuntimeParams == nil {
		cfg.RuntimeParams = make(map[string]string)
	}
	cfg.RuntimeParams["search_path"] = schema + ",extensions,public"
	db := stdlib.OpenDB(*cfg)
	t.Cleanup(func() { _ = db.Close() })

	ddl, err := os.ReadFile(filepath.Join("..", "..", "platform", "schema", "migrations", "0001_baseline.sql"))
	mustAutomation(t, err)
	tx, err := db.BeginTx(ctx, nil)
	mustAutomation(t, err)
	defer tx.Rollback()
	// The migration lock serializes extension setup for tests sharing the database.
	_, err = tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(49464612282)`)
	mustAutomation(t, err)
	_, err = tx.ExecContext(ctx, `CREATE TABLE schema_migrations (
		name text PRIMARY KEY, checksum text NOT NULL, applied_at timestamptz NOT NULL DEFAULT now()
	)`)
	mustAutomation(t, err)
	_, err = tx.ExecContext(ctx, string(ddl))
	mustAutomation(t, err)
	checksum := sha256.Sum256(ddl)
	_, err = tx.ExecContext(ctx, `INSERT INTO schema_migrations (name,checksum) VALUES ($1,$2)`, "0001_baseline.sql", hex.EncodeToString(checksum[:]))
	mustAutomation(t, err)
	mustAutomation(t, tx.Commit())
	return db
}

func mustAutomation(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func execAutomation(t *testing.T, db *sql.DB, query string, args ...any) {
	t.Helper()
	_, err := db.ExecContext(t.Context(), query, args...)
	mustAutomation(t, err)
}

func seedAutomationMember(t *testing.T, db *sql.DB, tenant, member string) authz.Subject {
	t.Helper()
	userID, err := platformid.NewString()
	mustAutomation(t, err)
	execAutomation(t, db, `INSERT INTO users (id,name) VALUES ($1,$2)`, userID, member)
	execAutomation(t, db, `INSERT INTO tenant_members (tenant_id,id,user_id,name) VALUES ($1,$2,$3,$2)`, tenant, member, userID)
	subject, err := authz.NewMemberSubject(tenant, member)
	mustAutomation(t, err)
	return subject
}
