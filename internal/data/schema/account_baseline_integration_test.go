package schema_test

import (
	"errors"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
)

func TestAccountScopeConstraintsOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	_, err := db.ExecContext(ctx, `INSERT INTO tenants (id,name,slug)
		VALUES ('scope-other','Other','scope-other'), ('scope-third','Third','scope-third')`)
	if err != nil {
		t.Fatal(err)
	}
	var userID string
	err = db.QueryRowContext(ctx, `SELECT user_id FROM tenant_members WHERE (tenant_id,id)=($1,$2)`,
		schema.DemoTenantID, schema.DemoMemberID).Scan(&userID)
	if err != nil {
		t.Fatal(err)
	}

	ready := make(chan struct{})
	results := make(chan error, 2)
	for _, tenant := range []string{"scope-other", "scope-third"} {
		go func() {
			<-ready
			_, err := db.ExecContext(ctx, `INSERT INTO tenant_members (tenant_id,id,user_id) VALUES ($1,'second',$2)`, tenant, userID)
			results <- err
		}()
	}
	close(ready)
	for range 2 {
		requireAccountSQLState(t, <-results, "23514")
	}
	_, err = db.ExecContext(ctx, `UPDATE users SET managed_by_tenant_id=NULL WHERE id=$1`, userID)
	requireAccountSQLState(t, err, "23514")
	_, err = db.ExecContext(ctx, `INSERT INTO platform_admins (user_id) VALUES ($1)`, userID)
	requireAccountSQLState(t, err, "23514")
	_, err = db.ExecContext(ctx, `INSERT INTO account_contacts (user_id,kind,normalized_value,verified_at)
		VALUES ($1,'email','managed@example.test',clock_timestamp())`, userID)
	requireAccountSQLState(t, err, "23514")

	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	_, err = tx.ExecContext(ctx, `INSERT INTO users (id,name,managed_by_tenant_id)
		VALUES ('019c0000-0000-7000-8000-000000000001','Orphan managed account','scope-other')`)
	if err != nil {
		t.Fatalf("managed account can be provisioned before its membership in the same transaction: %v", err)
	}
	requireAccountSQLState(t, tx.Commit(), "23503")

	_, err = db.ExecContext(ctx, `WITH personal AS (
		INSERT INTO users (id,name)
		VALUES ('019c0000-0000-7000-8000-000000000002','Personal account')
		RETURNING id
	)
	INSERT INTO tenant_members (tenant_id,id,user_id) SELECT 'scope-other','personal',id FROM personal`)
	if err != nil {
		t.Fatalf("create a personal account and a membership in a single statement: %v", err)
	}
}

func TestSingleTenantDemoBootstrapOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	if err := schema.SeedDemoForSingleTenant(ctx, db); err != nil {
		t.Fatalf("refreshing the sole demo organization: %v", err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO tenants (id,name,slug)
		VALUES ('scope-existing','Existing organization','scope-existing')`); err != nil {
		t.Fatal(err)
	}
	if err := schema.SeedDemoForSingleTenant(ctx, db); err == nil {
		t.Fatal("single-mode bootstrap accepted a second organization")
	}
}

func requireAccountSQLState(t *testing.T, err error, code string) {
	t.Helper()
	var pgError *pgconn.PgError
	if !errors.As(err, &pgError) || pgError.Code != code {
		t.Fatalf("expected PostgreSQL SQLSTATE %s, got %v", code, err)
	}
}
