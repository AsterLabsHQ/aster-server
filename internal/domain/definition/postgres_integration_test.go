package definition_test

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
	"ones.local/backend/internal/domain/definition"
	platformid "ones.local/backend/internal/platform/id"
)

func openDefinitionTestDB(t *testing.T) *sql.DB {
	t.Helper()
	dsn := os.Getenv("ONES_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set ONES_TEST_DATABASE_URL to enable Definition PostgreSQL integration tests")
	}
	ctx := t.Context()
	cfg, err := pgx.ParseConfig(dsn)
	mustDefinition(t, err)
	admin := stdlib.OpenDB(*cfg.Copy())
	t.Cleanup(func() { _ = admin.Close() })

	id, err := platformid.NewString()
	mustDefinition(t, err)
	schema := pgx.Identifier{"ones_definition_" + strings.ReplaceAll(id, "-", "")}.Sanitize()
	execDefinition(t, admin, `CREATE SCHEMA `+schema)
	t.Cleanup(func() {
		cleanCtx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		if _, err := admin.ExecContext(cleanCtx, `DROP SCHEMA `+schema+` CASCADE`); err != nil {
			t.Errorf("drop isolated Definition schema: %v", err)
		}
	})

	if cfg.RuntimeParams == nil {
		cfg.RuntimeParams = make(map[string]string)
	}
	cfg.RuntimeParams["search_path"] = schema + ",extensions,public"
	db := stdlib.OpenDB(*cfg)
	t.Cleanup(func() { _ = db.Close() })

	ddl, err := os.ReadFile(filepath.Join("..", "..", "platform", "schema", "migrations", "0001_baseline.sql"))
	mustDefinition(t, err)
	tx, err := db.BeginTx(ctx, nil)
	mustDefinition(t, err)
	defer tx.Rollback()
	// Other suites share the same advisory lock when setting up extensions.
	_, err = tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(49464612282)`)
	mustDefinition(t, err)
	_, err = tx.ExecContext(ctx, `CREATE TABLE schema_migrations (
		name text PRIMARY KEY, checksum text NOT NULL, applied_at timestamptz NOT NULL DEFAULT now()
	)`)
	mustDefinition(t, err)
	_, err = tx.ExecContext(ctx, string(ddl))
	mustDefinition(t, err)
	checksum := sha256.Sum256(ddl)
	_, err = tx.ExecContext(ctx, `INSERT INTO schema_migrations (name,checksum) VALUES ($1,$2)`, "0001_baseline.sql", hex.EncodeToString(checksum[:]))
	mustDefinition(t, err)
	mustDefinition(t, tx.Commit())
	return db
}

func mustDefinition(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func execDefinition(t *testing.T, db *sql.DB, query string, args ...any) {
	t.Helper()
	_, err := db.ExecContext(t.Context(), query, args...)
	mustDefinition(t, err)
}

func seedDefinitionMember(t *testing.T, db *sql.DB, tenantID, memberID string) definition.Actor {
	t.Helper()
	userID, err := platformid.NewString()
	mustDefinition(t, err)
	execDefinition(t, db, `INSERT INTO users (id,name) VALUES ($1,$2)`, userID, memberID)
	execDefinition(t, db, `INSERT INTO tenant_members (tenant_id,id,user_id,name) VALUES ($1,$2,$3,$2)`, tenantID, memberID, userID)
	subject, err := authz.NewMemberSubject(tenantID, memberID)
	mustDefinition(t, err)
	return definition.Actor{Subject: subject, RequestID: "definition-test"}
}
