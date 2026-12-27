package planning_test

import (
	"errors"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	definitionmodel "github.com/AsterLabsHQ/aster-server/internal/biz/definition/model"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	planningbiz "github.com/AsterLabsHQ/aster-server/internal/biz/planning"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/planning"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestDirectProjectAdministratorCannotObserveHiddenPlanTopologyOnPostgres(t *testing.T) {
	ctx := t.Context()
	repo := projectfixture.New(pgfixture.Open(t, ctx))
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	limited := testworld.Actor{TenantID: admin.TenantID, MemberID: "chen"}
	definition := projectfixture.SampleDefinition()
	definition.Types = append(definition.Types,
		configmodel.ProjectWorkItemType{ID: "topology-task", Key: "topology-task", Name: "计划任务", IsTask: true},
	)
	createProject := func(name string) definitionmodel.Project {
		t.Helper()
		space, err := repo.Definition.CreateSpace(ctx, definitionActorForTest(admin), name)
		must(t, err)
		project, err := repo.Definition.CreateProject(ctx, definitionActorForTest(admin), configmodel.CreateProjectInput{Name: name, SpaceID: space.ID})
		must(t, err)
		_, err = editProjectDefinition(ctx, repo, admin, project.ID, func(draft *configmodel.ProjectDefinition) { *draft = definition })
		must(t, err)
		return project
	}
	local := createProject("本地计划")
	hidden := createProject("内部上游")
	_, err := repo.Definition.SetProjectMember(ctx, definitionActorForTest(admin), local.ID, limited.MemberID, "admin")
	must(t, err)

	const day = "2026-12-07"
	const nextDay = "2026-12-08"
	create := func(project definitionmodel.Project, title, ownerID string) workitemmodel.Record {
		t.Helper()
		item, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(admin), project.ID, workitemmodel.CreateWorkItemInput{
			TypeID: "topology-task", Title: title, OwnerID: ownerID,
			Schedule: &workitemmodel.Schedule{StartDate: day, DueDate: day},
		}, "")
		must(t, err)
		return item
	}
	root := create(local, "排期根", "")
	child := create(local, "可编辑的活动", root.ID)
	upstream := create(hidden, "仅内部可见的前置活动", "")
	_, err = repo.WorkItems.Record(ctx, workItemActor(limited), hidden.ID, upstream.ID)
	requireDomainError(t, err, http.StatusNotFound, "project_not_found")

	read := func(actor testworld.Actor) planningbiz.RecordPlanDraft {
		t.Helper()
		draft, err := repo.Planning.RecordPlanDraft(ctx, planningActor(actor), local.ID, root.ID)
		must(t, err)
		return draft
	}
	empty := read(limited)
	if !empty.CanEdit || !empty.CanReset || empty.CanPublish {
		t.Fatalf("project administrator received unexpected draft capabilities: %+v", empty)
	}
	staged, err := repo.Planning.SaveRecordPlanDraft(ctx, planningActor(limited), local.ID, root.ID, planningbiz.SaveRecordPlanDraftInput{
		Revision: empty.Revision, Changes: []planningbiz.RecordPlanDraftEdit{{
			RowID: "record:" + child.ID, Dates: &planningbiz.RecordPlanDraftDates{StartDate: nextDay, DueDate: nextDay},
		}},
	})
	must(t, err)
	if len(staged.Changes) != 1 || !staged.CanEdit || !staged.CanReset || staged.CanPublish {
		t.Fatalf("direct project administrator could not save a visible draft with limited authority: %+v", staged)
	}
	request := planningbiz.RecordPlanScheduleInput{Direction: "forward", AnchorDate: day}
	review := planningbiz.PreviewRecordPlanDraftInput{Revision: staged.Revision, Direction: "forward"}
	dummyHash := strings.Repeat("0", 64)
	problem := func(result any, err error, code string) errs.Error {
		t.Helper()
		requireDomainError(t, err, http.StatusForbidden, code)
		var domain *errs.Error
		if !errors.As(err, &domain) || !reflect.ValueOf(result).IsZero() {
			t.Fatalf("denied complete operation exposed result data: %+v %v", result, err)
		}
		return *domain
	}
	observe := func() []errs.Error {
		t.Helper()
		schedule, err := repo.Planning.PreviewRecordPlanSchedule(ctx, planningActor(limited), local.ID, root.ID, request)
		got := []errs.Error{problem(schedule, err, "record_plan_schedule_authority_required")}
		scope, err := repo.Planning.DiscoverRecordPlanScheduleScope(ctx, planningActor(limited), local.ID, root.ID)
		got = append(got, problem(scope, err, "record_plan_schedule_authority_required"))
		applied, err := repo.Planning.ApplyRecordPlanSchedule(ctx, planningActor(limited), local.ID, root.ID, planningbiz.ApplyRecordPlanScheduleInput{
			RecordPlanScheduleInput: request, PreviewHash: dummyHash,
		})
		got = append(got, problem(applied, err, "record_plan_schedule_authority_required"))
		_, err = repo.Planning.UndoRecordPlanSchedule(ctx, planningActor(limited), local.ID, root.ID, "00000000-0000-7000-8000-000000000019")
		requireDomainError(t, err, http.StatusNotFound, "record_plan_schedule_application_not_found")
		preview, err := repo.Planning.PreviewRecordPlanDraft(ctx, planningActor(limited), local.ID, root.ID, review)
		got = append(got, problem(preview, err, "record_plan_draft_edit_forbidden"))
		published, err := repo.PlanSchedule.PublishRecordPlanDraft(ctx, planningActor(limited), local.ID, root.ID, planningbiz.PublishRecordPlanDraftInput{
			PreviewRecordPlanDraftInput: review, PreviewHash: dummyHash,
		})
		return append(got, problem(published, err, "record_plan_draft_publish_forbidden"))
	}
	before := observe()
	memberChange := planningbiz.RecordPlanScheduleInput{Direction: "forward", Change: &planning.RecordPlanScheduleChange{RowID: "record:" + child.ID, Date: nextDay}}
	memberBefore, err := repo.Planning.PreviewRecordPlanSchedule(ctx, planningActor(limited), local.ID, root.ID, memberChange)
	must(t, err)
	complete := read(admin)
	if !complete.CanPublish || !complete.CanReset {
		t.Fatalf("tenant and direct project administrator did not receive full draft authority: %+v", complete)
	}
	adminReview := planningbiz.PreviewRecordPlanDraftInput{Revision: complete.Revision, Direction: "forward"}
	positive, err := repo.Planning.PreviewRecordPlanDraft(ctx, planningActor(admin), local.ID, root.ID, adminReview)
	must(t, err)
	if positive.PreviewHash == "" || len(positive.Items) == 0 {
		t.Fatalf("topology-authorized actor did not receive a complete preview: %+v", positive)
	}

	link := planningbiz.UpdateCrossProjectPlanDependencyInput{
		TargetID: "record:" + root.ID, Kind: "finish_to_finish",
		Revision:    planActivityRevisionFixture(t, repo, admin, local.ID, root.ID, "record:"+root.ID),
		Predecessor: planning.CrossProjectPlanEndpoint{ProjectID: hidden.ID, RootRecordID: upstream.ID, ActivityID: "record:" + upstream.ID},
	}
	scheduleLinked := true
	link.ScheduleLinked = &scheduleLinked
	added, err := repo.Planning.UpdateCrossProjectPlanDependency(ctx, planningActor(admin), local.ID, root.ID, link)
	must(t, err)
	if after := observe(); !reflect.DeepEqual(before, after) {
		t.Fatalf("hidden incident scope changed identical denials: before=%+v after=%+v", before, after)
	}
	memberAfter, err := repo.Planning.PreviewRecordPlanSchedule(ctx, planningActor(limited), local.ID, root.ID, memberChange)
	must(t, err)
	memberAfter.RecordRevision = memberBefore.RecordRevision // It is not part of the response.
	if !reflect.DeepEqual(memberBefore, memberAfter) {
		t.Fatalf("a hidden project link changed a member's preview: before=%+v after=%+v", memberBefore, memberAfter)
	}
	if after := read(limited); !reflect.DeepEqual(staged, after) {
		t.Fatalf("the hidden incident changed limited draft authority: %+v", after)
	}
	scope, err := repo.Planning.DiscoverRecordPlanScheduleScope(ctx, planningActor(admin), local.ID, root.ID)
	must(t, err)
	if scope.Mode != "joint" || len(scope.Plans) != 2 {
		t.Fatalf("the authorized control could not observe the actual linked graph: %+v", scope)
	}
	adminReview.Revision = read(admin).Revision
	_, err = repo.Planning.PreviewRecordPlanDraft(ctx, planningActor(admin), local.ID, root.ID, adminReview)
	requireDomainError(t, err, http.StatusConflict, "record_plan_schedule_incomplete_scope")

	link.Revision, link.Kind, link.Remove, link.ScheduleLinked = added.ActivityRevision, "", true, nil
	_, err = repo.Planning.UpdateCrossProjectPlanDependency(ctx, planningActor(admin), local.ID, root.ID, link)
	must(t, err)
	adminReview.Revision = read(admin).Revision
	positive, err = repo.Planning.PreviewRecordPlanDraft(ctx, planningActor(admin), local.ID, root.ID, adminReview)
	must(t, err)
	published, err := repo.PlanSchedule.PublishRecordPlanDraft(ctx, planningActor(admin), local.ID, root.ID, planningbiz.PublishRecordPlanDraftInput{
		PreviewRecordPlanDraftInput: adminReview, PreviewHash: positive.PreviewHash,
	})
	must(t, err)
	activity, err := repo.WorkItems.Record(ctx, workItemActor(admin), local.ID, child.ID)
	must(t, err)
	if published.ChangedCount < 1 || len(read(admin).Changes) != 0 || activity.Schedule == nil || activity.Schedule.DueDate != nextDay {
		t.Fatalf("complete draft publish did not apply its edit and clear the draft: %+v", published)
	}
}
