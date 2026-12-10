package store_test

import (
	"net/http"
	"reflect"
	"testing"

	"ones.local/backend/internal/store"
	"ones.local/backend/internal/testworld/planningfixture"
)

func TestRecordPlanScheduleAroundMilestoneOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := newDefinitionTestStore(db)
	admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	editor := store.Principal{TenantID: admin.TenantID, MemberID: "chen"}
	space, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(admin), "里程碑联合排期验收")
	must(t, err)
	config := nodeFlowConfiguration()
	config.Types = append(config.Types, store.ProjectWorkItemType{ID: "joint-task", Key: "joint-task", Name: "交付事项", IsTask: true})
	flow := config.Workflows[0].NodeFlow
	flow.StartNodeID = "prepare"
	flow.Nodes = []store.ProjectWorkflowNode{
		{ID: "prepare", Name: "准备", Completion: "any", RoleIDs: []string{"developer"}, Restricted: true},
		{ID: "review", Name: "发布评审", Completion: "any", RoleIDs: []string{"lead"}, Milestone: true},
		{ID: "publish", Name: "发布", Completion: "any", RoleIDs: []string{"lead"}},
		{ID: "validation", Name: "另一验收截止日", Completion: "any", RoleIDs: []string{"lead"}, Milestone: true},
	}
	flow.Edges = []store.ProjectNodeEdge{{From: "prepare", To: "review"}, {From: "review", To: "publish"}, {From: "prepare", To: "validation"}}
	release := publishDefinitionFixture(t, repo, admin, space.ID, config)
	project, err := createProjectFromDefinition(ctx, repo, admin, store.CreateProjectInput{Name: "评审前后联合排期", SpaceID: space.ID}, release.Revision)
	must(t, err)
	_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), project.ID, editor.MemberID, "editor")
	must(t, err)
	root, err := createRecordForTest(repo, ctx, admin, project.ID, store.CreateRecordInput{Title: "版本交付", TypeID: "delivery",
		RoleAssignments: map[string][]string{"lead": {editor.MemberID}, "developer": {admin.MemberID}}}, "")
	must(t, err)
	create := func(title, ownerNodeID string, schedule *store.Schedule) store.Record {
		t.Helper()
		task, err := createRecordForTest(repo, ctx, admin, project.ID, store.CreateRecordInput{
			TypeID: "joint-task", Title: title, OwnerID: root.ID, OwnerNodeID: ownerNodeID, Schedule: schedule,
		}, "")
		must(t, err)
		return task
	}
	owned := create("评审材料", "review", nil)
	downstream := create("发布公告", "", &store.Schedule{StartDate: "2026-12-15", DueDate: "2026-12-15"})
	boundary := create("独立交付的开始日期", "", &store.Schedule{StartDate: "2026-12-11"})
	unrelated := create("无关工序", "", &store.Schedule{StartDate: "2026-12-01", DueDate: "2026-12-01"})
	nodeID := func(id string) string { return "node:" + root.ID + ":" + id }
	taskID := func(record store.Record) string { return "record:" + record.ID }
	read := func() store.RecordPlan {
		t.Helper()
		plan, err := store.PlanningForTest(repo).RecordPlan(ctx, admin, project.ID, root.ID)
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
				settings.NodeSchedules[index].Schedule = store.Schedule{DueDate: due}
				found = true
			}
			validationFound = validationFound || row.NodeID == "validation"
		}
		if !found {
			settings.NodeSchedules = append(settings.NodeSchedules, store.RecordPlanNodeSchedule{NodeID: "review", Schedule: store.Schedule{DueDate: due}})
		}
		if !validationFound {
			settings.NodeSchedules = append(settings.NodeSchedules, store.RecordPlanNodeSchedule{NodeID: "validation", Schedule: store.Schedule{DueDate: "2026-12-15"}})
		}
		_, err := store.PlanningForTest(repo).UpdateRecordPlan(ctx, admin, project.ID, root.ID, store.UpdateRecordPlanInput{RecordRevision: plan.WorkItemRevision, SettingsRevision: planSettingsRevisionValueFixture(plan), RecordPlanSettings: settings})
		must(t, err)
	}
	saveDue("2026-12-11")
	_, err = store.PlanningForTest(repo).UpdateTenantWorkCalendar(ctx, admin, planningfixture.TenantWorkCalendar{
		WorkingWeekdays: []int{1, 2, 3, 4, 5},
		Rules:           []planningfixture.WorkCalendarRule{{Date: "2026-12-10", Working: false}, {Date: "2026-12-14", Working: false}},
	})
	must(t, err)
	before := read()
	rules := []store.RecordPlanDateRule{
		{SourceRowID: nodeID("review"), SourceDate: "finish", TargetRowID: taskID(downstream), TargetDate: "start"},
		{SourceRowID: nodeID("prepare"), SourceDate: "finish", TargetRowID: taskID(downstream), TargetDate: "start", OffsetWorkdays: 2},
		{SourceRowID: nodeID("prepare"), SourceDate: "finish", TargetRowID: taskID(boundary), TargetDate: "start"},
	}
	_, err = store.PlanningForTest(repo).UpdateRecordPlanDateRules(ctx, admin, project.ID, root.ID, store.UpdateRecordPlanDateRulesInput{
		RecordRevision: before.WorkItemRevision, Revision: planSettingsRevisionValueFixture(before), Rules: &rules,
	})
	must(t, err)
	input := store.RecordPlanScheduleInput{MilestoneNodeID: "review",
		Durations: []store.RecordPlanScheduleDuration{{RowID: taskID(owned), Workdays: 2}}}
	preview := func(options store.RecordPlanScheduleInput) store.RecordPlanSchedulePreview {
		t.Helper()
		result, err := store.PlanningForTest(repo).PreviewRecordPlanSchedule(ctx, admin, project.ID, root.ID, options)
		must(t, err)
		return result
	}
	apply := func(options store.RecordPlanScheduleInput, proposal store.RecordPlanSchedulePreview) (store.RecordPlanScheduleApplyResult, error) {
		t.Helper()
		return store.PlanningForTest(repo).ApplyRecordPlanSchedule(ctx, admin, project.ID, root.ID, store.ApplyRecordPlanScheduleInput{
			RecordPlanScheduleInput: options, PreviewHash: proposal.PreviewHash,
		})
	}
	undo := func(applicationID string) (store.RecordPlanScheduleApplyResult, error) {
		t.Helper()
		return store.PlanningForTest(repo).UndoRecordPlanSchedule(ctx, admin, project.ID, root.ID, applicationID)
	}
	assertDates := func(proposal store.RecordPlanSchedulePreview, rowID, phase, start, due string, fixed bool) {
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
	denied, err := store.PlanningForTest(repo).PreviewRecordPlanSchedule(ctx, editor, project.ID, root.ID, input)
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
	bind := func(task store.Record, nodeID string) {
		t.Helper()
		binding, err := store.PlanningForTest(repo).GetRecordTaskNodeBinding(ctx, admin, project.ID, root.ID, task.ID)
		must(t, err)
		_, err = store.PlanningForTest(repo).SetRecordTaskNode(ctx, admin, project.ID, root.ID, task.ID, store.SetRecordTaskNodeInput{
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
	unchanged, err := readWorkItemRecord(repo, ctx, admin, project.ID, unrelated.ID)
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
	restored, err := readWorkItemRecord(repo, ctx, admin, project.ID, owned.ID)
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
		_, err := updateRecordForTest(repo, ctx, admin, project.ID, root.ID, store.UpdateRecordInput{
			Revision: read().RecordRevision, RoleAssignments: map[string][]string{"developer": {memberID}},
		})
		must(t, err)
	}
	must(t, identityServiceForTest(repo).GrantTenantAdmin(ctx, admin.TenantID, editor.MemberID))
	_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), project.ID, editor.MemberID, "admin")
	must(t, err)
	assignPrepare(editor.MemberID)
	editorProposal, err := store.PlanningForTest(repo).PreviewRecordPlanSchedule(ctx, editor, project.ID, root.ID, input)
	must(t, err)
	editorResult, err := store.PlanningForTest(repo).ApplyRecordPlanSchedule(ctx, editor, project.ID, root.ID, store.ApplyRecordPlanScheduleInput{
		RecordPlanScheduleInput: input, PreviewHash: editorProposal.PreviewHash,
	})
	must(t, err)
	if editorResult.ApplicationID == "" {
		t.Fatal("the authorized member's joint schedule did not produce an undo receipt")
	}
	_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), project.ID, editor.MemberID, "editor")
	must(t, err)
	beforeRevokedUndo := read()
	_, err = store.PlanningForTest(repo).UndoRecordPlanSchedule(ctx, editor, project.ID, root.ID, editorResult.ApplicationID)
	requireDomainError(t, err, http.StatusForbidden, "record_plan_schedule_authority_required")
	if !reflect.DeepEqual(read(), beforeRevokedUndo) {
		t.Fatal("undo succeeded after direct project administration was revoked")
	}
}
