package store_test

import (
	"fmt"
	"net/http"
	"reflect"
	"testing"

	"ones.local/backend/internal/store"
	"ones.local/backend/internal/testworld/planningfixture"
)

func TestRecordNodeDynamicPlanOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := newDefinitionTestStore(db)
	admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	ownerA := store.Principal{TenantID: admin.TenantID, MemberID: "zhou"}
	ownerB := store.Principal{TenantID: admin.TenantID, MemberID: "chen"}
	ownerC := store.Principal{TenantID: admin.TenantID, MemberID: "lin"}
	participant := store.Principal{TenantID: admin.TenantID, MemberID: "fang"}
	space, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(admin), "节点动态估分")
	must(t, err)
	config := nodeFlowConfiguration()
	config.Roles[0].Multiple = true
	config.Workflows[0].NodeFlow.Nodes[0].DefaultScheduleMode = store.NodeScheduleModeDynamic
	config.Types = append(config.Types,
		store.ProjectWorkItemType{ID: "open-task", Key: "open-task", Name: "开放工序", IsTask: true},
		store.ProjectWorkItemType{ID: "private-task", Key: "private-task", Name: "受限工序", IsTask: true, Visibility: "participants"})
	release := publishDefinitionFixture(t, repo, admin, space.ID, config)
	project, err := createProjectFromDefinition(ctx, repo, admin, store.CreateProjectInput{
		Name: "动态分配交付", SpaceID: space.ID}, release.Revision)
	must(t, err)
	for _, owner := range []store.Principal{ownerA, ownerB, ownerC} {
		_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), project.ID, owner.MemberID, "editor")
		must(t, err)
	}
	_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), project.ID, participant.MemberID, "viewer")
	must(t, err)
	item, err := createRecordForTest(repo, ctx, admin, project.ID, store.CreateRecordInput{
		Title: "动态估分工序", TypeID: "delivery",
		RoleAssignments: map[string][]string{"lead": {ownerA.MemberID, ownerB.MemberID, ownerC.MemberID}},
	}, "")
	must(t, err)
	planning := store.PlanningForTest(repo)
	read := func(as store.Principal) planningfixture.RecordNodePersonalPlan {
		t.Helper()
		plan, err := planning.GetRecordNodePersonalPlan(ctx, as, project.ID, item.ID, "intake")
		must(t, err)
		return plan
	}
	if initial := read(ownerA); initial.Mode != store.NodeScheduleModeDynamic || initial.ConfiguredMode != initial.Mode || initial.Dynamic == nil || initial.Summary != nil {
		t.Fatalf("wrong dynamic default or a synthetic estimate for an empty node: %+v", initial)
	}
	total := 600
	_, err = store.PlanningForTest(repo).UpdateRecordPlan(ctx, admin, project.ID, item.ID, store.UpdateRecordPlanInput{
		RecordRevision: planRootRevisionFixture(t, repo, admin, project.ID, item.ID), SettingsRevision: planSettingsRevisionFixture(t, repo, admin, project.ID, item.ID), RecordPlanSettings: store.RecordPlanSettings{NodeSchedules: []store.RecordPlanNodeSchedule{
			{NodeID: "intake", Schedule: store.Schedule{StartDate: "2026-12-01", DueDate: "2026-12-07", EstimateMinutes: &total}},
		}},
	})
	must(t, err)
	createTask := func(kind, node, title string, estimate int, assignee string) store.Record {
		t.Helper()
		task, err := createRecordForTest(repo, ctx, admin, project.ID, store.CreateRecordInput{
			TypeID: kind, Title: title, OwnerID: item.ID, OwnerNodeID: node, AssigneeIDs: []string{assignee},
			Schedule: &store.Schedule{StartDate: "2026-12-03", DueDate: "2026-12-05", EstimateMinutes: &estimate},
		}, "")
		must(t, err)
		return task
	}
	createTask("open-task", "intake", "负责人承担的节点任务", 240, ownerA.MemberID)
	participantTask := createTask("open-task", "intake", "参与人承担的节点任务", 90, participant.MemberID)
	createTask("open-task", "", "普通子任务", 999, ownerA.MemberID)
	createTask("open-task", "build", "其它节点任务", 600, ownerA.MemberID)
	for _, example := range []struct {
		who     store.Principal
		minutes int
	}{
		{ownerA, 240}, {ownerB, 135}, {ownerC, 135}, {participant, 90},
	} {
		plan := read(example.who)
		if plan.OwnSchedule == nil || plan.OwnSchedule.EstimateMinutes == nil || *plan.OwnSchedule.EstimateMinutes != example.minutes ||
			plan.CanEditOwn || plan.Dynamic.VisibleTaskCount != 2 || plan.Dynamic.ParticipantCount != 1 ||
			plan.Dynamic.TaskEstimateMinutes != 330 || plan.Dynamic.AllocatedEstimateMinutes != 600 ||
			plan.Dynamic.UnallocatedEstimateMinutes != 0 || plan.Dynamic.OverAllocatedEstimateMinutes != 0 ||
			plan.Summary == nil || *plan.Summary.EstimateMinutes != 600 {
			t.Fatalf("wrong allocation for %s: own=%+v dynamic=%+v", example.who.MemberID, plan.OwnSchedule, plan.Dynamic)
		}
	}
	readOnlyParticipant := read(participant)
	if readOnlyParticipant.CanChangeMode || readOnlyParticipant.OwnSchedule == nil ||
		readOnlyParticipant.OwnSchedule.StartDate != "2026-12-03" || readOnlyParticipant.OwnSchedule.DueDate != "2026-12-05" {
		t.Fatalf("participant lacked a task-only allocation or received planning authority: %+v", readOnlyParticipant)
	}
	scopes := []string{store.ApplicationScopeWorkItemsRead}
	credential := installLinkTestApplication(t, repo, admin, project, "动态排期只读应用", "viewer", scopes)
	application := issueEventTestPrincipal(t, repo, credential, scopes)
	baselineMember, baselineApp := read(ownerA), read(application)
	if baselineApp.OwnSchedule != nil || baselineApp.CanEditOwn || baselineApp.CanChangeMode ||
		!reflect.DeepEqual(baselineApp.Dynamic, baselineMember.Dynamic) {
		t.Fatalf("unexpected application projection: %+v", baselineApp)
	}
	hidden := createTask("private-task", "intake", "受限任务不会影响外部结果", 800, ownerB.MemberID)
	if !reflect.DeepEqual(read(ownerA), baselineMember) || !reflect.DeepEqual(read(application), baselineApp) {
		t.Fatal("adding a hidden task changed the caller's allocation, aggregate or revisions")
	}
	if visible := read(admin); visible.Dynamic.VisibleTaskCount != 3 || visible.Dynamic.TaskEstimateMinutes != 1130 ||
		visible.Dynamic.AllocatedEstimateMinutes != 1130 || visible.Dynamic.OverAllocatedEstimateMinutes != 530 ||
		visible.Summary == nil || *visible.Summary.EstimateMinutes != 1130 {
		t.Fatalf("visible overage did not preserve task effort: %+v", visible.Dynamic)
	}
	hiddenEstimate := 810
	_, err = updateRecordForTest(repo, ctx, admin, project.ID, hidden.ID, store.UpdateRecordInput{
		Revision: hidden.Revision, Schedule: &store.Schedule{EstimateMinutes: &hiddenEstimate},
	})
	must(t, err)
	if !reflect.DeepEqual(read(ownerA), baselineMember) || !reflect.DeepEqual(read(application), baselineApp) {
		t.Fatal("editing a hidden task changed an unauthorized allocation or aggregate")
	}

	// Dynamic aggregation uses all visible rows, independent of the list cap.
	for i := range 100 {
		createTask("open-task", "intake", fmt.Sprintf("估分补充任务 %03d", i), 1, ownerA.MemberID)
	}
	listed, err := store.PlanningForTest(repo).ListRecordNodeTasks(ctx, ownerA, project.ID, item.ID, "intake")
	must(t, err)
	more := read(ownerA)
	if len(listed.Items) != 100 || !listed.Truncated || more.Dynamic.VisibleTaskCount != 102 ||
		more.Dynamic.TaskEstimateMinutes != 430 || *more.OwnSchedule.EstimateMinutes != 340 {
		t.Fatalf("dynamic read truncated with the node task list or mixed scopes: %+v", more.Dynamic)
	}
	binding, err := store.PlanningForTest(repo).GetRecordTaskNodeBinding(ctx, admin, project.ID, item.ID, participantTask.ID)
	must(t, err)
	x, err := store.PlanningForTest(repo).SetRecordTaskNode(ctx, admin, project.ID, item.ID, participantTask.ID,
		store.SetRecordTaskNodeInput{BindingRevision: binding.BindingRevision})
	must(t, err)
	if after := read(participant); after.OwnSchedule != nil || after.Dynamic.ParticipantCount != 0 || after.Dynamic.VisibleTaskCount != 101 {
		t.Fatalf("detached work still affected dynamic allocation: %+v", after)
	}
	_, err = store.PlanningForTest(repo).SetRecordTaskNode(ctx, admin, project.ID, item.ID, participantTask.ID,
		store.SetRecordTaskNodeInput{BindingRevision: x.BindingRevision, NodeID: "intake"})
	must(t, err)

	switchMode := func(from planningfixture.RecordNodePersonalPlan, mode string) planningfixture.RecordNodePersonalPlan {
		t.Helper()
		result, err := planning.UpdateRecordNodePersonalPlan(ctx, ownerA, project.ID, item.ID, "intake", planningfixture.UpdateRecordNodePersonalPlanInput{
			RecordRevision: from.RecordRevision, Revision: from.Revision, Mode: mode,
		})
		must(t, err)
		return result
	}
	dynamic := read(ownerA)
	_, err = planning.UpdateRecordNodePersonalPlan(ctx, ownerA, project.ID, item.ID, "intake", planningfixture.UpdateRecordNodePersonalPlanInput{
		RecordRevision: dynamic.RecordRevision, Revision: dynamic.Revision, ScheduleSet: true, Schedule: &planningfixture.Schedule{EstimateMinutes: &total},
	})
	requireDomainError(t, err, http.StatusForbidden, "node_personal_plan_edit_forbidden")
	manual := switchMode(dynamic, store.NodeScheduleModePerPerson)
	if manual.Dynamic != nil || !manual.CanEditOwn || manual.OwnSchedule != nil {
		t.Fatalf("dynamic projection was stored as personal planning: %+v", manual)
	}
	minutes := 45
	manual, err = planning.UpdateRecordNodePersonalPlan(ctx, ownerA, project.ID, item.ID, "intake", planningfixture.UpdateRecordNodePersonalPlanInput{
		RecordRevision: manual.RecordRevision, Revision: manual.Revision, ScheduleSet: true, Schedule: &planningfixture.Schedule{EstimateMinutes: &minutes},
	})
	must(t, err)
	dynamic = switchMode(manual, store.NodeScheduleModeDynamic)
	if dynamic.Dynamic == nil || *dynamic.OwnSchedule.EstimateMinutes != 340 || dynamic.CanEditOwn {
		t.Fatalf("mode change did not return runtime allocation: %+v", dynamic)
	}
	manual = switchMode(dynamic, store.NodeScheduleModePerPerson)
	if manual.Dynamic != nil || manual.OwnSchedule == nil || *manual.OwnSchedule.EstimateMinutes != 45 {
		t.Fatalf("changing modes lost a previously saved personal schedule: %+v", manual)
	}
	switchMode(manual, store.NodeScheduleModeDynamic)
	_, err = identityServiceForTest(repo).SetTenantMemberActive(ctx, identitySubjectForTest(admin), admin.RequestID, participant.MemberID, false)
	must(t, err)
	if updated := read(ownerA); updated.Dynamic.ParticipantCount != 0 || updated.Dynamic.TaskEstimateMinutes != 430 ||
		updated.Dynamic.UnallocatedEstimateMinutes != 90 || updated.Dynamic.AllocatedEstimateMinutes != 510 {
		t.Fatalf("disabled assignee either retained a share or lost task effort: %+v", updated.Dynamic)
	}
}
