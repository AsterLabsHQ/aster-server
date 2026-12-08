package store_test

import (
	"fmt"
	"slices"
	"testing"

	"ones.local/backend/internal/store"
)

func TestRecordPlanActivityRevisionsBatchLocalTaskPredecessorsOnPostgres(t *testing.T) {
	ctx := t.Context()
	tracer := &authorizationReadTracer{}
	db := openProjectModelTestDBWithTracer(t, ctx, tracer)
	repo := store.New(db)
	admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	editor := store.Principal{TenantID: admin.TenantID, MemberID: "chen"}
	project, err := createProjectInOwnSpace(repo, ctx, admin, store.CreateProjectInput{Name: "Plan revision queries"})
	must(t, err)
	_, err = publishProjectDefinition(ctx, repo, admin, project.ID, store.ProjectDefinition{Types: []store.ProjectWorkItemType{
		{ID: "plan", Key: "plan", Name: "Plan"},
		{ID: "task", Key: "task", Name: "Task", IsTask: true},
		{ID: "private-task", Key: "private-task", Name: "Private task", IsTask: true, Visibility: "participants"},
	}})
	must(t, err)
	_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), project.ID, editor.MemberID, "editor")
	must(t, err)

	create := func(typeID, ownerID, title string) string {
		t.Helper()
		record, err := createRecordForTest(repo, ctx, admin, project.ID, store.CreateRecordInput{TypeID: typeID, OwnerID: ownerID, Title: title}, "")
		must(t, err)
		return record.ID
	}
	root := create("plan", "", "Plan root")
	target := create("task", root, "Dependency target")
	phase := create("task", root, "Visible phase")
	peers := make([]string, 8)
	for i := range peers {
		peers[i] = create("task", phase, fmt.Sprintf("Predecessor %d", i+1))
	}
	hiddenPhase := create("private-task", root, "Hidden phase")
	hiddenPeer := create("task", hiddenPhase, "Predecessor with a hidden ancestor")
	addDependencies := func(peerIDs []string) {
		t.Helper()
		_, err := db.ExecContext(ctx, `INSERT INTO task_dependencies (tenant_id,project_id,task_id,predecessor_id)
			SELECT $1,$2,$3::uuid,peer.id FROM unnest($4::uuid[]) peer(id)`, admin.TenantID, project.ID, target, peerIDs)
		must(t, err)
	}
	readPlan := func(actor store.Principal, wantPredecessors int) (store.PlanActivityRevision, int) {
		t.Helper()
		var plan store.RecordPlan
		statements, err := tracer.capture(func() error {
			var err error
			plan, err = store.PlanningForTest(repo).RecordPlanWithOptions(ctx, actor, project.ID, root, store.RecordPlanOptions{CriticalPath: true})
			return err
		})
		must(t, err)
		index := slices.IndexFunc(plan.Rows, func(row store.RecordPlanRow) bool { return row.RecordID == target })
		if index == -1 {
			t.Fatal("the plan did not return the dependency target")
		}
		row := plan.Rows[index]
		if !row.WorkItemRevision.Valid() || !row.ActivityRevision.Valid() || len(row.TaskDependencies) != wantPredecessors {
			t.Fatalf("dependency target did not return scoped revisions and %d visible predecessors: %+v", wantPredecessors, row)
		}
		return row.ActivityRevision, len(statements)
	}

	addDependencies(peers[:1])
	firstRevision, firstStatements := readPlan(editor, 1)
	addDependencies(peers[1:])
	revision, statements := readPlan(editor, len(peers))
	if firstRevision == revision {
		t.Fatal("adding visible predecessors did not change the activity revision")
	}
	if firstStatements == 0 || statements != firstStatements {
		t.Errorf("reading one predecessor issued %d SQL statements, reading %d issued %d", firstStatements, len(peers), statements)
	}
	t.Logf("plan statements for one and %d predecessors: %d and %d", len(peers), firstStatements, statements)
	adminRevision, _ := readPlan(admin, len(peers))
	addDependencies([]string{hiddenPeer})
	if after, _ := readPlan(editor, len(peers)); after != revision {
		t.Fatal("a predecessor with an invisible ancestor changed the activity revision")
	}
	single, err := store.PlanningForTest(repo).RecordPlanActivityRevision(ctx, editor, project.ID, root, "record:"+target)
	must(t, err)
	if single.Revision != revision {
		t.Fatal("the plan and single-activity query returned different revisions")
	}
	if after, _ := readPlan(admin, len(peers)+1); after == adminRevision {
		t.Fatal("the administrator's activity revision did not include the new predecessor")
	}
}
