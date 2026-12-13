package identity_test

import (
	"context"
	"database/sql"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	platformid "github.com/AsterLabsHQ/aster-server/internal/biz/id"
	platformschema "github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld/identityfixture"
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

	mustIdentity(t, platformschema.Migrate(ctx, db))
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
		mustIdentity(t, identityfixture.BootstrapTenantAdmin(ctx, db, tenantID, memberID))
	}
	subject, err := authz.NewMemberSubject(tenantID, memberID)
	mustIdentity(t, err)
	return subject
}

func seedPersonalTestAccount(t *testing.T, ctx context.Context, db *sql.DB, name, nickname string) uuid.UUID {
	t.Helper()
	userID, err := platformid.NewUUIDv7()
	mustIdentity(t, err)
	execIdentity(t, ctx, db, `INSERT INTO users (id,name,nickname) VALUES ($1,$2,NULLIF($3,''))`, userID, name, nickname)
	return userID
}

func attachPersonalTestMember(t *testing.T, ctx context.Context, db *sql.DB, tenantID string, userID uuid.UUID) string {
	t.Helper()
	memberID, err := platformid.NewString()
	mustIdentity(t, err)
	execIdentity(t, ctx, db, `INSERT INTO tenant_members (tenant_id,id,user_id) VALUES ($1,$2,$3)`, tenantID, memberID, userID)
	return memberID
}
