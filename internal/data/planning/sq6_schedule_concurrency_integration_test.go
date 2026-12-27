package planning_test

import (
	"context"
	"database/sql"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	planningbiz "github.com/AsterLabsHQ/aster-server/internal/biz/planning"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/planning"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestSQ6CrossProjectSchedulesLockOnlyOrderedPlanRecordsOnPostgres(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	db := pgfixture.Open(t, ctx)
	world := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	actor := planningActor(admin)
	space, err := world.Definition.CreateSpace(ctx, definitionActorForTest(admin), "Concurrent schedules")
	must(t, err)
	config := configmodel.ProjectDefinition{Types: []configmodel.ProjectWorkItemType{{ID: "task", Key: "task", Name: "Task", IsTask: true}}}
	release := publishPlanTemplate(t, world, admin, space.ID, config)
	newProject := func(name string) string {
		t.Helper()
		project, err := world.Definition.CreateProject(ctx, definitionActorForTest(admin), configmodel.CreateProjectInput{
			Name: name, SpaceID: space.ID, TemplateID: release.ID, TemplateRevision: release.Revision,
		})
		must(t, err)
		return project.ID
	}
	projects := []string{newProject("First project"), newProject("Second project")}
	slices.Sort(projects)
	newRef := func(projectID, title string) planning.CrossProjectPlanReference {
		t.Helper()
		item, err := world.WorkItems.CreateWorkItem(ctx, workItemActor(admin), projectID, workitemmodel.CreateWorkItemInput{
			TypeID: "task", Title: title,
		}, "")
		must(t, err)
		return planning.CrossProjectPlanReference{ProjectID: projectID, RecordID: item.ID}
	}
	low, high := newRef(projects[0], "Low held scope"), newRef(projects[1], "High held scope")
	peerA, peerB := newRef(projects[0], "First independent plan"), newRef(projects[1], "Second independent plan")
	endpoint := func(ref planning.CrossProjectPlanReference) planning.CrossProjectPlanEndpoint {
		return planning.CrossProjectPlanEndpoint{ProjectID: ref.ProjectID, RootRecordID: ref.RecordID, ActivityID: "record:" + ref.RecordID}
	}
	link := func(from, to planning.CrossProjectPlanReference) {
		t.Helper()
		linked := true
		target := endpoint(to)
		_, err := world.Planning.UpdateCrossProjectPlanDependency(ctx, actor, to.ProjectID, to.RecordID, planningbiz.UpdateCrossProjectPlanDependencyInput{
			TargetID: target.ActivityID, Revision: planActivityRevisionFixture(t, world, admin, to.ProjectID, to.RecordID, target.ActivityID),
			Predecessor: endpoint(from), Kind: "finish_to_start", ScheduleLinked: &linked,
		})
		must(t, err)
	}
	link(low, high)
	link(peerA, peerB)
	makeApply := func(refs ...planning.CrossProjectPlanReference) planningbiz.ApplyCrossProjectPlanScheduleInput {
		t.Helper()
		request := planningbiz.CrossProjectPlanScheduleInput{Plans: refs, Direction: "forward", AnchorDate: "2026-12-07"}
		for _, ref := range refs {
			request.Durations = append(request.Durations, planning.CrossProjectPlanScheduleDuration{CrossProjectPlanEndpoint: endpoint(ref), Workdays: 1})
		}
		preview, err := world.Planning.PreviewCrossProjectPlanSchedule(ctx, actor, request)
		must(t, err)
		return planningbiz.ApplyCrossProjectPlanScheduleInput{CrossProjectPlanScheduleInput: request, PreviewHash: preview.PreviewHash}
	}
	reversed := makeApply(high, low)
	forward := makeApply(low, high)
	independent := makeApply(peerA, peerB)
	if reversed.PreviewHash != forward.PreviewHash {
		t.Fatal("changing plan order changed the preview hash")
	}

	barrier, err := db.BeginTx(ctx, nil)
	must(t, err)
	defer barrier.Rollback()
	var blocker int
	must(t, barrier.QueryRowContext(ctx, `SELECT pg_backend_pid() FROM records
		WHERE (tenant_id,project_id,id)=($1,$2,$3) FOR NO KEY UPDATE`,
		admin.TenantID, high.ProjectID, high.RecordID).Scan(&blocker))
	type result struct {
		applied planningbiz.CrossProjectPlanScheduleApplyResult
		err     error
	}
	start := func(input planningbiz.ApplyCrossProjectPlanScheduleInput) <-chan result {
		done := make(chan result, 1)
		go func() {
			applied, err := world.PlanSchedule.ApplyCrossProjectPlanSchedule(ctx, actor, input)
			done <- result{applied: applied, err: err}
		}()
		return done
	}
	reverseDone := start(reversed)
	firstPID := awaitScheduleBlocker(t, ctx, db, blocker)
	forwardDone := start(forward)
	awaitScheduleBlocker(t, ctx, db, firstPID)

	// Both blocked applications refer to the same two projects. A command
	// targeting different plans in those projects must still commit.
	peerCtx, stopPeer := context.WithTimeout(ctx, 4*time.Second)
	defer stopPeer()
	peerResult, err := world.PlanSchedule.ApplyCrossProjectPlanSchedule(peerCtx, actor, independent)
	must(t, err)
	if peerResult.ChangedCount != 2 || peerResult.ApplicationID == "" {
		t.Fatalf("independent schedules did not both commit: %+v", peerResult)
	}

	must(t, barrier.Commit())
	winner, stale := <-reverseDone, <-forwardDone
	must(t, winner.err)
	if winner.applied.ChangedCount != 2 || winner.applied.ApplicationID == "" {
		t.Fatalf("expected a single application of both original plans: %+v", winner.applied)
	}
	requireDomainError(t, stale.err, http.StatusConflict, "stale_cross_project_plan_schedule_preview")
	for _, ref := range []planning.CrossProjectPlanReference{low, high, peerA, peerB} {
		item, err := world.WorkItems.Record(ctx, workItemActor(admin), ref.ProjectID, ref.RecordID)
		must(t, err)
		expected := "2026-12-07"
		if ref.ProjectID == projects[1] {
			expected = "2026-12-08"
		}
		if item.Schedule == nil || item.Schedule.StartDate != expected {
			t.Fatalf("incorrect schedule for %s: %+v", ref.RecordID, item.Schedule)
		}
	}
}

func awaitScheduleBlocker(t *testing.T, ctx context.Context, db *sql.DB, blocker int) int {
	t.Helper()
	wait, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	ticker := time.NewTicker(15 * time.Millisecond)
	defer ticker.Stop()
	for {
		var pid int
		err := db.QueryRowContext(wait, `SELECT pid FROM pg_stat_activity
			WHERE datname=current_database() AND $1::int=ANY(pg_blocking_pids(pid))
			ORDER BY pid LIMIT 1`, blocker).Scan(&pid)
		if err != sql.ErrNoRows {
			must(t, err)
			return pid
		}
		select {
		case <-wait.Done():
			t.Fatalf("schedule writer did not wait behind backend %d", blocker)
		case <-ticker.C:
		}
	}
}
