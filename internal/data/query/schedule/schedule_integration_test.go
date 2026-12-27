package schedule_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	schedulequery "github.com/AsterLabsHQ/aster-server/internal/biz/query/schedule"
	viewsquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/views"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	queryschedule "github.com/AsterLabsHQ/aster-server/internal/data/query/schedule"
	platformschema "github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/internal/service/httperr"
)

func openScheduleTestDB(t *testing.T, ctx context.Context) *sql.DB {
	t.Helper()
	dsn := os.Getenv("ONES_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set ONES_TEST_DATABASE_URL to enable schedule PostgreSQL integration tests")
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
	schema := pgx.Identifier{"ones_qsched_" + strings.ReplaceAll(uuid.NewString(), "-", "")}.Sanitize()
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

func TestScheduleServiceAuthzHolidaysPeersAndTwoWorldCursorNonInterferenceOnPostgres(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	db := openScheduleTestDB(t, ctx)
	svc := queryschedule.NewService(platformdb.NewTxManager(db))

	const (
		tenantID    = "tenant-sched"
		spaceID     = "space-sched"
		projectID   = "proj-sched"
		donorProjID = "proj-donor"
		adminID     = "member-admin"
		viewerID    = "member-viewer"
		appID       = "app-sched"
		installID   = "inst-sched"
		treeID      = "sched-tree"
		relID       = "sched-child"
		treeViewID  = "view-sched-tree"
		listViewID  = "view-sched-list"
		plainViewID = "view-plain-list"
	)
	appDigest := sha256.Sum256([]byte("schedule-app-token-fixture"))
	installDigest := sha256.Sum256([]byte("schedule-install-secret-fixture"))

	definitionJSON := `{
		"revision": 1,
		"types": [{"id": "story", "workflowIds": ["wf-node"]}, {"id": "task", "isTask": true, "workflowIds": ["wf-task"]}],
		"relations": [{"id": "sched-child", "sourceTypeId": "story", "targetTypeId": "story", "hierarchy": true}],
		"hierarchyTrees": [{"id": "sched-tree", "name": "Schedule Tree", "rootTypeId": "story", "levels": [{"kind": "hierarchy", "typeId": "story", "relationId": "sched-child"}]}],
		"workflows": [{"id": "wf-node", "statuses": [{"id": "open", "name": "Open", "category": "todo"}, {"id": "working", "name": "Working", "category": "in_progress"}, {"id": "done", "name": "Done", "category": "done"}]}]
	}`
	nodeFlowJSON := `{
		"statuses":[{"id":"open","name":"Open","category":"todo"},{"id":"working","name":"Working","category":"in_progress"},{"id":"done","name":"Done","category":"done"}],
		"roles":[{"id":"lead"}],
		"nodeFlow":{
			"startNodeId":"intake",
			"inProgressStatusId":"working",
			"completedStatusId":"done",
			"nodes":[
				{"id":"intake","name":"Intake","completion":"any","assigneeMode":"role_linked","defaultScheduleMode":"node_total","roleIds":["lead"],"scheduleRequired":true},
				{"id":"secret_gate","name":"Secret Gate","completion":"any","assigneeMode":"role_linked","defaultScheduleMode":"node_total","roleIds":["lead"],"restricted":true,"scheduleRequired":true}
			],
			"edges":[{"from":"intake","to":"secret_gate"}]
		}
	}`
	taskFlowJSON := `{"statuses":[{"id":"open","name":"Open","category":"todo"},{"id":"done","name":"Done","category":"done"}]}`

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
		"scope": "condition",
		"name": "Schedule Tree View",
		"visibility": "shared",
		"criteriaAudience": "view_readers",
		"typeId": "story",
		"mode": "tree",
		"columns": ["public_dates"],
		"treeBinding": "` + treeBinding + `",
		"tree": {
			"treeId": "sched-tree",
			"depth": 2,
			"rootSort": "title_asc",
			"levels": [{"level": 2, "sort": "title_asc", "columns": ["public_dates"]}]
		},
		"schedule": {
			"columns": ["public_dates"],
			"showTasks": true,
			"showDependencies": true
		}
	}`
	listSettingsJSON := `{
		"scope": "condition",
		"name": "Schedule List View",
		"visibility": "shared",
		"criteriaAudience": "view_readers",
		"typeId": "story",
		"mode": "list",
		"schedule": {
			"columns": ["public_dates"],
			"showTasks": true,
			"showDependencies": true
		}
	}`
	plainSettingsJSON := `{
		"scope": "condition",
		"name": "Non-schedule List View",
		"visibility": "shared",
		"criteriaAudience": "view_readers",
		"typeId": "story",
		"mode": "list"
	}`

	seedSQL := []struct {
		query string
		args  []any
	}{
		{`INSERT INTO tenants (id, name, slug) VALUES ($1, 'Schedule Tenant', 'sched-tenant')`, []any{tenantID}},
		{`INSERT INTO tenant_members (tenant_id, id, kind, name) VALUES
			($1, $2, 'agent', 'Admin'), ($1, $3, 'agent', 'Viewer')`, []any{tenantID, adminID, viewerID}},
		{`INSERT INTO spaces (tenant_id, id, name) VALUES ($1, $2, 'Schedule Space')`, []any{tenantID, spaceID}},
		{`INSERT INTO space_members (tenant_id, space_id, member_id, role) VALUES
			($1, $2, $3, 'admin'), ($1, $2, $4, 'member')`, []any{tenantID, spaceID, adminID, viewerID}},
		{`INSERT INTO projects (tenant_id, id, name, space_id) VALUES
			($1, $2, 'Local Project', $4), ($1, $3, 'Donor Project', $4)`, []any{tenantID, projectID, donorProjID, spaceID}},
		{`INSERT INTO project_members (tenant_id, project_id, member_id, role) VALUES
			($1, $2, $4, 'admin'), ($1, $2, $5, 'viewer'), ($1, $3, $4, 'admin')`,
			[]any{tenantID, projectID, donorProjID, adminID, viewerID}},
		{`INSERT INTO project_config_revisions (tenant_id, project_id, revision, snapshot, definition) VALUES
			($1, $2, 1, '{}'::jsonb, $4::jsonb), ($1, $3, 1, '{}'::jsonb, $4::jsonb)`,
			[]any{tenantID, projectID, donorProjID, definitionJSON}},
		{`UPDATE projects SET current_config_revision = 1 WHERE tenant_id = $1 AND id IN ($2, $3)`,
			[]any{tenantID, projectID, donorProjID}},
		{`INSERT INTO project_record_flows (tenant_id, project_id, config_revision, type_id, flow_key, snapshot) VALUES
			($1, $2, 1, 'story', 'wf-node', $4::jsonb), ($1, $2, 1, 'task', 'wf-task', $5::jsonb),
			($1, $2, 1, 'private_task', 'wf-task', $5::jsonb),
			($1, $3, 1, 'story', 'wf-node', $4::jsonb), ($1, $3, 1, 'task', 'wf-task', $5::jsonb)`,
			[]any{tenantID, projectID, donorProjID, nodeFlowJSON, taskFlowJSON}},
		{`INSERT INTO entity_types (tenant_id, project_id, id, key, name, is_task, visibility, visibility_rules, overall_schedule, workflow) VALUES
			($1, $2, 'story', 'story', 'Story', false, 'project',
			 '[{"match":"all","conditions":[{"fieldId":"hidden_flag","operator":"equals","value":true}],"participants":true}]'::jsonb,
			 '{"dateRangeFieldId":"public_dates","estimateFieldId":"est_hours","roleIds":["owner"]}'::jsonb,
			 '{"initialStatusId":"open","statuses":[{"id":"open","name":"Open","category":"todo"},{"id":"working","name":"Working","category":"in_progress"},{"id":"done","name":"Done","category":"done"}]}'::jsonb),
			($1, $2, 'task', 'task', 'Task', true, 'project', '[]'::jsonb, NULL,
			 '{"initialStatusId":"open","statuses":[{"id":"open","name":"Open","category":"todo"},{"id":"done","name":"Done","category":"done"}]}'::jsonb),
			($1, $2, 'private_task', 'private_task', 'Private Task', true, 'participants', '[]'::jsonb, NULL,
			 '{"initialStatusId":"open","statuses":[{"id":"open","name":"Open","category":"todo"},{"id":"done","name":"Done","category":"done"}]}'::jsonb),
			($1, $3, 'story', 'story', 'Donor Story', false, 'project', '[]'::jsonb, NULL,
			 '{"initialStatusId":"open","statuses":[{"id":"open","name":"Open","category":"todo"},{"id":"working","name":"Working","category":"in_progress"},{"id":"done","name":"Done","category":"done"}]}'::jsonb),
			($1, $3, 'task', 'task', 'Donor Task', true, 'project', '[]'::jsonb, NULL,
			 '{"initialStatusId":"open","statuses":[{"id":"open","name":"Open","category":"todo"},{"id":"done","name":"Done","category":"done"}]}'::jsonb)`,
			[]any{tenantID, projectID, donorProjID}},
		{`INSERT INTO field_defs (tenant_id, project_id, type_id, id, key, name, kind, position, read_role_ids) VALUES
			($1, $2, 'story', 'public_dates', 'public_dates', 'Overall Dates', 'date_range', 1, '{}'::text[]),
			($1, $2, 'story', 'est_hours', 'est_hours', 'Estimate', 'number', 2, '{}'::text[]),
			($1, $2, 'story', 'hidden_flag', 'hidden_flag', 'Hidden', 'boolean', 3, '{}'::text[])`,
			[]any{tenantID, projectID}},
		{`INSERT INTO relation_defs (tenant_id, project_id, id, name, reverse_name, source_type_id, target_type_id, target_max, hierarchy)
			VALUES ($1, $2, $3, 'Child', 'Parent', 'story', 'story', 1, true)`,
			[]any{tenantID, projectID, relID}},
		{`INSERT INTO project_views (tenant_id, project_id, id, created_by_member_id, visibility, revision, settings, access_mode) VALUES
			($1, $2, $3, $6, 'shared', 1, $7::jsonb, 'project'),
			($1, $2, $4, $6, 'shared', 1, $8::jsonb, 'project'),
			($1, $2, $5, $6, 'shared', 1, $9::jsonb, 'project')`,
			[]any{tenantID, projectID, treeViewID, listViewID, plainViewID, adminID, treeSettingsJSON, listSettingsJSON, plainSettingsJSON}},
		{`INSERT INTO platform_holiday_calendars (region, year, revision) VALUES ('CN', 2026, 1) ON CONFLICT DO NOTHING`, nil},
		{`INSERT INTO platform_holiday_calendar_days (region, year, holiday_date, working, name)
			VALUES ('CN', 2026, '2026-06-03'::date, false, 'Midweek Holiday') ON CONFLICT DO NOTHING`, nil},
		{`INSERT INTO tenant_work_calendar_revisions (tenant_id, revision, settings, actor_member_id, request_id)
			VALUES ($1, 1, '{"workingWeekdays":[1,2,3,4,5],"holidayRegion":"CN","rules":[],"standardDailyMinutes":480}'::jsonb, $2, 'seed')`,
			[]any{tenantID, adminID}},
		{`INSERT INTO applications (id, tenant_id, name, visibility, scopes) VALUES ($1, $2, 'Schedule Reader App', 'private', ARRAY['work_items:read'])`,
			[]any{appID, tenantID}},
		{`INSERT INTO application_installations (tenant_id, id, application_id, authorized_scopes, credential_revision, secret_digest)
			VALUES ($1, $2, $3, ARRAY['work_items:read'], 1, $4)`,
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

	// Create 3 visible stories (A, B, C) for multi-page cursor pagination plus tasks and node schedules.
	storyA := mustUUIDv7(t, 0x01)
	storyB := mustUUIDv7(t, 0x02)
	storyC := mustUUIDv7(t, 0x03)
	taskA1 := mustUUIDv7(t, 0x11)
	taskA2 := mustUUIDv7(t, 0x12)
	donorStory := mustUUIDv7(t, 0x21)
	donorTask := mustUUIDv7(t, 0x22)

	for _, stmt := range []struct {
		query string
		args  []any
	}{
		{`INSERT INTO records (tenant_id, project_id, id, type_id, title, status, attributes, revision, config_revision, flow_key)
			VALUES
			($1, $2, $3, 'story', 'A Alpha Story', 'working', '{"public_dates":{"startDate":"2026-06-01","endDate":"2026-06-05"}}'::jsonb, 1, 1, 'wf-node'),
			($1, $2, $4, 'story', 'B Beta Story', 'open', '{}'::jsonb, 1, 1, 'wf-node'),
			($1, $2, $5, 'story', 'C Gamma Story', 'open', '{}'::jsonb, 1, 1, 'wf-node'),
			($1, $6, $7, 'story', 'Donor Root', 'open', '{}'::jsonb, 1, 1, 'wf-node')`,
			[]any{tenantID, projectID, storyA, storyB, storyC, donorProjID, donorStory}},
		{`INSERT INTO records (tenant_id, project_id, id, type_id, title, status, attributes, revision, config_revision, flow_key, planned_start_date, planned_due_date)
			VALUES
			($1, $2, $3, 'task', 'Task A1', 'open', '{}'::jsonb, 1, 1, 'wf-task', '2026-06-01'::date, '2026-06-02'::date),
			($1, $2, $4, 'task', 'Task A2', 'open', '{}'::jsonb, 1, 1, 'wf-task', '2026-06-04'::date, '2026-06-05'::date),
			($1, $5, $6, 'task', 'Donor Peer Task', 'open', '{}'::jsonb, 1, 1, 'wf-task', '2026-06-08'::date, '2026-06-09'::date)`,
			[]any{tenantID, projectID, taskA1, taskA2, donorProjID, donorTask}},
		{`INSERT INTO tasks (tenant_id, project_id, id, owner_id) VALUES
			($1, $2, $3, $5), ($1, $2, $4, $5), ($1, $6, $7, $8)`,
			[]any{tenantID, projectID, taskA1, taskA2, storyA, donorProjID, donorTask, donorStory}},
		{`INSERT INTO task_dependencies (tenant_id, project_id, task_id, predecessor_id, kind, schedule_linked)
			VALUES ($1, $2, $3, $4, 'finish_to_start', true)`,
			[]any{tenantID, projectID, taskA2, taskA1}},
		{`INSERT INTO record_plan_revisions (tenant_id, project_id, record_id, revision, record_revision, flow_config_revision, flow_key, node_schedules, milestones)
			VALUES ($1, $2, $3, 1, 1, 1, 'wf-node',
			 '[{"nodeId":"intake","schedule":{"startDate":"2026-06-01","dueDate":"2026-06-02"}},{"nodeId":"secret_gate","schedule":{"startDate":"2026-06-04","dueDate":"2026-06-05"}}]'::jsonb,
			 '[]'::jsonb)`,
			[]any{tenantID, projectID, storyA}},
	} {
		if _, err := db.ExecContext(ctx, stmt.query, stmt.args...); err != nil {
			t.Fatalf("record seed failed (%s): %v", stmt.query, err)
		}
	}

	adminSubj, _ := authz.NewMemberSubject(tenantID, adminID)
	viewerSubj, _ := authz.NewMemberSubject(tenantID, viewerID)
	appSubj, _ := authz.NewInstallationSubject(tenantID, appID, installID)
	adminCaller := viewsquery.MemberCaller(adminSubj)
	viewerCaller := viewsquery.MemberCaller(viewerSubj)
	appCaller := viewsquery.InstallationCaller(appSubj, appDigest)

	// Non-schedule view is rejected.
	_, err := svc.QueryProjectViewSchedule(ctx, adminCaller, projectID, plainViewID, schedulequery.Query{
		StartDate: "2026-06-01", EndDate: "2026-06-15",
	})
	requireErrStatusCode(t, err, http.StatusBadRequest, "invalid_schedule_view")

	// List schedule rejects tree expansion options.
	_, err = svc.QueryProjectViewSchedule(ctx, adminCaller, projectID, listViewID, schedulequery.Query{
		StartDate: "2026-06-01", EndDate: "2026-06-15",
		TreeQuery: viewsquery.TreeQuery{ExpandDepth: 2},
	})
	requireErrStatusCode(t, err, http.StatusBadRequest, "invalid_record_query")

	// Admin sees restricted secret_gate node and holiday-adjusted critical path (Task A1 -> Task A2 across June 3 holiday has 0 float).
	adminPage, err := svc.QueryProjectViewSchedule(ctx, adminCaller, projectID, listViewID, schedulequery.Query{
		StartDate: "2026-06-01", EndDate: "2026-06-15",
	})
	if err != nil {
		t.Fatalf("admin schedule query failed: %v", err)
	}
	if !slices.ContainsFunc(adminPage.Bars, func(bar schedulequery.Bar) bool { return bar.Kind == "node" && bar.NodeID == "secret_gate" }) {
		t.Fatalf("admin should see restricted node secret_gate: %+v", adminPage.Bars)
	}
	var taskA1Bar *schedulequery.Bar
	for i := range adminPage.Bars {
		if adminPage.Bars[i].Kind == "task" && adminPage.Bars[i].RecordID == taskA1 {
			taskA1Bar = &adminPage.Bars[i]
		}
	}
	if taskA1Bar == nil || taskA1Bar.CriticalPath == nil || !taskA1Bar.CriticalPath.Critical || *taskA1Bar.CriticalPath.TotalFloatWorkdays != 0 {
		t.Fatalf("expected holiday-aware critical path for Task A1, got %+v", taskA1Bar)
	}

	// Capture FULL multi-page continuation baseline (limit=1 across all 3 pages) for BOTH viewer and application installation in tree & list modes!
	collectAllPages := func(t *testing.T, caller viewsquery.Caller, viewID string) [][]byte {
		t.Helper()
		var pages [][]byte
		cursor := ""
		for range 10 {
			page, err := svc.QueryProjectViewSchedule(ctx, caller, projectID, viewID, schedulequery.Query{
				StartDate: "2026-06-01", EndDate: "2026-06-15",
				TreeQuery: viewsquery.TreeQuery{Limit: 1, Cursor: cursor},
			})
			if err != nil {
				t.Fatalf("query view=%s cursor=%q failed: %v", viewID, cursor, err)
			}
			// Viewer/App must NEVER see restricted secret_gate node.
			if slices.ContainsFunc(page.Bars, func(bar schedulequery.Bar) bool { return bar.NodeID == "secret_gate" }) {
				t.Fatalf("non-admin saw restricted node secret_gate: %+v", page.Bars)
			}
			raw, err := json.Marshal(page)
			if err != nil {
				t.Fatal(err)
			}
			pages = append(pages, raw)
			if page.NextCursor == "" {
				break
			}
			// Changing time window must reject continuation cursor.
			_, badErr := svc.QueryProjectViewSchedule(ctx, caller, projectID, viewID, schedulequery.Query{
				StartDate: "2026-06-01", EndDate: "2026-06-16",
				TreeQuery: viewsquery.TreeQuery{Limit: 1, Cursor: page.NextCursor},
			})
			requireErrStatusCode(t, badErr, http.StatusBadRequest, "invalid_cursor")
			cursor = page.NextCursor
		}
		if len(pages) != 3 {
			t.Fatalf("expected 3 continuation pages for view=%s, got %d", viewID, len(pages))
		}
		return pages
	}

	// Task A2 starts after this window. The link still leads to its bar, but a
	// node or task that the caller cannot see is never named.
	endOfWindow := func(caller viewsquery.Caller) []byte {
		t.Helper()
		page, err := svc.QueryProjectViewSchedule(ctx, caller, projectID, listViewID, schedulequery.Query{
			StartDate: "2026-06-01", EndDate: "2026-06-02",
		})
		if err != nil {
			t.Fatal(err)
		}
		if len(page.PeerBars) != 1 || page.PeerBars[0].RecordID != taskA2 || page.PeerBars[0].StartDate != "2026-06-04" {
			t.Fatalf("the window does not name exactly the visible task behind it: %+v", page.PeerBars)
		}
		index := slices.IndexFunc(page.Dependencies, func(edge schedulequery.Dependency) bool { return edge.Target == page.PeerBars[0].Endpoint() })
		if len(page.Dependencies) != 1 || index != 0 || page.Dependencies[0].Violated || !page.Dependencies[0].Critical {
			t.Fatalf("unexpected links at the end of the window: %+v", page.Dependencies)
		}
		raw, err := json.Marshal(page)
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	viewerWindowBefore, appWindowBefore := endOfWindow(viewerCaller), endOfWindow(appCaller)
	viewerListBefore := collectAllPages(t, viewerCaller, listViewID)
	viewerTreeBefore := collectAllPages(t, viewerCaller, treeViewID)
	appListBefore := collectAllPages(t, appCaller, listViewID)
	appTreeBefore := collectAllPages(t, appCaller, treeViewID)

	// World B mutations invisible to viewer & app:
	// 1. Insert hidden story (hidden_flag=true -> participants visibility) between A and B.
	// 2. Insert hidden private task under storyA + dependency from taskA1.
	// 3. Insert cross-project dependency from taskA2 to donorTask in donorProjID (unauthorized to viewer & app).
	hiddenStory := mustUUIDv7(t, 0x31)
	hiddenTask := mustUUIDv7(t, 0x32)
	crossDepID := mustUUIDv7(t, 0x33)
	for _, stmt := range []struct {
		query string
		args  []any
	}{
		{`INSERT INTO records (tenant_id, project_id, id, type_id, title, status, attributes, revision, config_revision, flow_key)
			VALUES ($1, $2, $3, 'story', 'A2 Hidden Story', 'open', '{"hidden_flag":true,"public_dates":{"startDate":"2026-06-02","endDate":"2026-06-04"}}'::jsonb, 1, 1, 'wf-node')`,
			[]any{tenantID, projectID, hiddenStory}},
		{`INSERT INTO records (tenant_id, project_id, id, type_id, title, status, attributes, revision, config_revision, flow_key, planned_start_date, planned_due_date)
			VALUES ($1, $2, $3, 'private_task', 'Hidden Task', 'open', '{}'::jsonb, 1, 1, 'wf-task', '2026-06-05'::date, '2026-06-08'::date)`,
			[]any{tenantID, projectID, hiddenTask}},
		{`INSERT INTO tasks (tenant_id, project_id, id, owner_id) VALUES ($1, $2, $3, $4)`,
			[]any{tenantID, projectID, hiddenTask, storyA}},
		{`INSERT INTO task_dependencies (tenant_id, project_id, task_id, predecessor_id, kind, schedule_linked)
			VALUES ($1, $2, $3, $4, 'finish_to_start', true)`,
			[]any{tenantID, projectID, hiddenTask, taskA1}},
		{`INSERT INTO cross_project_plan_dependencies
			(tenant_id, id, target_project_id, target_root_record_id, target_record_id, target_node_id,
			 predecessor_project_id, predecessor_root_record_id, predecessor_record_id, predecessor_node_id, kind, schedule_linked)
			VALUES ($1, $2, $3, $4, $5, '', $6, $7, $8, '', 'finish_to_start', true)`,
			[]any{tenantID, crossDepID, donorProjID, donorStory, donorTask, projectID, storyA, taskA2}},
	} {
		if _, err := db.ExecContext(ctx, stmt.query, stmt.args...); err != nil {
			t.Fatalf("world B mutation failed (%s): %v", stmt.query, err)
		}
	}

	// Positive control: admin sees hidden story, hidden task, and cross-project donor peer bar + dependency!
	adminAfter, err := svc.QueryProjectViewSchedule(ctx, adminCaller, projectID, listViewID, schedulequery.Query{
		StartDate: "2026-06-01", EndDate: "2026-06-15",
	})
	if err != nil {
		t.Fatalf("admin positive control failed: %v", err)
	}
	if len(adminAfter.Rows) != 4 || len(adminAfter.PeerBars) != 1 || adminAfter.PeerBars[0].RecordID != donorTask {
		t.Fatalf("admin positive control missing hidden story or peer bar: rows=%d peers=%+v", len(adminAfter.Rows), adminAfter.PeerBars)
	}

	// Two-world non-interference across ALL continuation cursor pages for BOTH viewer and app in BOTH list and tree modes!
	assertEqualPages := func(label string, before, after [][]byte) {
		t.Helper()
		if len(before) != len(after) {
			t.Fatalf("%s page count drifted: before=%d after=%d", label, len(before), len(after))
		}
		for i := range before {
			if !bytes.Equal(before[i], after[i]) {
				t.Fatalf("%s page %d drifted:\nbefore: %s\nafter:  %s", label, i, before[i], after[i])
			}
		}
	}
	assertEqualPages("viewer window", [][]byte{viewerWindowBefore}, [][]byte{endOfWindow(viewerCaller)})
	assertEqualPages("app window", [][]byte{appWindowBefore}, [][]byte{endOfWindow(appCaller)})
	assertEqualPages("viewer list", viewerListBefore, collectAllPages(t, viewerCaller, listViewID))
	assertEqualPages("viewer tree", viewerTreeBefore, collectAllPages(t, viewerCaller, treeViewID))
	assertEqualPages("app list", appListBefore, collectAllPages(t, appCaller, listViewID))
	assertEqualPages("app tree", appTreeBefore, collectAllPages(t, appCaller, treeViewID))

	// Live revocation check inside read snapshot: revoking installation grant immediately conceals project.
	if _, err := db.ExecContext(ctx, `DELETE FROM application_project_grants WHERE tenant_id = $1 AND installation_id = $2`, tenantID, installID); err != nil {
		t.Fatal(err)
	}
	_, err = svc.QueryProjectViewSchedule(ctx, appCaller, projectID, listViewID, schedulequery.Query{
		StartDate: "2026-06-01", EndDate: "2026-06-15",
	})
	requireErrStatusCode(t, err, http.StatusNotFound, "project_not_found")
}
