package views_test

import (
	"database/sql"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	platformid "github.com/AsterLabsHQ/aster-server/internal/biz/id"
)

type spanWorld struct {
	*viewsWorld
	db       *sql.DB
	sequence int64
}

func openSpanWorld(t *testing.T, prefix string) *spanWorld {
	t.Helper()
	db := openViewsTestDB(t)
	w := &spanWorld{viewsWorld: seedViewsWorld(t, db, prefix), db: db}
	execViews(t, db, `UPDATE project_record_flows SET snapshot = $3::jsonb
		WHERE (tenant_id, project_id, config_revision, type_id, flow_key) = ($1, $2, 1, 'task', 'default')`, w.tenantID, w.projectID,
		`{"statuses":[{"id":"open","category":"todo"},{"id":"working","category":"in_progress"},{"id":"finished","category":"done"}]}`)
	return w
}

// change stores one audit event and, unless it is history, its place in the event stream.
func (w *spanWorld) change(t *testing.T, recordID, kind string, revision int64, at time.Time, details string, history bool) {
	t.Helper()
	id, err := platformid.NewString()
	mustViews(t, err)
	execViews(t, w.db, `INSERT INTO audit_events (id, tenant_id, project_id, actor_member_id, request_id, event_type, resource_type, resource_id, resource_revision, details, occurred_at)
		VALUES ($1, $2, $3, $4, 'req', $5, 'work_item', $6, $7, $8::jsonb, $9)`,
		id, w.tenantID, w.projectID, w.admin.MemberID(), kind, recordID, revision, details, at)
	if history {
		return
	}
	w.sequence++
	execViews(t, w.db, `INSERT INTO event_relay_streams (tenant_id, scope_kind, scope_id, last_sequence) VALUES ($1, 'project', $2, $3)
		ON CONFLICT (tenant_id, scope_kind, scope_id) DO UPDATE SET last_sequence = EXCLUDED.last_sequence`, w.tenantID, w.projectID, w.sequence)
	execViews(t, w.db, `INSERT INTO event_relay_queue (tenant_id, scope_kind, scope_id, stream_sequence, event_id, event_type, schema_version, occurred_at)
		VALUES ($1, 'project', $2, $3, $4, $5, 1, $6)`, w.tenantID, w.projectID, w.sequence, id, kind, at)
}

func (w *spanWorld) run(t *testing.T) int {
	t.Helper()
	for runs := 0; ; runs++ {
		worked, err := w.service.RunNextStatusSpans(t.Context())
		mustViews(t, err)
		if !worked {
			return runs
		}
	}
}

// want compares the spans of a work item, written as "status/category@revision" with "*" for an assumed start.
func (w *spanWorld) want(t *testing.T, recordID string, want ...string) {
	t.Helper()
	rows, err := w.db.QueryContext(t.Context(), `SELECT seq, status_id || '/' || status_category || '@' || entered_revision || CASE WHEN synthetic THEN '*' ELSE '' END,
			entered_at, exited_at FROM metric_work_item_status_spans
		WHERE (tenant_id, project_id, record_id) = ($1, $2, $3) ORDER BY seq`, w.tenantID, w.projectID, recordID)
	mustViews(t, err)
	defer rows.Close()
	var got []string
	var end sql.NullTime
	for rows.Next() {
		var seq int
		var span string
		var entered time.Time
		previous := end
		mustViews(t, rows.Scan(&seq, &span, &entered, &end))
		got = append(got, span)
		if seq != len(got) || (seq > 1 && (!previous.Valid || !previous.Time.Equal(entered))) {
			t.Fatalf("span %d %s starts at %v, the one before ends at %v", seq, span, entered, previous)
		}
	}
	mustViews(t, rows.Err())
	if !slices.Equal(got, want) || end.Valid {
		t.Fatalf("spans = %v, want %v, last one ends: %v", got, want, end.Valid)
	}
}

