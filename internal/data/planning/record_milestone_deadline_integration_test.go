package planning_test

import (
	"errors"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	planningbiz "github.com/AsterLabsHQ/aster-server/internal/biz/planning"
	planningmodel "github.com/AsterLabsHQ/aster-server/internal/biz/planning/model"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestRecordMilestoneDeadlineOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	repo := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	editor := testworld.Actor{TenantID: admin.TenantID, MemberID: "chen"}
	space, err := repo.Definition.CreateSpace(ctx, definitionActorForTest(admin), "里程碑截止日验收")
	must(t, err)
	config := projectfixture.NodeFlowDefinition()
	config.Types = append(config.Types,
		configmodel.ProjectWorkItemType{ID: "public-task", Key: "public-task", Name: "公开任务", IsTask: true},
		configmodel.ProjectWorkItemType{ID: "private-task", Key: "private-task", Name: "受限任务", IsTask: true, Visibility: "participants"},
	)
	initial := publishPlanTemplate(t, repo, admin, space.ID, config)
	project, err := repo.Definition.CreateProject(ctx, definitionActorForTest(admin), configmodel.CreateProjectInput{
		Name: "有里程碑的交付", SpaceID: space.ID, TemplateID: initial.ID, TemplateRevision: initial.Revision})
	must(t, err)
	_, err = repo.Definition.SetProjectMember(ctx, definitionActorForTest(admin), project.ID, editor.MemberID, "editor")
	must(t, err)
	newRoot := func(title string) workitemmodel.Record {
		t.Helper()
		record, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(admin), project.ID, workitemmodel.CreateWorkItemInput{
			Title: title, TypeID: "delivery",
			RoleAssignments: map[string][]string{"lead": {admin.MemberID}, "developer": {editor.MemberID}},
		}, "")
		must(t, err)
		return record
	}
	legacy := newRoot("普通交付节点")
	config = readProjectDefinition(t, repo, admin, project.ID)
	ship := &config.Workflows[0].NodeFlow.Nodes[4]
	ship.Milestone, ship.Restricted = true, true
	next := publishPlanTemplate(t, repo, admin, space.ID, config)
	currentConfig, err := repo.Definition.Config(ctx, definitionActorForTest(admin), project.ID)
	must(t, err)
	_, err = adoptPlanDefinition(ctx, repo, admin, project.ID, currentConfig.Revision, *next.Definition)
	must(t, err)
	root := newRoot("截止日交付节点")
	plan := func(actor testworld.Actor, recordID string) planningbiz.RecordPlan {
		t.Helper()
		result, err := repo.Planning.RecordPlan(ctx, planningActor(actor), project.ID, recordID)
		must(t, err)
		return result
	}
	node := func(snapshot planningbiz.RecordPlan, id string) planningbiz.RecordPlanRow {
		t.Helper()
		for _, row := range snapshot.Rows {
			if row.NodeID == id {
				return row
			}
		}
		t.Fatalf("missing node %s", id)
		return planningbiz.RecordPlanRow{}
	}
	marker := planningmodel.RecordPlanMilestone{ID: "ship", Title: "团队沟通日", Date: "2026-12-16"}
	save := func(actor testworld.Actor, current workitemmodel.Record, schedule *planningmodel.Schedule) (planningmodel.RecordPlanSettings, error) {
		t.Helper()
		input := planningmodel.UpdateRecordPlanInput{RecordRevision: planRootRevisionFixture(t, repo, actor, project.ID, current.ID), SettingsRevision: planSettingsRevisionFixture(t, repo, actor, project.ID, current.ID), RecordPlanSettings: planningmodel.RecordPlanSettings{
			Revision: plan(actor, current.ID).Settings.Revision, Milestones: []planningmodel.RecordPlanMilestone{marker},
		}}
		if schedule != nil {
			input.NodeSchedules = []planningmodel.RecordPlanNodeSchedule{{NodeID: "ship", Schedule: *schedule}}
		}
		return repo.Planning.UpdateRecordPlan(ctx, planningActor(actor), project.ID, current.ID, input)
	}
	ordinaryRange := &planningmodel.Schedule{StartDate: "2026-12-10", DueDate: "2026-12-11"}
	_, err = save(admin, legacy, ordinaryRange)
	must(t, err)
	if actual := node(plan(admin, legacy.ID), "ship"); actual.IsMilestone || !reflect.DeepEqual(actual.Schedule, ordinaryRange) {
		t.Fatalf("release adoption reinterpreted an older workflow instance: %+v", actual)
	}
	storedDue := &planningmodel.Schedule{DueDate: "2026-12-11"}
	_, err = save(admin, root, ordinaryRange)
	requireDomainError(t, err, http.StatusBadRequest, "invalid_record_milestone_schedule")
	zeroEstimate := 0
	_, err = save(admin, root, &planningmodel.Schedule{DueDate: storedDue.DueDate, EstimateMinutes: &zeroEstimate})
	requireDomainError(t, err, http.StatusBadRequest, "invalid_record_milestone_schedule")

	create := func(kind, title, ownerNode, due string) (workitemmodel.Record, error) {
		t.Helper()
		return repo.WorkItems.CreateWorkItem(ctx, workItemActor(admin), project.ID, workitemmodel.CreateWorkItemInput{
			Title: title, TypeID: kind, OwnerID: root.ID, OwnerNodeID: ownerNode, Schedule: &workitemmodel.Schedule{DueDate: due},
		}, "")
	}
	archived, err := create("public-task", "待归档的里程碑工序", "ship", "2026-12-15")
	must(t, err)
	archived, err = repo.WorkItems.SetRecordArchived(ctx, workItemActor(admin), project.ID, archived.ID, lifecycleFixtureRevision(t, repo, admin, project.ID, archived.ID), true)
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
	for _, schedule := range []*planningmodel.Schedule{nil, {DueDate: "2026-12-14"}} {
		_, err = save(editor, root, schedule)
		requireDomainError(t, err, http.StatusForbidden, "record_plan_settings_admin_required")
	}
	root, err = repo.WorkItems.UpdateRecord(ctx, workItemActor(admin), project.ID, root.ID, workitemtx.UpdateRecordTxInput{
		Revision: root.Revision, RoleAssignments: map[string][]string{"lead": {editor.MemberID}},
	})
	must(t, err)
	memberFlow, err := repo.Nodes.RecordNodeFlow(ctx, workItemActor(editor), project.ID, root.ID)
	must(t, err)
	view := requireNodeState(t, memberFlow, "ship", "inactive")
	if !view.Milestone || !view.CanReadNodeTasks || view.CanReadPersonalPlan || node(plan(editor, root.ID), "ship").CanEditMilestoneDue {
		t.Fatalf("milestone owner should read its tasks without gaining full plan editing access: %+v", view)
	}
	_, err = repo.Planning.GetRecordNodePersonalPlan(ctx, planningActor(editor), project.ID, root.ID, "ship")
	requireDomainError(t, err, http.StatusNotFound, "node_personal_plan_not_found")
	_, err = repo.WorkItems.Record(ctx, workItemActor(editor), project.ID, hidden.ID)
	requireStatus(t, err, http.StatusNotFound)
	conflict := func(err error) {
		t.Helper()
		requireDomainError(t, err, http.StatusConflict, "record_milestone_date_conflict")
		var domain *errs.Error
		if !errors.As(err, &domain) || domain.Message != "里程碑截止日期与所属任务排期冲突" ||
			strings.Contains(err.Error(), hidden.ID) || strings.Contains(err.Error(), hidden.Title) || strings.Contains(err.Error(), storedDue.DueDate) {
			t.Fatalf("conflict leaked task detail: %v", err)
		}
	}
	before := plan(admin, root.ID)
	_, err = save(editor, root, &planningmodel.Schedule{DueDate: "2026-12-10"})
	requireDomainError(t, err, http.StatusForbidden, "record_plan_settings_admin_required")
	_, err = save(admin, root, &planningmodel.Schedule{DueDate: "2026-12-10"})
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
	batchConfig, err := repo.Definition.Config(ctx, definitionActorForTest(admin), project.ID)
	must(t, err)
	batch, err := repo.WorkItems.PreviewRecordBatchUpdate(ctx, workItemActor(admin), project.ID, workitemmodel.RecordBatchUpdateInput{
		ExpectedConfigRevision: batchConfig.Revision,
		Items: []workitemmodel.RecordBatchUpdateItem{
			{ID: visible.ID, Revision: lifecycleFixtureRevision(t, repo, admin, project.ID, visible.ID), Schedule: &workitemmodel.Schedule{DueDate: "2026-12-14"}},
			{ID: unbound.ID, Revision: lifecycleFixtureRevision(t, repo, admin, project.ID, unbound.ID), Schedule: &workitemmodel.Schedule{DueDate: "2026-12-15"}},
		},
	})
	must(t, err)
	if batch.CanApply || len(batch.Items) != 2 {
		t.Fatalf("unexpected milestone preview: %+v", batch)
	}
	for _, row := range batch.Items {
		if row.ID == visible.ID && row.Code != "record_milestone_date_conflict" || row.ID == unbound.ID && !row.Allowed {
			t.Fatalf("deadline applied to the wrong task: %+v", row)
		}
	}
	_, err = repo.WorkItems.UpdateRecord(ctx, workItemActor(admin), project.ID, visible.ID, workitemtx.UpdateRecordTxInput{
		Revision: visible.Revision, Schedule: &workitemmodel.Schedule{DueDate: "2026-12-14"},
	})
	conflict(err)
	current, err := repo.WorkItems.Record(ctx, workItemActor(admin), project.ID, visible.ID)
	must(t, err)
	if current.Revision != visible.Revision || !reflect.DeepEqual(current.Schedule, visible.Schedule) {
		t.Fatalf("rejected child date was persisted: %+v", current)
	}
	binding, err := repo.Planning.GetRecordTaskNodeBinding(ctx, planningActor(admin), project.ID, root.ID, unbound.ID)
	must(t, err)
	_, err = repo.Planning.SetRecordTaskNode(ctx, planningActor(admin), project.ID, root.ID, unbound.ID, planningmodel.SetRecordTaskNodeInput{
		BindingRevision: binding.BindingRevision, NodeID: "ship",
	})
	conflict(err)
	must(t, db.QueryRowContext(ctx, "SELECT EXISTS (SELECT 1 FROM record_node_task_bindings WHERE tenant_id=$1 AND project_id=$2 AND task_id=$3)",
		admin.TenantID, project.ID, unbound.ID).Scan(&leaked))
	if leaked {
		t.Fatal("rejected binding became visible")
	}
	_, err = repo.WorkItems.SetRecordArchived(ctx, workItemActor(admin), project.ID, archived.ID, lifecycleFixtureRevision(t, repo, admin, project.ID, archived.ID), false)
	conflict(err)
	var stillArchived bool
	var revision int64
	must(t, db.QueryRowContext(ctx, "SELECT archived_at IS NOT NULL, revision FROM records WHERE (tenant_id,project_id,id)=($1,$2,$3)",
		admin.TenantID, project.ID, archived.ID).Scan(&stillArchived, &revision))
	if !stillArchived || revision != archived.Revision {
		t.Fatalf("rejected restore changed archive state: archived=%t revision=%d", stillArchived, revision)
	}

	scheduleInput := planningmodel.RecordPlanScheduleInput{Direction: "forward", AnchorDate: "2026-12-07"}
	exceeds := scheduleInput
	exceeds.Durations = []planningmodel.RecordPlanScheduleDuration{{RowID: "record:" + visible.ID, Workdays: 6}}
	_, err = repo.Planning.PreviewRecordPlanSchedule(ctx, planningActor(admin), project.ID, root.ID, exceeds)
	conflict(err)
	preview, err := repo.Planning.PreviewRecordPlanSchedule(ctx, planningActor(admin), project.ID, root.ID, scheduleInput)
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
	_, err = repo.Planning.ApplyRecordPlanSchedule(ctx, planningActor(admin), project.ID, root.ID, planningmodel.ApplyRecordPlanScheduleInput{
		RecordPlanScheduleInput: scheduleInput, PreviewHash: preview.PreviewHash,
	})
	must(t, err)
	after := plan(admin, root.ID)
	if !reflect.DeepEqual(node(after, "ship").Schedule, storedDue) || !reflect.DeepEqual(after.Settings.Milestones, []planningmodel.RecordPlanMilestone{marker}) {
		t.Fatalf("planning changed the milestone date or marker: %+v", after.Settings)
	}
}
