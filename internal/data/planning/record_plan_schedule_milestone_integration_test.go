package planning_test

import (
	"net/http"
	"reflect"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	planningbiz "github.com/AsterLabsHQ/aster-server/internal/biz/planning"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/planning"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/planningfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestRecordPlanScheduleAroundMilestoneOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	repo := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	editor := testworld.Actor{TenantID: admin.TenantID, MemberID: "chen"}
	space, err := repo.Definition.CreateSpace(ctx, definitionActorForTest(admin), "里程碑联合排期验收")
	must(t, err)
	config := projectfixture.NodeFlowDefinition()
	config.Types = append(config.Types, configmodel.ProjectWorkItemType{ID: "joint-task", Key: "joint-task", Name: "交付事项", IsTask: true})
	flow := config.Workflows[0].NodeFlow
	flow.StartNodeID = "prepare"
	flow.Nodes = []configmodel.ProjectWorkflowNode{
		{ID: "prepare", Name: "准备", Completion: "any", RoleIDs: []string{"developer"}, Restricted: true},
		{ID: "review", Name: "发布评审", Completion: "any", RoleIDs: []string{"lead"}, Milestone: true},
		{ID: "publish", Name: "发布", Completion: "any", RoleIDs: []string{"lead"}},
		{ID: "validation", Name: "另一验收截止日", Completion: "any", RoleIDs: []string{"lead"}, Milestone: true},
	}
	flow.Edges = []configmodel.ProjectNodeEdge{{From: "prepare", To: "review"}, {From: "review", To: "publish"}, {From: "prepare", To: "validation"}}
	release := publishPlanTemplate(t, repo, admin, space.ID, config)
	project, err := repo.Definition.CreateProject(ctx, definitionActorForTest(admin), configmodel.CreateProjectInput{Name: "评审前后联合排期", SpaceID: space.ID, TemplateID: release.ID, TemplateRevision: release.Revision})
	must(t, err)
	_, err = repo.Definition.SetProjectMember(ctx, definitionActorForTest(admin), project.ID, editor.MemberID, "editor")
	must(t, err)
	root, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(admin), project.ID, workitemmodel.CreateWorkItemInput{Title: "版本交付", TypeID: "delivery",
		RoleAssignments: map[string][]string{"lead": {editor.MemberID}, "developer": {admin.MemberID}}}, "")
	must(t, err)
	create := func(title, ownerNodeID string, schedule *planningbiz.Schedule) workitemmodel.Record {
		t.Helper()
		task, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(admin), project.ID, workitemmodel.CreateWorkItemInput{
			TypeID: "joint-task", Title: title, OwnerID: root.ID, OwnerNodeID: ownerNodeID, Schedule: (*workitemmodel.Schedule)(schedule),
		}, "")
		must(t, err)
		return task
	}
	owned := create("评审材料", "review", nil)
	downstream := create("发布公告", "", &planningbiz.Schedule{StartDate: "2026-12-15", DueDate: "2026-12-15"})
	boundary := create("独立交付的开始日期", "", &planningbiz.Schedule{StartDate: "2026-12-11"})
	unrelated := create("无关工序", "", &planningbiz.Schedule{StartDate: "2026-12-01", DueDate: "2026-12-01"})
	nodeID := func(id string) string { return "node:" + root.ID + ":" + id }
	taskID := func(record workitemmodel.Record) string { return "record:" + record.ID }
	read := func() planningbiz.RecordPlan {
		t.Helper()
		plan, err := repo.Planning.RecordPlan(ctx, planningActor(admin), project.ID, root.ID)
		must(t, err)
		return plan
	}
	saveDue := func(due string) {
		t.Helper()
		plan := read()
		settings := plan.Settings.RecordPlanSettings
		found := false
		validationFound := false
		for index, row := range settings.NodeSchedules {
			if row.NodeID == "review" {
				settings.NodeSchedules[index].Schedule = planningbiz.Schedule{DueDate: due}
				found = true
			}
			validationFound = validationFound || row.NodeID == "validation"
		}
		if !found {
			settings.NodeSchedules = append(settings.NodeSchedules, planning.RecordPlanNodeSchedule{NodeID: "review", Schedule: planningbiz.Schedule{DueDate: due}})
		}
		if !validationFound {
			settings.NodeSchedules = append(settings.NodeSchedules, planning.RecordPlanNodeSchedule{NodeID: "validation", Schedule: planningbiz.Schedule{DueDate: "2026-12-15"}})
		}
		_, err := repo.Planning.UpdateRecordPlan(ctx, planningActor(admin), project.ID, root.ID, planningbiz.UpdateRecordPlanInput{RecordRevision: plan.WorkItemRevision, SettingsRevision: planSettingsRevisionValueFixture(plan), RecordPlanSettings: settings})
		must(t, err)
	}
	saveDue("2026-12-11")
	_, err = repo.Planning.UpdateTenantWorkCalendar(ctx, testSubject(admin), admin.RequestID, planningfixture.TenantWorkCalendar{
		StandardDailyMinutes: 480,
		WorkingWeekdays:      []int{1, 2, 3, 4, 5},
		Rules:                []planningfixture.WorkCalendarRule{{Date: "2026-12-10", Working: false}, {Date: "2026-12-14", Working: false}},
	})
	must(t, err)
	before := read()
	rules := []planningbiz.RecordPlanDateRule{
		{SourceRowID: nodeID("review"), SourceDate: "finish", TargetRowID: taskID(downstream), TargetDate: "start"},
		{SourceRowID: nodeID("prepare"), SourceDate: "finish", TargetRowID: taskID(downstream), TargetDate: "start", OffsetWorkdays: 2},
		{SourceRowID: nodeID("prepare"), SourceDate: "finish", TargetRowID: taskID(boundary), TargetDate: "start"},
	}
	_, err = repo.Planning.UpdateRecordPlanDateRules(ctx, planningActor(admin), project.ID, root.ID, planningbiz.UpdateRecordPlanDateRulesInput{
		RecordRevision: before.WorkItemRevision, Revision: planSettingsRevisionValueFixture(before), Rules: &rules,
	})
	must(t, err)
	input := planningbiz.RecordPlanScheduleInput{MilestoneNodeID: "review",
		Durations: []planningbiz.RecordPlanScheduleDuration{{RowID: taskID(owned), Workdays: 2}}}
	preview := func(options planningbiz.RecordPlanScheduleInput) planningbiz.RecordPlanSchedulePreview {
		t.Helper()
		result, err := repo.Planning.PreviewRecordPlanSchedule(ctx, planningActor(admin), project.ID, root.ID, options)
		must(t, err)
		return result
	}
	apply := func(options planningbiz.RecordPlanScheduleInput, proposal planningbiz.RecordPlanSchedulePreview) (planningbiz.RecordPlanScheduleApplyResult, error) {
		t.Helper()
		return repo.Planning.ApplyRecordPlanSchedule(ctx, planningActor(admin), project.ID, root.ID, planningbiz.ApplyRecordPlanScheduleInput{
			RecordPlanScheduleInput: options, PreviewHash: proposal.PreviewHash,
		})
	}
	undo := func(applicationID string) (planningbiz.RecordPlanScheduleApplyResult, error) {
		t.Helper()
		return repo.Planning.UndoRecordPlanSchedule(ctx, planningActor(admin), project.ID, root.ID, applicationID)
	}
	assertDates := func(proposal planningbiz.RecordPlanSchedulePreview, rowID, phase, start, due string, fixed bool) {
		t.Helper()
		for _, row := range proposal.Items {
			if row.RowID == rowID {
				if row.MilestonePhase != phase || row.Fixed != fixed || row.Schedule.StartDate != start || row.Schedule.DueDate != due {
					t.Fatalf("unexpected milestone proposal for %s: %+v", rowID, row)
				}
				return
			}
		}
		t.Fatalf("missing milestone proposal row %s", rowID)
	}
	before = read()
	denied, err := repo.Planning.PreviewRecordPlanSchedule(ctx, planningActor(editor), project.ID, root.ID, input)
	requireDomainError(t, err, http.StatusForbidden, "record_plan_schedule_authority_required")
	if len(denied.Items) != 0 || denied.PreviewHash != "" {
		t.Fatalf("restricted predecessor leaked a preview: %+v", denied)
	}
	proposal := preview(input)
	assertDates(proposal, taskID(owned), "before", "2026-12-09", "2026-12-11", false)
	assertDates(proposal, nodeID("prepare"), "before", "2026-12-09", "2026-12-09", false)
	assertDates(proposal, nodeID("review"), "anchor", "", "2026-12-11", true)
	assertDates(proposal, nodeID("publish"), "after", "2026-12-15", "2026-12-15", false)
	assertDates(proposal, taskID(downstream), "after", "2026-12-16", "2026-12-16", false)
	if len(proposal.Items) != 5 || !reflect.DeepEqual(read(), before) {
		t.Fatalf("preview included outside rows or made writes: %+v", proposal)
	}
	locked := input
	locked.FixedRowIDs = []string{taskID(downstream)}
	lockedPreview := preview(locked)
	assertDates(lockedPreview, nodeID("prepare"), "before", "2026-12-08", "2026-12-08", false)
	assertDates(lockedPreview, taskID(downstream), "after", "2026-12-15", "2026-12-15", true)
	bind := func(task workitemmodel.Record, nodeID string) {
		t.Helper()
		binding, err := repo.Planning.GetRecordTaskNodeBinding(ctx, planningActor(admin), project.ID, root.ID, task.ID)
		must(t, err)
		_, err = repo.Planning.SetRecordTaskNode(ctx, planningActor(admin), project.ID, root.ID, task.ID, planningbiz.SetRecordTaskNodeInput{
			BindingRevision: binding.BindingRevision, NodeID: nodeID,
		})
		must(t, err)
	}
	bind(downstream, "validation")
	bounded := preview(input)
	assertDates(bounded, nodeID("prepare"), "before", "2026-12-08", "2026-12-08", false)
	assertDates(bounded, taskID(downstream), "after", "2026-12-15", "2026-12-15", false)
	if len(bounded.Items) != 5 {
		t.Fatalf("another milestone expanded the selected phases: %+v", bounded)
	}
	boundedApplication, err := apply(input, bounded)
	must(t, err)
	_, err = undo(boundedApplication.ApplicationID)
	must(t, err)
	bind(downstream, "")
	proposal = preview(input)

	lateOwner := create("会前签字", "", nil)
	bind(lateOwner, "review")
	_, err = apply(input, proposal)
	requireDomainError(t, err, http.StatusConflict, "stale_record_plan_schedule_preview")
	before = read()
	proposal = preview(input)
	result, err := apply(input, proposal)
	must(t, err)
	if result.ApplicationID == "" || result.ChangedCount < 4 {
		t.Fatalf("both segments should commit in one batch: %+v", result)
	}
	unchanged, err := repo.WorkItems.Record(ctx, workItemActor(admin), project.ID, unrelated.ID)
	must(t, err)
	if unchanged.Revision != unrelated.Revision || !reflect.DeepEqual(unchanged.Schedule, unrelated.Schedule) {
		t.Fatalf("unrelated task changed: %+v", unchanged)
	}
	firstUndo, err := undo(result.ApplicationID)
	must(t, err)
	replayed, err := undo(result.ApplicationID)
	must(t, err)
	afterUndo := read()
	if firstUndo != replayed || !reflect.DeepEqual(afterUndo.Settings.NodeSchedules, before.Settings.NodeSchedules) {
		t.Fatalf("undo did not restore the original node schedules: %+v", afterUndo.Settings)
	}
	restored, err := repo.WorkItems.Record(ctx, workItemActor(admin), project.ID, owned.ID)
	must(t, err)
	if restored.Schedule != nil {
		t.Fatalf("undo did not remove the proposed task dates: %+v", restored.Schedule)
	}
	result, err = apply(input, preview(input))
	must(t, err)
	saveDue("2026-12-15")
	_, err = undo(result.ApplicationID)
	requireDomainError(t, err, http.StatusConflict, "stale_record_plan_schedule_application")

	assignPrepare := func(memberID string) {
		t.Helper()
		_, err := repo.WorkItems.UpdateRecord(ctx, workItemActor(admin), project.ID, root.ID, workitemtx.UpdateRecordTxInput{
			Revision: read().RecordRevision, RoleAssignments: map[string][]string{"developer": {memberID}},
		})
		must(t, err)
	}
	must(t, repo.BootstrapTenantAdmin(ctx, admin.TenantID, editor.MemberID))
	_, err = repo.Definition.SetProjectMember(ctx, definitionActorForTest(admin), project.ID, editor.MemberID, "admin")
	must(t, err)
	assignPrepare(editor.MemberID)
	editorProposal, err := repo.Planning.PreviewRecordPlanSchedule(ctx, planningActor(editor), project.ID, root.ID, input)
	must(t, err)
	editorResult, err := repo.Planning.ApplyRecordPlanSchedule(ctx, planningActor(editor), project.ID, root.ID, planningbiz.ApplyRecordPlanScheduleInput{
		RecordPlanScheduleInput: input, PreviewHash: editorProposal.PreviewHash,
	})
	must(t, err)
	if editorResult.ApplicationID == "" {
		t.Fatal("the authorized member's joint schedule did not produce an undo receipt")
	}
	_, err = repo.Definition.SetProjectMember(ctx, definitionActorForTest(admin), project.ID, editor.MemberID, "editor")
	must(t, err)
	beforeRevokedUndo := read()
	_, err = repo.Planning.UndoRecordPlanSchedule(ctx, planningActor(editor), project.ID, root.ID, editorResult.ApplicationID)
	requireDomainError(t, err, http.StatusForbidden, "record_plan_schedule_authority_required")
	if !reflect.DeepEqual(read(), beforeRevokedUndo) {
		t.Fatal("undo succeeded after direct project administration was revoked")
	}
}
