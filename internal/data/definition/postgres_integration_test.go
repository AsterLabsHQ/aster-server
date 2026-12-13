package definition_test

import (
	"context"
	"database/sql"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	definitionbiz "github.com/AsterLabsHQ/aster-server/internal/biz/definition"
	platformid "github.com/AsterLabsHQ/aster-server/internal/biz/id"
	platformschema "github.com/AsterLabsHQ/aster-server/internal/data/schema"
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

	mustDefinition(t, platformschema.Migrate(ctx, db))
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

func seedDefinitionMember(t *testing.T, db *sql.DB, tenantID, memberID string) definitionbiz.Actor {
	t.Helper()
	userID, err := platformid.NewString()
	mustDefinition(t, err)
	execDefinition(t, db, `INSERT INTO users (id,name) VALUES ($1,$2)`, userID, memberID)
	execDefinition(t, db, `INSERT INTO tenant_members (tenant_id,id,user_id,name) VALUES ($1,$2,$3,$2)`, tenantID, memberID, userID)
	subject, err := authz.NewMemberSubject(tenantID, memberID)
	mustDefinition(t, err)
	return definitionbiz.Actor{Subject: subject, RequestID: "definition-test"}
}
