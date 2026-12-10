package store_test

import (
	"net/http"
	"testing"

	"ones.local/backend/internal/store"
)

func TestCrossProjectPlanDependencyScheduleLinkOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := store.New(db)
	actor := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}

	createTask := func(name string) (string, store.Record) {
		t.Helper()
		project, err := createProjectInOwnSpace(repo, ctx, actor, store.CreateProjectInput{Name: name, TemplateID: "software"})
		must(t, err)
		task, err := createRecordForTest(repo, ctx, actor, project.ID, store.CreateRecordInput{TypeID: "task", Title: name}, "")
		must(t, err)
		return project.ID, task
	}
	sourceProject, source := createTask("上游日期")
	targetProject, target := createTask("下游日期")
	input := store.UpdateCrossProjectPlanDependencyInput{
		TargetID: "record:" + target.ID, Revision: planActivityRevisionFixture(t, repo, actor, targetProject, target.ID, "record:"+target.ID), Kind: "finish_to_start",
		Predecessor: store.CrossProjectPlanEndpoint{ProjectID: sourceProject, RootRecordID: source.ID, ActivityID: "record:" + source.ID},
	}
	patch := func(input store.UpdateCrossProjectPlanDependencyInput) (store.RecordPlanActivityDependencyResult, error) {
		return store.PlanningForTest(repo).UpdateCrossProjectPlanDependency(ctx, actor, targetProject, target.ID, input)
	}
	assertLinked := func(expected bool) {
		t.Helper()
		for _, endpoint := range [][2]string{{targetProject, target.ID}, {sourceProject, source.ID}} {
			page, err := store.PlanningForTest(repo).ListCrossProjectPlanDependencies(ctx, actor, endpoint[0], endpoint[1], store.CrossProjectPlanDependencyQuery{})
			must(t, err)
			if len(page.Items) != 1 || page.Items[0].ScheduleLinked != expected {
				t.Fatalf("expected scheduleLinked=%t for project %s, got %+v", expected, endpoint[0], page.Items)
			}
		}
	}
	changeStatus := func(projectID string, task store.Record, status string) (store.Record, error) {
		return updateRecordForTest(repo, ctx, actor, projectID, task.ID, store.UpdateRecordInput{Revision: task.Revision, Status: &status})
	}

	added, err := patch(input)
	must(t, err)
	assertLinked(false)
	target.Revision = added.Revision
	_, err = changeStatus(targetProject, target, "in_progress")
	requireDomainError(t, err, http.StatusConflict, "plan_activity_predecessors_incomplete_for_start")
	source, err = changeStatus(sourceProject, source, "in_progress")
	must(t, err)
	source, err = changeStatus(sourceProject, source, "done")
	must(t, err)
	target, err = changeStatus(targetProject, target, "in_progress")
	must(t, err)
	_, err = changeStatus(sourceProject, source, "in_progress")
	must(t, err)

	// A scheduling change does not revalidate the runtime boundary after a predecessor has reopened.
	link := true
	input.Revision, input.ScheduleLinked = added.ActivityRevision, &link
	_, err = patch(input)
	requireDomainError(t, err, http.StatusConflict, "stale_revision")
	input.Revision = planActivityRevisionFixture(t, repo, actor, targetProject, target.ID, input.TargetID)
	linked, err := patch(input)
	must(t, err)
	if linked.Revision != target.Revision+1 {
		t.Fatalf("expected a new dependency revision, got %d", linked.Revision)
	}
	assertLinked(true)
	input.Revision, input.ScheduleLinked = linked.ActivityRevision, nil
	omitted, err := patch(input)
	must(t, err)
	if omitted.Revision != linked.Revision {
		t.Fatalf("omitting the setting should preserve the revision, got %d", omitted.Revision)
	}
	assertLinked(true)

	link = false
	input.ScheduleLinked = &link
	unlinked, err := patch(input)
	must(t, err)
	if unlinked.Revision != linked.Revision+1 {
		t.Fatalf("expected a new dependency revision, got %d", unlinked.Revision)
	}
	assertLinked(false)
	input.Revision = unlinked.ActivityRevision
	repeated, err := patch(input)
	must(t, err)
	if repeated.Revision != unlinked.Revision {
		t.Fatalf("repeating the same setting should preserve the revision, got %d", repeated.Revision)
	}
	target.Revision = unlinked.Revision
	target, err = changeStatus(targetProject, target, "todo")
	must(t, err)
	_, err = changeStatus(targetProject, target, "in_progress")
	requireDomainError(t, err, http.StatusConflict, "plan_activity_predecessors_incomplete_for_start")

	input.Remove, input.Kind, input.Revision = true, "", unlinked.ActivityRevision
	_, err = patch(input)
	requireDomainError(t, err, http.StatusBadRequest, "invalid_cross_project_plan_dependency")
}
