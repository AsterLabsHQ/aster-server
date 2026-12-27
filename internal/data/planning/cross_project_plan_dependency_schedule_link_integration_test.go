package planning_test

import (
	"net/http"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	planningbiz "github.com/AsterLabsHQ/aster-server/internal/biz/planning"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/planning"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestCrossProjectPlanDependencyScheduleLinkOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	repo := projectfixture.New(db)
	actor := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}

	createTask := func(name string) (string, workitemmodel.Record) {
		t.Helper()
		space, err := repo.Definition.CreateSpace(ctx, definitionActorForTest(actor), name)
		must(t, err)
		project, err := repo.Definition.CreateProject(ctx, definitionActorForTest(actor), configmodel.CreateProjectInput{Name: name, SpaceID: space.ID, TemplateID: "software"})
		must(t, err)
		task, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(actor), project.ID, workitemmodel.CreateWorkItemInput{TypeID: "task", Title: name}, "")
		must(t, err)
		return project.ID, task
	}
	sourceProject, source := createTask("上游日期")
	targetProject, target := createTask("下游日期")
	input := planningbiz.UpdateCrossProjectPlanDependencyInput{
		TargetID: "record:" + target.ID, Revision: planActivityRevisionFixture(t, repo, actor, targetProject, target.ID, "record:"+target.ID), Kind: "finish_to_start",
		Predecessor: planning.CrossProjectPlanEndpoint{ProjectID: sourceProject, RootRecordID: source.ID, ActivityID: "record:" + source.ID},
	}
	patch := func(input planningbiz.UpdateCrossProjectPlanDependencyInput) (planningbiz.RecordPlanActivityDependencyResult, error) {
		return repo.Planning.UpdateCrossProjectPlanDependency(ctx, planningActor(actor), targetProject, target.ID, input)
	}
	assertLinked := func(expected bool) {
		t.Helper()
		for _, endpoint := range [][2]string{{targetProject, target.ID}, {sourceProject, source.ID}} {
			page, err := repo.Planning.ListCrossProjectPlanDependencies(ctx, planningActor(actor), endpoint[0], endpoint[1], planningbiz.CrossProjectPlanDependencyQuery{})
			must(t, err)
			if len(page.Items) != 1 || page.Items[0].ScheduleLinked != expected {
				t.Fatalf("expected scheduleLinked=%t for project %s, got %+v", expected, endpoint[0], page.Items)
			}
		}
	}
	changeStatus := func(projectID string, task workitemmodel.Record, status string) (workitemmodel.Record, error) {
		return repo.WorkItems.UpdateRecord(ctx, workItemActor(actor), projectID, task.ID, workitemtx.UpdateRecordTxInput{Revision: task.Revision, Status: &status})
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