func TestStatusSpansFollowEventsOnPostgres(t *testing.T) {
	w := openSpanWorld(t, "span-follow")
	start := time.Date(2026, 3, 1, 8, 0, 0, 0, time.UTC)
	at := func(hours int) time.Time { return start.Add(time.Duration(hours) * time.Hour) }

	// recordA has its whole history, also from before statusCategory was stored. recordB has none.
	w.change(t, w.recordA, "work_item.created", 1, at(0), `{"typeId":"task"}`, true)
	w.change(t, w.recordA, "work_item.status_changed", 2, at(2), `{"previousStatus":"open","status":"working"}`, false)
	execViews(t, w.db, `UPDATE records SET status = 'working', revision = 4, status_entered_at = $4, status_entered_revision = 4
		WHERE (tenant_id, project_id, id) = ($1, $2, $3)`, w.tenantID, w.projectID, w.recordB, at(1))
	if runs := w.run(t); runs != 1 {
		t.Fatalf("the first pass took %d runs, want 1", runs)
	}
	w.want(t, w.recordA, "open/todo@1", "working/in_progress@2")
	w.want(t, w.recordB, "working/in_progress@4*")

	// Finished, taken back, moved to another workflow, and moved again without a new status.
	execViews(t, w.db, `INSERT INTO project_config_revisions (tenant_id, project_id, revision, snapshot, definition) VALUES ($1, $2, 2, '{}', '{}')`, w.tenantID, w.projectID)
	execViews(t, w.db, `INSERT INTO project_record_flows (tenant_id, project_id, config_revision, type_id, flow_key, snapshot)
		VALUES ($1, $2, 2, 'task', 'other', '{"statuses":[{"id":"closed","category":"done"}]}')`, w.tenantID, w.projectID)
	w.change(t, w.recordA, "work_item.status_changed", 3, at(5), `{"previousStatus":"working","status":"finished","statusCategory":"done"}`, false)
	w.change(t, w.recordA, "work_item.status_changed", 4, at(8), `{"previousStatus":"finished","status":"working","statusCategory":"in_progress"}`, false)
	w.change(t, w.recordA, "work_item.archived", 5, at(9), `{}`, false)
	w.change(t, w.recordA, "work_item.workflow_migrated", 7, at(12), `{"workflowId":"other","projectRevision":2,"previousStatus":"working","status":"closed"}`, false)
	w.change(t, w.recordA, "work_item.workflow_migrated", 8, at(13), `{"workflowId":"other","projectRevision":2,"previousStatus":"closed","status":"closed"}`, false)
	w.change(t, w.recordB, "work_item.status_changed", 5, at(20), `{"previousStatus":"working","status":"finished","statusCategory":"done"}`, false)
	if runs := w.run(t); runs != 1 {
		t.Fatalf("the events took %d runs, want 1", runs)
	}
	w.want(t, w.recordA, "open/todo@1", "working/in_progress@2", "finished/done@3", "working/in_progress@4", "closed/done@7")
	w.want(t, w.recordB, "working/in_progress@1*", "finished/done@5")
	if runs := w.run(t); runs != 0 {
		t.Fatalf("an idle project took %d runs", runs)
	}
}

