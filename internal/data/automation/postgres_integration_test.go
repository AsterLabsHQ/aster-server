package automation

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
	platformid "github.com/AsterLabsHQ/aster-server/internal/biz/id"
	platformschema "github.com/AsterLabsHQ/aster-server/internal/data/schema"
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

	mustAutomation(t, platformschema.Migrate(ctx, db))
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
