package store_test

import (
	"errors"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"ones.local/backend/internal/store"
)

func TestRecordMilestoneDeadlineOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := newDefinitionTestStore(db)
	admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	editor := store.Principal{TenantID: admin.TenantID, MemberID: "chen"}
	space, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(admin), "里程碑截止日验收")
	must(t, err)
	config := nodeFlowConfiguration()
	config.Types = append(config.Types,
		store.ProjectWorkItemType{ID: "public-task", Key: "public-task", Name: "公开任务", IsTask: true},
		store.ProjectWorkItemType{ID: "private-task", Key: "private-task", Name: "受限任务", IsTask: true, Visibility: "participants"},
	)
	initial := publishDefinitionFixture(t, repo, admin, space.ID, config)
	project, err := createProjectFromDefinition(ctx, repo, admin, store.CreateProjectInput{
		Name: "有里程碑的交付", SpaceID: space.ID}, initial.Revision)
	must(t, err)
	_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), project.ID, editor.MemberID, "editor")
	must(t, err)
	newRoot := func(title string) store.Record {
		t.Helper()
		record, err := createRecordForTest(repo, ctx, admin, project.ID, store.CreateRecordInput{
			Title: title, TypeID: "delivery",
			RoleAssignments: map[string][]string{"lead": {admin.MemberID}, "developer": {editor.MemberID}},
		}, "")
		must(t, err)
		return record
	}
	legacy := newRoot("普通交付节点")
	config, err = definitionFixtureDraft(ctx, repo, admin, space.ID)
	must(t, err)
	ship := &config.Workflows[0].NodeFlow.Nodes[4]
	ship.Milestone, ship.Restricted = true, true
	next := publishDefinitionFixture(t, repo, admin, space.ID, config)
	currentConfig, err := definitionServiceForTest(repo).Config(ctx, definitionActorForTest(admin), project.ID)
	must(t, err)
	_, err = publishDefinitionFixtureToProject(ctx, repo, admin, project.ID, currentConfig.Revision, next.Revision)
	must(t, err)
	root := newRoot("截止日交付节点")
	plan := func(actor store.Principal, recordID string) store.RecordPlan {
		t.Helper()
		result, err := store.PlanningForTest(repo).RecordPlan(ctx, actor, project.ID, recordID)
		must(t, err)
		return result
	}
	node := func(snapshot store.RecordPlan, id string) store.RecordPlanRow {
		t.Helper()
		for _, row := range snapshot.Rows {
			if row.NodeID == id {
				return row
			}
		}
		t.Fatalf("missing node %s", id)
		return store.RecordPlanRow{}
	}
	marker := store.RecordPlanMilestone{ID: "ship", Title: "团队沟通日", Date: "2026-12-16"}
	save := func(actor store.Principal, current store.Record, schedule *store.Schedule) (store.RecordPlanSettings, error) {
		t.Helper()
		input := store.UpdateRecordPlanInput{RecordRevision: planRootRevisionFixture(t, repo, actor, project.ID, current.ID), SettingsRevision: planSettingsRevisionFixture(t, repo, actor, project.ID, current.ID), RecordPlanSettings: store.RecordPlanSettings{
			Revision: plan(actor, current.ID).Settings.Revision, Milestones: []store.RecordPlanMilestone{marker},
		}}
		if schedule != nil {
			input.NodeSchedules = []store.RecordPlanNodeSchedule{{NodeID: "ship", Schedule: *schedule}}
		}
		return store.PlanningForTest(repo).UpdateRecordPlan(ctx, actor, project.ID, current.ID, input)
	}
	ordinaryRange := &store.Schedule{StartDate: "2026-12-10", DueDate: "2026-12-11"}
	_, err = save(admin, legacy, ordinaryRange)
	must(t, err)
	if actual := node(plan(admin, legacy.ID), "ship"); actual.IsMilestone || !reflect.DeepEqual(actual.Schedule, ordinaryRange) {
		t.Fatalf("release adoption reinterpreted an older workflow instance: %+v", actual)
	}
	storedDue := &store.Schedule{DueDate: "2026-12-11"}
	_, err = save(admin, root, ordinaryRange)
	requireDomainError(t, err, http.StatusBadRequest, "invalid_record_milestone_schedule")
	zeroEstimate := 0
	_, err = save(admin, root, &store.Schedule{DueDate: storedDue.DueDate, EstimateMinutes: &zeroEstimate})
	requireDomainError(t, err, http.StatusBadRequest, "invalid_record_milestone_schedule")

	create := func(kind, title, ownerNode, due string) (store.Record, error) {
		t.Helper()
		return createRecordForTest(repo, ctx, admin, project.ID, store.CreateRecordInput{
			Title: title, TypeID: kind, OwnerID: root.ID, OwnerNodeID: ownerNode, Schedule: &store.Schedule{DueDate: due},
		}, "")
	}
	archived, err := create("public-task", "待归档的里程碑工序", "ship", "2026-12-15")
	must(t, err)
	archived, err = setWorkItemArchived(repo, ctx, admin, project.ID, archived.ID, lifecycleFixtureRevision(t, repo, admin, project.ID, archived.ID), true)
	must(t, err)
	_, err = create("public-task", "其他节点的工序", "build", "2026-12-15")
	must(t, err)
	unbound, err := create("public-task", "尚未挂接的工序", "", "2026-12-14")
	must(t, err)
	hidden, err := create("private-task", "保密交付物", "ship", storedDue.DueDate)
	must(t, err)
	_, err = save(admin, root, storedDue)
	must(t, err)
	if actual := node(plan(admin, root.ID), "ship"); !actual.IsMilestone || !actual.CanEditMilestoneDue || actual.CanCoverTaskDates ||
		!reflect.DeepEqual(actual.Schedule, storedDue) || actual.Kind != "node" || actual.ID != "node:"+root.ID+":ship" {
		t.Fatalf("pinned milestone has wrong identity, access, or schedule: %+v", actual)
	}
	if actual := node(plan(editor, root.ID), "ship"); actual.CanEditMilestoneDue || actual.CanCoverTaskDates {
		t.Fatalf("protected milestone advertised an unauthorized operation: %+v", actual)
	}
	for _, schedule := range []*store.Schedule{nil, {DueDate: "2026-12-14"}} {
		_, err = save(editor, root, schedule)
		requireDomainError(t, err, http.StatusForbidden, "record_plan_settings_admin_required")
	}
	root, err = updateRecordForTest(repo, ctx, admin, project.ID, root.ID, store.UpdateRecordInput{
		Revision: root.Revision, RoleAssignments: map[string][]string{"lead": {editor.MemberID}},
	})
	must(t, err)
	memberFlow, err := repo.RecordNodeFlow(ctx, editor, project.ID, root.ID)
	must(t, err)
	view := requireNodeState(t, memberFlow, "ship", "inactive")
	if !view.Milestone || !view.CanReadNodeTasks || view.CanReadPersonalPlan || node(plan(editor, root.ID), "ship").CanEditMilestoneDue {
		t.Fatalf("milestone owner should read its tasks without gaining full plan editing access: %+v", view)
	}
	_, err = store.PlanningForTest(repo).GetRecordNodePersonalPlan(ctx, editor, project.ID, root.ID, "ship")
	requireDomainError(t, err, http.StatusNotFound, "node_personal_plan_not_found")
	_, err = readWorkItemRecord(repo, ctx, editor, project.ID, hidden.ID)
	requireStatus(t, err, http.StatusNotFound)
	conflict := func(err error) {
		t.Helper()
		requireDomainError(t, err, http.StatusConflict, "record_milestone_date_conflict")
		var domain *store.Error
		if !errors.As(err, &domain) || domain.Message != "里程碑截止日期与所属任务排期冲突" ||
			strings.Contains(err.Error(), hidden.ID) || strings.Contains(err.Error(), hidden.Title) || strings.Contains(err.Error(), storedDue.DueDate) {
			t.Fatalf("conflict leaked task detail: %v", err)
		}
	}
	before := plan(admin, root.ID)
	_, err = save(editor, root, &store.Schedule{DueDate: "2026-12-10"})
	requireDomainError(t, err, http.StatusForbidden, "record_plan_settings_admin_required")
	_, err = save(admin, root, &store.Schedule{DueDate: "2026-12-10"})
	conflict(err)
	if after := plan(admin, root.ID); !reflect.DeepEqual(before, after) {
		t.Fatalf("rejected milestone change wrote to plan: before=%+v after=%+v", before.Settings, after.Settings)
	}
	_, err = create("public-task", "这条创建应回滚", "ship", "2026-12-14")
	conflict(err)
	var leaked bool
	must(t, db.QueryRowContext(ctx, "SELECT EXISTS (SELECT 1 FROM records WHERE tenant_id=$1 AND project_id=$2 AND title=$3)",
		admin.TenantID, project.ID, "这条创建应回滚").Scan(&leaked))
	if leaked {
		t.Fatal("rejected task creation left a record")
	}
	visible, err := create("public-task", "里程碑同日完成的工序", "ship", storedDue.DueDate)
	must(t, err)
	_, err = updateRecordForTest(repo, ctx, admin, project.ID, visible.ID, store.UpdateRecordInput{
		Revision: visible.Revision, Schedule: &store.Schedule{DueDate: "2026-12-14"},
	})
	conflict(err)
	current, err := readWorkItemRecord(repo, ctx, admin, project.ID, visible.ID)
	must(t, err)
	if current.Revision != visible.Revision || !reflect.DeepEqual(current.Schedule, visible.Schedule) {
		t.Fatalf("rejected child date was persisted: %+v", current)
	}
	binding, err := store.PlanningForTest(repo).GetRecordTaskNodeBinding(ctx, admin, project.ID, root.ID, unbound.ID)
	must(t, err)
	_, err = store.PlanningForTest(repo).SetRecordTaskNode(ctx, admin, project.ID, root.ID, unbound.ID, store.SetRecordTaskNodeInput{
		BindingRevision: binding.BindingRevision, NodeID: "ship",
	})
	conflict(err)
	must(t, db.QueryRowContext(ctx, "SELECT EXISTS (SELECT 1 FROM record_node_task_bindings WHERE tenant_id=$1 AND project_id=$2 AND task_id=$3)",
		admin.TenantID, project.ID, unbound.ID).Scan(&leaked))
	if leaked {
		t.Fatal("rejected binding became visible")
	}
	_, err = setWorkItemArchived(repo, ctx, admin, project.ID, archived.ID, lifecycleFixtureRevision(t, repo, admin, project.ID, archived.ID), false)
	conflict(err)
	var stillArchived bool
	var revision int64
	must(t, db.QueryRowContext(ctx, "SELECT archived_at IS NOT NULL, revision FROM records WHERE (tenant_id,project_id,id)=($1,$2,$3)",
		admin.TenantID, project.ID, archived.ID).Scan(&stillArchived, &revision))
	if !stillArchived || revision != archived.Revision {
		t.Fatalf("rejected restore changed archive state: archived=%t revision=%d", stillArchived, revision)
	}

	scheduleInput := store.RecordPlanScheduleInput{Direction: "forward", AnchorDate: "2026-12-07"}
	exceeds := scheduleInput
	exceeds.Durations = []store.RecordPlanScheduleDuration{{RowID: "record:" + visible.ID, Workdays: 6}}
	_, err = store.PlanningForTest(repo).PreviewRecordPlanSchedule(ctx, admin, project.ID, root.ID, exceeds)
	conflict(err)
	preview, err := store.PlanningForTest(repo).PreviewRecordPlanSchedule(ctx, admin, project.ID, root.ID, scheduleInput)
	must(t, err)
	found := false
	for _, item := range preview.Items {
		if item.RowID == "node:"+root.ID+":ship" {
			found = true
			if !item.IsMilestone || !item.Fixed || item.Changed || !reflect.DeepEqual(&item.Schedule, storedDue) {
				t.Fatalf("planner moved the fixed deadline or projected a date range: %+v", item)
			}
		}
	}
	if !found {
		t.Fatal("missing milestone node in schedule preview")
	}
	_, err = store.PlanningForTest(repo).ApplyRecordPlanSchedule(ctx, admin, project.ID, root.ID, store.ApplyRecordPlanScheduleInput{
		RecordPlanScheduleInput: scheduleInput, PreviewHash: preview.PreviewHash,
	})
	must(t, err)
	after := plan(admin, root.ID)
	if !reflect.DeepEqual(node(after, "ship").Schedule, storedDue) || !reflect.DeepEqual(after.Settings.Milestones, []store.RecordPlanMilestone{marker}) {
		t.Fatalf("planning changed the milestone date or marker: %+v", after.Settings)
	}
}
