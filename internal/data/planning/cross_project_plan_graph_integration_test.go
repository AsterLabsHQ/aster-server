package planning_test

import (
	"context"
	"net/http"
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

func TestCrossProjectPlanDependencyCyclesOnPostgres(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 25*time.Second)
	defer cancel()
	db := pgfixture.Open(t, ctx)
	repo := projectfixture.New(db)
	actor := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	const kind = "finish_to_start"
	newProject := func(name string) string {
		t.Helper()
		space, err := repo.Definition.CreateSpace(ctx, definitionActorForTest(actor), name)
		must(t, err)
		project, err := repo.Definition.CreateProject(ctx, definitionActorForTest(actor), configmodel.CreateProjectInput{Name: name, SpaceID: space.ID, TemplateID: "software"})
		must(t, err)
		return project.ID
	}
	create := func(projectID, typ, ownerID, title string) workitemmodel.Record {
		t.Helper()
		record, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(actor), projectID, workitemmodel.CreateWorkItemInput{TypeID: typ, OwnerID: ownerID, Title: title}, "")
		must(t, err)
		return record
	}
	type endpoint struct {
		projectID string
		rootID    string
		task      workitemmodel.Record
	}
	standalone := func(projectID, title string) endpoint {
		task := create(projectID, "task", "", title)
		return endpoint{projectID, task.ID, task}
	}
	child := func(projectID, rootID, title string) endpoint {
		return endpoint{projectID, rootID, create(projectID, "task", rootID, title)}
	}
	cross := func(predecessor, target endpoint) error {
		_, err := repo.Planning.UpdateCrossProjectPlanDependency(ctx, planningActor(actor), target.projectID, target.rootID,
			planningbiz.UpdateCrossProjectPlanDependencyInput{
				TargetID: "record:" + target.task.ID,
				Revision: planActivityRevisionFixture(t, repo, actor, target.projectID, target.rootID, "record:"+target.task.ID),
				Kind:     kind,
				Predecessor: planning.CrossProjectPlanEndpoint{
					ProjectID: predecessor.projectID, RootRecordID: predecessor.rootID, ActivityID: "record:" + predecessor.task.ID,
				},
			})
		return err
	}
	local := func(predecessor, target endpoint) error {
		_, err := repo.Planning.UpdateRecordPlanTaskDependencies(ctx, planningActor(actor), target.projectID, target.rootID, target.task.ID,
			planningbiz.UpdateRecordPlanTaskDependenciesInput{
				Revision: planActivityRevisionFixture(t, repo, actor, target.projectID, target.rootID, "record:"+target.task.ID),
				Set:      []planningbiz.TaskDependency{{PredecessorID: predecessor.task.ID, Kind: kind}},
			})
		return err
	}
	expectConcurrentCycle := func(first, second func() error, code string) {
		t.Helper()
		// Both writers must reach the graph lock while holding disjoint project
		// locks. Without this barrier, a serial execution can mask a race.
		barrier, err := db.BeginTx(ctx, nil)
		must(t, err)
		defer barrier.Rollback()
		_, err = barrier.ExecContext(ctx, `SELECT pg_advisory_xact_lock(20261126, hashtext($1))`, actor.TenantID)
		must(t, err)
		results := make(chan error, 2)
		go func() { results <- first() }()
		go func() { results <- second() }()
		ticker := time.NewTicker(20 * time.Millisecond)
		defer ticker.Stop()
		rendezvous, stop := context.WithTimeout(ctx, 8*time.Second)
		defer stop()
		for {
			var waits int
			must(t, db.QueryRowContext(rendezvous, `SELECT count(*) FROM pg_locks
				WHERE locktype = 'advisory' AND NOT granted AND classid::bigint = 20261126 AND objsubid = 2
				AND objid::bigint = (hashtext($1)::bigint & 4294967295)
				AND database = (SELECT oid FROM pg_database WHERE datname = current_database())`, actor.TenantID).Scan(&waits))
			if waits >= 2 {
				break
			}
			select {
			case err := <-results:
				t.Fatalf("writer returned before acquiring the tenant graph lock: %v", err)
			case <-rendezvous.Done():
				t.Fatal("both disjoint writers did not reach the tenant graph lock")
			case <-ticker.C:
			}
		}
		must(t, barrier.Rollback())

		resultA, resultB := <-results, <-results
		if (resultA == nil) == (resultB == nil) {
			t.Fatalf("exactly one concurrent edge must commit: %v, %v", resultA, resultB)
		}
		if resultA == nil {
			resultA = resultB
		}
		requireDomainError(t, resultA, http.StatusConflict, code)
	}

	projectA, projectB := newProject("跨项目计划图 A"), newProject("跨项目计划图 B")
	projectC, projectD := newProject("跨项目计划图 C"), newProject("跨项目计划图 D")
	a, b := standalone(projectA, "A"), standalone(projectB, "B")
	c, d := standalone(projectC, "C"), standalone(projectD, "D")
	must(t, cross(a, b))
	must(t, cross(c, d))
	expectConcurrentCycle(func() error { return cross(b, c) }, func() error { return cross(d, a) },
		"cross_project_plan_dependency_cycle")

	rootA := create(projectA, "requirement", "", "计划 A")
	rootB := create(projectB, "requirement", "", "计划 B")
	a1, a2 := child(projectA, rootA.ID, "A1"), child(projectA, rootA.ID, "A2")
	b1, b2 := child(projectB, rootB.ID, "B1"), child(projectB, rootB.ID, "B2")
	must(t, cross(a1, b2))
	must(t, cross(b1, a2))
	expectConcurrentCycle(func() error { return local(a2, a1) }, func() error { return local(b2, b1) }, "task_dependency_cycle")
}
