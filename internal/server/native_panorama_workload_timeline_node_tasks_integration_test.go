package server_test

import (
	"encoding/json"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	identitybiz "github.com/AsterLabsHQ/aster-server/internal/biz/identity"
	planningbiz "github.com/AsterLabsHQ/aster-server/internal/biz/planning"
	planningmodel "github.com/AsterLabsHQ/aster-server/internal/biz/planning/model"
	viewsmodel "github.com/AsterLabsHQ/aster-server/internal/biz/views/model"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/panoramafixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestPanoramaWorkloadTimelineNodeTasksOnPostgres(t *testing.T) {
	ctx := t.Context()
	repo := projectfixture.New(openViewIntegrationDB(t, ctx))
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	member := func(id string) testworld.Actor { return testworld.Actor{TenantID: admin.TenantID, MemberID: id} }
	subject, coworker, viewer := member("chen"), member("zhou"), member("lin")
	group, err := repo.Identity.CreateTenantPermissionGroup(ctx, identityTestSubject(t, admin), admin.RequestID, identitybiz.CreateTenantPermissionGroupInput{
		Name: "团队任务明细", MemberIDs: []string{viewer.MemberID},
	})
	must(t, err)
	privateFieldGroup, err := repo.Identity.CreateTenantPermissionGroup(ctx, identityTestSubject(t, admin), admin.RequestID, identitybiz.CreateTenantPermissionGroupInput{
		Name: "协作者看不到的任务字段", MemberIDs: []string{admin.MemberID},
	})
	must(t, err)
	space, err := repo.Definition.CreateSpace(ctx, definitionActorForAPITest(t, admin), "节点任务时间轴")
	must(t, err)
	policy := &configmodel.WorkItemActionPolicy{TeamWorkload: &configmodel.WorkItemActionRule{GroupIDs: []string{group.ID}}}
	config := projectfixture.NodeFlowDefinition()
	config.Roles[0].Multiple = true
	config.Types[0].ActionPolicy = policy
	nodes := config.Workflows[0].NodeFlow.Nodes
	nodes[0].DefaultScheduleMode = planningmodel.NodeScheduleModeDynamic
	nodes[1].DefaultScheduleMode, nodes[1].Restricted = planningmodel.NodeScheduleModeDynamic, true
	const privateField = "timeline-private-note"
	config.Fields = append(config.Fields, configmodel.ProjectField{ID: privateField, Key: privateField, Name: "仅管理员可见的备注", Kind: "text"})
	config.Types = append(config.Types,
		configmodel.ProjectWorkItemType{ID: "timeline-task", Key: "timeline-task", Name: "普通任务", IsTask: true, ActionPolicy: policy,
			FieldBindings: []configmodel.ProjectFieldBinding{{FieldID: privateField, ReadGroupIDs: []string{privateFieldGroup.ID}}}},
		configmodel.ProjectWorkItemType{ID: "timeline-private-task", Key: "timeline-private-task", Name: "受限任务", IsTask: true, Visibility: "participants", ActionPolicy: policy})
	release := publishViewFixtureTemplate(t, repo, admin, space.ID, config)
	project, err := createViewFixtureProjectFromTemplate(ctx, repo, definitionActorForAPITest(t, admin), configmodel.CreateProjectInput{
		Name: "任务明细与排期", SpaceID: space.ID}, release)
	must(t, err)
	for _, actor := range []testworld.Actor{subject, coworker, viewer} {
		_, err = repo.Definition.SetSpaceMember(ctx, definitionActorForAPITest(t, admin), space.ID, actor.MemberID, "member")
		must(t, err)
		role := "editor"
		if actor.MemberID == viewer.MemberID {
			role = "viewer"
		}
		_, err = repo.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, admin), project.ID, actor.MemberID, role)
		must(t, err)
	}
	parent, err := createAPITestRecord(t, repo.WorkItems, ctx, admin, project.ID, workitemmodel.CreateWorkItemInput{
		TypeID: "delivery", Title: "需要节点任务明细的交付",
		RoleAssignments: map[string][]string{"lead": {subject.MemberID, coworker.MemberID}, "developer": {subject.MemberID}},
	}, "")
	must(t, err)
	const monday, tuesday, wednesday = "2026-12-07", "2026-12-08", "2026-12-09"
	schedule := func(start, due string, minutes int) *planningmodel.Schedule {
		return &planningmodel.Schedule{StartDate: start, DueDate: due, EstimateMinutes: &minutes}
	}
	_, err = repo.Planning.UpdateRecordPlan(ctx, planningActorForAPITest(t, admin), project.ID, parent.ID, planningbiz.UpdateRecordPlanInput{
		RecordRevision: viewFixturePlanRootRevision(t, repo, admin, project.ID, parent.ID), SettingsRevision: viewFixturePlanSettingsRevision(t, repo, admin, project.ID, parent.ID), RecordPlanSettings: planningmodel.RecordPlanSettings{NodeSchedules: []planningmodel.RecordPlanNodeSchedule{
			{NodeID: "intake", Schedule: *schedule(monday, wednesday, 160)},
			{NodeID: "build", Schedule: *schedule(tuesday, tuesday, 90)},
		}},
	})
	must(t, err)
	create := func(kind, node, title string, plan *planningmodel.Schedule, assignees ...string) workitemmodel.Record {
		t.Helper()
		task, err := createAPITestRecord(t, repo.WorkItems, ctx, admin, project.ID, workitemmodel.CreateWorkItemInput{
			TypeID: kind, Title: title, OwnerID: parent.ID, OwnerNodeID: node, AssigneeIDs: assignees, Schedule: (*workitemmodel.Schedule)(plan),
		}, "")
		must(t, err)
		return task
	}
	shared := create("timeline-task", "intake", "共同估算的任务", schedule(monday, tuesday, 81), subject.MemberID, coworker.MemberID)
	sameDates := create("timeline-task", "intake", "日期相同的第二条任务", schedule(monday, tuesday, 10), subject.MemberID)
	otherOwner := create("timeline-task", "intake", "其他成员的任务", schedule(tuesday, tuesday, 12), coworker.MemberID)
	hidden := create("timeline-private-task", "intake", "参与人可见任务", schedule(tuesday, tuesday, 45), subject.MemberID)
	restricted := create("timeline-task", "build", "仅节点负责人查看", schedule(tuesday, tuesday, 31), subject.MemberID)
	partial := create("timeline-task", "intake", "只有截止日期的任务", &planningmodel.Schedule{DueDate: tuesday}, subject.MemberID)
	disjoint := create("timeline-task", "intake", "已确定结束在窗口前", schedule("", monday, 20), subject.MemberID)
	blank := create("timeline-task", "intake", "无排期的节点任务", nil, subject.MemberID)
	archived := create("timeline-task", "intake", "已归档的节点任务", schedule(tuesday, tuesday, 70), subject.MemberID)
	_, err = repo.WorkItems.SetRecordArchived(ctx, workItemActorForAPITest(t, admin), project.ID, archived.ID, lifecycleFixtureRevision(t, repo, admin, project.ID, archived.ID), true)
	must(t, err)
	ordinary := create("timeline-task", "", "普通子任务", schedule(tuesday, tuesday, 23), subject.MemberID)
	view, err := repo.Views.CreatePanoramaView(ctx, viewFixtureActor(t, admin), viewsmodel.PanoramaViewInput{
		Name: "查看节点任务明细", Visibility: "shared", SpaceID: space.ID,
		Sources: []viewsmodel.PanoramaViewSource{{ProjectID: project.ID, TypeID: "delivery"}},
	})
	must(t, err)
	query := func(actor testworld.Actor, input panoramafixture.WorkloadTimelineInput) panoramafixture.PanoramaWorkloadTimeline {
		t.Helper()
		page, err := repo.Panorama.QueryPanoramaWorkloadTimeline(ctx, viewFixtureSubject(t, actor), view.ID, input)
		must(t, err)
		return page
	}
	nodeItem := func(page panoramafixture.PanoramaWorkloadTimeline, node string) panoramafixture.WorkloadTimelineItem {
		t.Helper()
		for _, item := range page.Items {
			if item.RecordID == parent.ID && item.Kind == "node" && item.NodeID == node && item.MemberID == subject.MemberID {
				return item
			}
		}
		t.Fatalf("missing node %s for %s in %+v", node, subject.MemberID, page.Items)
		return panoramafixture.WorkloadTimelineItem{}
	}
	taskDetail := func(item panoramafixture.WorkloadTimelineItem, id string) panoramafixture.WorkloadTimelineNodeTask {
		t.Helper()
		for _, task := range item.NodeTasks {
			if task.RecordID == id {
				return task
			}
		}
		t.Fatalf("missing node task %s in %+v", id, item.NodeTasks)
		return panoramafixture.WorkloadTimelineNodeTask{}
	}
	input := panoramafixture.WorkloadTimelineInput{Scope: "team", MemberIDs: []string{subject.MemberID},
		DateRange: panoramafixture.MetricDateRange{StartDate: tuesday, EndDate: tuesday}}
	base := query(viewer, input)
	if len(base.Items) != 1 || len(base.Members) != 1 || len(nodeItem(base, "intake").NodeTasks) != 0 {
		t.Fatalf("default timeline returned additional work or node detail: %+v", base)
	}
	raw, err := json.Marshal(base)
	must(t, err)
	if strings.Contains(string(raw), `"nodeTasks"`) {
		t.Fatalf("disabled node task detail must be omitted: %s", raw)
	}
	detailed := input
	detailed.IncludeNodeTasks = true
	page := query(viewer, detailed)
	withoutDetails := page
	withoutDetails.Items = slices.Clone(page.Items)
	for i := range withoutDetails.Items {
		withoutDetails.Items[i].NodeTasks = nil
	}
	if !reflect.DeepEqual(withoutDetails.WorkloadTimelinePage, base.WorkloadTimelinePage) {
		t.Fatalf("inline tasks changed existing workload rows or summaries: base=%+v detailed=%+v", base, withoutDetails)
	}
	if base.ViewRevision == "" || page.ViewRevision == "" || base.ViewRevision == page.ViewRevision {
		t.Fatal("the two workload projections must have distinct read revisions")
	}
	intake := nodeItem(page, "intake")
	if len(intake.NodeTasks) != 2 || slices.ContainsFunc(intake.NodeTasks, func(task panoramafixture.WorkloadTimelineNodeTask) bool {
		return task.RecordID != shared.ID && task.RecordID != sameDates.ID
	}) {
		t.Fatalf("viewer saw hidden, unrelated, disjoint, unplanned or archived details: %+v", intake.NodeTasks)
	}
	share, window := 40, "20"
	if subject.MemberID < coworker.MemberID {
		share, window = 41, "20.5"
	}
	assertSharedEstimate := func(detail panoramafixture.WorkloadTimelineNodeTask, task workitemmodel.Record, full, memberMinutes int, allocated string) {
		t.Helper()
		workItem, err := repo.WorkItems.Record(ctx, workItemActorForAPITest(t, viewer), project.ID, task.ID)
		must(t, err)
		if !detail.Revision.Valid() || string(detail.Revision) != string(workItem.WorkItemRevision) {
			t.Fatalf("timeline did not return the caller's work item revision: timeline=%s detail=%s", detail.Revision, workItem.WorkItemRevision)
		}
		if detail.RecordID != task.ID || detail.RecordTypeID != task.TypeID || detail.Title != task.Title || detail.Status != task.Status ||
			detail.ScheduleStatus != "scheduled" || detail.TaskEstimatedMinutes == nil || *detail.TaskEstimatedMinutes != full ||
			detail.MemberEstimatedMinutes == nil || *detail.MemberEstimatedMinutes != memberMinutes || detail.AllocatedMinutes == nil || *detail.AllocatedMinutes != allocated ||
			detail.PlannedStartDate != monday || detail.PlannedDueDate != tuesday || detail.DisplayStartDate != tuesday || detail.DisplayDueDate != tuesday {
			t.Fatalf("wrong member share, task identity or clipping: %+v", detail)
		}
	}
	assertSharedEstimate(taskDetail(intake, shared.ID), shared, 81, share, window)
	assertSharedEstimate(taskDetail(intake, sameDates.ID), sameDates, 10, 10, "5")
	personal := detailed
	personal.Scope, personal.MemberIDs = "personal", nil
	mine := query(subject, personal)
	if len(mine.Members) != 1 || mine.Members[0].MemberID != subject.MemberID ||
		taskDetail(nodeItem(mine, "intake"), hidden.ID).Title != hidden.Title || taskDetail(nodeItem(mine, "build"), restricted.ID).Title != restricted.Title {
		t.Fatalf("personal node details lost current task or node access: %+v", mine)
	}
	denied := query(coworker, detailed)
	if len(denied.Items) != 0 || len(denied.Members) != 0 {
		t.Fatalf("selecting a member bypassed the current team-workload rule: %+v", denied)
	}
	withPartial := detailed
	withPartial.IncludeUnscheduled = true
	rowsWithPartial := nodeItem(query(viewer, withPartial), "intake").NodeTasks
	if len(rowsWithPartial) != 3 || slices.ContainsFunc(rowsWithPartial, func(task panoramafixture.WorkloadTimelineNodeTask) bool {
		return task.RecordID == blank.ID || task.RecordID == disjoint.ID || task.RecordID == archived.ID || task.RecordID == otherOwner.ID
	}) {
		t.Fatalf("unexpected inline tasks with incomplete plans enabled: %+v", rowsWithPartial)
	}
	incomplete := taskDetail(panoramafixture.WorkloadTimelineItem{NodeTasks: rowsWithPartial}, partial.ID)
	if incomplete.ScheduleStatus != "incomplete" || incomplete.PlannedDueDate != tuesday || incomplete.PlannedStartDate != "" ||
		incomplete.DisplayStartDate != "" || incomplete.DisplayDueDate != "" || incomplete.TaskEstimatedMinutes != nil ||
		incomplete.MemberEstimatedMinutes != nil || incomplete.AllocatedMinutes != nil {
		t.Fatalf("a partial child got invented dates or minutes: %+v", incomplete)
	}
	expand := detailed
	expand.IncludeDirectSubtasks = true
	expanded := query(viewer, expand)
	if len(expanded.Items) != 2 || !reflect.DeepEqual(nodeItem(expanded, "intake").NodeTasks, intake.NodeTasks) ||
		!slices.ContainsFunc(expanded.Items, func(item panoramafixture.WorkloadTimelineItem) bool {
			return item.RecordID == ordinary.ID && item.Kind == "subtask" && item.ParentRecordID == parent.ID && len(item.NodeTasks) == 0
		}) {
		t.Fatalf("ordinary expansion altered inline node shares or identities: %+v", expanded)
	}
	expand.Limit = 1
	firstPage := query(viewer, expand)
	plain := expand
	plain.IncludeNodeTasks = false
	plainPage := query(viewer, plain)
	if firstPage.NextCursor == "" || plainPage.NextCursor == "" {
		t.Fatal("test requires detail and aggregate-only cursors")
	}
	next := expand
	next.Cursor = firstPage.NextCursor
	wrongMode := next
	wrongMode.IncludeNodeTasks = false
	_, err = repo.Panorama.QueryPanoramaWorkloadTimeline(ctx, viewFixtureSubject(t, viewer), view.ID, wrongMode)
	requireDomainError(t, err, http.StatusBadRequest, "invalid_cursor")
	rename := func(task workitemmodel.Record, title string) workitemmodel.Record {
		t.Helper()
		updated, err := updateAPITestRecord(t, repo.WorkItems, ctx, admin, project.ID, task.ID, workitemtx.UpdateRecordTxInput{Revision: task.Revision, Title: &title})
		must(t, err)
		return updated
	}
	rename(hidden, "隐藏标题改动")
	beforePrivateEdit, err := repo.WorkItems.Record(ctx, workItemActorForAPITest(t, viewer), project.ID, shared.ID)
	must(t, err)
	beforeOwnerEdit, err := repo.WorkItems.Record(ctx, workItemActorForAPITest(t, admin), project.ID, shared.ID)
	must(t, err)
	shared, err = updateAPITestRecord(t, repo.WorkItems, ctx, admin, project.ID, shared.ID, workitemtx.UpdateRecordTxInput{
		Revision: shared.Revision, Values: map[string]json.RawMessage{privateField: json.RawMessage(`"only administrators see this"`)},
	})
	must(t, err)
	afterPrivateEdit, err := repo.WorkItems.Record(ctx, workItemActorForAPITest(t, viewer), project.ID, shared.ID)
	must(t, err)
	afterOwnerEdit, err := repo.WorkItems.Record(ctx, workItemActorForAPITest(t, admin), project.ID, shared.ID)
	must(t, err)
	if afterPrivateEdit.Values[privateField] != nil || beforePrivateEdit.WorkItemRevision != afterPrivateEdit.WorkItemRevision ||
		beforeOwnerEdit.WorkItemRevision == afterOwnerEdit.WorkItemRevision || afterOwnerEdit.Revision == beforeOwnerEdit.Revision {
		t.Fatal("fixture did not create a real work item revision visible only to the administrator")
	}
	if after := query(viewer, expand); !reflect.DeepEqual(firstPage, after) {
		t.Fatalf("a hidden field edit on a visible node task changed the timeline or its cursor: before=%+v after=%+v", firstPage, after)
	}
	if stable := query(viewer, next); len(stable.Items) != 1 || stable.NextCursor != "" {
		t.Fatalf("editing a hidden task changed the authorized detail page: %+v", stable)
	}
	shared = rename(shared, "查看人能读到的新标题")
	_, err = repo.Panorama.QueryPanoramaWorkloadTimeline(ctx, viewFixtureSubject(t, viewer), view.ID, next)
	requireDomainError(t, err, http.StatusConflict, "stale_query_cursor")
	plain.Cursor = plainPage.NextCursor
	if stable := query(viewer, plain); len(stable.Items) != 1 || stable.NextCursor != "" {
		t.Fatalf("detail-only changes modified the aggregate-only timeline: %+v", stable)
	}
	assertSharedEstimate(taskDetail(nodeItem(query(viewer, detailed), "intake"), shared.ID), shared, 81, share, window)

	updated, err := updateAPITestRecord(t, repo.WorkItems, ctx, admin, project.ID, shared.ID, workitemtx.UpdateRecordTxInput{
		Revision: shared.Revision, Schedule: (*workitemmodel.Schedule)(schedule(tuesday, wednesday, 100)),
	})
	must(t, err)
	if updated.Revision != shared.Revision+1 {
		t.Fatalf("single task reschedule did not advance its revision: before=%d after=%d", shared.Revision, updated.Revision)
	}
	_, err = updateAPITestRecord(t, repo.WorkItems, ctx, admin, project.ID, shared.ID, workitemtx.UpdateRecordTxInput{
		Revision: shared.Revision, Schedule: (*workitemmodel.Schedule)(schedule(monday, tuesday, 200)),
	})
	requireDomainError(t, err, http.StatusConflict, "stale_revision")
	intake = nodeItem(query(viewer, detailed), "intake")
	changed := taskDetail(intake, shared.ID)
	current, err := repo.WorkItems.Record(ctx, workItemActorForAPITest(t, viewer), project.ID, shared.ID)
	must(t, err)
	if !changed.Revision.Valid() || string(changed.Revision) != string(current.WorkItemRevision) || string(changed.Revision) == string(beforePrivateEdit.WorkItemRevision) || changed.PlannedStartDate != tuesday || changed.PlannedDueDate != wednesday ||
		changed.DisplayStartDate != tuesday || changed.DisplayDueDate != tuesday ||
		changed.TaskEstimatedMinutes == nil || *changed.TaskEstimatedMinutes != 100 ||
		changed.MemberEstimatedMinutes == nil || *changed.MemberEstimatedMinutes != 50 || changed.AllocatedMinutes == nil || *changed.AllocatedMinutes != "25" {
		t.Fatalf("the rescheduled child did not refresh its exact share and clipped range: %+v", changed)
	}
	assertSharedEstimate(taskDetail(intake, sameDates.ID), sameDates, 10, 10, "5")
}
