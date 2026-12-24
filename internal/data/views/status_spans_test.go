package views_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"testing"
	"time"

	eventbusbiz "github.com/AsterLabsHQ/aster-server/internal/biz/eventbus"
	platformid "github.com/AsterLabsHQ/aster-server/internal/biz/id"
	viewsdata "github.com/AsterLabsHQ/aster-server/internal/data/views"
)

type spanSnapshot struct {
	Seq             int
	TypeID          string
	StatusID        string
	StatusCategory  string
	EnteredAt       time.Time
	ExitedAt        *time.Time
	EnteredRevision int64
	Synthetic       bool
}

func readSpans(t *testing.T, db *sql.DB, tenantID, projectID, recordID string) []spanSnapshot {
	t.Helper()
	rows, err := db.QueryContext(t.Context(), `SELECT seq, type_id, status_id, status_category, entered_at, exited_at, entered_revision, synthetic
		FROM metric_work_item_status_spans
		WHERE (tenant_id, project_id, record_id) = ($1, $2, $3)
		ORDER BY seq ASC`, tenantID, projectID, recordID)
	mustViews(t, err)
	defer rows.Close()
	var out []spanSnapshot
	for rows.Next() {
		var s spanSnapshot
		var exited sql.NullTime
		mustViews(t, rows.Scan(&s.Seq, &s.TypeID, &s.StatusID, &s.StatusCategory, &s.EnteredAt, &exited, &s.EnteredRevision, &s.Synthetic))
		s.EnteredAt = s.EnteredAt.UTC()
		if exited.Valid {
			tm := exited.Time.UTC()
			s.ExitedAt = &tm
		}
		out = append(out, s)
	}
	mustViews(t, rows.Err())
	return out
}

func projectSpanEvent(t *testing.T, db *sql.DB, ev eventbusbiz.Event, recordID string, rev int64, data map[string]any) {
	t.Helper()
	payload, err := json.Marshal(map[string]any{
		"event_id":       ev.EventID,
		"type":           ev.Type,
		"schema_version": ev.SchemaVersion,
		"occurred_at":    ev.OccurredAt,
		"tenant_id":      ev.TenantID,
		"project_id":     ev.ScopeID,
		"resource": map[string]any{
			"type":     "work_item",
			"id":       recordID,
			"revision": rev,
		},
		"data": data,
	})
	mustViews(t, err)
	tx, err := db.BeginTx(t.Context(), nil)
	mustViews(t, err)
	defer tx.Rollback()
	mustViews(t, viewsdata.ProjectStatusSpanEventTx(t.Context(), tx, ev, payload))
	mustViews(t, tx.Commit())
}

