package store_test

import (
	"testing"

	"ones.local/backend/internal/store"
)

func TestProjectRecyclePreservesNodeStartQueueOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := newDefinitionTestStore(db)
	actor := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	project := createLinkTestProject(t, repo, actor, "项目回收唤醒任务")
	record, err := createRecordForTest(repo, ctx, actor, project.ID, store.CreateRecordInput{TypeID: "bug", Title: "旧唤醒任务"}, "")
	must(t, err)

	// A job can remain after its scheduling dependency is removed. Preserve it
	// while its target project is recycled, then let the worker resolve it.
	var jobID int64
	must(t, db.QueryRowContext(ctx, `INSERT INTO cross_project_node_start_jobs (tenant_id, project_id, record_id)
		VALUES ($1, $2, $3) RETURNING id`, actor.TenantID, project.ID, record.ID).Scan(&jobID))
	parked, err := definitionServiceForTest(repo).DeleteProject(ctx, definitionActorForTest(actor), project.ID, 1)
	must(t, err)
	worked, err := store.PlanningForTest(repo).RunNextCrossProjectNodeStart(ctx)
	must(t, err)
	if worked {
		t.Fatal("worker processed a wakeup for a recycled project")
	}
	var attempts int
	must(t, db.QueryRowContext(ctx, `SELECT attempts FROM cross_project_node_start_jobs WHERE id = $1`, jobID).Scan(&attempts))
	if attempts != 0 {
		t.Fatalf("parking changed the wakeup attempt count: %d", attempts)
	}
	_, err = definitionServiceForTest(repo).RestoreProjectFromRecycleBin(ctx, definitionActorForTest(actor), project.ID, parked.Revision)
	must(t, err)
	setWorkerSpaceRecycled(t, ctx, db, actor, project.SpaceID, true)
	worked, err = store.PlanningForTest(repo).RunNextCrossProjectNodeStart(ctx)
	must(t, err)
	if worked {
		t.Fatal("worker processed a wakeup in a recycled space")
	}
	must(t, db.QueryRowContext(ctx, `SELECT attempts FROM cross_project_node_start_jobs WHERE id = $1`, jobID).Scan(&attempts))
	if attempts != 0 {
		t.Fatalf("space recycling changed the wakeup attempt count: %d", attempts)
	}
	setWorkerSpaceRecycled(t, ctx, db, actor, project.SpaceID, false)
	worked, err = store.PlanningForTest(repo).RunNextCrossProjectNodeStart(ctx)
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
