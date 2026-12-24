package server_test

import (
	"encoding/base64"
	"net/http"
	"reflect"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	planningmodel "github.com/AsterLabsHQ/aster-server/internal/biz/planning/model"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestMyWorkByDueDateOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	world := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	member := testworld.Actor{TenantID: admin.TenantID, MemberID: "fang"}
	newProject := func(name string, definition configmodel.ProjectDefinition) string {
		t.Helper()
		project := newSearchAcceptanceProject(t, world, admin, name, definition)
		_, err := world.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, admin), project.ID, member.MemberID, "editor")
		must(t, err)
		return project.ID
	}
	plain, nodes := newProject("我的工作 普通流程", projectfixture.SampleDefinition()), newProject("我的工作 节点流程", projectfixture.NodeFlowDefinition())
	create := func(projectID, typeID, title, due string, assignee, lead bool) workitemmodel.Record {
		t.Helper()
		input := workitemmodel.CreateWorkItemInput{TypeID: typeID, Title: title}
		if due != "" {
			input.Schedule = &workitemmodel.Schedule{DueDate: due}
		}
		if assignee {
			input.AssigneeIDs = []string{member.MemberID}
		}
		if lead {
			input.RoleAssignments = map[string][]string{"lead": {member.MemberID}}
		}
		record, err := createAPITestRecord(t, world.WorkItems, ctx, admin, projectID, input, "")
		must(t, err)
		return record
	}
	create(plain, "bug", "五号甲", "2031-01-05", true, false)
	create(plain, "bug", "五号乙", "2031-01-05", true, false)
	create(plain, "bug", "没有日期", "", true, false)
	create(plain, "bug", "别人的", "2031-01-01", false, false)
	done := create(plain, "bug", "已完成", "2031-01-03", true, false)
	closed := "closed"
	_, err := updateAPITestRecord(t, world.WorkItems, ctx, admin, plain, done.ID, workitemtx.UpdateRecordTxInput{Revision: done.Revision, Status: &closed})
	must(t, err)
	create(nodes, "delivery", "两个原因", "2031-01-02", true, true)
	node := create(nodes, "delivery", "节点有日期", "2031-01-10", false, true)
	_, err = world.Planning.UpdateRecordPlan(ctx, planningActorForAPITest(t, admin), nodes, node.ID, planningmodel.UpdateRecordPlanInput{
		RecordRevision:   automationPlanRootRevision(t, world, admin, nodes, node.ID),
		SettingsRevision: automationPlanSettingsRevision(t, world, admin, nodes, node.ID),
		RecordPlanSettings: planningmodel.RecordPlanSettings{NodeSchedules: []planningmodel.RecordPlanNodeSchedule{
			{NodeID: "intake", Schedule: planningmodel.Schedule{DueDate: "2031-01-04"}}, {NodeID: "ship", Schedule: planningmodel.Schedule{DueDate: "2031-01-01"}},
		}},
	})
	must(t, err)

	type row struct{ title, due, status, category string }
	read := func(query workitemmodel.MyWorkQuery) ([]row, []workitemmodel.MyWorkDueDate, map[string][]workitemmodel.MyWorkReason) {
		t.Helper()
		var rows []row
		var dates []workitemmodel.MyWorkDueDate
		reasons := map[string][]workitemmodel.MyWorkReason{}
		for query.Limit = 2; ; {
			page, err := world.WorkItems.MyWork(ctx, workItemActorForAPITest(t, member), query)
			must(t, err)
			if query.Cursor == "" {
				dates = page.DueDates
			} else if page.DueDates != nil {
				t.Fatalf("a later page repeats the dates: %+v", page.DueDates)
			}
			for _, item := range page.Items {
				rows = append(rows, row{item.Record.Title, item.DueDate, item.StatusName, item.StatusCategory})
				reasons[item.Record.Title] = item.Reasons
				if item.Record.WorkItemRevision == "" {
					t.Fatalf("%s has no revision", item.Record.Title)
				}
			}
			if page.NextCursor == "" {
				return rows, dates, reasons
			}
			query.Cursor = page.NextCursor
		}
	}
	rows, dates, reasons := read(workitemmodel.MyWorkQuery{ByDueDate: true, IncludeCompleted: true})
	byTitle := map[string]row{}
	var titles []string
	for _, item := range rows {
		byTitle[item.title] = item
		titles = append(titles, item.title)
	}
	if titles[3] == "五号乙" {
		titles[3], titles[4] = titles[4], titles[3]
	}
	if want := []string{"两个原因", "已完成", "节点有日期", "五号甲", "五号乙", "没有日期"}; !reflect.DeepEqual(titles, want) {
		t.Fatalf("order = %v, want %v", titles, want)
	}
	if want := []workitemmodel.MyWorkDueDate{{DueDate: "2031-01-02", Count: 1}, {DueDate: "2031-01-03", Count: 1}, {DueDate: "2031-01-04", Count: 1},
		{DueDate: "2031-01-05", Count: 2}, {Count: 1}}; !reflect.DeepEqual(dates, want) {
		t.Fatalf("dates = %+v, want %+v", dates, want)
	}
	if done := byTitle["已完成"]; done.category != "done" || done.status == "" {
		t.Fatalf("completed item = %+v", done)
	}
	assignee := func(due string) workitemmodel.MyWorkReason {
		return workitemmodel.MyWorkReason{Kind: workitemmodel.MyWorkReasonAssignee, DueDate: due}
	}
	intake := func(due string) workitemmodel.MyWorkReason {
		return workitemmodel.MyWorkReason{Kind: workitemmodel.MyWorkReasonNode, NodeID: "intake", NodeName: "受理", DueDate: due}
	}
	for title, want := range map[string][]workitemmodel.MyWorkReason{
		"两个原因": {assignee("2031-01-02"), intake("2031-01-02")}, "节点有日期": {intake("2031-01-04")}, "没有日期": {assignee("")},
	} {
		if !reflect.DeepEqual(reasons[title], want) {
			t.Errorf("reasons of %s = %+v, want %+v", title, reasons[title], want)
		}
	}

	open, dates, _ := read(workitemmodel.MyWorkQuery{ByDueDate: true})
	if len(open) != 5 || len(dates) != 4 {
		t.Fatalf("completed work is not left out: %+v %+v", open, dates)
	}
	byProject, dates, _ := read(workitemmodel.MyWorkQuery{})
	if len(byProject) != 5 || dates != nil {
		t.Fatalf("project order = %+v %+v", byProject, dates)
	}

	first, err := world.WorkItems.MyWork(ctx, workItemActorForAPITest(t, member), workitemmodel.MyWorkQuery{Limit: 1})
	must(t, err)
	_, err = world.WorkItems.MyWork(ctx, workItemActorForAPITest(t, member), workitemmodel.MyWorkQuery{ByDueDate: true, Cursor: first.NextCursor})
	requireDomainError(t, err, http.StatusBadRequest, "invalid_cursor")
	yearZero := base64.RawURLEncoding.EncodeToString([]byte(`["0000-01-01","` + first.Items[0].Project.ID + `","` + first.Items[0].Record.ID + `"]`))
	_, err = world.WorkItems.MyWork(ctx, workItemActorForAPITest(t, member), workitemmodel.MyWorkQuery{ByDueDate: true, Cursor: yearZero})
	requireDomainError(t, err, http.StatusBadRequest, "invalid_cursor")
}