func TestStatusSpanProjectionOnPostgres(t *testing.T) {
	db := openViewsTestDB(t)
	w := seedViewsWorld(t, db, "span-proj")

	// Install a flow snapshot with custom status IDs across todo, in_progress, done.
	flowV1 := `{"statuses":[{"id":"backlog","category":"todo"},{"id":"doing","category":"in_progress"},{"id":"shipped","category":"done"}]}`
	flowV2 := `{"statuses":[{"id":"queued","category":"todo"},{"id":"active","category":"in_progress"},{"id":"closed","category":"done"}]}`
	execViews(t, db, `UPDATE project_record_flows SET snapshot = $3::jsonb
		WHERE (tenant_id, project_id, config_revision, type_id, flow_key) = ($1, $2, 1, 'task', 'default')`,
		w.tenantID, w.projectID, flowV1)
	execViews(t, db, `INSERT INTO project_config_revisions (tenant_id, project_id, revision, snapshot, definition) VALUES ($1, $2, 2, '{}', '{}')`,
		w.tenantID, w.projectID)
	execViews(t, db, `INSERT INTO project_record_flows (tenant_id, project_id, config_revision, type_id, flow_key, snapshot)
		VALUES ($1, $2, 2, 'task', 'flow-v2', $3::jsonb)`, w.tenantID, w.projectID, flowV2)

	t0 := time.Date(2026, 4, 1, 9, 0, 0, 0, time.UTC)
	mkEvent := func(id, typ string, seq int64, at time.Time) eventbusbiz.Event {
		return eventbusbiz.Event{
			EventID: id, TenantID: w.tenantID, ScopeKind: eventbusbiz.ProjectScope, ScopeID: w.projectID,
			Type: typ, SchemaVersion: 1, Sequence: seq, OccurredAt: at,
		}
	}

	// 1. Create, two transitions, back out of done, archive ignored, and replay.
	projectSpanEvent(t, db, mkEvent("ev-1", "work_item.created", 1, t0), w.recordA, 1,
		map[string]any{"typeId": "task", "status": "backlog", "statusCategory": "todo"})
	projectSpanEvent(t, db, mkEvent("ev-2", "work_item.status_changed", 2, t0.Add(2*time.Hour)), w.recordA, 2,
		map[string]any{"previousStatus": "backlog", "status": "doing", "statusCategory": "in_progress"})
	projectSpanEvent(t, db, mkEvent("ev-3", "work_item.status_changed", 3, t0.Add(5*time.Hour)), w.recordA, 3,
		map[string]any{"previousStatus": "doing", "status": "shipped", "statusCategory": "done"})
	projectSpanEvent(t, db, mkEvent("ev-4", "work_item.status_changed", 4, t0.Add(8*time.Hour)), w.recordA, 4,
		map[string]any{"previousStatus": "shipped", "status": "doing", "statusCategory": "in_progress"})
	// Archive and delete events must not create spans.
	projectSpanEvent(t, db, mkEvent("ev-5", "work_item.archived", 5, t0.Add(9*time.Hour)), w.recordA, 5,
		map[string]any{"archivedAt": t0.Add(9 * time.Hour)})
	projectSpanEvent(t, db, mkEvent("ev-6", "work_item.deleted", 6, t0.Add(10*time.Hour)), w.recordA, 6,
		map[string]any{"deletedAt": t0.Add(10 * time.Hour)})
	// Replayed event must be idempotent.
	projectSpanEvent(t, db, mkEvent("ev-3", "work_item.status_changed", 3, t0.Add(5*time.Hour)), w.recordA, 3,
		map[string]any{"previousStatus": "doing", "status": "shipped", "statusCategory": "done"})

	// 2. Workflow migration changing status and a no-op migration keeping same status/category.
	projectSpanEvent(t, db, mkEvent("ev-7", "work_item.workflow_migrated", 7, t0.Add(12*time.Hour)), w.recordA, 7,
		map[string]any{"workflowId": "flow-v2", "projectRevision": 2, "previousStatus": "doing", "status": "closed", "statusCategory": "done"})
	projectSpanEvent(t, db, mkEvent("ev-8", "work_item.workflow_migrated", 8, t0.Add(13*time.Hour)), w.recordA, 8,
		map[string]any{"workflowId": "flow-v2", "projectRevision": 2, "previousStatus": "closed", "status": "closed", "statusCategory": "done"})

	spansA := readSpans(t, db, w.tenantID, w.projectID, w.recordA)
	if len(spansA) != 5 {
		t.Fatalf("recordA spans = %d, want 5: %+v", len(spansA), spansA)
	}
	wantA := []struct {
		seq      int
		status   string
		category string
		rev      int64
		entered  time.Time
		open     bool
	}{
		{1, "backlog", "todo", 1, t0, false},
		{2, "doing", "in_progress", 2, t0.Add(2 * time.Hour), false},
		{3, "shipped", "done", 3, t0.Add(5 * time.Hour), false},
		{4, "doing", "in_progress", 4, t0.Add(8 * time.Hour), false},
		{5, "closed", "done", 7, t0.Add(12 * time.Hour), true},
	}
	for i, want := range wantA {
		got := spansA[i]
		if got.Seq != want.seq || got.StatusID != want.status || got.StatusCategory != want.category ||
			got.EnteredRevision != want.rev || !got.EnteredAt.Equal(want.entered) || got.Synthetic {
			t.Fatalf("span[%d] = %+v, want %+v", i, got, want)
		}
		if want.open && got.ExitedAt != nil {
			t.Fatalf("span[%d] exited_at = %v, want nil", i, got.ExitedAt)
		}
		if !want.open && (got.ExitedAt == nil || !got.ExitedAt.Equal(wantA[i+1].entered)) {
			t.Fatalf("span[%d] exited_at = %v, want %v", i, got.ExitedAt, wantA[i+1].entered)
		}
	}

	// 3. Events out of order across two items (recordB gets rev 2 before rev 1, interleaved with a third item).
	recordC, err := platformid.NewString()
	mustViews(t, err)
	execViews(t, db, `INSERT INTO records (tenant_id,project_id,id,type_id,title,status,config_revision,flow_key)
		VALUES ($1,$2,$3,'task','Item C','backlog',1,'default')`, w.tenantID, w.projectID, recordC)

	projectSpanEvent(t, db, mkEvent("ev-b2", "work_item.status_changed", 9, t0.Add(4*time.Hour)), w.recordB, 2,
		map[string]any{"previousStatus": "backlog", "status": "doing", "statusCategory": "in_progress"})
	projectSpanEvent(t, db, mkEvent("ev-c1", "work_item.created", 10, t0.Add(1*time.Hour)), recordC, 1,
		map[string]any{"typeId": "task", "status": "backlog", "statusCategory": "todo"})
	projectSpanEvent(t, db, mkEvent("ev-b1", "work_item.created", 11, t0.Add(30*time.Minute)), w.recordB, 1,
		map[string]any{"typeId": "task", "status": "backlog", "statusCategory": "todo"})
	projectSpanEvent(t, db, mkEvent("ev-c2", "work_item.status_changed", 12, t0.Add(6*time.Hour)), recordC, 2,
		map[string]any{"previousStatus": "backlog", "status": "shipped", "statusCategory": "done"})

	spansB := readSpans(t, db, w.tenantID, w.projectID, w.recordB)
	if len(spansB) != 2 || spansB[0].EnteredRevision != 1 || spansB[0].StatusID != "backlog" ||
		spansB[0].ExitedAt == nil || !spansB[0].ExitedAt.Equal(t0.Add(4*time.Hour)) ||
		spansB[1].EnteredRevision != 2 || spansB[1].StatusID != "doing" || spansB[1].ExitedAt != nil {
		t.Fatalf("unexpected out-of-order recordB spans: %+v", spansB)
	}
	spansC := readSpans(t, db, w.tenantID, w.projectID, recordC)
	if len(spansC) != 2 || spansC[0].StatusCategory != "todo" || spansC[1].StatusCategory != "done" || spansC[1].ExitedAt != nil {
		t.Fatalf("unexpected recordC spans: %+v", spansC)
	}
}

