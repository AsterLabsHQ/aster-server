package store_test

import (
	"database/sql"
	"net/http"
	"testing"

	"ones.local/backend/internal/store"
)

func exerciseScheduleAndMyWork(t *testing.T, db *sql.DB, repo *store.Store, actor store.Principal) {
	t.Helper()
	ctx := t.Context()
	_, err := db.ExecContext(ctx, `INSERT INTO tenants (id, name) VALUES ('schedule-tenant', '排期测试租户');
		INSERT INTO tenant_members (tenant_id, id, user_id)
		SELECT 'schedule-tenant', id, user_id FROM tenant_members WHERE tenant_id = 'demo' AND id = 'producer'`)
	must(t, err)
	actor.TenantID = "schedule-tenant"
	zero := 0
	schedule := &store.Schedule{StartDate: "2028-02-29", DueDate: "2028-02-29", EstimateMinutes: &zero}
	software, err := createProjectInOwnSpace(repo, ctx, actor, store.CreateProjectInput{Name: "排期验证项目", TemplateID: "software"})
	must(t, err)
	created, err := createRecordForTest(repo, ctx, actor, software.ID, store.CreateRecordInput{
		TypeID: "requirement", Title: "研发排期", Schedule: schedule, AssigneeIDs: []string{actor.MemberID},
	}, "schedule-create")
	must(t, err)
	if created.Schedule == nil || created.Schedule.EstimateMinutes == nil || *created.Schedule.EstimateMinutes != 0 {
		t.Fatalf("explicit zero estimate was lost: %+v", created)
	}
	_, err = createRecordForTest(repo, ctx, actor, software.ID, store.CreateRecordInput{
		TypeID: "requirement", Title: "非法排期", Schedule: &store.Schedule{DueDate: "2027-02-29"},
	}, "")
	requireStatus(t, err, http.StatusBadRequest)

	content, err := createProjectInOwnSpace(repo, ctx, actor, store.CreateProjectInput{Name: "内容排期验证", TemplateID: "content"})
	must(t, err)
	contentItem, err := createRecordForTest(repo, ctx, actor, content.ID, store.CreateRecordInput{
		TypeID: "shot", Title: "制作排期", Schedule: &store.Schedule{DueDate: "2030-01-01"}, AssigneeIDs: []string{actor.MemberID},
	}, "")
	must(t, err)
	reversed := &store.Schedule{StartDate: "2030-01-02", DueDate: "2030-01-01"}
	_, err = updateRecordForTest(repo, ctx, actor, software.ID, created.ID, store.UpdateRecordInput{Revision: created.Revision, Schedule: reversed})
	requireStatus(t, err, http.StatusBadRequest)
	another, err := createRecordForTest(repo, ctx, actor, software.ID, store.CreateRecordInput{TypeID: "requirement", Title: "未分配"}, "")
	must(t, err)

	original, err := readWorkItemMyWork(repo, ctx, actor, store.MyWorkQuery{Limit: 1})
	must(t, err)
	if len(original.Items) != 1 || original.NextCursor == "" {
		t.Fatalf("pagination did not expose a continuation cursor: %+v", original)
	}
	next, err := readWorkItemMyWork(repo, ctx, actor, store.MyWorkQuery{Limit: 1, Cursor: original.NextCursor})
	must(t, err)
	if len(next.Items) != 1 || next.NextCursor != "" || original.Items[0].Project.ID == next.Items[0].Project.ID {
		t.Fatalf("my work did not cover two assigned projects: %+v and %+v", original, next)
	}
	found := map[string]store.MyWorkItem{
		original.Items[0].Record.ID: original.Items[0],
		next.Items[0].Record.ID:     next.Items[0],
	}
	item := found[created.ID]
	if item.Project.ID != software.ID || item.TypeName != "需求" || item.Record.Status != "backlog" || item.Record.Schedule == nil ||
		item.Record.Schedule.StartDate != schedule.StartDate || item.Record.Schedule.EstimateMinutes == nil ||
		*item.Record.Schedule.EstimateMinutes != 0 || item.Record.Workflow == nil || item.Record.Workflow.InitialStatusID != "backlog" {
		t.Fatalf("my work lost project, type, schedule or workflow data: %+v", item)
	}
	if _, ok := found[contentItem.ID]; !ok || found[another.ID].Record.ID != "" {
		t.Fatalf("my work included the wrong records: %+v", found)
	}
	_, err = readWorkItemMyWork(repo, ctx, actor, store.MyWorkQuery{Cursor: "invalid!"})
	requireStatus(t, err, http.StatusBadRequest)

	// A same-named member in another tenant cannot see the original assignments.
	_, err = db.ExecContext(ctx, `INSERT INTO tenants (id, name) VALUES ('schedule-other-tenant', '另一租户');
		INSERT INTO tenant_members (tenant_id, id, user_id)
		SELECT 'schedule-other-tenant', id, user_id FROM tenant_members WHERE tenant_id = 'demo' AND id = 'producer'`)
	must(t, err)
	other := store.Principal{TenantID: "schedule-other-tenant", MemberID: actor.MemberID}
	isolated, err := readWorkItemMyWork(repo, ctx, other, store.MyWorkQuery{Cursor: original.NextCursor})
	must(t, err)
	if len(isolated.Items) != 0 {
		t.Fatalf("cursor crossed tenant boundary: %+v", isolated)
	}

	unchanged, err := updateRecordForTest(repo, ctx, actor, software.ID, created.ID, store.UpdateRecordInput{
		Revision: created.Revision, Schedule: schedule,
	})
	must(t, err)
	if unchanged.Revision != created.Revision {
		t.Fatal("unchanged schedule incremented the record revision")
	}
	clear, err := updateRecordForTest(repo, ctx, actor, software.ID, created.ID, store.UpdateRecordInput{
		Revision: created.Revision, Schedule: &store.Schedule{},
	})
	must(t, err)
	if clear.Schedule != nil || clear.Revision != created.Revision+1 {
		t.Fatalf("clear failed to remove schedule: %+v", clear)
	}
	var createdWithSchedule, scheduleCleared int
	must(t, db.QueryRowContext(ctx, `SELECT count(*) FILTER (WHERE event_type = 'work_item.created' AND payload->'data'->'schedule'->>'estimateMinutes' = '0'),
		count(*) FILTER (WHERE event_type = 'work_item.schedule_changed'
			AND payload->'data'->'schedule' = 'null'::jsonb
			AND payload->'data'->'previousSchedule'->>'dueDate' = '2028-02-29')
		FROM event_outbox WHERE project_id = $1`, software.ID).Scan(&createdWithSchedule, &scheduleCleared))
	if createdWithSchedule != 1 || scheduleCleared != 1 {
		t.Fatalf("schedule event count or payload mismatch: created=%d cleared=%d", createdWithSchedule, scheduleCleared)
	}
}
