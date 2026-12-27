package server_test

import (
	"testing"

	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestProjectRecyclePreservesNodeStartQueueOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	world := projectfixture.New(db)
	actor := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	project := createLifecycleLinkProject(t, world, actor, "项目回收唤醒任务")
	record, err := world.WorkItems.CreateWorkItem(ctx, workItemActorForAPITest(t, actor), project.ID, workitemmodel.CreateWorkItemInput{TypeID: "bug", Title: "旧唤醒任务"}, "")
	must(t, err)

	// A job can remain after its scheduling dependency is removed. Preserve it
	// while its target project is recycled, then let the worker resolve it.
	var jobID int64
	must(t, db.QueryRowContext(ctx, `INSERT INTO cross_project_node_start_jobs (tenant_id, project_id, record_id)
		VALUES ($1, $2, $3) RETURNING id`, actor.TenantID, project.ID, record.ID).Scan(&jobID))
	parked, err := world.Definition.DeleteProject(ctx, definitionActorForAPITest(t, actor), project.ID, 1)
	must(t, err)
	worked, err := world.Planning.RunNextCrossProjectNodeStart(ctx)
	must(t, err)
	if worked {
		t.Fatal("worker processed a wakeup for a recycled project")
	}
	var attempts int
	must(t, db.QueryRowContext(ctx, `SELECT attempts FROM cross_project_node_start_jobs WHERE id = $1`, jobID).Scan(&attempts))
	if attempts != 0 {
		t.Fatalf("parking changed the wakeup attempt count: %d", attempts)
	}
	_, err = world.Definition.RestoreProjectFromRecycleBin(ctx, definitionActorForAPITest(t, actor), project.ID, parked.Revision)
	must(t, err)
	setWorkerSpaceRecycled(t, ctx, db, actor, project.SpaceID, true)
	worked, err = world.Planning.RunNextCrossProjectNodeStart(ctx)
	must(t, err)
	if worked {
		t.Fatal("worker processed a wakeup in a recycled space")
	}
	must(t, db.QueryRowContext(ctx, `SELECT attempts FROM cross_project_node_start_jobs WHERE id = $1`, jobID).Scan(&attempts))
	if attempts != 0 {
		t.Fatalf("space recycling changed the wakeup attempt count: %d", attempts)
	}
	setWorkerSpaceRecycled(t, ctx, db, actor, project.SpaceID, false)
	worked, err = world.Planning.RunNextCrossProjectNodeStart(ctx)
	must(t, err)
	if !worked {
		t.Fatal("restore did not make the original wakeup eligible again")
	}
	var exists bool
	must(t, db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM cross_project_node_start_jobs WHERE id = $1)`, jobID).Scan(&exists))
	if exists {
		t.Fatal("worker did not resolve the retained wakeup after restore")
	}
}