func TestStatusSpanBackfillOnPostgres(t *testing.T) {
	db := openViewsTestDB(t)
	w := seedViewsWorld(t, db, "span-bf")

	flowV1 := `{"statuses":[{"id":"open","category":"todo"},{"id":"working","category":"in_progress"},{"id":"finished","category":"done"}]}`
	execViews(t, db, `UPDATE project_record_flows SET snapshot = $3::jsonb
		WHERE (tenant_id, project_id, config_revision, type_id, flow_key) = ($1, $2, 1, 'task', 'default')`,
		w.tenantID, w.projectID, flowV1)

	t0 := time.Date(2026, 3, 1, 8, 0, 0, 0, time.UTC)

	// Record A: full audit history (pre-upgrade work_item.created without status + two status_changed events).
	execViews(t, db, `UPDATE records SET status = 'finished', revision = 3, created_at = $4, updated_at = $5, status_entered_at = $5, status_entered_revision = 3
		WHERE (tenant_id, project_id, id) = ($1, $2, $3)`,
		w.tenantID, w.projectID, w.recordA, t0, t0.Add(6*time.Hour))
	execViews(t, db, `INSERT INTO audit_events (id, tenant_id, project_id, actor_member_id, request_id, event_type, resource_type, resource_id, resource_revision, details, occurred_at)
		VALUES
		('bf-a-1', $1, $2, $3, 'req', 'work_item.created', 'work_item', $4, 1, '{"typeId":"task"}'::jsonb, $5),
		('bf-a-2', $1, $2, $3, 'req', 'work_item.status_changed', 'work_item', $4, 2, '{"previousStatus":"open","status":"working"}'::jsonb, $6),
		('bf-a-3', $1, $2, $3, 'req', 'work_item.status_changed', 'work_item', $4, 3, '{"previousStatus":"working","status":"finished"}'::jsonb, $7)`,
		w.tenantID, w.projectID, w.admin.MemberID(), w.recordA, t0, t0.Add(2*time.Hour), t0.Add(6*time.Hour))

	// Record B: no audit history -> must get one synthetic span from status_entered_at.
	enteredB := t0.Add(10 * time.Hour)
	execViews(t, db, `UPDATE records SET status = 'working', revision = 4, created_at = $4, updated_at = $5, status_entered_at = $5, status_entered_revision = 4
		WHERE (tenant_id, project_id, id) = ($1, $2, $3)`,
		w.tenantID, w.projectID, w.recordB, t0, enteredB)

	// Record C: overlap with live event — live projection writes rev 3 before backfill runs.
	recordC, err := platformid.NewString()
	mustViews(t, err)
	execViews(t, db, `INSERT INTO records (tenant_id, project_id, id, type_id, title, status, revision, config_revision, flow_key, created_at, updated_at, status_entered_at, status_entered_revision)
		VALUES ($1, $2, $3, 'task', 'Overlap C', 'finished', 3, 1, 'default', $4, $5, $5, 3)`,
		w.tenantID, w.projectID, recordC, t0, t0.Add(9*time.Hour))
	execViews(t, db, `INSERT INTO audit_events (id, tenant_id, project_id, actor_member_id, request_id, event_type, resource_type, resource_id, resource_revision, details, occurred_at)
		VALUES
		('bf-c-1', $1, $2, $3, 'req', 'work_item.created', 'work_item', $4, 1, '{"typeId":"task","status":"open","statusCategory":"todo"}'::jsonb, $5),
		('bf-c-2', $1, $2, $3, 'req', 'work_item.status_changed', 'work_item', $4, 2, '{"previousStatus":"open","status":"working","statusCategory":"in_progress"}'::jsonb, $6),
		('bf-c-3', $1, $2, $3, 'req', 'work_item.status_changed', 'work_item', $4, 3, '{"previousStatus":"working","status":"finished","statusCategory":"done"}'::jsonb, $7)`,
		w.tenantID, w.projectID, w.admin.MemberID(), recordC, t0, t0.Add(3*time.Hour), t0.Add(9*time.Hour))
	projectSpanEvent(t, db, eventbusbiz.Event{
		EventID: "bf-c-3", TenantID: w.tenantID, ScopeKind: eventbusbiz.ProjectScope, ScopeID: w.projectID,
		Type: "work_item.status_changed", SchemaVersion: 1, Sequence: 30, OccurredAt: t0.Add(9 * time.Hour),
	}, recordC, 3, map[string]any{"previousStatus": "working", "status": "finished", "statusCategory": "done"})

	// Records D & E: extra records to test bounded batches and resuming after interruption.
	recordD, err := platformid.NewString()
	mustViews(t, err)
	recordE, err := platformid.NewString()
	mustViews(t, err)
	for _, rec := range []struct{ id, title string }{{recordD, "Item D"}, {recordE, "Item E"}} {
		execViews(t, db, `INSERT INTO records (tenant_id, project_id, id, type_id, title, status, revision, config_revision, flow_key, created_at, updated_at, status_entered_at, status_entered_revision)
			VALUES ($1, $2, $3, 'task', $4, 'open', 1, 1, 'default', $5, $5, $5, 1)`,
			w.tenantID, w.projectID, rec.id, rec.title, t0)
	}

	// Batch 1 (bounded to 2 items) simulates stopping/interrupting mid-backfill.
	n1, err := w.service.RunStatusSpanBackfillBatch(t.Context(), 2)
	mustViews(t, err)
	if n1 != 2 {
		t.Fatalf("first bounded batch processed %d items, want 2", n1)
	}

	// Simulate an interrupted context before resuming.
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := w.service.RunStatusSpanBackfillBatch(canceled, 2); err == nil {
		t.Fatal("expected canceled backfill batch to return context error")
	}

	// Resume until complete.
	n2, err := w.service.RunStatusSpanBackfillBatch(t.Context(), 2)
	mustViews(t, err)
	if n2 != 2 {
		t.Fatalf("second resumed batch processed %d items, want 2", n2)
	}
	n3, err := w.service.RunStatusSpanBackfillBatch(t.Context(), 2)
	mustViews(t, err)
	if n3 != 1 {
		t.Fatalf("third resumed batch processed %d items, want 1", n3)
	}
	worked, err := w.service.RunNextStatusSpanBackfill(t.Context())
	mustViews(t, err)
	if worked {
		t.Fatal("expected backfill to report idle after all records were processed")
	}

	// Verify Record A (with history).
	spansA := readSpans(t, db, w.tenantID, w.projectID, w.recordA)
	if len(spansA) != 3 || spansA[0].StatusID != "open" || spansA[0].StatusCategory != "todo" || spansA[0].Synthetic ||
		spansA[1].StatusID != "working" || spansA[1].StatusCategory != "in_progress" ||
		spansA[2].StatusID != "finished" || spansA[2].StatusCategory != "done" || spansA[2].ExitedAt != nil {
		t.Fatalf("unexpected backfilled spans for recordA: %+v", spansA)
	}

	// Verify Record B (without history -> one synthetic span from status_entered_at).
	spansB := readSpans(t, db, w.tenantID, w.projectID, w.recordB)
	if len(spansB) != 1 || !spansB[0].Synthetic || spansB[0].StatusID != "working" || spansB[0].StatusCategory != "in_progress" ||
		!spansB[0].EnteredAt.Equal(enteredB) || spansB[0].EnteredRevision != 4 || spansB[0].ExitedAt != nil {
		t.Fatalf("unexpected synthetic span for recordB: %+v", spansB)
	}

	// Verify Record C (overlap with live event -> no duplicate rev 3 span, full 3-span chain).
	spansC := readSpans(t, db, w.tenantID, w.projectID, recordC)
	if len(spansC) != 3 || spansC[0].EnteredRevision != 1 || spansC[1].EnteredRevision != 2 || spansC[2].EnteredRevision != 3 ||
		spansC[0].Synthetic || spansC[1].Synthetic || spansC[2].Synthetic || spansC[2].ExitedAt != nil {
		t.Fatalf("unexpected overlap spans for recordC: %+v", spansC)
	}

	// Live event arriving after backfill on Record B appends cleanly without double spans.
	projectSpanEvent(t, db, eventbusbiz.Event{
		EventID: "live-after-bf-b", TenantID: w.tenantID, ScopeKind: eventbusbiz.ProjectScope, ScopeID: w.projectID,
		Type: "work_item.status_changed", SchemaVersion: 1, Sequence: 40, OccurredAt: enteredB.Add(2 * time.Hour),
	}, w.recordB, 5, map[string]any{"previousStatus": "working", "status": "finished", "statusCategory": "done"})
	spansBAfter := readSpans(t, db, w.tenantID, w.projectID, w.recordB)
	if len(spansBAfter) != 2 || !spansBAfter[0].Synthetic || spansBAfter[0].ExitedAt == nil ||
		!spansBAfter[0].ExitedAt.Equal(enteredB.Add(2*time.Hour)) ||
		spansBAfter[1].Synthetic || spansBAfter[1].StatusCategory != "done" || spansBAfter[1].ExitedAt != nil {
		t.Fatalf("unexpected post-backfill live spans for recordB: %+v", spansBAfter)
	}
}
