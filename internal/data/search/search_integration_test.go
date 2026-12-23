package search_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	searchbiz "github.com/AsterLabsHQ/aster-server/internal/biz/search"
	searchmodel "github.com/AsterLabsHQ/aster-server/internal/biz/search/model"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	platformschema "github.com/AsterLabsHQ/aster-server/internal/data/schema"
	searchdata "github.com/AsterLabsHQ/aster-server/internal/data/search"
	"github.com/AsterLabsHQ/aster-server/internal/service/httperr"
)

func openDomainSearchTestDB(t *testing.T, ctx context.Context) *sql.DB {
	t.Helper()
	dsn := os.Getenv("ONES_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set ONES_TEST_DATABASE_URL to enable domain/search PostgreSQL integration tests")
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
	schema := pgx.Identifier{"ones_dsearch_" + strings.ReplaceAll(uuid.NewString(), "-", "")}.Sanitize()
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

	if err := platformschema.Migrate(ctx, conn); err != nil {
		t.Fatalf("apply current schema: %v", err)
	}
	return conn
}

func execDomainSearchSQL(t *testing.T, ctx context.Context, db *sql.DB, statement string, args ...any) {
	t.Helper()
	if _, err := db.ExecContext(ctx, statement, args...); err != nil {
		t.Fatalf("exec %q: %v", statement, err)
	}
}

func mustDomainUUIDv7(t *testing.T, seq byte) string {
	t.Helper()
	id, err := uuid.NewV7()
	if err != nil {
		t.Fatal(err)
	}
	id[15] = seq
	return id.String()
}

func requireDomainSearchErr(t *testing.T, err error, status int, code string) {
	t.Helper()
	if err == nil {
		t.Fatalf("expected error %d %s, got nil", status, code)
	}
	mapped := httperr.MapHTTP(err)
	if mapped.Status != status || mapped.Code != code {
		t.Fatalf("expected %d %s, got %d %s (%v)", status, code, mapped.Status, mapped.Code, err)
	}
}

