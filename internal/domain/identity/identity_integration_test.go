package identity_test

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
	"ones.local/backend/internal/platform/errs"
	platformid "ones.local/backend/internal/platform/id"
)

func openIdentityTestDB(t *testing.T, ctx context.Context, tracers ...pgx.QueryTracer) *sql.DB {
	t.Helper()
	dsn := os.Getenv("ONES_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set ONES_TEST_DATABASE_URL to enable Identity PostgreSQL integration tests")
	}
	cfg, err := pgx.ParseConfig(dsn)
	mustIdentity(t, err)
	admin := stdlib.OpenDB(*cfg.Copy())
	t.Cleanup(func() { _ = admin.Close() })

	id, err := platformid.NewString()
	mustIdentity(t, err)
	schema := pgx.Identifier{"ones_identity_" + strings.ReplaceAll(id, "-", "")}.Sanitize()
	execIdentity(t, ctx, admin, `CREATE SCHEMA `+schema)
	t.Cleanup(func() {
		cleanupCtx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		if _, err := admin.ExecContext(cleanupCtx, `DROP SCHEMA `+schema+` CASCADE`); err != nil {
			t.Errorf("drop isolated Identity schema: %v", err)
		}
	})

	scoped := cfg.Copy()
	if len(tracers) != 0 {
		scoped.Tracer = tracers[0]
	}
	if scoped.RuntimeParams == nil {
		scoped.RuntimeParams = make(map[string]string)
	}
	scoped.RuntimeParams["search_path"] = schema + ",extensions,public"
	db := stdlib.OpenDB(*scoped)
	t.Cleanup(func() { _ = db.Close() })

	ddl, err := os.ReadFile(filepath.Join("..", "..", "platform", "schema", "migrations", "0001_baseline.sql"))
	mustIdentity(t, err)
	tx, err := db.BeginTx(ctx, nil)
	mustIdentity(t, err)
	defer tx.Rollback()
	// Match the schema migration's serialization when tests share the extension.
	_, err = tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(49464612282)`)
	mustIdentity(t, err)
	_, err = tx.ExecContext(ctx, `CREATE TABLE schema_migrations (
		name text PRIMARY KEY, checksum text NOT NULL, applied_at timestamptz NOT NULL DEFAULT now()
	)`)
	mustIdentity(t, err)
	_, err = tx.ExecContext(ctx, string(ddl))
	mustIdentity(t, err)
	checksum := sha256.Sum256(ddl)
	_, err = tx.ExecContext(ctx, `INSERT INTO schema_migrations (name,checksum) VALUES ($1,$2)`, "0001_baseline.sql", hex.EncodeToString(checksum[:]))
	mustIdentity(t, err)
	mustIdentity(t, tx.Commit())
	return db
}

func mustIdentity(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func execIdentity(t *testing.T, ctx context.Context, db *sql.DB, query string, args ...any) {
	t.Helper()
	_, err := db.ExecContext(ctx, query, args...)
	mustIdentity(t, err)
}

func requireIdentityError(t *testing.T, err error, status int, code string) {
	t.Helper()
	got, ok := errs.As(err)
	if !ok || got.Status != status || got.Code != code {
		t.Fatalf("got error %v, want %d %s", err, status, code)
	}
}

func seedIdentityTenant(t *testing.T, ctx context.Context, db *sql.DB, id string) {
	t.Helper()
	execIdentity(t, ctx, db, `INSERT INTO tenants (id, slug, name) VALUES ($1,$1,$1)`, id)
}

func seedIdentityMember(t *testing.T, ctx context.Context, db *sql.DB, tenantID, memberID string, admin bool) authz.Subject {
	t.Helper()
	userID, err := platformid.NewString()
	mustIdentity(t, err)
	execIdentity(t, ctx, db, `INSERT INTO users (id,name) VALUES ($1::uuid,$2)`, userID, memberID)
	execIdentity(t, ctx, db, `INSERT INTO tenant_members (tenant_id,id,user_id,name) VALUES ($1,$2,$3::uuid,$2)`, tenantID, memberID, userID)
	if admin {
		execIdentity(t, ctx, db, `INSERT INTO tenant_admins (tenant_id,member_id) VALUES ($1,$2)`, tenantID, memberID)
	}
	subject, err := authz.NewMemberSubject(tenantID, memberID)
	mustIdentity(t, err)
	return subject
}
