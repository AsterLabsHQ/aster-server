package server_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	identitybiz "github.com/AsterLabsHQ/aster-server/internal/biz/identity"
	planningmodel "github.com/AsterLabsHQ/aster-server/internal/biz/planning/model"
	viewsmodel "github.com/AsterLabsHQ/aster-server/internal/biz/views/model"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/panoramafixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/planningfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestPanoramaUnscheduledWorkloadOnPostgres(t *testing.T) {
	ctx := t.Context()
	repo := projectfixture.New(openViewIntegrationDB(t, ctx))
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	first := testworld.Actor{TenantID: admin.TenantID, MemberID: "zhou"}
	second := testworld.Actor{TenantID: admin.TenantID, MemberID: "chen"}
	analyst := testworld.Actor{TenantID: admin.TenantID, MemberID: "lin"}
	outsider := testworld.Actor{TenantID: admin.TenantID, MemberID: "fang"}
	group, err := repo.Identity.CreateTenantPermissionGroup(ctx, identityTestSubject(t, admin), admin.RequestID, identitybiz.CreateTenantPermissionGroupInput{
		Name: "待排期查看授权", MemberIDs: []string{analyst.MemberID},
	})
	must(t, err)
	privateGroup, err := repo.Identity.CreateTenantPermissionGroup(ctx, identityTestSubject(t, admin), admin.RequestID, identitybiz.CreateTenantPermissionGroupInput{
		Name: "不公开工作量字段", MemberIDs: []string{second.MemberID},
	})
	must(t, err)
	space, err := repo.Definition.CreateSpace(ctx, definitionActorForAPITest(t, admin), "待排期清单")
	must(t, err)
	config := projectfixture.NodeFlowDefinition()
	config.Roles[0].Multiple = true
	graph := config.Workflows[0].NodeFlow
	graph.Nodes[0].DefaultScheduleMode = planningmodel.NodeScheduleModePerPerson
	graph.Nodes[0].TrackUnscheduled = true
	graph.Nodes[1].TrackUnscheduled, graph.Nodes[1].Restricted = true, true
	base := config.Workflows[0]
	base.ID, base.Key, base.Name = "untracked-flow", "untracked-flow", "无需进入待排期"
	baseGraph := *graph
	baseGraph.Nodes = slices.Clone(graph.Nodes)
	baseGraph.Nodes[0].TrackUnscheduled, baseGraph.Nodes[1].TrackUnscheduled = false, false
	base.NodeFlow = &baseGraph
	config.Workflows = append(config.Workflows, base)
	config.Types[0].WorkflowIDs = append(config.Types[0].WorkflowIDs, base.ID)
	policy := &configmodel.WorkItemActionPolicy{TeamWorkload: &configmodel.WorkItemActionRule{GroupIDs: []string{group.ID}}}
	config.Types[0].ActionPolicy = policy
	config.Fields = append(config.Fields,
		configmodel.ProjectField{ID: "pending-dates", Key: "pending-dates", Name: "排期", Kind: "date_range"},
		configmodel.ProjectField{ID: "pending-minutes", Key: "pending-minutes", Name: "计划分钟", Kind: "number"})
	workType := configmodel.ProjectWorkItemType{ID: "pending-work", Key: "pending-work", Name: "有整体排期配置的工作项", RoleIDs: []string{"lead"}, ActionPolicy: policy,
		FieldBindings: []configmodel.ProjectFieldBinding{{FieldID: "pending-dates"}, {FieldID: "pending-minutes"}},
		OverallSchedule: &configmodel.WorkItemOverallSchedule{
			DateRangeFieldID: "pending-dates", EstimateFieldID: "pending-minutes", RoleIDs: []string{"lead"},
		}}
	privateType := workType
	privateType.ID, privateType.Key, privateType.Name = "private-pending", "private-pending", "字段受限的工作项"
	privateType.FieldBindings = slices.Clone(workType.FieldBindings)
	privateType.FieldBindings[1].ReadGroupIDs = []string{privateGroup.ID}
	config.Types = append(config.Types, workType, privateType,
		configmodel.ProjectWorkItemType{ID: "pending-task", Key: "pending-task", Name: "普通任务", IsTask: true, ActionPolicy: policy},
		configmodel.ProjectWorkItemType{ID: "private-task", Key: "private-task", Name: "受限任务", IsTask: true, Visibility: "participants", ActionPolicy: policy})
	release := publishViewFixtureTemplate(t, repo, admin, space.ID, config)
	project, err := createViewFixtureProjectFromTemplate(ctx, repo, definitionActorForAPITest(t, admin), configmodel.CreateProjectInput{Name: "多种未填写排期", SpaceID: space.ID}, release)
	must(t, err)
	for _, actor := range []testworld.Actor{first, second, analyst, outsider} {
		_, err = repo.Definition.SetSpaceMember(ctx, definitionActorForAPITest(t, admin), space.ID, actor.MemberID, "member")
		must(t, err)
		role := "viewer"
		if actor.MemberID == first.MemberID || actor.MemberID == second.MemberID {
			role = "editor"
		}
		_, err = repo.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, admin), project.ID, actor.MemberID, role)
		must(t, err)
	}
	create := func(input workitemmodel.CreateWorkItemInput) workitemmodel.Record {
		t.Helper()
		item, err := createAPITestRecord(t, repo.WorkItems, ctx, admin, project.ID, input, "")
		must(t, err)
		return item
	}
	newFlowItem := func(title, workflow string) workitemmodel.Record {
		t.Helper()
		return create(workitemmodel.CreateWorkItemInput{TypeID: "delivery", Title: title, WorkflowID: workflow,
			RoleAssignments: map[string][]string{"lead": {first.MemberID, second.MemberID}, "developer": {first.MemberID}}})
	}
	blank := newFlowItem("两名负责人都未填写", "")
	mixed := newFlowItem("第一位负责人已填写", "")
	untracked := newFlowItem("未配置待排期", base.ID)
	const monday, tuesday, wednesday = "2026-12-07", "2026-12-08", "2026-12-09"
	estimate := 25
	plan, err := repo.Planning.GetRecordNodePersonalPlan(ctx, planningActorForAPITest(t, first), project.ID, mixed.ID, "intake")
	must(t, err)
	_, err = repo.Planning.UpdateRecordNodePersonalPlan(ctx, planningActorForAPITest(t, first), project.ID, mixed.ID, "intake", planningfixture.UpdateRecordNodePersonalPlanInput{
		RecordRevision: plan.RecordRevision, Revision: plan.Revision, ScheduleSet: true,
		Schedule: &planningfixture.Schedule{StartDate: tuesday, DueDate: tuesday, EstimateMinutes: &estimate},
	})
	must(t, err)
	newTask := func(title, kind, ownerID, memberID string, schedule *planningmodel.Schedule) workitemmodel.Record {
		t.Helper()
		return create(workitemmodel.CreateWorkItemInput{TypeID: kind, Title: title, OwnerID: ownerID, AssigneeIDs: []string{memberID}, Schedule: (*workitemmodel.Schedule)(schedule)})
	}
	direct := newTask("直接选入的待排期任务", "pending-task", blank.ID, first.MemberID, nil)
	expanded := newTask("由父项展开的待排期任务", "pending-task", blank.ID, second.MemberID, nil)
	partial := newTask("有日期的未完成排期", "pending-task", blank.ID, first.MemberID, &planningmodel.Schedule{StartDate: tuesday})
	zero := 0
	newTask("窗口外明确估算为零的任务", "pending-task", blank.ID, first.MemberID, &planningmodel.Schedule{StartDate: monday, DueDate: monday, EstimateMinutes: &zero})
	newTask("不可见的普通任务", "private-task", blank.ID, first.MemberID, nil)
	closed := newTask("已完成但无排期的任务", "pending-task", blank.ID, first.MemberID, nil)
	for _, status := range []string{"in_progress", "done"} {
		closed, err = updateAPITestRecord(t, repo.WorkItems, ctx, admin, project.ID, closed.ID, workitemtx.UpdateRecordTxInput{Revision: closed.Revision, Status: &status})
		must(t, err)
	}
	whole := func(kind, title string) workitemmodel.Record {
		t.Helper()
		return create(workitemmodel.CreateWorkItemInput{TypeID: kind, Title: title, RoleAssignments: map[string][]string{"lead": {first.MemberID}}})
	}
	status := whole(workType.ID, "状态流工作项未填写")
	confidential := whole(privateType.ID, "工作量字段受限的空排期")
	selection := []viewsmodel.PanoramaViewRecordRef{
		{ProjectID: project.ID, RecordID: blank.ID}, {ProjectID: project.ID, RecordID: mixed.ID}, {ProjectID: project.ID, RecordID: untracked.ID},
		{ProjectID: project.ID, RecordID: direct.ID}, {ProjectID: project.ID, RecordID: status.ID}, {ProjectID: project.ID, RecordID: confidential.ID},
	}
	view, err := repo.Views.CreatePanoramaView(ctx, viewFixtureActor(t, admin), viewsmodel.PanoramaViewInput{Name: "个人和团队待排期", Visibility: "shared", SpaceID: space.ID,
		Scope: "fixed", Records: &selection,
		Sources: []viewsmodel.PanoramaViewSource{{ProjectID: project.ID, TypeID: "delivery"}, {ProjectID: project.ID, TypeID: "pending-task"},
			{ProjectID: project.ID, TypeID: workType.ID}, {ProjectID: project.ID, TypeID: privateType.ID}},
	})
	must(t, err)
	input := panoramafixture.WorkloadTimelineInput{Scope: "team", IncludeDirectSubtasks: true, IncludeUnscheduled: true,
		DateRange: panoramafixture.MetricDateRange{StartDate: tuesday, EndDate: wednesday}}
	page, err := repo.Panorama.QueryPanoramaWorkloadTimeline(ctx, viewFixtureSubject(t, analyst), view.ID, input)
	must(t, err)
	if len(page.Items) != 8 || len(page.Members) != 2 {
		t.Fatalf("unexpected open member workload: %+v", page)
	}
	for _, summary := range page.Members {
		if summary.UnscheduledCount != 3 {
			t.Fatalf("blank plans were mixed with incomplete or scheduled shares: %+v", summary)
		}
		if summary.MemberID == first.MemberID && (summary.ScheduledCount != 1 || summary.IncompleteCount != 1 ||
			summary.AllocatedMinutes == nil || *summary.AllocatedMinutes != "25") {
			t.Fatalf("incomplete and blank rows changed the scheduled estimate: %+v", summary)
		}
	}
	blankMemberRows := map[[2]string]bool{{blank.ID, first.MemberID}: true, {blank.ID, second.MemberID}: true,
		{mixed.ID, second.MemberID}: true, {direct.ID, first.MemberID}: true, {expanded.ID, second.MemberID}: true, {status.ID, first.MemberID}: true}
	for _, row := range page.Items {
		if row.ScheduleStatus == "unscheduled" {
			key := [2]string{row.RecordID, row.MemberID}
			if !blankMemberRows[key] || len(row.Segments) != 0 || row.EstimatedMinutes != nil || row.AllocatedMinutes != nil ||
				row.PlannedStartDate != "" || row.PlannedDueDate != "" || (row.Kind == "node" && row.NodeID != "intake") {
				t.Fatalf("unexpected blank plan or invented schedule values: %+v", row)
			}
			delete(blankMemberRows, key)
		} else if row.ScheduleStatus == "incomplete" && row.RecordID != partial.ID {
			t.Fatalf("wrong item treated as partially scheduled: %+v", row)
		}
	}
	if len(blankMemberRows) != 0 {
		t.Fatalf("lost blank member assignments: %+v", blankMemberRows)
	}
	without := input
	without.IncludeUnscheduled = false
	ready, err := repo.Panorama.QueryPanoramaWorkloadTimeline(ctx, viewFixtureSubject(t, analyst), view.ID, without)
	must(t, err)
	if len(ready.Items) != 1 || ready.Items[0].RecordID != mixed.ID || ready.Items[0].ScheduleStatus != "scheduled" {
		t.Fatalf("blank plan appeared by default: %+v", ready)
	}
	denied, err := repo.Panorama.QueryPanoramaWorkloadTimeline(ctx, viewFixtureSubject(t, outsider), view.ID, input)
	must(t, err)
	if len(denied.Items) != 0 || len(denied.Members) != 0 {
		t.Fatalf("pending list bypassed the team gate: %+v", denied)
	}
	limit := input
	limit.Limit = 1
	firstPage, err := repo.Panorama.QueryPanoramaWorkloadTimeline(ctx, viewFixtureSubject(t, analyst), view.ID, limit)
	must(t, err)
	if firstPage.NextCursor == "" {
		t.Fatal("pending rows did not produce a cursor")
	}
	_, err = updateAPITestRecord(t, repo.WorkItems, ctx, first, project.ID, direct.ID, workitemtx.UpdateRecordTxInput{Revision: direct.Revision,
		Schedule: &workitemmodel.Schedule{StartDate: tuesday, DueDate: tuesday, EstimateMinutes: &estimate}})
	must(t, err)
	limit.Cursor = firstPage.NextCursor
	_, err = repo.Panorama.QueryPanoramaWorkloadTimeline(ctx, viewFixtureSubject(t, analyst), view.ID, limit)
	requireDomainError(t, err, http.StatusConflict, "stale_query_cursor")
	flow, err := repo.Nodes.RecordNodeFlow(ctx, workItemActorForAPITest(t, first), project.ID, blank.ID)
	must(t, err)
	_, err = repo.Nodes.ActOnRecordNode(ctx, workItemActorForAPITest(t, first), project.ID, blank.ID, "intake", workitemmodel.RecordNodeActionInput{
		Revision: requireNodeState(t, flow, "intake", "active").ActionRevision, Attempt: 1, Action: "confirm", Values: map[string]json.RawMessage{"extended": json.RawMessage(`false`)},
	})
	must(t, err)
	updated, err := repo.Panorama.QueryPanoramaWorkloadTimeline(ctx, viewFixtureSubject(t, analyst), view.ID, input)
	must(t, err)
	if slices.ContainsFunc(updated.Items, func(row panoramafixture.WorkloadTimelineItem) bool {
		return row.Kind == "node" && row.RecordID == blank.ID
	}) {
		t.Fatalf("completed intake or restricted successor appeared as a team pending node: %+v", updated)
	}
	personal := input
	personal.Scope = "personal"
	mine, err := repo.Panorama.QueryPanoramaWorkloadTimeline(ctx, viewFixtureSubject(t, first), view.ID, personal)
	must(t, err)
	if !slices.ContainsFunc(mine.Items, func(row panoramafixture.WorkloadTimelineItem) bool {
		return row.RecordID == blank.ID && row.NodeID == "build" && row.ScheduleStatus == "unscheduled"
	}) {
		t.Fatalf("the current owner lost their active restricted pending node: %+v", mine)
	}
}
