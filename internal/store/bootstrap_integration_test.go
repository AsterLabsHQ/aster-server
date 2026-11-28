package store_test

import (
	"context"
	"database/sql"
	"fmt"
	"net/http"
	"os"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"

	"ones.local/backend/internal/store"
)

func TestLocalBootstrapOnPostgres(t *testing.T) {
	dsn := os.Getenv("ONES_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set ONES_TEST_DATABASE_URL to enable the PostgreSQL integration test")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 25*time.Second)
	defer cancel()
	config, err := pgx.ParseConfig(dsn)
	must(t, err)
	admin := stdlib.OpenDB(*config)
	defer admin.Close()
	schema := pgx.Identifier{fmt.Sprintf("ones_local_test_%d", time.Now().UnixNano())}.Sanitize()
	_, err = admin.ExecContext(ctx, "CREATE SCHEMA "+schema)
	must(t, err)
	defer func() {
		cleanup, stop := context.WithTimeout(context.Background(), 5*time.Second)
		defer stop()
		if _, err := admin.ExecContext(cleanup, "DROP SCHEMA "+schema+" CASCADE"); err != nil {
			t.Error(err)
		}
	}()
	config.RuntimeParams["search_path"] = schema
	db := stdlib.OpenDB(*config)
	defer db.Close()
	must(t, store.Migrate(ctx, db))
	local := bootstrapLocalTestPrincipal(t, db)
	second := bootstrapLocalTestPrincipal(t, db)
	if local != second {
		t.Fatalf("bootstrap changed identity: %v -> %v", local, second)
	}
	local.RequestID = "bootstrap-integration"
	var tenantID, memberID, userID, slug string
	var createdAt, updatedAt time.Time
	must(t, db.QueryRowContext(ctx, `SELECT a.tenant_id,a.member_id,m.user_id,t.slug,t.created_at,t.updated_at
		FROM tenant_admins a JOIN tenant_members m ON (m.tenant_id,m.id)=(a.tenant_id,a.member_id)
		JOIN tenants t ON t.id=a.tenant_id`).Scan(&tenantID, &memberID, &userID, &slug, &createdAt, &updatedAt))
	for _, id := range []string{tenantID, memberID, userID} {
		parsed, err := uuid.Parse(id)
		must(t, err)
		if parsed.Version() != 7 || parsed.String() != id {
			t.Fatalf("local identity is not canonical UUIDv7: %s", id)
		}
	}
	if tenantID != local.TenantID || memberID != local.MemberID || slug != "ones-local" || createdAt.IsZero() || !createdAt.Equal(updatedAt) {
		t.Fatalf("unexpected bootstrap tenant metadata: %s %s %s %v %v", tenantID, memberID, slug, createdAt, updatedAt)
	}
	_, err = db.ExecContext(ctx, `UPDATE tenants SET name=name WHERE id=$1`, tenantID)
	must(t, err)
	var unchanged time.Time
	must(t, db.QueryRowContext(ctx, `SELECT updated_at FROM tenants WHERE id=$1`, tenantID).Scan(&unchanged))
	if !unchanged.Equal(updatedAt) {
		t.Fatal("no-op tenant update changed updated_at")
	}
	_, err = db.ExecContext(ctx, `UPDATE tenants SET name='本地租户' WHERE id=$1`, tenantID)
	must(t, err)
	var createdAfter, updatedAfter time.Time
	must(t, db.QueryRowContext(ctx, `SELECT created_at,updated_at FROM tenants WHERE id=$1`, tenantID).Scan(&createdAfter, &updatedAfter))
	if !createdAfter.Equal(createdAt) || !updatedAfter.After(updatedAt) {
		t.Fatalf("renaming did not preserve creation and advance update timestamps: %v %v", createdAfter, updatedAfter)
	}

	repo := store.New(db)
	legacy := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	projects, err := repo.Projects(ctx, local)
	must(t, err)
	if len(projects) != 0 {
		t.Fatalf("expected empty project list after bootstrap: %+v", projects)
	}
	_, err = repo.Templates(ctx, legacy)
	requireStatus(t, err, http.StatusForbidden)
	var tenants, members, users int
	must(t, db.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM tenants),
		(SELECT count(*) FROM tenant_members), (SELECT count(*) FROM users)`).Scan(&tenants, &members, &users))
	if tenants != 1 || members != 1 || users != 1 {
		t.Fatalf("expected a single local identity after repeated bootstrap, found %d tenants, %d members, %d users", tenants, members, users)
	}

	blank, err := repo.CreateProject(ctx, local, store.CreateProjectInput{Name: "从零配置"})
	must(t, err)
	workspace, err := repo.Workspace(ctx, local, blank.ID)
	must(t, err)
	views, err := repo.Views(ctx, local, blank.ID)
	must(t, err)
	taskTemplates, err := repo.TaskTemplates(ctx, local, blank.ID)
	must(t, err)
	if len(workspace.Types)+len(workspace.Relations)+len(workspace.Records)+len(workspace.Links)+len(views)+len(taskTemplates) != 0 {
		t.Fatalf("project creation without a template populated domain data: %+v, views=%+v, taskTemplates=%+v", workspace, views, taskTemplates)
	}
	for _, preset := range []struct{ id, kind, taskTemplate string }{
		{"software", "requirement", "requirement_delivery"},
		{"content", "asset", "shot_production"},
	} {
		project, err := repo.CreateProject(ctx, local, store.CreateProjectInput{Name: preset.id, TemplateID: preset.id})
		must(t, err)
		workspace, err := repo.Workspace(ctx, local, project.ID)
		must(t, err)
		found := false
		for _, kind := range workspace.Types {
			found = found || kind.ID == preset.kind
		}
		packs, err := repo.TaskTemplates(ctx, local, project.ID)
		must(t, err)
		if !found || len(workspace.Relations) == 0 || len(workspace.Records) != 0 || len(packs) != 1 || packs[0].ID != preset.taskTemplate {
			t.Fatalf("unexpected configuration for explicit %s template: %+v, packs=%+v", preset.id, workspace, packs)
		}
	}

	must(t, store.SeedDemo(ctx, db))
	must(t, store.BootstrapLocal(ctx, db))
	projects, err = repo.Projects(ctx, local)
	must(t, err)
	if len(projects) != 3 {
		t.Fatalf("repeated bootstrap changed local projects: %+v", projects)
	}
	legacyWorkspace, err := repo.Workspace(ctx, legacy, store.DemoProjectID)
	must(t, err)
	if len(legacyWorkspace.Records) == 0 {
		t.Fatal("legacy demo data should remain accessible to the legacy principal")
	}
	_, err = repo.Workspace(ctx, local, store.DemoProjectID)
	requireStatus(t, err, http.StatusNotFound)
}

func bootstrapLocalTestPrincipal(t *testing.T, db *sql.DB) store.Principal {
	t.Helper()
	must(t, store.BootstrapLocal(t.Context(), db))
	actor, err := store.LocalBootstrapPrincipal(t.Context(), db)
	must(t, err)
	return actor
}