func TestStatusSpansBackfillInBatchesOnPostgres(t *testing.T) {
	w := openSpanWorld(t, "span-batches")
	start := time.Date(2026, 3, 1, 8, 0, 0, 0, time.UTC)
	execViews(t, w.db, `INSERT INTO records (tenant_id, project_id, id, type_id, title, status, config_revision, flow_key, created_at, updated_at)
		SELECT $1, $2, ('019a0000-0000-7000-8000-' || lpad(to_hex(n), 12, '0'))::uuid, 'task', 'Item ' || n, 'open', 1, 'default', $3, $3
		FROM (SELECT n FROM generate_series(1, 230) n) numbers`, w.tenantID, w.projectID, start)
	worked, err := w.service.RunNextStatusSpans(t.Context())
	mustViews(t, err)
	if !worked {
		t.Fatal("the first batch found no work")
	}
	var spans int
	var done bool
	progress := func() {
		t.Helper()
		mustViews(t, w.db.QueryRowContext(t.Context(), `SELECT (SELECT count(*) FROM metric_work_item_status_spans WHERE tenant_id = $1),
			backfilled_at IS NOT NULL FROM metric_status_span_progress WHERE tenant_id = $1`, w.tenantID).Scan(&spans, &done))
	}
	if progress(); spans != 100 || done {
		t.Fatalf("after one batch: %d spans, done %v", spans, done)
	}
	// recordA is changed after the first pass has read its position.
	w.change(t, w.recordA, "work_item.created", 1, start, `{"typeId":"task","status":"open"}`, true)
	w.change(t, w.recordA, "work_item.status_changed", 2, start.Add(time.Hour), `{"previousStatus":"open","status":"finished"}`, false)

	var workers sync.WaitGroup
	failed := make(chan error, 2)
	for range 2 {
		workers.Go(func() {
			for range 10 {
				if _, err := w.service.RunNextStatusSpans(t.Context()); err != nil {
					failed <- err
					return
				}
			}
		})
	}
	workers.Wait()
	select {
	case err := <-failed:
		t.Fatal(err)
	default:
	}
	w.run(t)
	if progress(); spans != 233 || !done {
		t.Fatalf("after the first pass: %d spans, done %v", spans, done)
	}
	w.want(t, w.recordA, "open/todo@1", "finished/done@2")

	// More events than one run takes.
	for revision := int64(3); revision < 253; revision++ {
		status := []string{"working", "finished"}[revision%2]
		w.change(t, w.recordA, "work_item.status_changed", revision, start.Add(time.Duration(revision)*time.Hour), fmt.Sprintf(`{"status":%q}`, status), false)
	}
	if runs := w.run(t); runs != 2 {
		t.Fatalf("250 events took %d runs, want 2", runs)
	}
	if progress(); spans != 483 {
		t.Fatalf("after 250 events: %d spans", spans)
	}
}

func TestStatusSpansAcrossTypeChangeOnPostgres(t *testing.T) {
	w := openSpanWorld(t, "span-type-change")
	start := time.Date(2026, 4, 1, 9, 0, 0, 0, time.UTC)
	at := func(hours int) time.Time { return start.Add(time.Duration(hours) * time.Hour) }

	execViews(t, w.db, `INSERT INTO entity_types (tenant_id, project_id, id, key, name)
		VALUES ($1, $2, 'bug', 'bug', 'Bug'),
		       ($1, $2, 'story', 'story', 'Story')`, w.tenantID, w.projectID)
	execViews(t, w.db, `INSERT INTO project_record_flows (tenant_id, project_id, config_revision, type_id, flow_key, snapshot)
		VALUES ($1, $2, 1, 'bug', 'bug-flow', '{"statuses":[{"id":"triage","category":"in_progress"},{"id":"fixed","category":"done"}]}'),
		       ($1, $2, 1, 'story', 'story-flow', '{"statuses":[{"id":"fixed","category":"done"}]}')`,
		w.tenantID, w.projectID)
	execViews(t, w.db, `UPDATE records SET type_id = 'story', flow_key = 'story-flow', status = 'fixed', revision = 5
		WHERE (tenant_id, project_id, id) = ($1, $2, $3)`, w.tenantID, w.projectID, w.recordA)

	w.change(t, w.recordA, "work_item.created", 1, at(0), `{"typeId":"task","workflowId":"default","status":"open","statusCategory":"todo"}`, true)
	w.change(t, w.recordA, "work_item.status_changed", 2, at(2), `{"previousStatus":"open","status":"working","statusCategory":"in_progress"}`, false)
	w.change(t, w.recordA, "work_item.type_changed", 3, at(4), `{"previousTypeId":"task","typeId":"bug","previousWorkflowId":"default","workflowId":"bug-flow","previousStatus":"working","status":"triage","statusCategory":"in_progress"}`, false)
	w.change(t, w.recordA, "work_item.status_changed", 4, at(7), `{"previousStatus":"triage","status":"fixed","statusCategory":"done"}`, false)
	w.change(t, w.recordA, "work_item.type_changed", 5, at(10), `{"previousTypeId":"bug","typeId":"story","previousWorkflowId":"bug-flow","workflowId":"story-flow","previousStatus":"fixed","status":"fixed","statusCategory":"done"}`, false)

	if runs := w.run(t); runs != 1 {
		t.Fatalf("expected 1 run, got %d", runs)
	}
	w.want(t, w.recordA, "open/todo@1", "working/in_progress@2", "triage/in_progress@3", "fixed/done@4", "fixed/done@5")

	rows, err := w.db.QueryContext(t.Context(), `SELECT type_id FROM metric_work_item_status_spans
		WHERE (tenant_id, project_id, record_id) = ($1, $2, $3) ORDER BY seq`, w.tenantID, w.projectID, w.recordA)
	mustViews(t, err)
	defer rows.Close()
	var types []string
	for rows.Next() {
		var typeID string
		mustViews(t, rows.Scan(&typeID))
		types = append(types, typeID)
	}
	mustViews(t, rows.Err())
	if want := []string{"task", "task", "bug", "bug", "story"}; !slices.Equal(types, want) {
		t.Fatalf("span type_ids = %v, want %v", types, want)
	}
}

