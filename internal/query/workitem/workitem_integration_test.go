package workitem_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/csv"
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
	"github.com/xuri/excelize/v2"

	"ones.local/backend/internal/authz"
	platformdb "ones.local/backend/internal/platform/db"
	"ones.local/backend/internal/platform/errs"
	queryworkitem "ones.local/backend/internal/query/workitem"
)

func openWorkItemTestDB(t *testing.T, ctx context.Context) *sql.DB {
	t.Helper()
	dsn := os.Getenv("ONES_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set ONES_TEST_DATABASE_URL to enable workitem query PostgreSQL integration tests")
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
	schema := pgx.Identifier{"ones_qwi_" + strings.ReplaceAll(uuid.NewString(), "-", "")}.Sanitize()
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

func execSQL(t *testing.T, ctx context.Context, db *sql.DB, statement string, args ...any) {
	t.Helper()
	if _, err := db.ExecContext(ctx, statement, args...); err != nil {
		t.Fatalf("exec %q: %v", statement, err)
	}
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

type fixtureWorld struct {
	tenantID    string
	spaceID     string
	projA       string
	projB       string
	adminID     string
	readerID    string
	appID       string
	installID   string
	tokenDigest [32]byte
	groupID     string
	recA1       string
	recA2       string
	recA3       string
	recAPriv    string
	recB1       string
	recB2       string
}

func seedWorld(t *testing.T, ctx context.Context, db *sql.DB, suffix string, extraHidden bool) fixtureWorld {
	t.Helper()
	tokenDigest := sha256.Sum256([]byte("test-wi-app-fixture-token-" + suffix))
	secretDigest := sha256.Sum256([]byte("test-wi-app-fixture-secret-" + suffix))
	w := fixtureWorld{
		tenantID:    "tenant-wi-" + suffix,
		spaceID:     "space-wi-" + suffix,
		projA:       "proj-a-" + suffix,
		projB:       "proj-b-" + suffix,
		adminID:     "member-admin-" + suffix,
		readerID:    "member-reader-" + suffix,
		appID:       "app-wi-" + suffix,
		installID:   "inst-wi-" + suffix,
		tokenDigest: tokenDigest,
		groupID:     "grp-secret-" + suffix,
		recA1:       "01950000-0000-7000-8000-000000000001",
		recA2:       "01950000-0000-7000-8000-000000000002",
		recA3:       "01950000-0000-7000-8000-000000000003",
		recAPriv:    "01950000-0000-7000-8000-000000000004",
		recB1:       "01950000-0000-7000-8000-000000000011",
		recB2:       "01950000-0000-7000-8000-000000000012",
	}
	t0 := time.Date(2026, 4, 1, 10, 0, 0, 0, time.UTC)

	execSQL(t, ctx, db, `INSERT INTO tenants (id, name, slug) VALUES ($1, $2, $3)`, w.tenantID, "Tenant "+suffix, "slug-"+suffix)
	execSQL(t, ctx, db, `INSERT INTO tenant_members (tenant_id, id, kind, name) VALUES ($1, $2, 'agent', 'Admin'), ($1, $3, 'agent', 'Reader')`,
		w.tenantID, w.adminID, w.readerID)
	execSQL(t, ctx, db, `INSERT INTO spaces (tenant_id, id, name) VALUES ($1, $2, 'Space')`, w.tenantID, w.spaceID)
	execSQL(t, ctx, db, `INSERT INTO space_members (tenant_id, space_id, member_id, role) VALUES ($1, $2, $3, 'admin'), ($1, $2, $4, 'member')`,
		w.tenantID, w.spaceID, w.adminID, w.readerID)

	execSQL(t, ctx, db, `INSERT INTO tenant_permission_groups (tenant_id, id, name, active) VALUES ($1, $2, 'Secret Group', true)`,
		w.tenantID, w.groupID)
	execSQL(t, ctx, db, `INSERT INTO tenant_permission_group_members (tenant_id, group_id, member_id) VALUES ($1, $2, $3)`,
		w.tenantID, w.groupID, w.adminID)

	// Space business line directory (bl-root -> bl-sub).
	execSQL(t, ctx, db, `INSERT INTO space_business_line_directories (tenant_id, space_id, revision) VALUES ($1, $2, 1)`, w.tenantID, w.spaceID)
	execSQL(t, ctx, db, `INSERT INTO space_business_lines (tenant_id, space_id, id, parent_id, name, sort_position, active, routing_key)
		VALUES ($1, $2, 'bl-root', NULL, 'Core', 0, true, 'core'),
		       ($1, $2, 'bl-sub', 'bl-root', 'Core Sub', 1, true, 'core-sub')`,
		w.tenantID, w.spaceID)

	for _, proj := range []string{w.projA, w.projB} {
		execSQL(t, ctx, db, `INSERT INTO projects (tenant_id, id, name, space_id, created_at, search_metadata_changed_at)
			VALUES ($1, $2, $3, $4, $5, $5)`, w.tenantID, proj, "Project "+proj, w.spaceID, t0)
		execSQL(t, ctx, db, `INSERT INTO project_members (tenant_id, project_id, member_id, role)
			VALUES ($1, $2, $3, 'admin'), ($1, $2, $4, 'viewer')`, w.tenantID, proj, w.adminID, w.readerID)
	}

	// Definition snapshots for projA and projB (projB uses mapped type/field/option keys).
	defA := `{
		"types": [
			{"id":"type-task","key":"task","name":"Task","visibility":"project","fieldBindings":[
				{"fieldId":"f_score"},{"fieldId":"f_secret","readGroupIds":["` + w.groupID + `"]},{"fieldId":"f_prio"},{"fieldId":"f_double"}
			]},
			{"id":"type-secret","key":"secret","name":"Secret","visibility":"project","readGroupIds":["` + w.groupID + `"],"fieldBindings":[]}
		],
		"fields": [
			{"id":"f_score","key":"score","name":"Score","kind":"number"},
			{"id":"f_secret","key":"secret_note","name":"Secret Note","kind":"text"},
			{"id":"f_prio","key":"priority","name":"Priority","kind":"select"},
			{"id":"f_double","key":"double_score","name":"Double Score","kind":"formula","formula":{"resultKind":"number","expression":{"op":"multiply","args":[{"op":"field","fieldId":"f_score"},{"op":"literal","kind":"number","value":"2"}]}}}
		],
		"relations": []
	}`
	defB := `{
		"types": [
			{"id":"type-issue","key":"issue","name":"Issue","visibility":"project","fieldBindings":[
				{"fieldId":"f_weight"},{"fieldId":"f_sev"}
			]}
		],
		"fields": [
			{"id":"f_weight","key":"weight","name":"Weight","kind":"number"},
			{"id":"f_sev","key":"severity","name":"Severity","kind":"select"}
		],
		"relations": []
	}`
	execSQL(t, ctx, db, `INSERT INTO project_config_revisions (tenant_id, project_id, revision, snapshot, definition)
		VALUES ($1, $2, 1, '{}'::jsonb, $3::jsonb), ($1, $4, 1, '{}'::jsonb, $5::jsonb)`,
		w.tenantID, w.projA, defA, w.projB, defB)
	execSQL(t, ctx, db, `UPDATE projects SET current_config_revision = 1 WHERE tenant_id = $1 AND id = ANY($2::text[])`,
		w.tenantID, []string{w.projA, w.projB})

	wfJSON := `{"initialStatusId":"open","statuses":[{"id":"open","name":"Open","category":"todo"},{"id":"done","name":"Done","category":"done"}]}`
	flowSnap := `{"statuses":[{"id":"open","name":"Open","category":"todo"},{"id":"done","name":"Done","category":"done"}],"roles":[]}`
	execSQL(t, ctx, db, `INSERT INTO entity_types (tenant_id, project_id, id, key, name, visibility, read_group_ids, visibility_rules, workflow, action_policy)
		VALUES ($1, $2, 'type-task', 'task', 'Task', 'project', '{}'::text[], '[]'::jsonb, $3::jsonb, '{"export":{"projectEditors":true,"creator":true,"assignees":true,"applications":true}}'::jsonb),
		       ($1, $2, 'type-secret', 'secret', 'Secret', 'project', ARRAY[$4]::text[], '[]'::jsonb, $3::jsonb, '{}'::jsonb),
		       ($1, $5, 'type-issue', 'issue', 'Issue', 'project', '{}'::text[], '[]'::jsonb, $3::jsonb, '{}'::jsonb)`,
		w.tenantID, w.projA, wfJSON, w.groupID, w.projB)
	execSQL(t, ctx, db, `INSERT INTO project_record_flows (tenant_id, project_id, config_revision, type_id, flow_key, snapshot)
		VALUES ($1, $2, 1, 'type-task', 'default', $3::jsonb),
		       ($1, $2, 1, 'type-secret', 'default', $3::jsonb),
		       ($1, $4, 1, 'type-issue', 'default', $3::jsonb)`,
		w.tenantID, w.projA, flowSnap, w.projB)

	formulaJSON := `{"resultKind":"number","expression":{"op":"multiply","args":[{"op":"field","fieldId":"f_score"},{"op":"literal","kind":"number","value":"2"}]}}`
	execSQL(t, ctx, db, `INSERT INTO field_defs (tenant_id, project_id, type_id, id, key, name, kind, position, read_group_ids, read_role_ids, formula)
		VALUES ($1, $2, 'type-task', 'f_score', 'score', 'Score', 'number', 1, '{}'::text[], '{}'::text[], NULL),
		       ($1, $2, 'type-task', 'f_secret', 'secret_note', 'Secret Note', 'text', 2, ARRAY[$3]::text[], '{}'::text[], NULL),
		       ($1, $2, 'type-task', 'f_prio', 'priority', 'Priority', 'select', 3, '{}'::text[], '{}'::text[], NULL),
		       ($1, $2, 'type-task', 'f_double', 'double_score', 'Double Score', 'formula', 4, '{}'::text[], '{}'::text[], $4::jsonb),
		       ($1, $5, 'type-issue', 'f_weight', 'weight', 'Weight', 'number', 1, '{}'::text[], '{}'::text[], NULL),
		       ($1, $5, 'type-issue', 'f_sev', 'severity', 'Severity', 'select', 2, '{}'::text[], '{}'::text[], NULL)`,
		w.tenantID, w.projA, w.groupID, formulaJSON, w.projB)

	execSQL(t, ctx, db, `INSERT INTO field_options (tenant_id, project_id, type_id, field_id, id, label, position)
		VALUES ($1, $2, 'type-task', 'f_prio', 'opt-high', 'High', 1),
		       ($1, $2, 'type-task', 'f_prio', 'opt-low', 'Low', 2),
		       ($1, $3, 'type-issue', 'f_sev', 'opt-p0', 'P0', 1),
		       ($1, $3, 'type-issue', 'f_sev', 'opt-p2', 'P2', 2)`,
		w.tenantID, w.projA, w.projB)

	// Saved view in projA.
	execSQL(t, ctx, db, `INSERT INTO project_views (tenant_id, project_id, id, visibility, revision, access_mode, settings, created_by_member_id, created_at, updated_at, search_metadata_changed_at)
		VALUES ($1, $2, 'view-high', 'shared', 1, 'project',
			'{"name":"High Priority","visibility":"shared","criteriaAudience":"view_readers","typeId":"type-task","mode":"list","filter":{"fieldId":"f_prio","operator":"eq","value":"opt-high"}}'::jsonb,
			$3, $4, $4, $4)`,
		w.tenantID, w.projA, w.adminID, t0)

	secretVal := "classified-A"
	secretClock := int64(1)
	if extraHidden {
		secretVal = "classified-B-mutated"
		secretClock = 9
	}

	// Records in projA (created_at descending: A3 > A2 > A1; score: A1=30, A2=10, A3=20).
	execSQL(t, ctx, db, `INSERT INTO records (tenant_id, project_id, id, type_id, title, status, revision, attributes, business_line_id, business_line_space_id, created_by_member_id, config_revision, flow_key, created_at, updated_at, record_header_changed_at)
		VALUES ($1, $2, $3::uuid, 'type-task', 'Alpha Task', 'open', 1, $4::jsonb, 'bl-sub', $5, $6, 1, 'default', $7, $7, $7),
		       ($1, $2, $8::uuid, 'type-task', 'Beta Task', 'open', 1, $9::jsonb, 'bl-root', $5, $10, 1, 'default', $11, $11, $11),
		       ($1, $2, $12::uuid, 'type-task', 'Gamma Task', 'done', 1, $13::jsonb, NULL, NULL, $6, 1, 'default', $14, $14, $14),
		       ($1, $2, $15::uuid, 'type-secret', 'Secret Item', 'open', 1, '{}'::jsonb, NULL, NULL, $10, 1, 'default', $16, $16, $16)`,
		w.tenantID, w.projA,
		w.recA1, `{"f_score":30,"f_secret":"`+secretVal+`","f_prio":"opt-high"}`, w.spaceID, w.readerID, t0.Add(1*time.Minute),
		w.recA2, `{"f_score":10,"f_secret":"`+secretVal+`","f_prio":"opt-low"}`, w.adminID, t0.Add(2*time.Minute),
		w.recA3, `{"f_score":20,"f_secret":"`+secretVal+`","f_prio":"opt-high"}`, t0.Add(3*time.Minute),
		w.recAPriv, t0.Add(2*time.Minute+30*time.Second))

	// Mutate hidden field clock in World B to verify non-interference on WorkItemRevision!
	execSQL(t, ctx, db, `INSERT INTO record_field_clocks (tenant_id, project_id, record_id, field_id, generation, changed_at)
		VALUES ($1, $2, $3::uuid, 'f_secret', $4, $6), ($1, $2, $5::uuid, 'f_secret', $4, $6)
		ON CONFLICT (tenant_id, project_id, record_id, field_id) DO UPDATE SET generation = EXCLUDED.generation, changed_at = EXCLUDED.changed_at`,
		w.tenantID, w.projA, w.recA1, secretClock, w.recA2, t0.Add(time.Duration(secretClock)*time.Minute))

	// Assign reader to recA3 so export action_policy allows recA1 (creator) & recA3 (assignee), NOT recA2.
	execSQL(t, ctx, db, `INSERT INTO record_assignees (tenant_id, project_id, record_id, member_id) VALUES ($1, $2, $3::uuid, $4)`,
		w.tenantID, w.projA, w.recA3, w.readerID)

	// Records in projB (weight: B1=25 P0, B2=5 P2).
	execSQL(t, ctx, db, `INSERT INTO records (tenant_id, project_id, id, type_id, title, status, revision, attributes, created_by_member_id, config_revision, flow_key, created_at, updated_at, record_header_changed_at)
		VALUES ($1, $2, $3::uuid, 'type-issue', 'Issue One', 'open', 1, '{"f_weight":25,"f_sev":"opt-p0"}'::jsonb, $4, 1, 'default', $5, $5, $5),
		       ($1, $2, $6::uuid, 'type-issue', 'Issue Two', 'open', 1, '{"f_weight":5,"f_sev":"opt-p2"}'::jsonb, $4, 1, 'default', $7, $7, $7)`,
		w.tenantID, w.projB, w.recB1, w.adminID, t0.Add(4*time.Minute), w.recB2, t0.Add(30*time.Second))

	if extraHidden {
		// Insert extra hidden records in restricted type interleaving timestamps & titles.
		for i := byte(50); i < 56; i++ {
			id := mustUUIDv7(t, i)
			ts := t0.Add(time.Duration(i) * time.Second)
			execSQL(t, ctx, db, `INSERT INTO records (tenant_id, project_id, id, type_id, title, status, revision, attributes, created_by_member_id, config_revision, flow_key, created_at, updated_at, record_header_changed_at)
				VALUES ($1, $2, $3::uuid, 'type-secret', $4, 'open', 1, '{}'::jsonb, $5, 1, 'default', $6, $6, $6)`,
				w.tenantID, w.projA, id, "Aardvark Hidden "+string('A'+i-50), w.adminID, ts)
		}
	}

	// Register an app installation with work_items:read on projA.
	execSQL(t, ctx, db, `INSERT INTO applications (id, tenant_id, name, visibility, scopes) VALUES ($1, $2, 'WI App', 'private', ARRAY['work_items:read']::text[])`, w.appID, w.tenantID)
	execSQL(t, ctx, db, `INSERT INTO application_installations (tenant_id, id, application_id, authorized_scopes, credential_revision, secret_digest)
		VALUES ($1, $2, $3, ARRAY['work_items:read']::text[], 1, $4)`,
		w.tenantID, w.installID, w.appID, secretDigest[:])
	execSQL(t, ctx, db, `INSERT INTO application_access_tokens (digest, tenant_id, installation_id, scopes, credential_revision, expires_at)
		VALUES ($1, $2, $3, ARRAY['work_items:read']::text[], 1, now() + interval '1 hour')`,
		tokenDigest[:], w.tenantID, w.installID)
	execSQL(t, ctx, db, `INSERT INTO application_project_grants (tenant_id, installation_id, project_id, role)
		VALUES ($1, $2, $3, 'viewer')`, w.tenantID, w.installID, w.projA)

	return w
}

func TestWorkItemQuerySingleCrossExportAndTwoWorldNonInterferenceOnPostgres(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	db := openWorkItemTestDB(t, ctx)
	db.SetMaxOpenConns(4)
	svc := queryworkitem.NewService(platformdb.NewTxManager(db))

	wA := seedWorld(t, ctx, db, "worlda", false)
	wB := seedWorld(t, ctx, db, "worldb", true)

	adminSubA, err := authz.NewMemberSubject(wA.tenantID, wA.adminID)
	if err != nil {
		t.Fatal(err)
	}
	readerSubA, err := authz.NewMemberSubject(wA.tenantID, wA.readerID)
	if err != nil {
		t.Fatal(err)
	}
	readerSubB, err := authz.NewMemberSubject(wB.tenantID, wB.readerID)
	if err != nil {
		t.Fatal(err)
	}
	instSubA, err := authz.NewInstallationSubject(wA.tenantID, wA.appID, wA.installID)
	if err != nil {
		t.Fatal(err)
	}

	adminA := queryworkitem.MemberCaller(adminSubA)
	readerA := queryworkitem.MemberCaller(readerSubA)
	readerB := queryworkitem.MemberCaller(readerSubB)
	installA := queryworkitem.InstallationCaller(instSubA, wA.tokenDigest)

	// 1. Admin sees all 4 records including secret type & f_secret field; reader sees only 3 & f_secret redacted.
	adminPage, err := svc.QueryRecords(ctx, adminA, wA.projA, queryworkitem.RecordQueryInput{Limit: 10})
	if err != nil {
		t.Fatalf("admin QueryRecords: %v", err)
	}
	if len(adminPage.Items) != 4 {
		t.Fatalf("admin items = %d, want 4", len(adminPage.Items))
	}
	for _, item := range adminPage.Items {
		if item.ID == wA.recA1 && string(item.Values["f_double"]) != `"60"` {
			t.Fatalf("admin formula f_double = %s, want %q", string(item.Values["f_double"]), `"60"`)
		}
		if item.ID == wA.recA1 && string(item.Values["f_secret"]) != `"classified-A"` {
			t.Fatalf("admin should read f_secret, got %s", string(item.Values["f_secret"]))
		}
	}

	// 2. Saved view: reader can query, installation MUST get 403 application_operation_forbidden.
	viewPage, err := svc.QueryRecords(ctx, readerA, wA.projA, queryworkitem.RecordQueryInput{ViewID: "view-high", Limit: 10})
	if err != nil {
		t.Fatalf("reader view QueryRecords: %v", err)
	}
	if len(viewPage.Items) != 2 || viewPage.ViewRevision == "" {
		t.Fatalf("view items = %d, rev = %q, want 2 & non-empty rev", len(viewPage.Items), viewPage.ViewRevision)
	}
	_, err = svc.QueryRecords(ctx, installA, wA.projA, queryworkitem.RecordQueryInput{ViewID: "view-high", Limit: 10})
	requireErrStatusCode(t, err, http.StatusForbidden, "application_operation_forbidden")

	// Installation CAN list records without viewId and sees only public records/fields.
	instPage, err := svc.QueryRecords(ctx, installA, wA.projA, queryworkitem.RecordQueryInput{Limit: 10})
	if err != nil {
		t.Fatalf("installation QueryRecords: %v", err)
	}
	if len(instPage.Items) != 3 {
		t.Fatalf("installation items = %d, want 3", len(instPage.Items))
	}
	for _, item := range instPage.Items {
		if _, leaked := item.Values["f_secret"]; leaked {
			t.Fatalf("installation leaked restricted field f_secret on %s", item.ID)
		}
	}

	// 3. Business line filter (hierarchy includeDescendants).
	blPage, err := svc.QueryRecords(ctx, readerA, wA.projA, queryworkitem.RecordQueryInput{
		BusinessLineFilter: &queryworkitem.BusinessLineFilter{LineIDs: []string{"bl-root"}, IncludeDescendants: true},
		Limit:              10,
	})
	if err != nil {
		t.Fatalf("businessLineFilter QueryRecords: %v", err)
	}
	if len(blPage.Items) != 2 {
		t.Fatalf("businessLineFilter items = %d, want 2 (bl-root + bl-sub)", len(blPage.Items))
	}

	// 4. Formula sort + filter (double_score DESC -> recA1(60), recA3(40), recA2(20)) with page size 1.
	formulaInput := queryworkitem.RecordQueryInput{
		TypeIDs:     []string{"type-task"},
		FormulaSort: &queryworkitem.RecordFormulaSort{FieldID: "f_double", Direction: "desc"},
		Limit:       1,
	}
	var gotFormulaIDs []string
	cursor := ""
	for {
		formulaInput.Cursor = cursor
		page, err := svc.QueryRecords(ctx, readerA, wA.projA, formulaInput)
		if err != nil {
			t.Fatalf("formula page cursor=%q: %v", cursor, err)
		}
		for _, item := range page.Items {
			gotFormulaIDs = append(gotFormulaIDs, item.ID)
		}
		if page.NextCursor == "" {
			break
		}
		cursor = page.NextCursor
	}
	wantFormulaIDs := []string{wA.recA1, wA.recA3, wA.recA2}
	if !slices.Equal(gotFormulaIDs, wantFormulaIDs) {
		t.Fatalf("formula sorted IDs = %v, want %v", gotFormulaIDs, wantFormulaIDs)
	}

	// 5. Cross-project mapped query with portable filter & scalar numeric sort DESC, paginated limit=2.
	crossInputFor := func(w fixtureWorld) queryworkitem.CrossProjectRecordQueryInput {
		return queryworkitem.CrossProjectRecordQueryInput{
			Projects: []queryworkitem.CrossRecordProjectQuery{
				{ProjectID: w.projA},
				{
					ProjectID:    w.projB,
					TypeMappings: []queryworkitem.CrossProjectRecordTypeMapping{{TypeKey: "task", ProjectTypeKey: "issue"}},
					FieldMappings: []queryworkitem.CrossProjectRecordFieldMapping{
						{FieldKey: "score", ProjectFieldKey: "weight"},
						{
							FieldKey:        "priority",
							ProjectFieldKey: "severity",
							OptionMappings:  []queryworkitem.CrossProjectRecordOptionMapping{{Label: "High", ProjectLabel: "P0"}},
						},
					},
				},
			},
			Shared: &queryworkitem.CrossProjectRecordSharedCriteria{
				TypeKeys: []string{"task"},
				Filter:   &queryworkitem.PortableFilter{FieldKey: "priority", FieldKind: "select", Operator: "eq", Value: json.RawMessage(`"High"`)},
			},
			Sort:  &queryworkitem.CrossProjectRecordSort{FieldKey: "score", FieldKind: "number", Direction: "desc"},
			Limit: 2,
		}
	}
	var crossIDs []string
	crossCursor := ""
	crossReqA := crossInputFor(wA)
	for {
		crossReqA.Cursor = crossCursor
		page, err := svc.QueryRecordsAcrossProjects(ctx, readerA, crossReqA)
		if err != nil {
			t.Fatalf("cross-project sorted page: %v", err)
		}
		for _, item := range page.Items {
			crossIDs = append(crossIDs, item.ID)
		}
		if page.NextCursor == "" {
			break
		}
		crossCursor = page.NextCursor
	}
	wantCrossIDs := []string{wA.recA1, wA.recB1, wA.recA3}
	if !slices.Equal(crossIDs, wantCrossIDs) {
		t.Fatalf("cross-project sorted mapped IDs = %v, want %v", crossIDs, wantCrossIDs)
	}

	// 6. ExportRecords: CSV & XLSX (importable), enforcing export action_policy (reader exports recA1 & recA3, NOT recA2) & redacting f_secret.
	csvRes, err := svc.ExportRecords(ctx, readerA, wA.projA, queryworkitem.RecordExportInput{
		Columns: []string{"__id", "__title", "f_score", "f_double", "f_secret"},
		Format:  queryworkitem.FormatCSV,
	})
	if err != nil {
		t.Fatalf("reader ExportRecords CSV: %v", err)
	}
	if csvRes.Count != 2 {
		t.Fatalf("reader CSV export count = %d, want 2 (action_policy excludes recA2)", csvRes.Count)
	}
	csvRows, err := csv.NewReader(bytes.NewReader(csvRes.Content)).ReadAll()
	if err != nil || len(csvRows) != 3 {
		t.Fatalf("parse CSV rows = %v, err = %v", csvRows, err)
	}
	for _, r := range csvRows[1:] {
		if r[4] != "" {
			t.Fatalf("CSV leaked hidden field f_secret: %v", r)
		}
	}

	xlsxRes, err := svc.ExportRecords(ctx, readerA, wA.projA, queryworkitem.RecordExportInput{
		Columns:    []string{"__id", "__title", "f_score", "f_secret"},
		Format:     queryworkitem.FormatXLSX,
		Importable: true,
	})
	if err != nil {
		t.Fatalf("reader ExportRecords XLSX: %v", err)
	}
	wb, err := excelize.OpenReader(bytes.NewReader(xlsxRes.Content))
	if err != nil {
		t.Fatalf("open XLSX: %v", err)
	}
	defer func() { _ = wb.Close() }()
	sheetRows, err := wb.GetRows("工作项导入")
	if err != nil || len(sheetRows) != 4 {
		t.Fatalf("XLSX importable rows = %d (want 2 headers + 2 rows), err = %v", len(sheetRows), err)
	}

	// RecordIDs with unavailable item -> 404 unless OmitUnavailable: true.
	_, err = svc.ExportRecords(ctx, readerA, wA.projA, queryworkitem.RecordExportInput{
		RecordIDs: []string{wA.recA1, wA.recAPriv},
		Columns:   []string{"__id"},
	})
	requireErrStatusCode(t, err, http.StatusNotFound, "record_export_unavailable")
	omitRes, err := svc.ExportRecords(ctx, readerA, wA.projA, queryworkitem.RecordExportInput{
		RecordIDs:       []string{wA.recA1, wA.recAPriv},
		OmitUnavailable: true,
		Columns:         []string{"__id"},
	})
	if err != nil || omitRes.Count != 1 {
		t.Fatalf("OmitUnavailable export count = %d, err = %v", omitRes.Count, err)
	}

	// 7. Two-World Non-Interference across ALL continuation cursor pages & hidden-field redaction.
	collectAllSinglePages := func(caller queryworkitem.Caller, projID string, req queryworkitem.RecordQueryInput) []queryworkitem.RecordQueryPage {
		var pages []queryworkitem.RecordQueryPage
		cur := ""
		for {
			req.Cursor = cur
			page, err := svc.QueryRecords(ctx, caller, projID, req)
			if err != nil {
				t.Fatalf("collectAllSinglePages sort=%q formula=%v: %v", req.Sort, req.FormulaSort != nil, err)
			}
			pages = append(pages, page)
			if page.NextCursor == "" {
				break
			}
			cur = page.NextCursor
		}
		return pages
	}
	assertPagesEquivalent := func(name string, pagesA, pagesB []queryworkitem.RecordQueryPage) {
		t.Helper()
		if len(pagesA) != len(pagesB) || len(pagesA) < 2 {
			t.Fatalf("%s: page counts A=%d B=%d (want equal and >=2)", name, len(pagesA), len(pagesB))
		}
		for i := range pagesA {
			if len(pagesA[i].Items) != len(pagesB[i].Items) {
				t.Fatalf("%s page %d item count A=%d B=%d", name, i, len(pagesA[i].Items), len(pagesB[i].Items))
			}
			if (pagesA[i].NextCursor == "") != (pagesB[i].NextCursor == "") {
				t.Fatalf("%s page %d cursor presence mismatch", name, i)
			}
			for j := range pagesA[i].Items {
				ia, ib := pagesA[i].Items[j], pagesB[i].Items[j]
				if ia.ID != ib.ID || ia.Title != ib.Title || ia.Status != ib.Status ||
					ia.DisplayCode != ib.DisplayCode || ia.BusinessLineID != ib.BusinessLineID {
					t.Fatalf("%s page %d item %d mismatch: A=%+v B=%+v", name, i, j, ia, ib)
				}
				if _, leaked := ia.Values["f_secret"]; leaked {
					t.Fatalf("%s leaked hidden field in world A", name)
				}
				if _, leaked := ib.Values["f_secret"]; leaked {
					t.Fatalf("%s leaked hidden field in world B", name)
				}
				rawA, _ := json.Marshal(ia.Values)
				rawB, _ := json.Marshal(ib.Values)
				if !bytes.Equal(rawA, rawB) {
					t.Fatalf("%s page %d item %d values differ: A=%s B=%s", name, i, j, rawA, rawB)
				}
			}
		}
	}

	assertPagesEquivalent("default-desc",
		collectAllSinglePages(readerA, wA.projA, queryworkitem.RecordQueryInput{Limit: 1}),
		collectAllSinglePages(readerB, wB.projA, queryworkitem.RecordQueryInput{Limit: 1}))
	assertPagesEquivalent("title-asc",
		collectAllSinglePages(readerA, wA.projA, queryworkitem.RecordQueryInput{Sort: "title_asc", Limit: 1}),
		collectAllSinglePages(readerB, wB.projA, queryworkitem.RecordQueryInput{Sort: "title_asc", Limit: 1}))
	assertPagesEquivalent("formula-desc",
		collectAllSinglePages(readerA, wA.projA, queryworkitem.RecordQueryInput{TypeIDs: []string{"type-task"}, FormulaSort: &queryworkitem.RecordFormulaSort{FieldID: "f_double", Direction: "desc"}, Limit: 1}),
		collectAllSinglePages(readerB, wB.projA, queryworkitem.RecordQueryInput{TypeIDs: []string{"type-task"}, FormulaSort: &queryworkitem.RecordFormulaSort{FieldID: "f_double", Direction: "desc"}, Limit: 1}))

	// Two-world non-interference for cross-project sorted pagination.
	collectCrossPages := func(caller queryworkitem.Caller, req queryworkitem.CrossProjectRecordQueryInput) []queryworkitem.CrossProjectRecordQueryPage {
		var pages []queryworkitem.CrossProjectRecordQueryPage
		cur := ""
		for {
			req.Cursor = cur
			page, err := svc.QueryRecordsAcrossProjects(ctx, caller, req)
			if err != nil {
				t.Fatalf("collectCrossPages: %v", err)
			}
			pages = append(pages, page)
			if page.NextCursor == "" {
				break
			}
			cur = page.NextCursor
		}
		return pages
	}
	crossPagesA := collectCrossPages(readerA, crossInputFor(wA))
	crossPagesB := collectCrossPages(readerB, crossInputFor(wB))
	if len(crossPagesA) != len(crossPagesB) || len(crossPagesA) < 2 {
		t.Fatalf("cross-project two-world page counts A=%d B=%d", len(crossPagesA), len(crossPagesB))
	}
	for i := range crossPagesA {
		if len(crossPagesA[i].Items) != len(crossPagesB[i].Items) {
			t.Fatalf("cross page %d len A=%d B=%d", i, len(crossPagesA[i].Items), len(crossPagesB[i].Items))
		}
		for j := range crossPagesA[i].Items {
			if crossPagesA[i].Items[j].ID != crossPagesB[i].Items[j].ID {
				t.Fatalf("cross page %d item %d mismatch", i, j)
			}
		}
	}

	// Two-world non-interference for CSV export.
	expA, err := svc.ExportRecords(ctx, readerA, wA.projA, queryworkitem.RecordExportInput{Columns: []string{"__id", "__title", "f_score", "f_secret"}})
	if err != nil {
		t.Fatalf("export world A: %v", err)
	}
	expB, err := svc.ExportRecords(ctx, readerB, wB.projA, queryworkitem.RecordExportInput{Columns: []string{"__id", "__title", "f_score", "f_secret"}})
	if err != nil {
		t.Fatalf("export world B: %v", err)
	}
	if !bytes.Equal(expA.Content, expB.Content) {
		t.Fatalf("two-world CSV export differs:\nA=%s\nB=%s", expA.Content, expB.Content)
	}

	// Verify WorkItemRevision non-interference within the SAME tenant/project when mutating a hidden field clock!
	revBefore, err := svc.QueryRecords(ctx, readerA, wA.projA, queryworkitem.RecordQueryInput{Limit: 10})
	if err != nil {
		t.Fatalf("revBefore: %v", err)
	}
	execSQL(t, ctx, db, `UPDATE record_field_clocks SET generation = generation + 5 WHERE tenant_id = $1 AND project_id = $2 AND field_id = 'f_secret'`, wA.tenantID, wA.projA)
	execSQL(t, ctx, db, `UPDATE records SET attributes = jsonb_set(attributes, '{f_secret}', '"mutated-secret"'::jsonb) WHERE tenant_id = $1 AND project_id = $2 AND id = $3::uuid`, wA.tenantID, wA.projA, wA.recA1)
	revAfter, err := svc.QueryRecords(ctx, readerA, wA.projA, queryworkitem.RecordQueryInput{Limit: 10})
	if err != nil {
		t.Fatalf("revAfter: %v", err)
	}
	for i := range revBefore.Items {
		if revBefore.Items[i].WorkItemRevision != revAfter.Items[i].WorkItemRevision {
			t.Fatalf("hidden field mutation changed WorkItemRevision on %s: before=%s after=%s",
				revBefore.Items[i].ID, revBefore.Items[i].WorkItemRevision, revAfter.Items[i].WorkItemRevision)
		}
	}
}
