package panorama_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	panoramaquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/panorama"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	querypanorama "github.com/AsterLabsHQ/aster-server/internal/data/query/panorama"
	platformschema "github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/internal/service/httperr"
)

func openPanoramaTestDB(t *testing.T, ctx context.Context) *sql.DB {
	t.Helper()
	dsn := os.Getenv("ONES_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set ONES_TEST_DATABASE_URL to enable panorama PostgreSQL integration tests")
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
	schema := pgx.Identifier{"ones_qpan_" + strings.ReplaceAll(uuid.NewString(), "-", "")}.Sanitize()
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

func requireErrStatusCode(t *testing.T, err error, status int, code string) {
	t.Helper()
	if err == nil {
		t.Fatalf("expected error %d %s, got nil", status, code)
	}
	mapped := httperr.MapHTTP(err)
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

func mustMemberSubject(t *testing.T, tenantID, memberID string) authz.Subject {
	t.Helper()
	subject, err := authz.NewMemberSubject(tenantID, memberID)
	if err != nil {
		t.Fatal(err)
	}
	return subject
}

func mustInstallSubject(t *testing.T, tenantID, appID, installID string) authz.Subject {
	t.Helper()
	subject, err := authz.NewInstallationSubject(tenantID, appID, installID)
	if err != nil {
		t.Fatal(err)
	}
	return subject
}

func execSQL(t *testing.T, ctx context.Context, db *sql.DB, stmt string, args ...any) {
	t.Helper()
	if _, err := db.ExecContext(ctx, stmt, args...); err != nil {
		t.Fatalf("exec %q: %v", stmt, err)
	}
}

func TestPanoramaViewQueryOperationsAndTwoWorldCursorNonInterferenceOnPostgres(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	db := openPanoramaTestDB(t, ctx)
	svc := querypanorama.NewService(platformdb.NewTxManager(db))

	const (
		tenantID   = "tenant-qpan"
		spaceID    = "space-qpan"
		projA      = "proj-pan-a"
		projB      = "proj-pan-b"
		projHidden = "proj-pan-hidden"
		adminID    = "member-admin"
		viewerID   = "member-viewer"
		outsiderID = "member-outsider"
		viewID     = "view-pan-main"
	)

	flowJSON := `{"statuses":[{"id":"open","name":"Open","category":"todo"},{"id":"done","name":"Done","category":"done"}]}`
	defJSON := `{"revision":1,"types":[{"id":"bug","workflowIds":["wf-bug"]},{"id":"secret_bug","visibility":"participants","workflowIds":["wf-bug"]}],"workflows":[{"id":"wf-bug","statuses":[{"id":"open","name":"Open","category":"todo"},{"id":"done","name":"Done","category":"done"}]}]}`
	viewSettingsJSON := `{
		"scope": "condition",
		"name": "Cross-project Bug Panorama",
		"spaceId": "` + spaceID + `",
		"visibility": "shared",
		"sort": "title_asc",
		"sources": [
			{"projectId": "` + projA + `", "typeId": "bug"},
			{"projectId": "` + projB + `", "typeId": "bug"},
			{"projectId": "` + projA + `", "typeId": "secret_bug"},
			{"projectId": "` + projHidden + `", "typeId": "bug"}
		],
		"columnKinds": {"priority": "select", "effort": "number", "secret-note": "text"},
		"columns": [
			{
				"id": "priority",
				"name": "Priority",
				"mappings": [
					{"projectId": "` + projA + `", "typeId": "bug", "fieldId": "prio"},
					{"projectId": "` + projB + `", "typeId": "bug", "fieldId": "prio"},
					{"projectId": "` + projHidden + `", "typeId": "bug", "fieldId": "prio"}
				]
			},
			{
				"id": "effort",
				"name": "Effort",
				"mappings": [
					{"projectId": "` + projA + `", "typeId": "bug", "fieldId": "est"},
					{"projectId": "` + projB + `", "typeId": "bug", "fieldId": "est"},
					{"projectId": "` + projHidden + `", "typeId": "bug", "fieldId": "est"}
				]
			},
			{
				"id": "secret-note",
				"name": "Secret Note",
				"mappings": [
					{"projectId": "` + projA + `", "typeId": "bug", "fieldId": "note"},
					{"projectId": "` + projB + `", "typeId": "bug", "fieldId": "note"}
				]
			}
		]
	}`

	execSQL(t, ctx, db, `INSERT INTO tenants (id, name, slug) VALUES ($1, 'Panorama Tenant', 'pan-tenant')`, tenantID)
	execSQL(t, ctx, db, `INSERT INTO tenant_members (tenant_id, id, kind, name) VALUES
		($1, $2, 'agent', 'Admin'), ($1, $3, 'agent', 'Viewer'), ($1, $4, 'agent', 'Outsider')`,
		tenantID, adminID, viewerID, outsiderID)
	execSQL(t, ctx, db, `INSERT INTO spaces (tenant_id, id, name) VALUES ($1, $2, 'Panorama Space')`, tenantID, spaceID)
	execSQL(t, ctx, db, `INSERT INTO space_members (tenant_id, space_id, member_id, role) VALUES
		($1, $2, $3, 'admin'), ($1, $2, $4, 'member')`, tenantID, spaceID, adminID, viewerID)
	execSQL(t, ctx, db, `INSERT INTO projects (tenant_id, id, name, space_id) VALUES
		($1, $2, 'Project A', $5), ($1, $3, 'Project B', $5), ($1, $4, 'Hidden Project', $5)`,
		tenantID, projA, projB, projHidden, spaceID)
	execSQL(t, ctx, db, `INSERT INTO project_members (tenant_id, project_id, member_id, role) VALUES
		($1, $2, $5, 'admin'), ($1, $2, $6, 'viewer'),
		($1, $3, $5, 'admin'), ($1, $3, $6, 'viewer'),
		($1, $4, $5, 'admin')`,
		tenantID, projA, projB, projHidden, adminID, viewerID)
	for _, pid := range []string{projA, projB, projHidden} {
		execSQL(t, ctx, db, `INSERT INTO project_config_revisions (tenant_id, project_id, revision, snapshot, definition) VALUES ($1, $2, 1, '{}'::jsonb, $3::jsonb)`, tenantID, pid, defJSON)
		execSQL(t, ctx, db, `UPDATE projects SET current_config_revision = 1 WHERE tenant_id = $1 AND id = $2`, tenantID, pid)
		execSQL(t, ctx, db, `INSERT INTO project_record_flows (tenant_id, project_id, config_revision, type_id, flow_key, snapshot) VALUES
			($1, $2, 1, 'bug', 'wf-bug', $3::jsonb), ($1, $2, 1, 'secret_bug', 'wf-bug', $3::jsonb)`, tenantID, pid, flowJSON)
		execSQL(t, ctx, db, `INSERT INTO entity_types (tenant_id, project_id, id, key, name, is_task, visibility, visibility_rules, workflow) VALUES
			($1, $2, 'bug', 'bug', 'Bug', false, 'project', '[]'::jsonb, $3::jsonb),
			($1, $2, 'secret_bug', 'secret_bug', 'Secret Bug', false, 'participants', '[]'::jsonb, $3::jsonb)`,
			tenantID, pid, flowJSON)
		execSQL(t, ctx, db, `INSERT INTO field_defs (tenant_id, project_id, type_id, id, key, name, kind, position, read_role_ids) VALUES
			($1, $2, 'bug', 'prio', 'prio', 'Priority', 'select', 1, '{}'::text[]),
			($1, $2, 'bug', 'est', 'est', 'Estimate', 'number', 2, '{}'::text[]),
			($1, $2, 'bug', 'note', 'note', 'Private Note', 'text', 3, ARRAY['qa'])`,
			tenantID, pid)
		execSQL(t, ctx, db, `INSERT INTO field_options (tenant_id, project_id, type_id, field_id, id, label, position) VALUES
			($1, $2, 'bug', 'prio', 'high', 'High', 1),
			($1, $2, 'bug', 'prio', 'low', 'Low', 2)`,
			tenantID, pid)
	}
	execSQL(t, ctx, db, `INSERT INTO panorama_views (tenant_id, space_id, id, created_by_member_id, visibility, revision, settings, access_mode)
		VALUES ($1, $2, $3, $4, 'shared', 1, $5::jsonb, 'space')`,
		tenantID, spaceID, viewID, adminID, viewSettingsJSON)

	recA1 := mustUUIDv7(t, 0x01)
	recB1 := mustUUIDv7(t, 0x02)
	recA2 := mustUUIDv7(t, 0x03)
	recHiddenProj := mustUUIDv7(t, 0x04)
	recHiddenType := mustUUIDv7(t, 0x05)

	insertRec := func(projID, id, typeID, title, attrs string) {
		execSQL(t, ctx, db, `INSERT INTO records (tenant_id, project_id, id, type_id, title, status, attributes, revision, config_revision, flow_key, created_at, updated_at)
			VALUES ($1, $2, $3::uuid, $4, $5, 'open', $6::jsonb, 1, 1, 'wf-bug', '2026-06-01T10:00:00Z', '2026-06-01T10:00:00Z')`,
			tenantID, projID, id, typeID, title, attrs)
	}
	insertRec(projA, recA1, "bug", "Alpha bug", `{"prio":"high","est":30,"note":"secret-before"}`)
	insertRec(projB, recB1, "bug", "Beta bug", `{"prio":"low","est":10,"note":"secret-b"}`)
	insertRec(projA, recA2, "bug", "Gamma bug", `{"prio":"high","est":20,"note":"secret-g"}`)

	viewer := mustMemberSubject(t, tenantID, viewerID)
	outsider := mustMemberSubject(t, tenantID, outsiderID)
	app := mustInstallSubject(t, tenantID, "app-pan", "inst-pan")

	// Access control checks
	_, err := svc.QueryPanoramaView(ctx, app, viewID, panoramaquery.ViewQueryInput{})
	requireErrStatusCode(t, err, http.StatusForbidden, "application_operation_forbidden")
	_, err = svc.QueryPanoramaView(ctx, outsider, viewID, panoramaquery.ViewQueryInput{})
	requireErrStatusCode(t, err, http.StatusNotFound, "panorama_view_not_found")

	readAllPages := func(input panoramaquery.ViewQueryInput, expectedOrder []string) []panoramaquery.ViewPage {
		t.Helper()
		var pages []panoramaquery.ViewPage
		var ids []string
		cursor := ""
		for range len(expectedOrder) {
			q := input
			q.Limit = 1
			q.Cursor = cursor
			page, err := svc.QueryPanoramaView(ctx, viewer, viewID, q)
			if err != nil {
				t.Fatalf("QueryPanoramaView(cursor=%q): %v", cursor, err)
			}
			if len(page.Items) != 1 {
				t.Fatalf("expected 1 item, got %d (%+v)", len(page.Items), page)
			}
			if _, leaked := page.Items[0].Record.Values["secret-note"]; leaked {
				t.Fatalf("protected field leaked to viewer: %+v", page.Items[0])
			}
			pages = append(pages, page)
			ids = append(ids, page.Items[0].Record.ID)
			cursor = page.NextCursor
		}
		if cursor != "" {
			t.Fatalf("expected terminal cursor, got %q", cursor)
		}
		if !slices.Equal(ids, expectedOrder) {
			t.Fatalf("got order %v, want %v", ids, expectedOrder)
		}
		return pages
	}

	// World A: read all pages of BOTH basic query and mapped-column operations query
	basicInput := panoramaquery.ViewQueryInput{}
	basicWorldA := readAllPages(basicInput, []string{recA1, recB1, recA2})

	opsInput := panoramaquery.ViewQueryInput{
		GroupColumnID: "priority",
		SortColumnID:  "effort",
		SortDirection: "desc",
		Filter: &panoramaquery.RecordQueryFilter{
			FieldID:  "effort",
			Operator: "gte",
			Value:    json.RawMessage(`10`),
		},
	}
	// Group "High" (est 30, 20) before "Low" (est 10)
	opsWorldA := readAllPages(opsInput, []string{recA1, recA2, recB1})
	if opsWorldA[0].Items[0].GroupValue == nil || *opsWorldA[0].Items[0].GroupValue != "High" {
		t.Fatalf("expected group value High, got %+v", opsWorldA[0].Items[0])
	}

	// Mutate secrets invisible to viewer between World A and World B:
	// 1. Add record in hidden unauthorized project source
	insertRec(projHidden, recHiddenProj, "bug", "Aardvark hidden project bug", `{"prio":"high","est":999,"note":"top-secret"}`)
	// 2. Add record in participants-only type inside visible project A
	insertRec(projA, recHiddenType, "secret_bug", "Aardvark hidden participant bug", `{}`)
	// 3. Mutate read-restricted field on visible record A1 (bumping record revision, NOT header generation)
	execSQL(t, ctx, db, `UPDATE records SET attributes = jsonb_set(attributes, '{note}', '"secret-after"'::jsonb), revision = revision + 1
		WHERE tenant_id = $1 AND project_id = $2 AND id = $3::uuid`, tenantID, projA, recA1)

	assertJSONEqual := func(label string, a, b any) {
		t.Helper()
		rawA, err := json.Marshal(a)
		if err != nil {
			t.Fatalf("%s marshal A: %v", label, err)
		}
		rawB, err := json.Marshal(b)
		if err != nil {
			t.Fatalf("%s marshal B: %v", label, err)
		}
		if string(rawA) != string(rawB) {
			t.Fatalf("%s violated two-world non-interference:\nworldA=%s\nworldB=%s", label, rawA, rawB)
		}
	}

	// World B: fresh pagination across ALL pages must be byte-for-byte identical on the wire to World A
	basicWorldB := readAllPages(basicInput, []string{recA1, recB1, recA2})
	assertJSONEqual("basic QueryPanoramaView", basicWorldA, basicWorldB)
	opsWorldB := readAllPages(opsInput, []string{recA1, recA2, recB1})
	assertJSONEqual("operations QueryPanoramaView", opsWorldA, opsWorldB)

	// World A continuation cursors must ALSO work identically in World B!
	for i := 0; i < len(basicWorldA)-1; i++ {
		q := basicInput
		q.Limit = 1
		q.Cursor = basicWorldA[i].NextCursor
		got, err := svc.QueryPanoramaView(ctx, viewer, viewID, q)
		if err != nil {
			t.Fatalf("basic World A cursor %d failed in World B: %v", i, err)
		}
		assertJSONEqual("basic World A cursor continuation", got, basicWorldA[i+1])
	}
	for i := 0; i < len(opsWorldA)-1; i++ {
		q := opsInput
		q.Limit = 1
		q.Cursor = opsWorldA[i].NextCursor
		got, err := svc.QueryPanoramaView(ctx, viewer, viewID, q)
		if err != nil {
			t.Fatalf("ops World A cursor %d failed in World B: %v", i, err)
		}
		assertJSONEqual("ops World A cursor continuation", got, opsWorldA[i+1])
	}
}

func TestPanoramaWorkloadTimelineSpaceNavigationSourceOptionsAndTwoWorldNonInterferenceOnPostgres(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	db := openPanoramaTestDB(t, ctx)
	svc := querypanorama.NewService(platformdb.NewTxManager(db))

	const (
		tenantID   = "tenant-qwl"
		spaceID    = "space-qwl"
		projVis    = "proj-wl-vis"
		projHid    = "proj-wl-hid"
		adminID    = "member-admin"
		workerID   = "member-worker"
		viewerID   = "member-viewer"
		outsiderID = "member-outsider"
		groupID    = "grp-wl-team"
		privGrpID  = "grp-wl-priv"
		viewPubID  = "view-wl-pub"
		viewPinID  = "view-wl-pin"
	)
	teamID := uuid.NewString()

	nodeFlowJSON := `{
		"statuses":[{"id":"open","name":"Open","category":"todo"},{"id":"working","name":"Working","category":"in_progress"},{"id":"done","name":"Done","category":"done"}],
		"roles":[{"id":"lead"}],
		"nodeFlow":{
			"startNodeId":"intake",
			"inProgressStatusId":"working",
			"completedStatusId":"done",
			"nodes":[
				{"id":"intake","name":"Intake","completion":"any","assigneeMode":"role_linked","roleIds":["lead"],"defaultScheduleMode":"dynamic","trackUnscheduled":true},
				{"id":"secret_node","name":"Secret Node","completion":"any","assigneeMode":"role_linked","defaultScheduleMode":"node_total","roleIds":["lead"],"restricted":true,"trackUnscheduled":true}
			],
			"edges":[{"from":"intake","to":"secret_node"}]
		}
	}`
	taskFlowJSON := `{"statuses":[{"id":"open","name":"Open","category":"todo"},{"id":"done","name":"Done","category":"done"}]}`
	defJSON := `{
		"revision":1,
		"types":[
			{"id":"delivery","name":"Delivery","workflowIds":["wf-node"],"defaultWorkflowId":"wf-node","actionPolicy":{"teamWorkload":{"groupIds":["` + groupID + `"]}}},
			{"id":"task","name":"Task","isTask":true,"workflowIds":["wf-task"],"defaultWorkflowId":"wf-task","actionPolicy":{"teamWorkload":{"groupIds":["` + groupID + `"]}}},
			{"id":"priv_task","name":"Private Task","isTask":true,"visibility":"participants","workflowIds":["wf-task"],"defaultWorkflowId":"wf-task","actionPolicy":{"teamWorkload":{"groupIds":["` + groupID + `"]}}},
			{"id":"overall_work","name":"Overall Work","workflowIds":["wf-task"],"defaultWorkflowId":"wf-task","overallSchedule":{"dateRangeFieldId":"dates","estimateFieldId":"est","roleIds":["lead"]}},
			{"id":"prot_work","name":"Protected Overall","workflowIds":["wf-task"],"defaultWorkflowId":"wf-task","fieldBindings":[{"fieldId":"dates"},{"fieldId":"est","readGroupIds":["` + privGrpID + `"]}],"overallSchedule":{"dateRangeFieldId":"dates","estimateFieldId":"est","roleIds":["lead"]}},
			{"id":"retired_task","name":"Retired Task","isTask":true,"disabled":true,"workflowIds":["wf-task"],"defaultWorkflowId":"wf-task"}
		],
		"workflows":[
			{"id":"wf-node","statuses":[{"id":"open","name":"Open","category":"todo"},{"id":"working","name":"Working","category":"in_progress"},{"id":"done","name":"Done","category":"done"}],"nodeFlow":{"startNodeId":"intake","inProgressStatusId":"working","completedStatusId":"done","nodes":[{"id":"intake","name":"Intake","completion":"any","assigneeMode":"role_linked","defaultScheduleMode":"node_total","roleIds":["lead"]},{"id":"secret_node","name":"Secret Node","completion":"any","assigneeMode":"role_linked","defaultScheduleMode":"node_total","roleIds":["lead"],"restricted":true}],"edges":[{"from":"intake","to":"secret_node"}]}},
			{"id":"wf-task","statuses":[{"id":"open","name":"Open","category":"todo"},{"id":"done","name":"Done","category":"done"}]}
		]
	}`
	actionPolicyJSON := `{"teamWorkload":{"groupIds":["` + groupID + `"]}}`
	pubViewSettings := `{
		"scope": "condition",
		"name": "Published Workload View",
		"spaceId": "` + spaceID + `",
		"visibility": "shared",
		"workloadNavigationPublished": true,
		"workloadTimelineDefaults": {"scope": "personal"},
		"sources": [
			{"projectId": "` + projVis + `", "typeId": "delivery"},
			{"projectId": "` + projHid + `", "typeId": "delivery"}
		]
	}`
	pinViewSettings := `{
		"scope": "condition",
		"name": "Pinned Workload View",
		"spaceId": "` + spaceID + `",
		"visibility": "shared",
		"workloadTimelineDefaults": {"scope": "personal"},
		"sources": [
			{"projectId": "` + projVis + `", "typeId": "delivery"}
		]
	}`

	execSQL(t, ctx, db, `INSERT INTO tenants (id, name, slug) VALUES ($1, 'Workload Tenant', 'wl-tenant')`, tenantID)
	execSQL(t, ctx, db, `INSERT INTO tenant_members (tenant_id, id, kind, name) VALUES
		($1, $2, 'agent', 'Admin'), ($1, $3, 'agent', 'Worker'), ($1, $4, 'agent', 'Viewer'), ($1, $5, 'agent', 'Outsider')`,
		tenantID, adminID, workerID, viewerID, outsiderID)
	execSQL(t, ctx, db, `INSERT INTO tenant_permission_groups (tenant_id, id, name, active, revision) VALUES
		($1, $2, 'Team Workload Readers', true, 1), ($1, $3, 'Private Field Readers', true, 1)`,
		tenantID, groupID, privGrpID)
	execSQL(t, ctx, db, `INSERT INTO tenant_permission_group_members (tenant_id, group_id, member_id) VALUES
		($1, $2, $4), ($1, $3, $5)`, tenantID, groupID, privGrpID, viewerID, adminID)
	execSQL(t, ctx, db, `INSERT INTO spaces (tenant_id, id, name) VALUES ($1, $2, 'Workload Space')`, tenantID, spaceID)
	execSQL(t, ctx, db, `INSERT INTO space_members (tenant_id, space_id, member_id, role) VALUES
		($1, $2, $3, 'admin'), ($1, $2, $4, 'member'), ($1, $2, $5, 'member')`,
		tenantID, spaceID, adminID, workerID, viewerID)
	execSQL(t, ctx, db, `INSERT INTO projects (tenant_id, id, name, space_id) VALUES
		($1, $2, 'Visible Delivery', $4), ($1, $3, 'Hidden Delivery', $4)`,
		tenantID, projVis, projHid, spaceID)
	execSQL(t, ctx, db, `INSERT INTO project_members (tenant_id, project_id, member_id, role) VALUES
		($1, $2, $4, 'admin'), ($1, $2, $5, 'editor'), ($1, $2, $6, 'viewer'),
		($1, $3, $4, 'admin'), ($1, $3, $5, 'editor')`,
		tenantID, projVis, projHid, adminID, workerID, viewerID)
	for _, pid := range []string{projVis, projHid} {
		execSQL(t, ctx, db, `INSERT INTO project_config_revisions (tenant_id, project_id, revision, snapshot, definition) VALUES ($1, $2, 1, '{}'::jsonb, $3::jsonb)`, tenantID, pid, defJSON)
		execSQL(t, ctx, db, `UPDATE projects SET current_config_revision = 1 WHERE tenant_id = $1 AND id = $2`, tenantID, pid)
		execSQL(t, ctx, db, `INSERT INTO project_record_flows (tenant_id, project_id, config_revision, type_id, flow_key, snapshot) VALUES
			($1, $2, 1, 'delivery', 'wf-node', $3::jsonb),
			($1, $2, 1, 'task', 'wf-task', $4::jsonb),
			($1, $2, 1, 'priv_task', 'wf-task', $4::jsonb),
			($1, $2, 1, 'overall_work', 'wf-task', $4::jsonb),
			($1, $2, 1, 'prot_work', 'wf-task', $4::jsonb)`,
			tenantID, pid, nodeFlowJSON, taskFlowJSON)
		execSQL(t, ctx, db, `INSERT INTO entity_types (tenant_id, project_id, id, key, name, is_task, disabled, visibility, visibility_rules, action_policy, overall_schedule, workflow) VALUES
			($1, $2, 'delivery', 'delivery', 'Delivery', false, false, 'project', '[]'::jsonb, $3::jsonb, NULL, $4::jsonb),
			($1, $2, 'task', 'task', 'Task', true, false, 'project', '[]'::jsonb, $3::jsonb, NULL, $5::jsonb),
			($1, $2, 'priv_task', 'priv_task', 'Private Task', true, false, 'participants', '[]'::jsonb, $3::jsonb, NULL, $5::jsonb),
			($1, $2, 'overall_work', 'overall_work', 'Overall Work', false, false, 'project', '[]'::jsonb, NULL, '{"dateRangeFieldId":"dates","estimateFieldId":"est","roleIds":["lead"]}'::jsonb, $5::jsonb),
			($1, $2, 'prot_work', 'prot_work', 'Protected Overall', false, false, 'project', '[]'::jsonb, NULL, '{"dateRangeFieldId":"dates","estimateFieldId":"est","roleIds":["lead"]}'::jsonb, $5::jsonb),
			($1, $2, 'retired_task', 'retired_task', 'Retired Task', true, true, 'project', '[]'::jsonb, NULL, NULL, $5::jsonb)`,
			tenantID, pid, actionPolicyJSON, nodeFlowJSON, taskFlowJSON)
		execSQL(t, ctx, db, `INSERT INTO field_defs (tenant_id, project_id, type_id, id, key, name, kind, position, read_group_ids) VALUES
			($1, $2, 'task', 'secret_note', 'secret_note', 'Secret Note', 'text', 1, ARRAY[$3]),
			($1, $2, 'overall_work', 'dates', 'dates', 'Dates', 'date_range', 1, '{}'::text[]),
			($1, $2, 'overall_work', 'est', 'est', 'Est', 'number', 2, '{}'::text[]),
			($1, $2, 'prot_work', 'dates', 'dates', 'Dates', 'date_range', 1, '{}'::text[]),
			($1, $2, 'prot_work', 'est', 'est', 'Est', 'number', 2, ARRAY[$3])`,
			tenantID, pid, privGrpID)
	}
	// Regional holiday on Wednesday 2026-06-03
	execSQL(t, ctx, db, `INSERT INTO platform_holiday_calendars (region, year, revision) VALUES ('CN', 2026, 1) ON CONFLICT DO NOTHING`)
	execSQL(t, ctx, db, `INSERT INTO platform_holiday_calendar_days (region, year, holiday_date, working, name)
		VALUES ('CN', 2026, '2026-06-03'::date, false, 'Midweek Holiday') ON CONFLICT DO NOTHING`)
	execSQL(t, ctx, db, `INSERT INTO tenant_work_calendar_revisions (tenant_id, revision, settings, actor_member_id, request_id)
		VALUES ($1, 1, '{"workingWeekdays":[1,2,3,4,5],"holidayRegion":"CN","rules":[],"standardDailyMinutes":480}'::jsonb, $2, 'seed')`,
		tenantID, adminID)
	// Planning team
	execSQL(t, ctx, db, `INSERT INTO tenant_planning_teams (tenant_id, id, name, visibility, active, revision)
		VALUES ($1, $2::uuid, 'Delivery Team', 'spaces', true, 1)`, tenantID, teamID)
	execSQL(t, ctx, db, `INSERT INTO tenant_planning_team_spaces (tenant_id, team_id, space_id) VALUES ($1, $2::uuid, $3)`,
		tenantID, teamID, spaceID)
	execSQL(t, ctx, db, `INSERT INTO tenant_planning_team_members (tenant_id, team_id, member_id) VALUES ($1, $2::uuid, $3)`,
		tenantID, teamID, workerID)
	// Panorama views + pins (pubView is BOTH published AND pinned to verify deduplication!)
	execSQL(t, ctx, db, `INSERT INTO panorama_views (tenant_id, space_id, id, created_by_member_id, visibility, revision, settings, access_mode) VALUES
		($1, $2, $3, $5, 'shared', 1, $6::jsonb, 'space'),
		($1, $2, $4, $5, 'shared', 1, $7::jsonb, 'space')`,
		tenantID, spaceID, viewPubID, viewPinID, adminID, pubViewSettings, pinViewSettings)
	execSQL(t, ctx, db, `INSERT INTO panorama_workload_view_pins (tenant_id, member_id, view_id, pinned_at) VALUES
		($1, $2, $3, '2026-06-01T08:00:00Z'), ($1, $2, $4, '2026-06-01T09:00:00Z')`,
		tenantID, viewerID, viewPubID, viewPinID)

	// Seed visible delivery parent + node plan + bound task + direct subtask + unscheduled task
	parentVis := mustUUIDv7(t, 0x10)
	boundTask := mustUUIDv7(t, 0x11)
	directTask := mustUUIDv7(t, 0x12)
	unschedTask := mustUUIDv7(t, 0x13)
	hiddenParent := mustUUIDv7(t, 0x20)
	hiddenBoundTask := mustUUIDv7(t, 0x21)

	// Parent delivery in visible project: intake scheduled Tue 2026-06-02..Thu 2026-06-04 (Wed is CN holiday => 2 working days)
	execSQL(t, ctx, db, `INSERT INTO records (tenant_id, project_id, id, type_id, title, status, attributes, revision, config_revision, flow_key)
		VALUES ($1, $2, $3::uuid, 'delivery', 'Release Delivery', 'working', '{}'::jsonb, 1, 1, 'wf-node')`,
		tenantID, projVis, parentVis)
	execSQL(t, ctx, db, `INSERT INTO record_role_assignments (tenant_id, project_id, record_id, role_id, member_id)
		VALUES ($1, $2, $3::uuid, 'lead', $4)`, tenantID, projVis, parentVis, workerID)
	execSQL(t, ctx, db, `INSERT INTO record_plan_revisions (tenant_id, project_id, record_id, revision, record_revision, flow_config_revision, flow_key, node_schedules, milestones)
		VALUES ($1, $2, $3::uuid, 1, 1, 1, 'wf-node', '[{"nodeId":"intake","startDate":"2026-06-02","dueDate":"2026-06-04","estimateMinutes":120}]'::jsonb, '[]'::jsonb)`,
		tenantID, projVis, parentVis)

	// Bound node task on intake (Tue..Thu, 60 min across 2 working days = 30 min/day)
	execSQL(t, ctx, db, `INSERT INTO records (tenant_id, project_id, id, type_id, title, status, attributes, revision, config_revision, flow_key, planned_start_date, planned_due_date, estimate_minutes)
		VALUES ($1, $2, $3::uuid, 'task', 'Bound Intake Task', 'open', '{"secret_note":"before"}'::jsonb, 1, 1, 'wf-task', '2026-06-02'::date, '2026-06-04'::date, 60)`,
		tenantID, projVis, boundTask)
	execSQL(t, ctx, db, `INSERT INTO tasks (tenant_id, project_id, id, owner_id) VALUES ($1, $2, $3::uuid, $4::uuid)`,
		tenantID, projVis, boundTask, parentVis)
	execSQL(t, ctx, db, `INSERT INTO record_node_task_bindings (tenant_id, project_id, task_id, owner_id, owner_type_id, owner_flow_revision, owner_flow_key, owner_workflow_epoch, owner_node_id)
		VALUES ($1, $2, $3::uuid, $4::uuid, 'delivery', 1, 'wf-node', 0, 'intake')`,
		tenantID, projVis, boundTask, parentVis)
	execSQL(t, ctx, db, `INSERT INTO record_assignees (tenant_id, project_id, record_id, member_id) VALUES ($1, $2, $3::uuid, $4)`,
		tenantID, projVis, boundTask, workerID)

	// Direct unbound subtask (scheduled Tue..Tue, 40 min)
	execSQL(t, ctx, db, `INSERT INTO records (tenant_id, project_id, id, type_id, title, status, attributes, revision, config_revision, flow_key, planned_start_date, planned_due_date, estimate_minutes)
		VALUES ($1, $2, $3::uuid, 'task', 'Direct Subtask', 'open', '{}'::jsonb, 1, 1, 'wf-task', '2026-06-02'::date, '2026-06-02'::date, 40)`,
		tenantID, projVis, directTask)
	execSQL(t, ctx, db, `INSERT INTO tasks (tenant_id, project_id, id, owner_id) VALUES ($1, $2, $3::uuid, $4::uuid)`,
		tenantID, projVis, directTask, parentVis)
	execSQL(t, ctx, db, `INSERT INTO record_assignees (tenant_id, project_id, record_id, member_id) VALUES ($1, $2, $3::uuid, $4)`,
		tenantID, projVis, directTask, workerID)

	// Direct unbound unscheduled subtask
	execSQL(t, ctx, db, `INSERT INTO records (tenant_id, project_id, id, type_id, title, status, attributes, revision, config_revision, flow_key)
		VALUES ($1, $2, $3::uuid, 'task', 'Unscheduled Subtask', 'open', '{}'::jsonb, 1, 1, 'wf-task')`,
		tenantID, projVis, unschedTask)
	execSQL(t, ctx, db, `INSERT INTO tasks (tenant_id, project_id, id, owner_id) VALUES ($1, $2, $3::uuid, $4::uuid)`,
		tenantID, projVis, unschedTask, parentVis)
	execSQL(t, ctx, db, `INSERT INTO record_assignees (tenant_id, project_id, record_id, member_id) VALUES ($1, $2, $3::uuid, $4)`,
		tenantID, projVis, unschedTask, workerID)

	admin := mustMemberSubject(t, tenantID, adminID)
	worker := mustMemberSubject(t, tenantID, workerID)
	viewer := mustMemberSubject(t, tenantID, viewerID)
	outsider := mustMemberSubject(t, tenantID, outsiderID)
	app := mustInstallSubject(t, tenantID, "app-wl", "inst-wl")

	// 1. PanoramaWorkloadNavigation
	nav, err := svc.PanoramaWorkloadNavigation(ctx, viewer, spaceID)
	if err != nil {
		t.Fatalf("PanoramaWorkloadNavigation: %v", err)
	}
	if len(nav.System) != 1 || nav.System[0].ViewID != viewPubID || len(nav.Personal) != 1 || nav.Personal[0].ViewID != viewPinID {
		t.Fatalf("expected deduplicated system=[%s] personal=[%s], got %+v", viewPubID, viewPinID, nav)
	}
	_, err = svc.PanoramaWorkloadNavigation(ctx, outsider, spaceID)
	requireErrStatusCode(t, err, http.StatusNotFound, "space_not_found")
	_, err = svc.PanoramaWorkloadNavigation(ctx, app, spaceID)
	requireErrStatusCode(t, err, http.StatusForbidden, "application_operation_forbidden")

	// 2. PanoramaWorkloadSourceOptions
	viewerOpts, err := svc.PanoramaWorkloadSourceOptions(ctx, viewer, projVis)
	if err != nil {
		t.Fatalf("PanoramaWorkloadSourceOptions(viewer): %v", err)
	}
	findOpt := func(opts panoramaquery.WorkloadSourceOptions, typeID string) (panoramaquery.WorkloadSourceOption, bool) {
		for _, opt := range opts.Types {
			if opt.TypeID == typeID {
				return opt, true
			}
		}
		return panoramaquery.WorkloadSourceOption{}, false
	}
	deliveryOpt, ok := findOpt(viewerOpts, "delivery")
	if !ok || !slices.Equal(deliveryOpt.ScheduleKinds, []string{"node"}) || !deliveryOpt.TeamWorkloadConfigured ||
		len(deliveryOpt.Nodes) != 1 || deliveryOpt.Nodes[0].ID != "intake" {
		t.Fatalf("viewer delivery options wrong (should exclude restricted node): %+v", deliveryOpt)
	}
	if protOpt, ok := findOpt(viewerOpts, "prot_work"); !ok || len(protOpt.ScheduleKinds) != 0 {
		t.Fatalf("viewer should not get overall schedule kind for protected estimate field: %+v", protOpt)
	}
	if _, ok := findOpt(viewerOpts, "priv_task"); ok {
		t.Fatalf("viewer should not see participants-only task type")
	}
	if _, ok := findOpt(viewerOpts, "retired_task"); ok {
		t.Fatalf("disabled type should not appear in source options")
	}
	adminOpts, err := svc.PanoramaWorkloadSourceOptions(ctx, admin, projVis)
	if err != nil {
		t.Fatalf("PanoramaWorkloadSourceOptions(admin): %v", err)
	}
	if admDel, ok := findOpt(adminOpts, "delivery"); !ok || len(admDel.Nodes) != 2 {
		t.Fatalf("admin should see both public and restricted nodes: %+v", admDel)
	}
	if admProt, ok := findOpt(adminOpts, "prot_work"); !ok || !slices.Equal(admProt.ScheduleKinds, []string{"overall"}) {
		t.Fatalf("admin should see overall schedule kind for protected estimate field: %+v", admProt)
	}
	_, err = svc.PanoramaWorkloadSourceOptions(ctx, viewer, projHid)
	requireErrStatusCode(t, err, http.StatusNotFound, "project_not_found")
	_, err = svc.PanoramaWorkloadSourceOptions(ctx, app, projVis)
	requireErrStatusCode(t, err, http.StatusForbidden, "application_operation_forbidden")

	// 3a. Verify NodeFilters restricts delivery to the selected node (and excludes direct subtasks on that filtered source)
	nodeFilteredPage, err := svc.QueryPanoramaWorkloadTimeline(ctx, viewer, viewPubID, panoramaquery.WorkloadTimelineInput{
		Scope:                 "team",
		TeamIDs:               []string{teamID},
		DateRange:             panoramaquery.MetricDateRange{StartDate: "2026-06-02", EndDate: "2026-06-04"},
		IncludeDirectSubtasks: true,
		IncludeUnscheduled:    true,
		IncludeNodeTasks:      true,
		NodeFilters:           []panoramaquery.WorkloadTimelineNodeFilter{{ProjectID: projVis, TypeID: "delivery", NodeIDs: []string{"intake"}}},
	})
	if err != nil {
		t.Fatalf("QueryPanoramaWorkloadTimeline(nodeFilters): %v", err)
	}
	if len(nodeFilteredPage.Items) != 1 || nodeFilteredPage.Items[0].Kind != "node" || nodeFilteredPage.Items[0].NodeID != "intake" {
		t.Fatalf("nodeFilters did not restrict to intake node: %+v", nodeFilteredPage.Items)
	}

	// 3b. QueryPanoramaWorkloadTimeline (team + regional holiday + unscheduled + nodeTasks + directSubtasks + multi-page cursor pagination)
	timelineInput := panoramaquery.WorkloadTimelineInput{
		Scope:                 "team",
		TeamIDs:               []string{teamID},
		DateRange:             panoramaquery.MetricDateRange{StartDate: "2026-06-02", EndDate: "2026-06-04"},
		IncludeDirectSubtasks: true,
		IncludeUnscheduled:    true,
		IncludeNodeTasks:      true,
		MemberSort:            "allocated_minutes_desc",
		Limit:                 1,
	}
	readAllTimelinePages := func() []panoramaquery.PanoramaWorkloadTimelinePage {
		t.Helper()
		var pages []panoramaquery.PanoramaWorkloadTimelinePage
		cursor := ""
		for range 3 {
			q := timelineInput
			q.Cursor = cursor
			page, err := svc.QueryPanoramaWorkloadTimeline(ctx, viewer, viewPubID, q)
			if err != nil {
				t.Fatalf("QueryPanoramaWorkloadTimeline(cursor=%q): %v", cursor, err)
			}
			if len(page.Items) != 1 {
				t.Fatalf("expected 1 timeline item per page, got %d (%+v)", len(page.Items), page)
			}
			pages = append(pages, page)
			cursor = page.NextCursor
		}
		if cursor != "" {
			t.Fatalf("expected terminal timeline cursor, got %q", cursor)
		}
		return pages
	}

	// Verify regional holiday (2026-06-03 non-working) and full multi-page World A
	timelineWorldA := readAllTimelinePages()
	if len(timelineWorldA[0].Days) != 3 || !timelineWorldA[0].Days[0].Working || timelineWorldA[0].Days[1].Working || !timelineWorldA[0].Days[2].Working {
		t.Fatalf("regional holiday 2026-06-03 not applied to calendar days: %+v", timelineWorldA[0].Days)
	}
	if len(timelineWorldA[0].Members) != 1 || timelineWorldA[0].Members[0].ScheduledCount != 2 ||
		timelineWorldA[0].Members[0].UnscheduledCount != 1 || timelineWorldA[0].Members[0].AllocatedMinutes == nil ||
		*timelineWorldA[0].Members[0].AllocatedMinutes != "100" {
		gotAlloc := "<nil>"
		if len(timelineWorldA[0].Members) > 0 && timelineWorldA[0].Members[0].AllocatedMinutes != nil {
			gotAlloc = *timelineWorldA[0].Members[0].AllocatedMinutes
		}
		t.Fatalf("unexpected member summary across 3 items (alloc=%s, want 100 = 60 dynamic bound task + 40 direct): %+v", gotAlloc, timelineWorldA[0].Members)
	}
	// Verify regional holiday 2026-06-03 split 60-min boundTask across 2 working days (30 min on Tue, not 20 min across 3 days)
	singleDayPage, err := svc.QueryPanoramaWorkloadTimeline(ctx, viewer, viewPubID, panoramaquery.WorkloadTimelineInput{
		Scope:            "team",
		TeamIDs:          []string{teamID},
		DateRange:        panoramaquery.MetricDateRange{StartDate: "2026-06-02", EndDate: "2026-06-02"},
		IncludeNodeTasks: true,
	})
	if err != nil {
		t.Fatalf("QueryPanoramaWorkloadTimeline(single day holiday check): %v", err)
	}
	if len(singleDayPage.Items) != 1 || singleDayPage.Items[0].AllocatedMinutes == nil || *singleDayPage.Items[0].AllocatedMinutes != "30" {
		t.Fatalf("regional holiday 2026-06-03 did not adjust daily allocation to 30 min: %+v", singleDayPage.Items)
	}
	// Verify node task expansion on the node item
	var sawNodeWithTask, sawUnscheduled bool
	for _, p := range timelineWorldA {
		item := p.Items[0]
		if item.Kind == "node" && item.NodeID == "intake" && len(item.NodeTasks) == 1 && item.NodeTasks[0].RecordID == boundTask {
			sawNodeWithTask = true
		}
		if item.RecordID == unschedTask && item.ScheduleStatus == "unscheduled" {
			sawUnscheduled = true
		}
	}
	if !sawNodeWithTask || !sawUnscheduled {
		t.Fatalf("missing nodeTasks or unscheduled item in timeline World A: %+v", timelineWorldA)
	}

	// Mutate secrets invisible to viewer between World A and World B:
	// 1. Add delivery + node plan in unauthorized hidden project source
	execSQL(t, ctx, db, `INSERT INTO records (tenant_id, project_id, id, type_id, title, status, attributes, revision, config_revision, flow_key)
		VALUES ($1, $2, $3::uuid, 'delivery', 'Hidden Delivery', 'working', '{}'::jsonb, 1, 1, 'wf-node')`,
		tenantID, projHid, hiddenParent)
	execSQL(t, ctx, db, `INSERT INTO record_role_assignments (tenant_id, project_id, record_id, role_id, member_id)
		VALUES ($1, $2, $3::uuid, 'lead', $4)`, tenantID, projHid, hiddenParent, workerID)
	execSQL(t, ctx, db, `INSERT INTO record_plan_revisions (tenant_id, project_id, record_id, revision, record_revision, flow_config_revision, flow_key, node_schedules, milestones)
		VALUES ($1, $2, $3::uuid, 1, 1, 1, 'wf-node', '[{"nodeId":"intake","startDate":"2026-06-02","dueDate":"2026-06-04","estimateMinutes":300}]'::jsonb, '[]'::jsonb)`,
		tenantID, projHid, hiddenParent)
	// 2. Add hidden participants-only bound node task to visible parentVis
	execSQL(t, ctx, db, `INSERT INTO records (tenant_id, project_id, id, type_id, title, status, attributes, revision, config_revision, flow_key, planned_start_date, planned_due_date, estimate_minutes)
		VALUES ($1, $2, $3::uuid, 'priv_task', 'Hidden Bound Task', 'open', '{}'::jsonb, 1, 1, 'wf-task', '2026-06-02'::date, '2026-06-04'::date, 200)`,
		tenantID, projVis, hiddenBoundTask)
	execSQL(t, ctx, db, `INSERT INTO tasks (tenant_id, project_id, id, owner_id) VALUES ($1, $2, $3::uuid, $4::uuid)`,
		tenantID, projVis, hiddenBoundTask, parentVis)
	execSQL(t, ctx, db, `INSERT INTO record_node_task_bindings (tenant_id, project_id, task_id, owner_id, owner_type_id, owner_flow_revision, owner_flow_key, owner_workflow_epoch, owner_node_id)
		VALUES ($1, $2, $3::uuid, $4::uuid, 'delivery', 1, 'wf-node', 0, 'intake')`,
		tenantID, projVis, hiddenBoundTask, parentVis)
	execSQL(t, ctx, db, `INSERT INTO record_assignees (tenant_id, project_id, record_id, member_id) VALUES ($1, $2, $3::uuid, $4)`,
		tenantID, projVis, hiddenBoundTask, workerID)
	// 3. Mutate protected secret_note field on visible boundTask
	execSQL(t, ctx, db, `UPDATE records SET attributes = jsonb_set(attributes, '{secret_note}', '"after"'::jsonb), revision = revision + 1
		WHERE tenant_id = $1 AND project_id = $2 AND id = $3::uuid`, tenantID, projVis, boundTask)

	// World B: ALL pages + World A cursor continuation must be byte-for-byte identical!
	timelineWorldB := readAllTimelinePages()
	if !reflect.DeepEqual(timelineWorldA, timelineWorldB) {
		t.Fatalf("QueryPanoramaWorkloadTimeline violated two-world non-interference:\nworldA=%+v\nworldB=%+v", timelineWorldA, timelineWorldB)
	}
	for i := 0; i < len(timelineWorldA)-1; i++ {
		q := timelineInput
		q.Cursor = timelineWorldA[i].NextCursor
		got, err := svc.QueryPanoramaWorkloadTimeline(ctx, viewer, viewPubID, q)
		if err != nil {
			t.Fatalf("timeline World A cursor %d failed in World B: %v", i, err)
		}
		if !reflect.DeepEqual(got, timelineWorldA[i+1]) {
			t.Fatalf("timeline World A cursor %d diverged in World B:\ngot=%+v\nwant=%+v", i, got, timelineWorldA[i+1])
		}
	}

	// Verify personal scope sees worker's own hidden participants bound task
	personalPage, err := svc.QueryPanoramaWorkloadTimeline(ctx, worker, viewPubID, panoramaquery.WorkloadTimelineInput{
		Scope:            "personal",
		DateRange:        panoramaquery.MetricDateRange{StartDate: "2026-06-02", EndDate: "2026-06-04"},
		IncludeNodeTasks: true,
	})
	if err != nil {
		t.Fatalf("QueryPanoramaWorkloadTimeline(personal): %v", err)
	}
	var sawPersonalHiddenTask bool
	for _, item := range personalPage.Items {
		for _, task := range item.NodeTasks {
			if task.RecordID == hiddenBoundTask {
				sawPersonalHiddenTask = true
			}
		}
	}
	if !sawPersonalHiddenTask {
		t.Fatalf("personal scope lost worker's own participants-only node task: %+v", personalPage.Items)
	}

	// 4. QuerySpaceWorkloadTimeline
	if timelineWorldA[0].Members[0].AvailableMinutes != nil {
		t.Fatalf("member without personal work time unexpectedly reported availableMinutes: %+v", timelineWorldA[0].Members[0])
	}
	spacePage, err := svc.QuerySpaceWorkloadTimeline(ctx, viewer, spaceID, panoramaquery.WorkloadTimelineInput{
		Scope:            "team",
		TeamIDs:          []string{teamID},
		DateRange:        panoramaquery.MetricDateRange{StartDate: "2026-06-02", EndDate: "2026-06-04"},
		IncludeNodeTasks: true,
	})
	if err != nil {
		t.Fatalf("QuerySpaceWorkloadTimeline: %v", err)
	}
	if len(spacePage.Members) != 1 || spacePage.Members[0].MemberID != workerID || len(spacePage.Items) != 2 || spacePage.Members[0].AvailableMinutes != nil {
		t.Fatalf("expected delivery node + direct unbound task without personal overrides in space timeline, got %+v", spacePage)
	}
	_, err = svc.QuerySpaceWorkloadTimeline(ctx, app, spaceID, panoramaquery.WorkloadTimelineInput{
		Scope: "team", TeamIDs: []string{teamID}, DateRange: panoramaquery.MetricDateRange{StartDate: "2026-06-02", EndDate: "2026-06-04"},
	})
	requireErrStatusCode(t, err, http.StatusForbidden, "application_operation_forbidden")
	_, err = svc.QuerySpaceWorkloadTimeline(ctx, viewer, spaceID, panoramaquery.WorkloadTimelineInput{
		Scope: "personal", TeamIDs: []string{teamID}, DateRange: panoramaquery.MetricDateRange{StartDate: "2026-06-02", EndDate: "2026-06-04"},
	})
	requireErrStatusCode(t, err, http.StatusBadRequest, "invalid_panorama_workload_timeline")

	// 5. Personal work time and absences in panorama and space workload timelines.
	viewerTask := mustUUIDv7(t, 0x14)
	execSQL(t, ctx, db, `INSERT INTO tenant_planning_team_members (tenant_id, team_id, member_id) VALUES ($1, $2::uuid, $3)`,
		tenantID, teamID, viewerID)
	execSQL(t, ctx, db, `INSERT INTO records (tenant_id, project_id, id, type_id, title, status, attributes, revision, config_revision, flow_key, planned_start_date, planned_due_date, estimate_minutes)
		VALUES ($1, $2, $3::uuid, 'task', 'Viewer Direct Task', 'open', '{}'::jsonb, 1, 1, 'wf-task', '2026-06-02'::date, '2026-06-02'::date, 40)`,
		tenantID, projVis, viewerTask)
	execSQL(t, ctx, db, `INSERT INTO tasks (tenant_id, project_id, id, owner_id) VALUES ($1, $2, $3::uuid, $4::uuid)`,
		tenantID, projVis, viewerTask, parentVis)
	execSQL(t, ctx, db, `INSERT INTO record_assignees (tenant_id, project_id, record_id, member_id) VALUES ($1, $2, $3::uuid, $4)`,
		tenantID, projVis, viewerTask, viewerID)
	execSQL(t, ctx, db, `INSERT INTO member_work_times (tenant_id, member_id, weekday_minutes, absences, revision)
		VALUES ($1, $2, ARRAY[0,120,480,360,0,0,0], '[{"startDate":"2026-06-02","endDate":"2026-06-04","minutes":240}]'::jsonb, 1)`,
		tenantID, workerID)

	wantWorkerAvail := []int{120, 0, 240}
	checkPersonalMembers := func(label string, days []panoramaquery.WorkloadTimelineDay, members []panoramaquery.WorkloadTimelineMember) {
		t.Helper()
		if len(days) != 3 || days[0].AvailableMinutes != 480 || days[1].AvailableMinutes != 0 || days[2].AvailableMinutes != 480 {
			t.Fatalf("%s: org calendar days changed unexpectedly: %+v", label, days)
		}
		var sawWorker, sawViewer bool
		for _, m := range members {
			switch m.MemberID {
			case workerID:
				sawWorker = true
				if !reflect.DeepEqual(m.AvailableMinutes, wantWorkerAvail) {
					t.Fatalf("%s: worker availableMinutes = %v, want %v", label, m.AvailableMinutes, wantWorkerAvail)
				}
			case viewerID:
				sawViewer = true
				if m.AvailableMinutes != nil {
					t.Fatalf("%s: viewer without personal row should omit availableMinutes: %+v", label, m)
				}
			}
		}
		if !sawWorker || !sawViewer {
			t.Fatalf("%s: missing expected members (worker=%t viewer=%t): %+v", label, sawWorker, sawViewer, members)
		}
	}

	personalPanorama, err := svc.QueryPanoramaWorkloadTimeline(ctx, viewer, viewPubID, panoramaquery.WorkloadTimelineInput{
		Scope:                 "team",
		TeamIDs:               []string{teamID},
		DateRange:             panoramaquery.MetricDateRange{StartDate: "2026-06-02", EndDate: "2026-06-04"},
		IncludeDirectSubtasks: true,
		Limit:                 10,
	})
	if err != nil {
		t.Fatalf("QueryPanoramaWorkloadTimeline(personal work time): %v", err)
	}
	checkPersonalMembers("panorama", personalPanorama.Days, personalPanorama.Members)

	personalSpace, err := svc.QuerySpaceWorkloadTimeline(ctx, viewer, spaceID, panoramaquery.WorkloadTimelineInput{
		Scope:     "team",
		TeamIDs:   []string{teamID},
		DateRange: panoramaquery.MetricDateRange{StartDate: "2026-06-02", EndDate: "2026-06-04"},
		Limit:     10,
	})
	if err != nil {
		t.Fatalf("QuerySpaceWorkloadTimeline(personal work time): %v", err)
	}
	checkPersonalMembers("space", personalSpace.Days, personalSpace.Members)

	// Cursor remains valid when an invisible member's work time changes, and stales when a visible member's changes.
	pagedInput := panoramaquery.WorkloadTimelineInput{
		Scope:                 "team",
		TeamIDs:               []string{teamID},
		DateRange:             panoramaquery.MetricDateRange{StartDate: "2026-06-02", EndDate: "2026-06-04"},
		IncludeDirectSubtasks: true,
		Limit:                 1,
	}
	firstPersonalPage, err := svc.QueryPanoramaWorkloadTimeline(ctx, viewer, viewPubID, pagedInput)
	if err != nil || firstPersonalPage.NextCursor == "" {
		t.Fatalf("expected paginated timeline cursor: %+v, err=%v", firstPersonalPage, err)
	}
	execSQL(t, ctx, db, `INSERT INTO member_work_times (tenant_id, member_id, weekday_minutes, absences, revision)
		VALUES ($1, $2, ARRAY[0,240,0,0,0,0,0], '[]'::jsonb, 1)`, tenantID, outsiderID)
	pagedInput.Cursor = firstPersonalPage.NextCursor
	if _, err := svc.QueryPanoramaWorkloadTimeline(ctx, viewer, viewPubID, pagedInput); err != nil {
		t.Fatalf("outsider member_work_times change invalidated viewer cursor: %v", err)
	}
	execSQL(t, ctx, db, `UPDATE member_work_times SET weekday_minutes[4] = 0, revision = 2 WHERE tenant_id = $1 AND member_id = $2`,
		tenantID, workerID)
	_, err = svc.QueryPanoramaWorkloadTimeline(ctx, viewer, viewPubID, pagedInput)
	requireErrStatusCode(t, err, http.StatusConflict, "stale_query_cursor")

	// Empty weeks still apply leave. A change in capacity does not redistribute planned minutes.
	execSQL(t, ctx, db, `INSERT INTO member_work_times (tenant_id, member_id, weekday_minutes, absences)
		VALUES ($1, $2, ARRAY[0,0,0,0,0,0,0], '[{"startDate":"2026-06-02","endDate":"2026-06-03","minutes":60}]'::jsonb)`,
		tenantID, viewerID)
	pagedInput.Cursor, pagedInput.Limit = "", 10
	after, err := svc.QueryPanoramaWorkloadTimeline(ctx, viewer, viewPubID, pagedInput)
	if err != nil {
		t.Fatal(err)
	}
	wantAvailability := map[string][]int{viewerID: {60, 0, 480}, workerID: {120, 0, 0}}
	for _, member := range after.Members {
		want, ok := wantAvailability[member.MemberID]
		if !ok || !slices.Equal(member.AvailableMinutes, want) {
			t.Fatalf("unexpected member availability: %+v", member)
		}
		delete(wantAvailability, member.MemberID)
		for _, original := range personalPanorama.Members {
			if original.MemberID == member.MemberID && !slices.Equal(original.DailyMinutes, member.DailyMinutes) {
				t.Fatalf("planned minutes changed with availability: %v to %v", original.DailyMinutes, member.DailyMinutes)
			}
		}
	}
	if len(wantAvailability) != 0 {
		t.Fatalf("missing timeline members: %v", wantAvailability)
	}
}