func TestStatusSpansTerminationAndResumptionOnPostgres(t *testing.T) {
	w := openSpanWorld(t, "span-terminate")
	start := time.Date(2026, 5, 1, 9, 0, 0, 0, time.UTC)
	at := func(hours int) time.Time { return start.Add(time.Duration(hours) * time.Hour) }

	w.change(t, w.recordA, "work_item.created", 1, at(0), `{"typeId":"task","status":"open","statusCategory":"todo"}`, true)
	w.change(t, w.recordA, "work_item.status_changed", 2, at(2), `{"previousStatus":"open","status":"working","statusCategory":"in_progress"}`, false)
	w.change(t, w.recordA, "work_item.terminated", 3, at(5), `{"terminatedAt":"2026-05-01T14:00:00Z"}`, false)
	if runs := w.run(t); runs != 1 {
		t.Fatalf("termination pass took %d runs, want 1", runs)
	}

	type spanRow struct {
		statusID  string
		category  string
		enteredAt time.Time
		exitedAt  sql.NullTime
	}
	readSpans := func() []spanRow {
		t.Helper()
		rows, err := w.db.QueryContext(t.Context(), `SELECT status_id, status_category, entered_at, exited_at
			FROM metric_work_item_status_spans
			WHERE (tenant_id, project_id, record_id) = ($1, $2, $3) ORDER BY seq`, w.tenantID, w.projectID, w.recordA)
		mustViews(t, err)
		defer rows.Close()
		var out []spanRow
		for rows.Next() {
			var r spanRow
			mustViews(t, rows.Scan(&r.statusID, &r.category, &r.enteredAt, &r.exitedAt))
			out = append(out, r)
		}
		mustViews(t, rows.Err())
		return out
	}

	got := readSpans()
	if len(got) != 2 || got[1].statusID != "working" || !got[1].exitedAt.Valid || !got[1].exitedAt.Time.Equal(at(5)) {
		t.Fatalf("expected working span closed at termination %v, got %+v", at(5), got)
	}

	// Resuming opens a fresh span in the same status, leaving a gap while terminated.
	w.change(t, w.recordA, "work_item.resumed", 4, at(9), `{"previousTerminatedAt":"2026-05-01T14:00:00Z"}`, false)
	w.change(t, w.recordA, "work_item.status_changed", 5, at(12), `{"previousStatus":"working","status":"finished","statusCategory":"done"}`, false)
	if runs := w.run(t); runs != 1 {
		t.Fatalf("resumption pass took %d runs, want 1", runs)
	}
	got = readSpans()
	if len(got) != 4 ||
		got[1].statusID != "working" || !got[1].exitedAt.Valid || !got[1].exitedAt.Time.Equal(at(5)) ||
		got[2].statusID != "working" || got[2].category != "in_progress" || !got[2].enteredAt.Equal(at(9)) ||
		!got[2].exitedAt.Valid || !got[2].exitedAt.Time.Equal(at(12)) ||
		got[3].statusID != "finished" || got[3].category != "done" || !got[3].enteredAt.Equal(at(12)) || got[3].exitedAt.Valid {
		t.Fatalf("unexpected spans after resume and completion: %+v", got)
	}
}