func TestSearchDomainWriterRecentAndReindexOnPostgres(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	db := openDomainSearchTestDB(t, ctx)
	txManager := platformdb.NewTxManager(db)
	svc := searchdata.NewService(txManager)
	writer := svc.Writer()

	const (
		tenantID   = "tenant-dsearch"
		spaceID    = "space-dsearch"
		projectID  = "proj-dsearch"
		adminID    = "member-admin"
		readerID   = "member-reader"
		agentID    = "member-agent"
		groupID    = "grp-secret"
		projViewID = "view-proj"
		panoViewID = "view-pano"
		flowKey    = "default"
		configRev  = 1
	)
	recID := mustDomainUUIDv7(t, 1)
	secretRecID := mustDomainUUIDv7(t, 2)
	commentID := mustDomainUUIDv7(t, 3)
	projBoardID := mustDomainUUIDv7(t, 4)
	spaceBoardID := mustDomainUUIDv7(t, 5)
	chartID := mustDomainUUIDv7(t, 6)
	tBase := time.Date(2026, 4, 1, 10, 0, 0, 0, time.UTC)

	execDomainSearchSQL(t, ctx, db, `INSERT INTO tenants (id, name, slug) VALUES ($1, 'Domain Search', 'domain-search')`, tenantID)
	for i, memberID := range []string{adminID, readerID} {
		userID := mustDomainUUIDv7(t, byte(7+i))
		execDomainSearchSQL(t, ctx, db, `INSERT INTO users (id, name) VALUES ($1, $2)`, userID, memberID)
		execDomainSearchSQL(t, ctx, db, `INSERT INTO tenant_members (tenant_id, id, kind, user_id, name)
			VALUES ($1, $2, 'human', $3, $2)`, tenantID, memberID, userID)
	}
	execDomainSearchSQL(t, ctx, db, `INSERT INTO tenant_members (tenant_id, id, kind, name) VALUES ($1, $2, 'agent', 'Agent')`, tenantID, agentID)
	execDomainSearchSQL(t, ctx, db, `INSERT INTO spaces (tenant_id, id, name) VALUES ($1, $2, 'Main Space')`, tenantID, spaceID)
	execDomainSearchSQL(t, ctx, db, `INSERT INTO space_members (tenant_id, space_id, member_id, role)
		VALUES ($1, $2, $3, 'admin'), ($1, $2, $4, 'member'), ($1, $2, $5, 'member')`, tenantID, spaceID, adminID, readerID, agentID)
	execDomainSearchSQL(t, ctx, db, `INSERT INTO projects (tenant_id, id, name, space_id, created_at, search_metadata_changed_at)
		VALUES ($1, $2, '搜索写域项目', $3, $4, $4)`, tenantID, projectID, spaceID, tBase)
	execDomainSearchSQL(t, ctx, db, `INSERT INTO project_members (tenant_id, project_id, member_id, role)
		VALUES ($1, $2, $3, 'admin'), ($1, $2, $4, 'viewer'), ($1, $2, $5, 'viewer')`, tenantID, projectID, adminID, readerID, agentID)
	execDomainSearchSQL(t, ctx, db, `INSERT INTO tenant_permission_groups (tenant_id, id, name, active) VALUES ($1, $2, 'Secret Group', true)`, tenantID, groupID)
	execDomainSearchSQL(t, ctx, db, `INSERT INTO project_config_revisions (tenant_id, project_id, revision, snapshot, definition)
		VALUES ($1, $2, $3, '{}'::jsonb, '{}'::jsonb)`, tenantID, projectID, configRev)
	execDomainSearchSQL(t, ctx, db, `UPDATE projects SET current_config_revision = $3 WHERE (tenant_id, id) = ($1, $2)`, tenantID, projectID, configRev)
	execDomainSearchSQL(t, ctx, db, `INSERT INTO entity_types (tenant_id, project_id, id, key, name, visibility, read_group_ids, visibility_rules, workflow)
		VALUES ($1, $2, 'bug', 'bug', 'Bug', 'project', '{}'::text[], '[]'::jsonb, '{"initialStatusId":"open","statuses":[{"id":"open","name":"Open","category":"todo"}]}'::jsonb),
		       ($1, $2, 'secret', 'secret', 'Secret', 'project', ARRAY[$3]::text[], '[]'::jsonb, '{"initialStatusId":"open","statuses":[{"id":"open","name":"Open","category":"todo"}]}'::jsonb)`,
		tenantID, projectID, groupID)
	execDomainSearchSQL(t, ctx, db, `INSERT INTO field_defs (tenant_id, project_id, type_id, id, key, name, kind, position, read_group_ids, read_role_ids)
		VALUES ($1, $2, 'bug', 'notes', 'notes', 'Notes', 'rich_text', 1, '{}'::text[], '{}'::text[])`, tenantID, projectID)
	execDomainSearchSQL(t, ctx, db, `INSERT INTO project_record_flows (tenant_id, project_id, config_revision, type_id, flow_key, snapshot)
		VALUES ($1, $2, $3, 'bug', $4, '{"statuses":[{"id":"open","category":"todo"}]}'::jsonb),
		       ($1, $2, $3, 'secret', $4, '{"statuses":[{"id":"open","category":"todo"}]}'::jsonb)`,
		tenantID, projectID, configRev, flowKey)
	execDomainSearchSQL(t, ctx, db, `INSERT INTO records (tenant_id, project_id, id, type_id, title, status, attributes, created_by_member_id, flow_key, config_revision, created_at, updated_at, record_header_changed_at)
		VALUES ($1, $2, $3::uuid, 'bug', '接口评审', 'open', '{"notes":"**说明正文**"}'::jsonb, $4, $5, $6, $7, $7, $7),
		       ($1, $2, $8::uuid, 'secret', '机密事项', 'open', '{}'::jsonb, $4, $5, $6, $7, $7, $7)`,
		tenantID, projectID, recID, adminID, flowKey, configRev, tBase, secretRecID)
	execDomainSearchSQL(t, ctx, db, `INSERT INTO record_comments (tenant_id, project_id, record_id, id, author_member_id, body, revision, created_at, updated_at)
		VALUES ($1, $2, $3::uuid, $4::uuid, $5, '**评论要点**', 1, $6, $6)`,
		tenantID, projectID, recID, commentID, adminID, tBase)
	execDomainSearchSQL(t, ctx, db, `INSERT INTO project_views (tenant_id, project_id, id, visibility, revision, access_mode, settings, created_by_member_id, created_at, updated_at, search_metadata_changed_at)
		VALUES ($1, $2, $3, 'shared', 1, 'project', '{"name":"项目视图","visibility":"shared","criteriaAudience":"view_readers","typeId":"bug","mode":"list"}'::jsonb, $4, $5, $5, $5)`,
		tenantID, projectID, projViewID, adminID, tBase)
	execDomainSearchSQL(t, ctx, db, `INSERT INTO panorama_views (tenant_id, space_id, id, visibility, revision, access_mode, settings, created_by_member_id, created_at, updated_at, search_metadata_changed_at)
		VALUES ($1, $2, $3, 'shared', 1, 'space', jsonb_build_object('name', '空间全景', 'spaceId', $2::text, 'visibility', 'shared'), $4, $5, $5, $5)`,
		tenantID, spaceID, panoViewID, adminID, tBase)
	execDomainSearchSQL(t, ctx, db, `INSERT INTO metric_boards (tenant_id, space_id, project_id, id, name, filters, revision, access_mode, created_at, updated_at, search_metadata_changed_at)
		VALUES ($1, $2, $3, $4::uuid, '项目看板', '{}'::jsonb, 1, 'project', $6, $6, $6),
		       ($1, $2, NULL, $5::uuid, '空间看板', '{}'::jsonb, 1, 'space', $6, $6, $6)`,
		tenantID, spaceID, projectID, projBoardID, spaceBoardID, tBase)
	execDomainSearchSQL(t, ctx, db, `INSERT INTO metric_charts (tenant_id, owner_kind, metric_board_id, project_id, id, name, revision, query_definition, display, board_settings, update_mode, created_at, updated_at, search_metadata_changed_at)
		VALUES ($1, 'metric_board', $2::uuid, NULL, $3::uuid, '空间指标图', 1, '{}'::jsonb, '{}'::jsonb, '{"source":{}}'::jsonb, 'live', $4, $4, $4)`,
		tenantID, spaceBoardID, chartID, tBase)

	// 1. Test Writer transactional indexing, rollback atomicity, update, and removal.
	sentinelErr := errors.New("intentional rollback")
	if err := txManager.ReadWrite(ctx, func(tx *sql.Tx) error {
		if err := writer.WriteCatalogTitle(ctx, tx, tenantID, projectID, "project", projectID, "回滚标题"); err != nil {
			return err
		}
		return sentinelErr
	}); !errors.Is(err, sentinelErr) {
		t.Fatalf("expected rollback sentinel, got %v", err)
	}
	var count int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM search_documents`).Scan(&count); err != nil || count != 0 {
		t.Fatalf("rolled-back write left %d search_documents (err=%v)", count, err)
	}

	if err := txManager.ReadWrite(ctx, func(tx *sql.Tx) error {
		if err := writer.SeedDemoCatalogDocuments(ctx, tx, tenantID, projectID); err != nil {
			return err
		}
		if err := writer.SyncRecordTexts(ctx, tx, tenantID, projectID, searchmodel.RecordTextChange{RecordTextInput: searchmodel.RecordTextInput{
			ID: recID, TypeID: "bug", Title: "接口评审",
			Values: map[string]json.RawMessage{"notes": json.RawMessage(`"**说明正文**"`)},
		}, TitleChanged: true, FieldIDs: []string{"notes"}}); err != nil {
			return err
		}
		return writer.SyncRecordComment(ctx, tx, tenantID, projectID, searchmodel.RecordCommentInput{
			RecordID: recID, CommentID: commentID, Body: "**评论要点**",
		})
	}); err != nil {
		t.Fatalf("writer tx failed: %v", err)
	}

	var content, pinyin, initials string
	if err := db.QueryRowContext(ctx, `SELECT content, pinyin, initials FROM search_documents
		WHERE (tenant_id, project_id, object_kind, object_id, fragment_kind, fragment_id) = ($1, $2, 'work_item', $3, 'title', '')`,
		tenantID, projectID, recID).Scan(&content, &pinyin, &initials); err != nil {
		t.Fatalf("read title doc: %v", err)
	}
	if content != "接口评审" || pinyin != "jiekoupingshen" || initials != "jkps" {
		t.Fatalf("unexpected title doc: %q/%q/%q", content, pinyin, initials)
	}

	// Clearing comment body removes the comment fragment; RemoveRecordDocuments removes all record fragments.
	if err := txManager.ReadWrite(ctx, func(tx *sql.Tx) error {
		if err := writer.SyncRecordComment(ctx, tx, tenantID, projectID, searchmodel.RecordCommentInput{
			RecordID: recID, CommentID: commentID, Body: "",
		}); err != nil {
			return err
		}
		return writer.RemoveRecordDocuments(ctx, tx, tenantID, projectID, []string{recID})
	}); err != nil {
		t.Fatalf("cleanup tx failed: %v", err)
	}
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM search_documents WHERE object_kind='work_item' AND object_id=$1`, recID).Scan(&count); err != nil || count != 0 {
		t.Fatalf("expected 0 work_item docs after remove, got %d (err=%v)", count, err)
	}

	// SeedDemoRecordDocuments rebuilds record fragments in-tx.
	if err := txManager.ReadWrite(ctx, func(tx *sql.Tx) error {
		return writer.SeedDemoRecordDocuments(ctx, tx, tenantID, projectID)
	}); err != nil {
		t.Fatalf("SeedDemoRecordDocuments failed: %v", err)
	}
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM search_documents WHERE object_kind='work_item' AND object_id=$1`, recID).Scan(&count); err != nil || count != 3 {
		t.Fatalf("expected 3 work_item fragments (title+description+comment), got %d (err=%v)", count, err)
	}

	// 2. Test ReindexSearch (single project, full DB, invalid ID, missing project).
	execDomainSearchSQL(t, ctx, db, `DELETE FROM search_documents`)
	projRes, err := svc.ReindexSearch(ctx, projectID)
	if err != nil {
		t.Fatalf("ReindexSearch(project) failed: %v", err)
	}
	if projRes.Projects != 1 || projRes.Records != 2 || projRes.Catalog != 2 {
		t.Fatalf("unexpected project reindex result: %+v", projRes)
	}
	execDomainSearchSQL(t, ctx, db, `DELETE FROM search_documents`)
	fullRes, err := svc.ReindexSearch(ctx, "")
	if err != nil {
		t.Fatalf("ReindexSearch(all) failed: %v", err)
	}
	if fullRes.Projects != 1 || fullRes.Records != 2 || fullRes.Catalog != 5 {
		t.Fatalf("unexpected full reindex result: %+v", fullRes)
	}
	_, err = svc.ReindexSearch(ctx, "bad project id")
	requireDomainSearchErr(t, err, http.StatusBadRequest, "invalid_search_project")
	_, err = svc.ReindexSearch(ctx, "missing-project")
	requireDomainSearchErr(t, err, http.StatusNotFound, "search_project_not_found")

	// 3. Test RecordRecentSearchItem across work_item, project view, panorama view, dashboards, and denials.
	readerSub, err := authz.NewMemberSubject(tenantID, readerID)
	if err != nil {
		t.Fatal(err)
	}
	appSub, err := authz.NewInstallationSubject(tenantID, "app-1", "inst-1")
	if err != nil {
		t.Fatal(err)
	}
	delegatedSub, err := authz.NewDelegatedSubject(appSub, readerSub)
	if err != nil {
		t.Fatal(err)
	}

	for _, ref := range []searchbiz.RecentSearchItemRef{
		{Kind: "work_item", ProjectID: projectID, ID: recID},
		{Kind: "view", ProjectID: projectID, ID: projViewID},
		{Kind: "view", ID: panoViewID},
		{Kind: "dashboard", ID: projBoardID},
		{Kind: "dashboard", ID: spaceBoardID},
	} {
		if err := svc.RecordRecentSearchItem(ctx, readerSub, ref); err != nil {
			t.Fatalf("RecordRecentSearchItem(%+v) failed: %v", ref, err)
		}
	}
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM search_recent_items WHERE (tenant_id, member_id) = ($1, $2)`,
		tenantID, readerID).Scan(&count); err != nil || count != 5 {
		t.Fatalf("expected 5 search_recent_items, got %d (err=%v)", count, err)
	}

	agentSub, err := authz.NewMemberSubject(tenantID, agentID)
	if err != nil {
		t.Fatal(err)
	}
	visible := searchbiz.RecentSearchItemRef{Kind: "work_item", ProjectID: projectID, ID: recID}
	requireDomainSearchErr(t, svc.RecordRecentSearchItem(ctx, agentSub, visible), http.StatusForbidden, "agent_token_read_only")
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM search_recent_items WHERE (tenant_id, member_id) = ($1, $2)`,
		tenantID, agentID).Scan(&count); err != nil || count != 0 {
		t.Fatalf("denied agent write left %d recent items (err=%v)", count, err)
	}
	execDomainSearchSQL(t, ctx, db, `UPDATE tenant_members SET disabled_at = clock_timestamp() WHERE (tenant_id, id) = ($1, $2)`, tenantID, agentID)
	requireDomainSearchErr(t, svc.RecordRecentSearchItem(ctx, agentSub, visible), http.StatusForbidden, errs.CodeTenantMembershipRequired)

	requireDomainSearchErr(t, svc.RecordRecentSearchItem(ctx, readerSub, searchbiz.RecentSearchItemRef{
		Kind: "work_item", ProjectID: projectID, ID: secretRecID,
	}), http.StatusNotFound, "recent_item_not_found")
	requireDomainSearchErr(t, svc.RecordRecentSearchItem(ctx, appSub, searchbiz.RecentSearchItemRef{
		Kind: "work_item", ProjectID: projectID, ID: recID,
	}), http.StatusForbidden, errs.CodeApplicationOperationDenied)
	requireDomainSearchErr(t, svc.RecordRecentSearchItem(ctx, delegatedSub, searchbiz.RecentSearchItemRef{
		Kind: "work_item", ProjectID: projectID, ID: recID,
	}), http.StatusForbidden, errs.CodeApplicationOperationDenied)
	requireDomainSearchErr(t, svc.RecordRecentSearchItem(ctx, authz.Subject{}, searchbiz.RecentSearchItemRef{
		Kind: "work_item", ProjectID: projectID, ID: recID,
	}), http.StatusForbidden, errs.CodeTenantMembershipRequired)
}
