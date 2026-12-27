package planning_test

import (
	"fmt"
	"slices"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	planningbiz "github.com/AsterLabsHQ/aster-server/internal/biz/planning"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestRecordPlanActivityRevisionsBatchLocalTaskPredecessorsOnPostgres(t *testing.T) {
	ctx := t.Context()
	tracer := &pgfixture.QueryTrace{}
	db := pgfixture.OpenWithTracer(t, ctx, tracer)
	repo := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	editor := testworld.Actor{TenantID: admin.TenantID, MemberID: "chen"}
	project := createTaskTemplateProject(t, repo, admin, "Plan revision queries", "")
	config, err := repo.Definition.Config(ctx, definitionActorForTest(admin), project.ID)
	must(t, err)
	_, err = adoptPlanDefinition(ctx, repo, admin, project.ID, config.Revision, configmodel.ProjectDefinition{Types: []configmodel.ProjectWorkItemType{
		{ID: "plan", Key: "plan", Name: "Plan"},
		{ID: "task", Key: "task", Name: "Task", IsTask: true},
		{ID: "private-task", Key: "private-task", Name: "Private task", IsTask: true, Visibility: "participants"},
	}})
	must(t, err)
	_, err = repo.Definition.SetProjectMember(ctx, definitionActorForTest(admin), project.ID, editor.MemberID, "editor")
	must(t, err)

	create := func(typeID, ownerID, title string) string {
		t.Helper()
		record, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(admin), project.ID, workitemmodel.CreateWorkItemInput{TypeID: typeID, OwnerID: ownerID, Title: title}, "")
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
	readPlan := func(actor testworld.Actor, wantPredecessors int) (planningbiz.PlanActivityRevision, int) {
		t.Helper()
		var plan planningbiz.RecordPlan
		statements, err := tracer.Capture(func() error {
			var err error
			plan, err = repo.Planning.RecordPlanWithOptions(ctx, planningActor(actor), project.ID, root, planningbiz.RecordPlanOptions{CriticalPath: true})
			return err
		})
		must(t, err)
		index := slices.IndexFunc(plan.Rows, func(row planningbiz.RecordPlanRow) bool { return row.RecordID == target })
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
	single, err := repo.Planning.RecordPlanActivityRevision(ctx, planningActor(editor), project.ID, root, "record:"+target)
	must(t, err)
	if single.Revision != revision {
		t.Fatal("the plan and single-activity query returned different revisions")
	}
	if after, _ := readPlan(admin, len(peers)+1); after == adminRevision {
		t.Fatal("the administrator's activity revision did not include the new predecessor")
	}
}
