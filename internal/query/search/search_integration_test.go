package search_test

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"

	"ones.local/backend/internal/authz"
	platformdb "ones.local/backend/internal/platform/db"
	"ones.local/backend/internal/platform/errs"
	querysearch "ones.local/backend/internal/query/search"
)

func openSearchTestDB(t *testing.T, ctx context.Context) *sql.DB {
	t.Helper()
	dsn := os.Getenv("ONES_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set ONES_TEST_DATABASE_URL to enable search PostgreSQL integration tests")
	}
	cfg, err := pgx.ParseConfig(dsn)
	if err != nil {
		t.Fatalf("parse ONES_TEST_DATABASE_URL: %v", err)
	}
	admin := stdlib.OpenDB(*cfg.Copy())
	t.Cleanup(func() { _ = admin.Close() })

	if _, err := admin.ExecContext(ctx, `CREATE SCHEMA IF NOT EXISTS extensions; CREATE EXTENSION IF NOT EXISTS pg_trgm WITH SCHEMA extensions`); err != nil {
		t.Fatalf("ensure pg_trgm extension: %v", err)
	}
	schema := pgx.Identifier{"ones_qsearch_" + strings.ReplaceAll(uuid.NewString(), "-", "")}.Sanitize()
	if _, err := admin.ExecContext(ctx, "CREATE SCHEMA "+schema); err != nil {
		t.Fatalf("create temp schema: %v", err)
	}
	t.Cleanup(func() {
		cleanupCtx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		if _, err := admin.ExecContext(cleanupCtx, "DROP SCHEMA IF EXISTS "+schema+" CASCADE"); err != nil {
			t.Errorf("drop temp schema: %v", err)
		}
	})
	scoped := cfg.Copy()
	if scoped.RuntimeParams == nil {
		scoped.RuntimeParams = make(map[string]string)
	}
	scoped.RuntimeParams["search_path"] = schema + ",extensions,public"
	conn := stdlib.OpenDB(*scoped)
	t.Cleanup(func() { _ = conn.Close() })

	rawSQL, err := os.ReadFile(filepath.Join("..", "..", "platform", "schema", "migrations", "0001_baseline.sql"))
	if err != nil {
		t.Fatalf("read baseline SQL: %v", err)
	}
	if _, err := conn.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS schema_migrations (
		name text PRIMARY KEY, checksum text NOT NULL, applied_at timestamptz NOT NULL DEFAULT now()
	)`); err != nil {
		t.Fatalf("create schema_migrations: %v", err)
	}
	if _, err := conn.ExecContext(ctx, string(rawSQL)); err != nil {
		t.Fatalf("apply baseline schema: %v", err)
	}
	return conn
}

func requireErrStatusCode(t *testing.T, err error, status int, code string) {
	t.Helper()
	if err == nil {
		t.Fatalf("expected error %d %s, got nil", status, code)
	}
	mapped := errs.MapHTTP(err)
	if mapped.Status != status || mapped.Code != code {
		t.Fatalf("expected %d %s, got %d %s (%v)", status, code, mapped.Status, mapped.Code, err)
	}
}

func mustUUIDv7(t *testing.T, seq byte) string {
	t.Helper()
	id, err := uuid.NewV7()
	if err != nil {
		t.Fatal(err)
	}
	id[15] = seq
	return id.String()
}

func execSQL(t *testing.T, ctx context.Context, db *sql.DB, statement string, args ...any) {
	t.Helper()
	if _, err := db.ExecContext(ctx, statement, args...); err != nil {
		t.Fatalf("exec %q: %v", statement, err)
	}
}

func TestSearchServiceAuthorizationRecencyAndLiveInstallationOnPostgres(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	db := openSearchTestDB(t, ctx)
	db.SetMaxOpenConns(2)
	svc := querysearch.NewService(platformdb.NewTxManager(db))

	const (
		tenantID   = "tenant-qsearch"
		spaceID    = "space-qsearch"
		projectID  = "proj-qsearch"
		otherProj  = "proj-hidden"
		adminID    = "member-admin"
		readerID   = "member-reader"
		appID      = "app-qsearch"
		installID  = "inst-qsearch"
		groupID    = "grp-secret"
		viewID     = "view-qsearch"
		flowKey    = "default"
		configRev  = 1
		tokenLabel = "test-search-app-credential-fixture"
	)

	tBase := time.Date(2026, 4, 1, 10, 0, 0, 0, time.UTC)
	rec1 := mustUUIDv7(t, 1)
	rec2 := mustUUIDv7(t, 2)
	recHidden := mustUUIDv7(t, 3)

	execSQL(t, ctx, db, `INSERT INTO tenants (id, name, slug) VALUES ($1, 'Search Tenant', 'search-tenant')`, tenantID)
	execSQL(t, ctx, db, `INSERT INTO tenant_members (tenant_id, id, kind, name) VALUES ($1, $2, 'agent', 'Admin'), ($1, $3, 'agent', 'Reader')`, tenantID, adminID, readerID)
	execSQL(t, ctx, db, `INSERT INTO spaces (tenant_id, id, name) VALUES ($1, $2, 'Main Space')`, tenantID, spaceID)
	execSQL(t, ctx, db, `INSERT INTO space_members (tenant_id, space_id, member_id, role) VALUES ($1, $2, $3, 'admin'), ($1, $2, $4, 'member')`,
		tenantID, spaceID, adminID, readerID)
	execSQL(t, ctx, db, `INSERT INTO projects (tenant_id, id, name, space_id, created_at, search_metadata_changed_at)
		VALUES ($1, $2, '接口评审项目', $3, $4, $4), ($1, $5, '隐藏项目', $3, $4, $4)`,
		tenantID, projectID, spaceID, tBase, otherProj)
	execSQL(t, ctx, db, `INSERT INTO project_members (tenant_id, project_id, member_id, role)
		VALUES ($1, $2, $3, 'admin'), ($1, $2, $4, 'viewer'), ($1, $5, $3, 'admin')`,
		tenantID, projectID, adminID, readerID, otherProj)

	execSQL(t, ctx, db, `INSERT INTO tenant_permission_groups (tenant_id, id, name, active) VALUES ($1, $2, 'Admin Secret Group', true)`,
		tenantID, groupID)
	execSQL(t, ctx, db, `INSERT INTO tenant_permission_group_members (tenant_id, group_id, member_id) VALUES ($1, $2, $3)`,
		tenantID, groupID, adminID)

	execSQL(t, ctx, db, `INSERT INTO project_config_revisions (tenant_id, project_id, revision, snapshot, definition)
		VALUES ($1, $2, $3, '{}'::jsonb, '{}'::jsonb)`, tenantID, projectID, configRev)
	execSQL(t, ctx, db, `UPDATE projects SET current_config_revision = $3 WHERE (tenant_id, id) = ($1, $2)`,
		tenantID, projectID, configRev)
	execSQL(t, ctx, db, `INSERT INTO entity_types (tenant_id, project_id, id, key, name, visibility, read_group_ids, visibility_rules, workflow)
		VALUES ($1, $2, 'bug', 'bug', 'Bug', 'project', '{}'::text[], '[]'::jsonb, '{"initialStatusId":"open","statuses":[{"id":"open","name":"Open","category":"todo"}]}'::jsonb),
		       ($1, $2, 'secret', 'secret', 'Secret', 'project', ARRAY[$3]::text[], '[]'::jsonb, '{"initialStatusId":"open","statuses":[{"id":"open","name":"Open","category":"todo"}]}'::jsonb)`,
		tenantID, projectID, groupID)
	execSQL(t, ctx, db, `INSERT INTO field_defs (tenant_id, project_id, type_id, id, key, name, kind, position, read_group_ids, read_role_ids)
		VALUES ($1, $2, 'bug', 'public_desc', 'public_desc', 'Public Desc', 'text', 1, '{}'::text[], '{}'::text[]),
		       ($1, $2, 'bug', 'secret_note', 'secret_note', 'Secret Note', 'text', 2, ARRAY[$3]::text[], '{}'::text[])`,
		tenantID, projectID, groupID)
	execSQL(t, ctx, db, `INSERT INTO project_record_flows (tenant_id, project_id, config_revision, type_id, flow_key, snapshot)
		VALUES ($1, $2, $3, 'bug', $4, '{"statuses":[{"id":"open","category":"todo"}]}'::jsonb),
		       ($1, $2, $3, 'secret', $4, '{"statuses":[{"id":"open","category":"todo"}]}'::jsonb)`,
		tenantID, projectID, configRev, flowKey)

	execSQL(t, ctx, db, `INSERT INTO records (tenant_id, project_id, id, type_id, title, status, attributes, created_by_member_id, flow_key, config_revision, created_at, updated_at, record_header_changed_at)
		VALUES ($1, $2, $3::uuid, 'bug', '接口评审早期', 'open', '{"public_desc":"公共描述词","secret_note":"机密内容"}'::jsonb, $4, $5, $6, $7, $7, $7),
		       ($1, $2, $8::uuid, 'bug', '接口评审近期', 'open', '{}'::jsonb, $4, $5, $6, $9, $9, $9),
		       ($1, $2, $10::uuid, 'secret', '接口评审机密项', 'open', '{}'::jsonb, $4, $5, $6, $11, $11, $11)`,
		tenantID, projectID, rec1, adminID, flowKey, configRev, tBase,
		rec2, tBase.Add(time.Hour),
		recHidden, tBase.Add(2*time.Hour))

	// Advance secret_note clock on rec1 past rec2: admin sees rec1 as newer, reader must NOT!
	tSecretEdit := tBase.Add(3 * time.Hour)
	execSQL(t, ctx, db, `UPDATE record_field_clocks SET changed_at = $4 WHERE (tenant_id, project_id, record_id, field_id) = ($1, $2, $3::uuid, 'secret_note')`,
		tenantID, projectID, rec1, tSecretEdit)
	execSQL(t, ctx, db, `UPDATE record_field_clocks SET changed_at = $4 WHERE (tenant_id, project_id, record_id, field_id) = ($1, $2, $3::uuid, 'public_desc')`,
		tenantID, projectID, rec1, tBase)

	execSQL(t, ctx, db, `INSERT INTO project_views (tenant_id, project_id, id, visibility, revision, access_mode, settings, created_by_member_id, created_at, updated_at, search_metadata_changed_at)
		VALUES ($1, $2, $3, 'shared', 1, 'project', '{"name":"接口评审视图","visibility":"shared","criteriaAudience":"view_readers","typeId":"bug","mode":"list"}'::jsonb, $4, $5, $5, $5)`,
		tenantID, projectID, viewID, adminID, tBase)

	execSQL(t, ctx, db, `INSERT INTO search_documents (tenant_id, project_id, object_kind, object_id, fragment_kind, fragment_id, content, pinyin, initials)
		VALUES ($1, $2, 'project', $2, 'title', '', '接口评审项目', 'jiekoupingshenxiangmu', 'jkpsxm'),
		       ($1, $2, 'view', $3, 'title', '', '接口评审视图', 'jiekoupingshenshitu', 'jkpsst'),
		       ($1, $2, 'work_item', $4, 'title', '', '接口评审早期', 'jiekoupingshenzaoqi', 'jkpszq'),
		       ($1, $2, 'work_item', $4, 'description', 'public_desc', '公共描述词', '', ''),
		       ($1, $2, 'work_item', $4, 'description', 'secret_note', '机密内容', '', ''),
		       ($1, $2, 'work_item', $5, 'title', '', '接口评审近期', 'jiekoupingshenjinqi', 'jkpsjq'),
		       ($1, $2, 'work_item', $6, 'title', '', '接口评审机密项', 'jiekoupingshenjimixiang', 'jkpsjmx')`,
		tenantID, projectID, viewID, rec1, rec2, recHidden)

	execSQL(t, ctx, db, `INSERT INTO search_recent_items (tenant_id, member_id, project_id, object_kind, object_id, accessed_at)
		VALUES ($1, $2, $3, 'work_item', $4, $6), ($1, $2, $3, 'view', $5, $7)`,
		tenantID, readerID, projectID, rec1, viewID, tBase.Add(time.Minute), tBase.Add(2*time.Minute))

	adminSub, err := authz.NewMemberSubject(tenantID, adminID)
	if err != nil {
		t.Fatal(err)
	}
	readerSub, err := authz.NewMemberSubject(tenantID, readerID)
	if err != nil {
		t.Fatal(err)
	}
	adminCaller := querysearch.MemberCaller(adminSub)
	readerCaller := querysearch.MemberCaller(readerSub)

	// 1. Reader sees only rec2 then rec1 (secret_note clock on rec1 is invisible; recHidden is invisible).
	res, err := svc.GlobalSearch(ctx, readerCaller, querysearch.GlobalSearchInput{
		Query: "接口评审", Categories: []string{querysearch.SearchWorkItems}, Limit: 1,
	})
	if err != nil {
		t.Fatalf("reader GlobalSearch: %v", err)
	}
	if len(res.Groups) != 1 || res.Groups[0].Total == nil || *res.Groups[0].Total != 2 ||
		len(res.Groups[0].Items) != 1 || res.Groups[0].Items[0].ID != rec2 || res.Groups[0].NextCursor == "" {
		t.Fatalf("unexpected reader page 1: %+v", res.Groups)
	}
	resPage2, err := svc.GlobalSearch(ctx, readerCaller, querysearch.GlobalSearchInput{
		Query: "接口评审", Categories: []string{querysearch.SearchWorkItems}, Limit: 1,
		Cursors: map[string]string{querysearch.SearchWorkItems: res.Groups[0].NextCursor},
	})
	if err != nil {
		t.Fatalf("reader GlobalSearch page 2: %v", err)
	}
	if len(resPage2.Groups[0].Items) != 1 || resPage2.Groups[0].Items[0].ID != rec1 ||
		!resPage2.Groups[0].Items[0].UpdatedAt.Equal(tBase) || resPage2.Groups[0].NextCursor != "" {
		t.Fatalf("unexpected reader page 2 (hidden clock leaked?): %+v", resPage2.Groups[0])
	}

	// 2. Admin sees rec1 first (because secret_note clock at +3h is readable), then recHidden (+2h), then rec2 (+1h).
	adminRes, err := svc.GlobalSearch(ctx, adminCaller, querysearch.GlobalSearchInput{
		Query: "接口评审", Categories: []string{querysearch.SearchWorkItems},
	})
	if err != nil {
		t.Fatalf("admin GlobalSearch: %v", err)
	}
	gotAdminIDs := []string{adminRes.Groups[0].Items[0].ID, adminRes.Groups[0].Items[1].ID, adminRes.Groups[0].Items[2].ID}
	if !slices.Equal(gotAdminIDs, []string{rec1, recHidden, rec2}) {
		t.Fatalf("admin order = %v, want [%s %s %s]", gotAdminIDs, rec1, recHidden, rec2)
	}

	// 3. Reader cannot match unreadable description fragment, but CAN match readable description & pinyin initials.
	secretHit, err := svc.GlobalSearch(ctx, readerCaller, querysearch.GlobalSearchInput{
		Query: "机密内容", Categories: []string{querysearch.SearchWorkItems},
	})
	if err != nil || len(secretHit.Groups[0].Items) != 0 {
		t.Fatalf("reader matched hidden description: %+v err=%v", secretHit, err)
	}
	pinyinSug, err := svc.SuggestSearch(ctx, readerCaller, "jkps")
	if err != nil {
		t.Fatalf("pinyin suggest: %v", err)
	}
	if len(pinyinSug.Groups) != 4 || len(pinyinSug.Groups[0].Items) != 2 || len(pinyinSug.Groups[1].Items) != 1 || len(pinyinSug.Groups[3].Items) != 1 {
		t.Fatalf("unexpected pinyin suggestions: %+v", pinyinSug.Groups)
	}

	// 4. Blank suggest returns recent items for member, and RecentSearchItems keeps reader's visible timestamp.
	blankSug, err := svc.SuggestSearch(ctx, readerCaller, "")
	if err != nil || blankSug.RecentItems == nil || len(*blankSug.RecentItems) != 2 || (*blankSug.RecentItems)[0].ID != viewID || (*blankSug.RecentItems)[1].ID != rec1 {
		t.Fatalf("unexpected blank suggest recent items: %+v err=%v", blankSug, err)
	}
	recentItems, err := svc.RecentSearchItems(ctx, readerCaller)
	if err != nil || len(recentItems) != 2 || !recentItems[1].UpdatedAt.Equal(tBase) {
		t.Fatalf("unexpected RecentSearchItems: %+v err=%v", recentItems, err)
	}

	// 5. Application installation live scope + token revocation revalidation inside REPEATABLE READ tx.
	tokenDigest := sha256.Sum256([]byte(tokenLabel))
	secretDigest := sha256.Sum256([]byte("test-search-app-secret-fixture"))
	execSQL(t, ctx, db, `INSERT INTO applications (id, tenant_id, name, visibility, scopes) VALUES ($1, $2, 'Search App', 'private', ARRAY['projects:read','work_items:read']::text[])`, appID, tenantID)
	execSQL(t, ctx, db, `INSERT INTO application_installations (tenant_id, id, application_id, authorized_scopes, credential_revision, secret_digest)
		VALUES ($1, $2, $3, ARRAY['projects:read','work_items:read']::text[], 1, $4)`,
		tenantID, installID, appID, secretDigest[:])
	execSQL(t, ctx, db, `INSERT INTO application_access_tokens (digest, tenant_id, installation_id, scopes, credential_revision, expires_at)
		VALUES ($1, $2, $3, ARRAY['projects:read']::text[], 1, now() + interval '1 hour')`,
		tokenDigest[:], tenantID, installID)
	execSQL(t, ctx, db, `INSERT INTO application_project_grants (tenant_id, installation_id, project_id, role)
		VALUES ($1, $2, $3, 'viewer')`, tenantID, installID, projectID)

	instSub, err := authz.NewInstallationSubject(tenantID, appID, installID)
	if err != nil {
		t.Fatal(err)
	}
	appCaller := querysearch.InstallationCaller(instSub, tokenDigest)

	// Projects-only token succeeds on projects, fails with insufficient_scope on work_items only, and is forbidden on RecentSearchItems.
	appProj, err := svc.GlobalSearch(ctx, appCaller, querysearch.GlobalSearchInput{
		Query: "接口评审", Categories: []string{querysearch.SearchProjects},
	})
	if err != nil || len(appProj.Groups) != 1 || len(appProj.Groups[0].Items) != 1 || appProj.Groups[0].Items[0].APIPath != "/open/v1/projects" {
		t.Fatalf("unexpected app project search: %+v err=%v", appProj, err)
	}
	_, err = svc.GlobalSearch(ctx, appCaller, querysearch.GlobalSearchInput{
		Query: "接口评审", Categories: []string{querysearch.SearchWorkItems},
	})
	requireErrStatusCode(t, err, http.StatusForbidden, errs.CodeInsufficientScope)
	_, err = svc.RecentSearchItems(ctx, appCaller)
	requireErrStatusCode(t, err, http.StatusForbidden, errs.CodeApplicationOperationDenied)

	// Revoke installation and confirm live revalidation rejects token with 401 invalid_token.
	execSQL(t, ctx, db, `UPDATE application_installations SET revoked_at = now() WHERE (tenant_id, id) = ($1, $2)`, tenantID, installID)
	_, err = svc.GlobalSearch(ctx, appCaller, querysearch.GlobalSearchInput{Query: "接口评审"})
	requireErrStatusCode(t, err, http.StatusUnauthorized, "invalid_token")

	// 6. Verify plan_cache_mode was NOT leaked onto the pooled session.
	var mode string
	if err := db.QueryRowContext(ctx, `SHOW plan_cache_mode`).Scan(&mode); err != nil {
		t.Fatal(err)
	}
	if mode != "auto" {
		t.Fatalf("search leaked plan_cache_mode=%q onto session", mode)
	}
}
