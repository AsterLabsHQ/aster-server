package views_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/json"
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
	queryviews "ones.local/backend/internal/query/views"
)

func openViewsTestDB(t *testing.T, ctx context.Context) *sql.DB {
	t.Helper()
	dsn := os.Getenv("ONES_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set ONES_TEST_DATABASE_URL to enable views PostgreSQL integration tests")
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
	schema := pgx.Identifier{"ones_qviews_" + strings.ReplaceAll(uuid.NewString(), "-", "")}.Sanitize()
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

func TestViewsServiceAccessAndTwoWorldTreeNonInterferenceOnPostgres(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	db := openViewsTestDB(t, ctx)
	svc := queryviews.NewService(platformdb.NewTxManager(db))

	const (
		tenantID   = "tenant-views"
		otherTen   = "tenant-other"
		spaceID    = "space-views"
		projectID  = "proj-views"
		adminID    = "member-admin"
		editorID   = "member-editor"
		restrictID = "member-restricted"
		appID      = "app-views"
		installID  = "inst-views"
		treeID     = "delivery-tree"
		relID      = "sub-story"
		treeViewID = "view-tree-shared"
		privViewID = "view-private-admin"
		restViewID = "view-restricted-shared"
	)
	appDigest := sha256.Sum256([]byte("fixture-app-digest-1"))
	installDigest := sha256.Sum256([]byte("fixture-install-digest-1"))

	definitionJSON := `{
		"revision": 1,
		"types": [{"id": "story", "workflowIds": ["wf-default"]}],
		"relations": [{"id": "sub-story", "sourceTypeId": "story", "targetTypeId": "story", "hierarchy": true}],
		"hierarchyTrees": [{"id": "delivery-tree", "name": "Delivery Tree", "rootTypeId": "story", "levels": [{"kind": "hierarchy", "typeId": "story", "relationId": "sub-story"}]}],
		"workflows": [{"id": "wf-default", "statuses": [{"id": "open", "name": "Open", "category": "todo"}, {"id": "done", "name": "Done", "category": "done"}]}]
	}`
	flowJSON := `{"statuses":[{"id":"open","name":"Open","category":"todo"},{"id":"done","name":"Done","category":"done"}],"roles":[{"id":"reviewer"}]}`
	bindingPayload, _ := json.Marshal(struct {
		ID, RootTypeID string
		Levels         []struct {
			Kind       string `json:"kind"`
			TypeID     string `json:"typeId"`
			RelationID string `json:"relationId,omitempty"`
		}
	}{
		ID: treeID, RootTypeID: "story",
		Levels: []struct {
			Kind       string `json:"kind"`
			TypeID     string `json:"typeId"`
			RelationID string `json:"relationId,omitempty"`
		}{{Kind: "hierarchy", TypeID: "story", RelationID: relID}},
	})
	bindingSum := sha256.Sum256(bindingPayload)
	treeBinding := base64.RawURLEncoding.EncodeToString(bindingSum[:])
	treeSettingsJSON := `{
		"name": "Shared Delivery Tree",
		"visibility": "shared",
		"criteriaAudience": "view_readers",
		"typeId": "story",
		"mode": "tree",
		"columns": ["public_rank", "secret_note"],
		"treeBinding": "` + treeBinding + `",
		"tree": {
			"treeId": "delivery-tree",
			"depth": 2,
			"rootSort": "title_asc",
			"levels": [{"level": 2, "sort": "title_asc", "columns": ["public_rank", "secret_note"]}]
		}
	}`
	privateSettingsJSON := `{
		"name": "Admin Private View",
		"visibility": "private",
		"typeId": "story",
		"mode": "list"
	}`
	restrictedSettingsJSON := `{
		"name": "Restricted Shared View",
		"visibility": "shared",
		"criteriaAudience": "view_readers",
		"typeId": "story",
		"mode": "list"
	}`

	// Seed tenant, members, space, project, schema, application installation, and views directly via SQL (zero internal/store import).
	seedSQL := []struct {
		query string
		args  []any
	}{
		{`INSERT INTO tenants (id, name, slug) VALUES ($1, 'Views Test Tenant', 'views-test'), ($2, 'Other Tenant', 'views-other')`, []any{tenantID, otherTen}},
		{`INSERT INTO tenant_members (tenant_id, id, kind, name) VALUES
			($1, $2, 'agent', 'Admin'), ($1, $3, 'agent', 'Editor'), ($1, $4, 'agent', 'Restricted'), ($5, $2, 'agent', 'OtherAdmin')`,
			[]any{tenantID, adminID, editorID, restrictID, otherTen}},
		{`INSERT INTO spaces (tenant_id, id, name) VALUES ($1, $2, 'Views Space')`, []any{tenantID, spaceID}},
		{`INSERT INTO space_members (tenant_id, space_id, member_id, role) VALUES
			($1, $2, $3, 'admin'), ($1, $2, $4, 'member'), ($1, $2, $5, 'member')`,
			[]any{tenantID, spaceID, adminID, editorID, restrictID}},
		{`INSERT INTO projects (tenant_id, id, name, space_id) VALUES ($1, $2, 'Views Project', $3)`,
			[]any{tenantID, projectID, spaceID}},
		{`INSERT INTO project_members (tenant_id, project_id, member_id, role) VALUES
			($1, $2, $3, 'admin'), ($1, $2, $4, 'editor'), ($1, $2, $5, 'viewer')`,
			[]any{tenantID, projectID, adminID, editorID, restrictID}},
		{`INSERT INTO project_config_revisions (tenant_id, project_id, revision, snapshot, definition) VALUES ($1, $2, 1, '{}'::jsonb, $3::jsonb)`,
			[]any{tenantID, projectID, definitionJSON}},
		{`UPDATE projects SET current_config_revision = 1 WHERE (tenant_id, id) = ($1, $2)`,
			[]any{tenantID, projectID}},
		{`INSERT INTO project_record_flows (tenant_id, project_id, config_revision, type_id, flow_key, snapshot) VALUES ($1, $2, 1, 'story', 'wf-default', $3::jsonb)`,
			[]any{tenantID, projectID, flowJSON}},
		{`INSERT INTO entity_types (tenant_id, project_id, id, key, name, visibility, visibility_rules, workflow) VALUES
			($1, $2, 'story', 'story', 'Story', 'project',
			 '[{"match":"all","conditions":[{"fieldId":"hidden_flag","operator":"equals","value":true}],"participants":true}]'::jsonb,
			 '{"initialStatusId":"open","statuses":[{"id":"open","name":"Open","category":"todo"},{"id":"done","name":"Done","category":"done"}]}'::jsonb)`,
			[]any{tenantID, projectID}},
		{`INSERT INTO field_defs (tenant_id, project_id, type_id, id, key, name, kind, position, read_role_ids) VALUES
			($1, $2, 'story', 'public_rank', 'public_rank', 'Rank', 'text', 1, '{}'::text[]),
			($1, $2, 'story', 'secret_note', 'secret_note', 'Secret Note', 'text', 2, ARRAY['reviewer']),
			($1, $2, 'story', 'hidden_flag', 'hidden_flag', 'Hidden', 'boolean', 3, '{}'::text[])`,
			[]any{tenantID, projectID}},
		{`INSERT INTO relation_defs (tenant_id, project_id, id, name, reverse_name, source_type_id, target_type_id, target_max, hierarchy)
			VALUES ($1, $2, $3, 'Child', 'Parent', 'story', 'story', 1, true)`,
			[]any{tenantID, projectID, relID}},
		{`INSERT INTO project_views (tenant_id, project_id, id, created_by_member_id, visibility, revision, settings, access_mode) VALUES
			($1, $2, $3, $4, 'shared', 1, $5::jsonb, 'project'),
			($1, $2, $6, $4, 'private', 1, $7::jsonb, 'project'),
			($1, $2, $8, $4, 'shared', 1, $9::jsonb, 'restricted')`,
			[]any{tenantID, projectID, treeViewID, adminID, treeSettingsJSON, privViewID, privateSettingsJSON, restViewID, restrictedSettingsJSON}},
		{`INSERT INTO project_view_member_grants (tenant_id, project_id, view_id, member_id, role) VALUES ($1, $2, $3, $4, 'collaborator')`,
			[]any{tenantID, projectID, restViewID, editorID}},
		{`INSERT INTO applications (id, tenant_id, name, visibility, scopes) VALUES ($1, $2, 'Views Reader App', 'private', ARRAY['projects:read', 'work_items:read'])`,
			[]any{appID, tenantID}},
		{`INSERT INTO application_installations (tenant_id, id, application_id, authorized_scopes, credential_revision, secret_digest)
			VALUES ($1, $2, $3, ARRAY['projects:read', 'work_items:read'], 1, $4)`,
			[]any{tenantID, installID, appID, installDigest[:]}},
		{`INSERT INTO application_access_tokens (digest, tenant_id, installation_id, credential_revision, scopes, expires_at)
			VALUES ($1, $2, $3, 1, ARRAY['work_items:read'], now() + interval '1 hour')`,
			[]any{appDigest[:], tenantID, installID}},
		{`INSERT INTO application_project_grants (tenant_id, installation_id, project_id, role)
			VALUES ($1, $2, $3, 'viewer')`,
			[]any{tenantID, installID, projectID}},
	}
	for _, stmt := range seedSQL {
		if _, err := db.ExecContext(ctx, stmt.query, stmt.args...); err != nil {
			t.Fatalf("seed failed (%s): %v", stmt.query, err)
		}
	}

	adminSubj, _ := authz.NewMemberSubject(tenantID, adminID)
	editorSubj, _ := authz.NewMemberSubject(tenantID, editorID)
	restrictSubj, _ := authz.NewMemberSubject(tenantID, restrictID)
	otherTenantSubj, _ := authz.NewMemberSubject(otherTen, adminID)
	appSubj, _ := authz.NewInstallationSubject(tenantID, appID, installID)

	adminCaller := queryviews.MemberCaller(adminSubj)
	editorCaller := queryviews.MemberCaller(editorSubj)
	restrictCaller := queryviews.MemberCaller(restrictSubj)
	appCaller := queryviews.InstallationCaller(appSubj, appDigest)

	// 1. Verify Views & View access control, redaction, and cross-tenant isolation.
	adminViews, err := svc.Views(ctx, adminSubj, projectID)
	if err != nil || len(adminViews) != 3 {
		t.Fatalf("admin expected 3 views, got %d err=%v", len(adminViews), err)
	}
	editorViews, err := svc.Views(ctx, editorSubj, projectID)
	if err != nil || len(editorViews) != 2 {
		t.Fatalf("editor expected 2 shared views, got %d err=%v", len(editorViews), err)
	}
	restrictViews, err := svc.Views(ctx, restrictSubj, projectID)
	if err != nil || len(restrictViews) != 1 || restrictViews[0].ID != treeViewID {
		t.Fatalf("restricted viewer expected only project-wide view, got %+v err=%v", restrictViews, err)
	}
	// Protected column secret_note must be redacted from non-admin view settings.
	if restrictViews[0].Columns == nil || slices.Contains(*restrictViews[0].Columns, "secret_note") ||
		!slices.Equal(*restrictViews[0].Columns, []string{"public_rank"}) {
		t.Fatalf("restricted viewer saw protected column in view settings: %+v", restrictViews[0].Columns)
	}
	// Restricted viewer cannot fetch restricted or private view; cross-tenant cannot access project; app cannot call member-only Views/View.
	_, err = svc.View(ctx, restrictSubj, projectID, restViewID)
	requireErrStatusCode(t, err, http.StatusNotFound, "view_not_found")
	_, err = svc.View(ctx, editorSubj, projectID, privViewID)
	requireErrStatusCode(t, err, http.StatusNotFound, "view_not_found")
	_, err = svc.Views(ctx, otherTenantSubj, projectID)
	requireErrStatusCode(t, err, http.StatusNotFound, "project_not_found")
	_, err = svc.Views(ctx, appSubj, projectID)
	requireErrStatusCode(t, err, http.StatusForbidden, "application_operation_forbidden")
	_, err = svc.View(ctx, appSubj, projectID, treeViewID)
	requireErrStatusCode(t, err, http.StatusForbidden, "application_operation_forbidden")

	// 2. Seed visible tree records: 2 roots (rootA with 2 children child1 & child2; rootB standalone).
	rootA := mustUUIDv7(t, 1)
	rootB := mustUUIDv7(t, 2)
	child1 := mustUUIDv7(t, 3)
	child2 := mustUUIDv7(t, 4)
	const secretInitial = "classified-initial-note"
	const secretMutated = "classified-mutated-note"

	insertRecord := func(id, title, rank, secret string, hidden bool) {
		t.Helper()
		attrs, _ := json.Marshal(map[string]any{
			"public_rank": rank,
			"secret_note": secret,
			"hidden_flag": hidden,
		})
		if _, err := db.ExecContext(ctx, `INSERT INTO records
			(tenant_id, project_id, id, type_id, title, status, attributes, config_revision, flow_key)
			VALUES ($1, $2, $3::uuid, 'story', $4, 'open', $5::jsonb, 1, 'wf-default')`,
			tenantID, projectID, id, title, string(attrs)); err != nil {
			t.Fatalf("insert record %s: %v", title, err)
		}
	}
	insertLink := func(sourceID, targetID string) {
		t.Helper()
		if _, err := db.ExecContext(ctx, `INSERT INTO record_links
			(tenant_id, project_id, relation_id, source_type_id, target_type_id, source_id, target_id, hierarchy)
			VALUES ($1, $2, $3, 'story', 'story', $4::uuid, $5::uuid, true)`,
			tenantID, projectID, relID, sourceID, targetID); err != nil {
			t.Fatalf("insert link %s->%s: %v", sourceID, targetID, err)
		}
	}

	insertRecord(rootA, "A Visible Root", "1", secretInitial, false)
	insertRecord(rootB, "B Visible Orphan", "2", secretInitial, false)
	insertRecord(child1, "C Visible Child 1", "3", secretInitial, false)
	insertRecord(child2, "D Visible Child 2", "4", secretInitial, false)
	insertLink(rootA, child1)
	insertLink(rootA, child2)

	// Helper that drains EVERY continuation cursor page and serializes each page to canonical JSON bytes.
	drainTreePages := func(caller queryviews.Caller, query queryviews.TreeQuery) ([][]byte, []queryviews.TreePage) {
		t.Helper()
		var rawPages [][]byte
		var pages []queryviews.TreePage
		cursor := ""
		for step := 0; step < 10; step++ {
			q := query
			q.Cursor = cursor
			page, err := svc.QueryProjectViewTree(ctx, caller, projectID, treeViewID, q)
			if err != nil {
				t.Fatalf("QueryProjectViewTree step %d failed: %v", step, err)
			}
			encoded, err := json.Marshal(page)
			if err != nil {
				t.Fatal(err)
			}
			rawPages = append(rawPages, encoded)
			pages = append(pages, page)
			if page.NextCursor == "" {
				return rawPages, pages
			}
			cursor = page.NextCursor
		}
		t.Fatal("tree cursor pagination did not terminate")
		return nil, nil
	}

	// Capture World A across ALL root continuation pages AND ALL child continuation pages for editor, restricted viewer, and app!
	rootQuery := queryviews.TreeQuery{Limit: 1, ExpandDepth: 2}
	childQuery := queryviews.TreeQuery{ParentID: rootA, ParentLevel: 1, Limit: 1, ExpandDepth: 1}
	type worldSnapshot struct {
		name       string
		caller     queryviews.Caller
		rootPages  [][]byte
		childPages [][]byte
	}
	identities := []worldSnapshot{
		{name: "editor", caller: editorCaller},
		{name: "restricted_viewer", caller: restrictCaller},
		{name: "application", caller: appCaller},
	}
	for i := range identities {
		var rootDecoded, childDecoded []queryviews.TreePage
		identities[i].rootPages, rootDecoded = drainTreePages(identities[i].caller, rootQuery)
		identities[i].childPages, childDecoded = drainTreePages(identities[i].caller, childQuery)
		if len(rootDecoded) != 2 || len(childDecoded) != 2 {
			t.Fatalf("%s expected 2 root pages and 2 child pages, got %d / %d", identities[i].name, len(rootDecoded), len(childDecoded))
		}
		if rootDecoded[0].Rows[0].Record.ID != rootA || rootDecoded[1].Rows[0].Record.ID != rootB {
			t.Fatalf("%s unexpected root pagination order", identities[i].name)
		}
		if childDecoded[0].Rows[0].Record.ID != child1 || childDecoded[1].Rows[0].Record.ID != child2 {
			t.Fatalf("%s unexpected child pagination order", identities[i].name)
		}
	}

	// Capture admin baseline before hidden mutations.
	adminBefore, err := svc.QueryProjectViewTree(ctx, adminCaller, projectID, treeViewID, queryviews.TreeQuery{ExpandDepth: 2})
	if err != nil || len(adminBefore.Rows) != 4 {
		t.Fatalf("admin baseline failed: len=%d err=%v", len(adminBefore.Rows), err)
	}

	// World B mutations: add hidden root (sorts before rootA!), hidden parent above rootB, hidden child under rootA,
	// AND mutate protected secret_note + bump record_field_clocks on child1!
	hiddenRoot := mustUUIDv7(t, 10)
	hiddenParent := mustUUIDv7(t, 11)
	hiddenChild := mustUUIDv7(t, 12)
	insertRecord(hiddenRoot, "0 Hidden Leading Root", "0", secretMutated, true)
	insertRecord(hiddenParent, "Hidden Parent Sentinel", "5", secretMutated, true)
	insertRecord(hiddenChild, "A Hidden Child Sentinel", "6", secretMutated, true)
	insertLink(hiddenParent, rootB)
	insertLink(rootA, hiddenChild)
	if _, err := db.ExecContext(ctx, `UPDATE records SET attributes = jsonb_set(attributes, '{secret_note}', to_jsonb($4::text))
		WHERE (tenant_id, project_id, id) = ($1, $2, $3::uuid)`, tenantID, projectID, child1, secretMutated); err != nil {
		t.Fatalf("update protected field: %v", err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO record_field_clocks (tenant_id, project_id, record_id, field_id, generation, changed_at)
		VALUES ($1, $2, $3::uuid, 'secret_note', 1, now())
		ON CONFLICT (tenant_id, project_id, record_id, field_id)
		DO UPDATE SET generation = record_field_clocks.generation + 1, changed_at = now()`, tenantID, projectID, child1); err != nil {
		t.Fatalf("bump protected field clock: %v", err)
	}

	// Verify World B is BYTE-FOR-BYTE IDENTICAL to World A on EVERY root page and EVERY child page for ALL non-admin identities!
	secrets := []string{hiddenRoot, hiddenParent, hiddenChild, secretInitial, secretMutated}
	for _, id := range identities {
		rootAfter, _ := drainTreePages(id.caller, rootQuery)
		childAfter, _ := drainTreePages(id.caller, childQuery)
		if len(rootAfter) != len(id.rootPages) || len(childAfter) != len(id.childPages) {
			t.Fatalf("%s page count drifted after hidden mutations", id.name)
		}
		for p := range rootAfter {
			if !bytes.Equal(id.rootPages[p], rootAfter[p]) {
				t.Errorf("%s root page %d leaked hidden mutation:\nbefore=%s\nafter =%s", id.name, p+1, id.rootPages[p], rootAfter[p])
			}
			for _, secret := range secrets {
				if bytes.Contains(rootAfter[p], []byte(secret)) {
					t.Errorf("%s root page %d exposed %q", id.name, p+1, secret)
				}
			}
		}
		for p := range childAfter {
			if !bytes.Equal(id.childPages[p], childAfter[p]) {
				t.Errorf("%s child page %d leaked hidden mutation:\nbefore=%s\nafter =%s", id.name, p+1, id.childPages[p], childAfter[p])
			}
			for _, secret := range secrets {
				if bytes.Contains(childAfter[p], []byte(secret)) {
					t.Errorf("%s child page %d exposed %q", id.name, p+1, secret)
				}
			}
		}
		// Protected field search probe must return 0 rows for non-admin callers.
		probed, err := svc.QueryProjectViewTree(ctx, id.caller, projectID, treeViewID, queryviews.TreeQuery{Search: secretMutated, ExpandDepth: 2})
		if err != nil || len(probed.Rows) != 0 {
			t.Fatalf("%s search probed protected field: rows=%d err=%v", id.name, len(probed.Rows), err)
		}
	}

	// Verify admin DOES see hidden records and can search protected field.
	adminSearch, err := svc.QueryProjectViewTree(ctx, adminCaller, projectID, treeViewID, queryviews.TreeQuery{Search: secretMutated, ExpandDepth: 2})
	if err != nil || len(adminSearch.Rows) == 0 {
		t.Fatalf("admin should match protected field search: rows=%d err=%v", len(adminSearch.Rows), err)
	}

	// Verify live application credential enforcement inside REPEATABLE READ snapshot.
	_, err = svc.QueryProjectViewTree(ctx, appCaller, projectID, privViewID, queryviews.TreeQuery{})
	requireErrStatusCode(t, err, http.StatusNotFound, "view_not_found")
	if _, err := db.ExecContext(ctx, `DELETE FROM application_project_grants WHERE tenant_id = $1 AND installation_id = $2`, tenantID, installID); err != nil {
		t.Fatal(err)
	}
	_, err = svc.QueryProjectViewTree(ctx, appCaller, projectID, treeViewID, queryviews.TreeQuery{})
	requireErrStatusCode(t, err, http.StatusNotFound, "project_not_found")
	if _, err := db.ExecContext(ctx, `INSERT INTO application_project_grants (tenant_id, installation_id, project_id, role) VALUES ($1, $2, $3, 'viewer')`,
		tenantID, installID, projectID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `UPDATE application_access_tokens SET scopes = ARRAY['projects:read'] WHERE digest = $1`, appDigest[:]); err != nil {
		t.Fatal(err)
	}
	_, err = svc.QueryProjectViewTree(ctx, appCaller, projectID, treeViewID, queryviews.TreeQuery{})
	requireErrStatusCode(t, err, http.StatusForbidden, "insufficient_scope")
	if _, err := db.ExecContext(ctx, `UPDATE application_access_tokens SET expires_at = now() - interval '1 minute' WHERE digest = $1`, appDigest[:]); err != nil {
		t.Fatal(err)
	}
	_, err = svc.QueryProjectViewTree(ctx, appCaller, projectID, treeViewID, queryviews.TreeQuery{})
	requireErrStatusCode(t, err, http.StatusUnauthorized, "invalid_token")
}
