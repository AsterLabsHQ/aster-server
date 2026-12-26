package workitem_test

import (
	"context"
	"database/sql"
	"testing"
	"time"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	workitemquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/workitem"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	queryworkitem "github.com/AsterLabsHQ/aster-server/internal/data/query/workitem"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
)

func TestSprintDailyTrendOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openWorkItemTestDB(t, ctx)
	w := seedWorld(t, ctx, db, "trend", false)
	member, err := authz.NewMemberSubject(w.tenantID, w.readerID)
	if err != nil {
		t.Fatal(err)
	}
	actor := workitemmodel.Actor{Subject: member}
	one := 1
	access := func(_ context.Context, _ *sql.Tx, a workitemmodel.Actor, projectID, recordID string) (workitemtx.SprintAccess, error) {
		if a != actor || projectID != w.projA || recordID != w.recA3 {
			t.Fatalf("unexpected sprint access: %s, %s, %s", a.MemberID(), projectID, recordID)
		}
		return workitemtx.SprintAccess{
			TenantID: w.tenantID, ProjectID: projectID, MemberID: w.readerID,
			Definition: configmodel.ProjectDefinition{
				Revision: 1,
				Types: []configmodel.ProjectWorkItemType{{
					ID: "type-task", Sprint: &configmodel.SprintSettings{ItemRelationIDs: []string{"items"}},
				}},
				Relations: []configmodel.Relation{{ID: "items", SourceTypeID: "type-task", TargetTypeID: "type-secret", TargetMax: &one}},
			},
		}, nil
	}
	reader := queryworkitem.NewProjectReader(platformdb.NewTxManager(db), access, nil, nil, nil)
	query := workitemquery.SprintReportQuery{IncludeDailyTrend: true}
	read := func() workitemquery.SprintReport {
		t.Helper()
		report, err := reader.GetSprintReport(ctx, actor, w.projA, w.recA3, query)
		if err != nil || report.SprintTrend == nil || len(report.DailyTrend) != 5 {
			t.Fatalf("trend = %+v, error = %v", report.SprintTrend, err)
		}
		return report
	}

	// Midnight in Shanghai falls on the previous UTC date.
	start := time.Date(2026, 4, 1, 16, 0, 0, 0, time.UTC)
	done, removed := start.AddDate(0, 0, 1), start.AddDate(0, 0, 2)
	back, closed := start.AddDate(0, 0, 3), start.AddDate(0, 0, 4)
	execSQL(t, ctx, db, `UPDATE spaces SET base_time_zone = 'Asia/Shanghai' WHERE (tenant_id, id) = ($1, $2)`, w.tenantID, w.spaceID)
	execSQL(t, ctx, db, `UPDATE records SET status_entered_at = $4, status_entered_revision = 1
		WHERE (tenant_id, project_id, id) = ($1, $2, $3)`, w.tenantID, w.projA, w.recA3, closed)
	execSQL(t, ctx, db, `INSERT INTO sprint_scope_entries
		(tenant_id, project_id, sprint_id, record_id, seq, added_at, initial, removed_at, final_category) VALUES
		($1, $2, $3, $4, 1, $6, true, $7, NULL),
		($1, $2, $3, $4, 2, $8, false, NULL, 'done'),
		($1, $2, $3, $5, 1, $6, false, NULL, 'terminated')`,
		w.tenantID, w.projA, w.recA3, w.recA1, w.recAPriv, start, removed, back)
	execSQL(t, ctx, db, `INSERT INTO metric_work_item_status_spans
		(tenant_id, project_id, record_id, seq, type_id, status_id, status_category, entered_at, exited_at, entered_revision) VALUES
		($1, $2, $3, 1, 'type-task', 'open', 'todo', $4, $5, 1),
		($1, $2, $3, 2, 'type-task', 'done', 'done', $5, $6, 2),
		($1, $2, $3, 3, 'type-task', 'open', 'todo', $6, $7, 3),
		($1, $2, $3, 4, 'type-task', 'open', 'todo', $8, NULL, 5),
		('other', $2, $3, 1, 'type-task', 'done', 'done', $4, NULL, 1),
		($1, 'other', $3, 1, 'type-task', 'done', 'done', $4, NULL, 1)`,
		w.tenantID, w.projA, w.recA1, start, done, back, back.Add(time.Hour), closed)

	report := read()
	if report.TimeZone != "Asia/Shanghai" || report.HistoryComplete || report.CurrentThrough != nil ||
		report.DailyTrend[0].Done != nil || report.DailyTrend[4].Done == nil || *report.DailyTrend[4].Done != 1 {
		t.Fatalf("backfill or frozen result = %+v", report.SprintTrend)
	}
	execSQL(t, ctx, db, `INSERT INTO metric_status_span_progress (tenant_id, project_id, last_sequence, backfilled_at)
		VALUES ($1, $2, 0, $3)`, w.tenantID, w.projA, start)
	execSQL(t, ctx, db, `INSERT INTO audit_events
		(id, tenant_id, project_id, actor_member_id, request_id, event_type, resource_type, resource_id, details, occurred_at) VALUES
		('hidden', $1, $2, $3, 'trend', 'work_item.terminated', 'work_item', $4, '{}', $6),
		('later', $1, $2, $3, 'trend', 'work_item.terminated', 'work_item', $5, '{}', $8),
		('visible', $1, $2, $3, 'trend', 'work_item.terminated', 'work_item', $5, '{}', $7)`,
		w.tenantID, w.projA, w.adminID, w.recAPriv, w.recA1, start, back.Add(time.Hour), closed.Add(time.Hour))
	execSQL(t, ctx, db, `INSERT INTO event_relay_streams (tenant_id, scope_kind, scope_id, last_sequence) VALUES ($1, 'project', $2, 3)`,
		w.tenantID, w.projA)
	execSQL(t, ctx, db, `INSERT INTO event_relay_queue (tenant_id, scope_kind, scope_id, stream_sequence, event_id, event_type, schema_version, occurred_at) VALUES
		($1, 'project', $2, 1, 'hidden', 'work_item.terminated', 1, $3),
		($1, 'project', $2, 2, 'later', 'work_item.terminated', 1, $5),
		($1, 'project', $2, 3, 'visible', 'work_item.terminated', 1, $4)`, w.tenantID, w.projA, start, back.Add(time.Hour), closed.Add(time.Hour))
	report = read()
	if report.HistoryComplete || report.CurrentThrough == nil || !report.CurrentThrough.Equal(back.Add(time.Hour)) ||
		report.DailyTrend[1].Done == nil || *report.DailyTrend[1].Done != 1 || report.DailyTrend[3].Terminated != nil {
		t.Fatalf("pending visible event = %+v", report.SprintTrend)
	}
	execSQL(t, ctx, db, `UPDATE metric_status_span_progress SET last_sequence = 3 WHERE (tenant_id, project_id) = ($1, $2)`, w.tenantID, w.projA)
	execSQL(t, ctx, db, `INSERT INTO tenant_permission_group_members (tenant_id, group_id, member_id) VALUES ($1, $2, $3)`,
		w.tenantID, w.groupID, w.readerID)
	if granted := read(); granted.DailyTrend[0].InScope != 2 || granted.HistoryComplete || granted.DailyTrend[0].Done != nil {
		t.Fatalf("newly visible item with missing history = %+v", granted.SprintTrend)
	}
	execSQL(t, ctx, db, `DELETE FROM tenant_permission_group_members WHERE (tenant_id, group_id, member_id) = ($1, $2, $3)`,
		w.tenantID, w.groupID, w.readerID)
	report = read()
	days := report.DailyTrend
	if !report.HistoryComplete || report.CurrentThrough == nil || !report.CurrentThrough.Equal(closed) ||
		days[0].Date != "2026-04-02" || days[0].InScope != 1 || days[0].Added != 0 || *days[0].Remaining != 1 ||
		*days[1].Done != 1 || days[2].Removed != 1 || days[2].InScope != 0 ||
		days[3].Added != 1 || *days[3].Terminated != 1 || *days[4].Done != 1 {
		t.Fatalf("after revocation = %+v", report.SprintTrend)
	}
	// An empty restart must not take the date of the previous run or the first hidden addition.
	execSQL(t, ctx, db, `INSERT INTO audit_events
		(id, tenant_id, project_id, actor_member_id, request_id, event_type, resource_type, resource_id, details, occurred_at) VALUES
		('old', $1, $2, $3, 'trend', 'work_item.status_changed', 'work_item', $4, '{"statusCategory":"in_progress"}', $5),
		('reset', $1, $2, $3, 'trend', 'work_item.status_changed', 'work_item', $4, '{"statusCategory":"todo"}', $6),
		('start', $1, $2, $3, 'trend', 'work_item.status_changed', 'work_item', $4, '{"statusCategory":"in_progress"}', $7)`,
		w.tenantID, w.projA, w.adminID, w.recA3, start.AddDate(0, 0, -2), start.AddDate(0, 0, -1), start)
	execSQL(t, ctx, db, `UPDATE sprint_scope_entries SET initial = false, added_at = CASE WHEN record_id = $4 THEN $5::timestamptz ELSE $6 END
		WHERE (tenant_id, project_id, sprint_id, seq) = ($1, $2, $3, 1)`, w.tenantID, w.projA, w.recA3, w.recAPriv, start.Add(time.Hour), done)
	report = read()
	if report.Sprint.StartedAt == nil || !report.Sprint.StartedAt.Equal(start) || report.Committed.ItemCount != 0 ||
		report.DailyTrend[0].InScope != 0 || report.DailyTrend[1].Added != 1 {
		t.Fatalf("empty restart = %+v", report.SprintTrend)
	}
}
