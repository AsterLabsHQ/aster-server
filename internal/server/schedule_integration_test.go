package server_test

import (
	"net/http"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestScheduleAndMyWorkOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	world := projectfixture.New(db)
	actor := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID, RequestID: "integration"}
	_, err := db.ExecContext(ctx, `INSERT INTO tenants (id, name, slug) VALUES ('schedule-tenant', '排期测试租户', 'schedule-tenant');
		WITH account AS (
			INSERT INTO users (id,name) VALUES ('019c0000-0000-7000-8000-000000000104','Schedule producer') RETURNING id
		)
		INSERT INTO tenant_members (tenant_id, id, user_id) SELECT 'schedule-tenant', 'producer', id FROM account`)
	must(t, err)
	actor.TenantID = "schedule-tenant"
	zero := 0
	schedule := &workitemmodel.Schedule{StartDate: "2028-02-29", DueDate: "2028-02-29", EstimateMinutes: &zero}
	software, err := createAPITestProjectInOwnSpace(t, world, actor, configmodel.CreateProjectInput{Name: "排期验证项目", TemplateID: "software"})
	must(t, err)
	created, err := createAPITestRecord(t, world.WorkItems, ctx, actor, software.ID, workitemmodel.CreateWorkItemInput{
		TypeID: "requirement", Title: "研发排期", Schedule: schedule, AssigneeIDs: []string{actor.MemberID},
	}, "schedule-create")
	must(t, err)
	if created.Schedule == nil || created.Schedule.EstimateMinutes == nil || *created.Schedule.EstimateMinutes != 0 {
		t.Fatalf("explicit zero estimate was lost: %+v", created)
	}
	_, err = createAPITestRecord(t, world.WorkItems, ctx, actor, software.ID, workitemmodel.CreateWorkItemInput{
		TypeID: "requirement", Title: "非法排期", Schedule: &workitemmodel.Schedule{DueDate: "2027-02-29"},
	}, "")
	requireStatus(t, err, http.StatusBadRequest)

	content, err := createAPITestProjectInOwnSpace(t, world, actor, configmodel.CreateProjectInput{Name: "内容排期验证", TemplateID: "content"})
	must(t, err)
	contentItem, err := createAPITestRecord(t, world.WorkItems, ctx, actor, content.ID, workitemmodel.CreateWorkItemInput{
		TypeID: "shot", Title: "制作排期", Schedule: &workitemmodel.Schedule{DueDate: "2030-01-01"}, AssigneeIDs: []string{actor.MemberID},
	}, "")
	must(t, err)
	reversed := &workitemmodel.Schedule{StartDate: "2030-01-02", DueDate: "2030-01-01"}
	_, err = updateAPITestRecord(t, world.WorkItems, ctx, actor, software.ID, created.ID, workitemtx.UpdateRecordTxInput{Revision: created.Revision, Schedule: reversed})
	requireStatus(t, err, http.StatusBadRequest)
	another, err := createAPITestRecord(t, world.WorkItems, ctx, actor, software.ID, workitemmodel.CreateWorkItemInput{TypeID: "requirement", Title: "未分配"}, "")
	must(t, err)

	original, err := world.WorkItemProjects.MyWork(ctx, workItemActorForAPITest(t, actor), workitemmodel.MyWorkQuery{Limit: 1})
	must(t, err)
	if len(original.Items) != 1 || original.NextCursor == "" {
		t.Fatalf("pagination did not expose a continuation cursor: %+v", original)
	}
	next, err := world.WorkItemProjects.MyWork(ctx, workItemActorForAPITest(t, actor), workitemmodel.MyWorkQuery{Limit: 1, Cursor: original.NextCursor})
	must(t, err)
	if len(next.Items) != 1 || next.NextCursor != "" || original.Items[0].Project.ID == next.Items[0].Project.ID {
		t.Fatalf("my work did not cover two assigned projects: %+v and %+v", original, next)
	}
	found := map[string]workitemmodel.MyWorkItem{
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
	_, err = world.WorkItemProjects.MyWork(ctx, workItemActorForAPITest(t, actor), workitemmodel.MyWorkQuery{Cursor: "invalid!"})
	requireStatus(t, err, http.StatusBadRequest)

	// A same-named member in another tenant cannot see the original assignments.
	_, err = db.ExecContext(ctx, `INSERT INTO tenants (id, name, slug) VALUES ('schedule-other-tenant', '另一租户', 'schedule-other-tenant');
		INSERT INTO tenant_members (tenant_id, id, user_id)
		SELECT 'schedule-other-tenant', id, user_id FROM tenant_members WHERE tenant_id = 'schedule-tenant' AND id = 'producer'`)
	must(t, err)
	other := testworld.Actor{TenantID: "schedule-other-tenant", MemberID: actor.MemberID}
	_, err = world.WorkItemProjects.MyWork(ctx, workItemActorForAPITest(t, other), workitemmodel.MyWorkQuery{Cursor: original.NextCursor})
	requireDomainError(t, err, http.StatusBadRequest, "invalid_cursor")
	isolated, err := world.WorkItemProjects.MyWork(ctx, workItemActorForAPITest(t, other), workitemmodel.MyWorkQuery{ByDueDate: true})
	must(t, err)
	if len(isolated.Items) != 0 || len(isolated.DueDates) != 0 || isolated.Summary == nil || *isolated.Summary != (workitemmodel.MyWorkSummary{}) {
		t.Fatalf("assignments crossed tenant boundary: %+v", isolated)
	}

	unchanged, err := updateAPITestRecord(t, world.WorkItems, ctx, actor, software.ID, created.ID, workitemtx.UpdateRecordTxInput{
		Revision: created.Revision, Schedule: schedule,
	})
	must(t, err)
	if unchanged.Revision != created.Revision {
		t.Fatal("unchanged schedule incremented the record revision")
	}
	clear, err := updateAPITestRecord(t, world.WorkItems, ctx, actor, software.ID, created.ID, workitemtx.UpdateRecordTxInput{
		Revision: created.Revision, Schedule: &workitemmodel.Schedule{},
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
