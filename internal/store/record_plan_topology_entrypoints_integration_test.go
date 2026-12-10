package store_test

import (
	"errors"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"ones.local/backend/internal/store"
)

func TestDirectProjectAdministratorCannotObserveHiddenPlanTopologyOnPostgres(t *testing.T) {
	ctx := t.Context()
	repo := store.New(openProjectModelTestDB(t, ctx))
	admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	limited := store.Principal{TenantID: admin.TenantID, MemberID: "chen"}
	definition := sampleProjectDefinition()
	definition.Types = append(definition.Types,
		store.ProjectWorkItemType{ID: "topology-task", Key: "topology-task", Name: "计划任务", IsTask: true},
	)
	createProject := func(name string) store.Project {
		t.Helper()
		project, err := createProjectInOwnSpace(repo, ctx, admin, store.CreateProjectInput{Name: name})
		must(t, err)
		_, err = publishProjectDefinition(ctx, repo, admin, project.ID, definition)
		must(t, err)
		return project
	}
	local := createProject("本地计划")
	hidden := createProject("内部上游")
	_, err := definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), local.ID, limited.MemberID, "admin")
	must(t, err)

	const day = "2026-12-07"
	const nextDay = "2026-12-08"
	create := func(project store.Project, title, ownerID string) store.Record {
		t.Helper()
		item, err := createRecordForTest(repo, ctx, admin, project.ID, store.CreateRecordInput{
			TypeID: "topology-task", Title: title, OwnerID: ownerID,
			Schedule: &store.Schedule{StartDate: day, DueDate: day},
		}, "")
		must(t, err)
		return item
	}
	root := create(local, "排期根", "")
	child := create(local, "可编辑的活动", root.ID)
	upstream := create(hidden, "仅内部可见的前置活动", "")
	_, err = readWorkItemRecord(repo, ctx, limited, hidden.ID, upstream.ID)
	requireDomainError(t, err, http.StatusNotFound, "project_not_found")

	read := func(actor store.Principal) store.RecordPlanDraft {
		t.Helper()
		draft, err := store.PlanningForTest(repo).RecordPlanDraft(ctx, actor, local.ID, root.ID)
		must(t, err)
		return draft
	}
	empty := read(limited)
	if !empty.CanEdit || !empty.CanReset || empty.CanPublish {
		t.Fatalf("project administrator received unexpected draft capabilities: %+v", empty)
	}
	staged, err := store.PlanningForTest(repo).SaveRecordPlanDraft(ctx, limited, local.ID, root.ID, store.SaveRecordPlanDraftInput{
		Revision: empty.Revision, Changes: []store.RecordPlanDraftEdit{{
			RowID: "record:" + child.ID, Dates: &store.RecordPlanDraftDates{StartDate: nextDay, DueDate: nextDay},
		}},
	})
	must(t, err)
	if len(staged.Changes) != 1 || !staged.CanEdit || !staged.CanReset || staged.CanPublish {
		t.Fatalf("direct project administrator could not save a visible draft with limited authority: %+v", staged)
	}
	request := store.RecordPlanScheduleInput{Direction: "forward", AnchorDate: day}
	review := store.PreviewRecordPlanDraftInput{Revision: staged.Revision, Direction: "forward"}
	dummyHash := strings.Repeat("0", 64)
	problem := func(result any, err error, code string) store.Error {
		t.Helper()
		requireDomainError(t, err, http.StatusForbidden, code)
		var domain *store.Error
		if !errors.As(err, &domain) || !reflect.ValueOf(result).IsZero() {
			t.Fatalf("denied complete operation exposed result data: %+v %v", result, err)
		}
		return *domain
	}
	observe := func() []store.Error {
		t.Helper()
		schedule, err := store.PlanningForTest(repo).PreviewRecordPlanSchedule(ctx, limited, local.ID, root.ID, request)
		got := []store.Error{problem(schedule, err, "record_plan_schedule_authority_required")}
		scope, err := store.PlanningForTest(repo).DiscoverRecordPlanScheduleScope(ctx, limited, local.ID, root.ID)
		got = append(got, problem(scope, err, "record_plan_schedule_authority_required"))
		applied, err := store.PlanningForTest(repo).ApplyRecordPlanSchedule(ctx, limited, local.ID, root.ID, store.ApplyRecordPlanScheduleInput{
			RecordPlanScheduleInput: request, PreviewHash: dummyHash,
		})
		got = append(got, problem(applied, err, "record_plan_schedule_authority_required"))
		undo, err := store.PlanningForTest(repo).UndoRecordPlanSchedule(ctx, limited, local.ID, root.ID, "00000000-0000-7000-8000-000000000019")
		got = append(got, problem(undo, err, "record_plan_schedule_authority_required"))
		preview, err := store.PlanningForTest(repo).PreviewRecordPlanDraft(ctx, limited, local.ID, root.ID, review)
		got = append(got, problem(preview, err, "record_plan_draft_edit_forbidden"))
		published, err := store.PlanningForTest(repo).PublishRecordPlanDraft(ctx, limited, local.ID, root.ID, store.PublishRecordPlanDraftInput{
			PreviewRecordPlanDraftInput: review, PreviewHash: dummyHash,
		})
		return append(got, problem(published, err, "record_plan_draft_publish_forbidden"))
	}
	before := observe()
	complete := read(admin)
	if !complete.CanPublish || !complete.CanReset {
		t.Fatalf("tenant and direct project administrator did not receive full draft authority: %+v", complete)
	}
	adminReview := store.PreviewRecordPlanDraftInput{Revision: complete.Revision, Direction: "forward"}
	positive, err := store.PlanningForTest(repo).PreviewRecordPlanDraft(ctx, admin, local.ID, root.ID, adminReview)
	must(t, err)
	if positive.PreviewHash == "" || len(positive.Items) == 0 {
		t.Fatalf("topology-authorized actor did not receive a complete preview: %+v", positive)
	}

	link := store.UpdateCrossProjectPlanDependencyInput{
		TargetID: "record:" + root.ID, Kind: "finish_to_finish",
		Revision:    planActivityRevisionFixture(t, repo, admin, local.ID, root.ID, "record:"+root.ID),
		Predecessor: store.CrossProjectPlanEndpoint{ProjectID: hidden.ID, RootRecordID: upstream.ID, ActivityID: "record:" + upstream.ID},
	}
	scheduleLinked := true
	link.ScheduleLinked = &scheduleLinked
	added, err := store.PlanningForTest(repo).UpdateCrossProjectPlanDependency(ctx, admin, local.ID, root.ID, link)
	must(t, err)
	if after := observe(); !reflect.DeepEqual(before, after) {
		t.Fatalf("hidden incident scope changed identical denials: before=%+v after=%+v", before, after)
	}
	if after := read(limited); !reflect.DeepEqual(staged, after) {
		t.Fatalf("the hidden incident changed limited draft authority: %+v", after)
	}
	scope, err := store.PlanningForTest(repo).DiscoverRecordPlanScheduleScope(ctx, admin, local.ID, root.ID)
	must(t, err)
	if scope.Mode != "joint" || len(scope.Plans) != 2 {
		t.Fatalf("the authorized control could not observe the actual linked graph: %+v", scope)
	}
	adminReview.Revision = read(admin).Revision
	_, err = store.PlanningForTest(repo).PreviewRecordPlanDraft(ctx, admin, local.ID, root.ID, adminReview)
	requireDomainError(t, err, http.StatusConflict, "record_plan_schedule_incomplete_scope")

	link.Revision, link.Kind, link.Remove, link.ScheduleLinked = added.ActivityRevision, "", true, nil
	_, err = store.PlanningForTest(repo).UpdateCrossProjectPlanDependency(ctx, admin, local.ID, root.ID, link)
	must(t, err)
	adminReview.Revision = read(admin).Revision
	positive, err = store.PlanningForTest(repo).PreviewRecordPlanDraft(ctx, admin, local.ID, root.ID, adminReview)
	must(t, err)
	published, err := store.PlanningForTest(repo).PublishRecordPlanDraft(ctx, admin, local.ID, root.ID, store.PublishRecordPlanDraftInput{
		PreviewRecordPlanDraftInput: adminReview, PreviewHash: positive.PreviewHash,
	})
	must(t, err)
	activity, err := readWorkItemRecord(repo, ctx, admin, local.ID, child.ID)
	must(t, err)
	if published.ChangedCount < 1 || len(read(admin).Changes) != 0 || activity.Schedule == nil || activity.Schedule.DueDate != nextDay {
		t.Fatalf("complete draft publish did not apply its edit and clear the draft: %+v", published)
	}
}
