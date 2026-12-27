package planning_test

import (
	"net/http"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	planningbiz "github.com/AsterLabsHQ/aster-server/internal/biz/planning"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestRecordPlanDraftRevisionFencesWorkflowPinOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	repo := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	editor := testworld.Actor{TenantID: admin.TenantID, MemberID: "chen"}
	space, err := repo.Definition.CreateSpace(ctx, definitionActorForTest(admin), "草稿流程绑定")
	must(t, err)
	definition := batchWorkflowMigrationConfiguration()
	release := publishPlanTemplate(t, repo, admin, space.ID, definition)
	project, err := repo.Definition.CreateProject(ctx, definitionActorForTest(admin), configmodel.CreateProjectInput{
		Name: "草稿流程轮次", SpaceID: space.ID, TemplateID: release.ID, TemplateRevision: release.Revision})
	must(t, err)
	_, err = repo.Definition.SetProjectMember(ctx, definitionActorForTest(admin), project.ID, editor.MemberID, "editor")
	must(t, err)
	root, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(admin), project.ID, workitemmodel.CreateWorkItemInput{TypeID: "delivery", Title: "复用节点标识"}, "")
	must(t, err)

	rowID := "node:" + root.ID + ":intake"
	readDraft := func() planningbiz.RecordPlanDraft {
		t.Helper()
		draft, err := repo.Planning.RecordPlanDraft(ctx, planningActor(editor), project.ID, root.ID)
		must(t, err)
		return draft
	}
	save := func(revision planningbiz.RecordPlanDraftRevision, edit planningbiz.RecordPlanDraftEdit) (planningbiz.RecordPlanDraft, error) {
		t.Helper()
		edit.RowID = rowID
		return repo.Planning.SaveRecordPlanDraft(ctx, planningActor(editor), project.ID, root.ID, planningbiz.SaveRecordPlanDraftInput{
			Revision: revision, Changes: []planningbiz.RecordPlanDraftEdit{edit},
		})
	}
	type persistedCell struct {
		workflow string
		revision int64
		epoch    int64
		start    string
	}
	readCells := func() []persistedCell {
		t.Helper()
		rows, err := db.QueryContext(ctx, `SELECT pin->>'id',(pin->>'revision')::bigint,(pin->>'epoch')::bigint,
			cell #>> '{edit,dates,startDate}' FROM record_plan_draft_cells
			WHERE (tenant_id,project_id,record_id,row_id)=($1,$2,$3,$4)
			ORDER BY (pin->>'revision')::bigint,(pin->>'epoch')::bigint`, admin.TenantID, project.ID, root.ID, rowID)
		must(t, err)
		defer rows.Close()
		var cells []persistedCell
		for rows.Next() {
			var cell persistedCell
			must(t, rows.Scan(&cell.workflow, &cell.revision, &cell.epoch, &cell.start))
			cells = append(cells, cell)
		}
		must(t, rows.Err())
		return cells
	}

	emptyOld := readDraft()
	if !emptyOld.CanEdit || len(emptyOld.Changes) != 0 {
		t.Fatalf("expected an editable empty original projection: %+v", emptyOld)
	}
	const oldDate, currentDate = "2027-01-12", "2027-02-02"
	oldEdit := planningbiz.RecordPlanDraftEdit{Dates: &planningbiz.RecordPlanDraftDates{StartDate: oldDate, DueDate: oldDate}}
	stagedOld, err := save(emptyOld.Revision, oldEdit)
	must(t, err)
	oldCells := readCells()
	if len(stagedOld.Changes) != 1 || len(oldCells) != 1 || oldCells[0].workflow != "delivery-flow" || oldCells[0].start != oldDate {
		t.Fatalf("original draft cell was not stored under its workflow pin: %+v", oldCells)
	}

	nextConfig, err := editProjectDefinition(ctx, repo, admin, project.ID, func(definition *configmodel.ProjectDefinition) {
		definition.Workflows[0].NodeFlow.Nodes[0].Name = "新版受理"
	})
	must(t, err)
	if stillPinned := readDraft(); stillPinned.Revision != stagedOld.Revision {
		t.Fatal("publishing configuration changed a record that still uses its original pending node")
	}
	migratePlanDraftRecord(t, repo, admin, project.ID, root, nextConfig.Revision)

	emptyCurrent := readDraft()
	if !emptyCurrent.CanEdit || len(emptyCurrent.Changes) != 0 || emptyCurrent.Revision == emptyOld.Revision {
		t.Fatalf("current empty projection reused the old token or showed old staged changes: %+v", emptyCurrent)
	}
	currentEdit := planningbiz.RecordPlanDraftEdit{Dates: &planningbiz.RecordPlanDraftDates{StartDate: currentDate, DueDate: currentDate}}
	_, err = save(emptyOld.Revision, currentEdit)
	requireDomainError(t, err, http.StatusConflict, "stale_record_plan_draft_revision")
	stagedCurrent, err := save(emptyCurrent.Revision, currentEdit)
	must(t, err)
	if len(stagedCurrent.Changes) != 1 || stagedCurrent.Changes[0].RowID != rowID ||
		stagedCurrent.Changes[0].Dates == nil || stagedCurrent.Changes[0].Dates.StartDate != currentDate {
		t.Fatalf("current revision did not edit the reused node row: %+v", stagedCurrent)
	}
	cells := readCells()
	if len(cells) != 2 || cells[0] != oldCells[0] || cells[1].workflow != cells[0].workflow ||
		cells[1].revision <= cells[0].revision || cells[1].epoch <= cells[0].epoch || cells[1].start != currentDate {
		t.Fatalf("same row ID did not retain independent cells across workflow revisions: %+v", cells)
	}

	reverted, err := save(stagedCurrent.Revision, planningbiz.RecordPlanDraftEdit{Revert: []string{"dates"}})
	must(t, err)
	remaining := readCells()
	if len(reverted.Changes) != 0 || reverted.Revision != emptyCurrent.Revision || len(remaining) != 1 || remaining[0] != oldCells[0] {
		t.Fatalf("scoped revert removed the old node cell or recovered the old token: %+v", remaining)
	}
}

func TestRecordPlanDraftRevisionFencesMilestoneEndpointOnPostgres(t *testing.T) {
	ctx := t.Context()
	repo := projectfixture.New(pgfixture.Open(t, ctx))
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	editor := testworld.Actor{TenantID: admin.TenantID, MemberID: "chen"}
	space, err := repo.Definition.CreateSpace(ctx, definitionActorForTest(admin), "只读里程碑绑定")
	must(t, err)
	definition := batchWorkflowMigrationConfiguration()
	flow := definition.Workflows[0].NodeFlow
	flow.Nodes[0].Restricted = true
	flow.Nodes[1].Milestone = true
	definition.Types = append(definition.Types, configmodel.ProjectWorkItemType{ID: "plan-task", Key: "plan-task", Name: "排期任务", IsTask: true})
	release := publishPlanTemplate(t, repo, admin, space.ID, definition)
	project, err := repo.Definition.CreateProject(ctx, definitionActorForTest(admin), configmodel.CreateProjectInput{
		Name: "里程碑依赖", SpaceID: space.ID, TemplateID: release.ID, TemplateRevision: release.Revision})
	must(t, err)
	_, err = repo.Definition.SetProjectMember(ctx, definitionActorForTest(admin), project.ID, editor.MemberID, "editor")
	must(t, err)
	root, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(admin), project.ID, workitemmodel.CreateWorkItemInput{
		TypeID: "delivery", Title: "里程碑所在计划",
		RoleAssignments: map[string][]string{"lead": {admin.MemberID}, "qa": {admin.MemberID}},
	}, "")
	must(t, err)
	task, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(admin), project.ID, workitemmodel.CreateWorkItemInput{
		TypeID: "plan-task", Title: "可编辑任务", OwnerID: root.ID,
	}, "")
	must(t, err)

	intake, milestone, taskRow := "node:"+root.ID+":intake", "node:"+root.ID+":review", "record:"+task.ID
	plan, err := repo.Planning.RecordPlan(ctx, planningActor(editor), project.ID, root.ID)
	must(t, err)
	flags := make(map[string]bool)
	var nodes int
	for _, row := range plan.Rows {
		if row.Kind == "node" {
			nodes++
		}
		switch row.ID {
		case intake:
			flags[intake] = row.Kind == "node" && !row.IsMilestone && !row.CanEditActivityDependencies
		case milestone:
			flags[milestone] = row.Kind == "node" && row.IsMilestone && row.CanEditActivityDependencies
		case taskRow:
			flags[taskRow] = row.Kind == "task" && row.CanEditTaskDependencies
		}
	}
	if nodes != 2 || !flags[intake] || !flags[milestone] || !flags[taskRow] {
		t.Fatalf("fixture requires one restricted node, one milestone, and one editable task: %+v", plan.Rows)
	}
	readDraft := func() planningbiz.RecordPlanDraft {
		t.Helper()
		draft, err := repo.Planning.RecordPlanDraft(ctx, planningActor(editor), project.ID, root.ID)
		must(t, err)
		return draft
	}
	save := func(revision planningbiz.RecordPlanDraftRevision, edit planningbiz.RecordPlanDraftEdit) (planningbiz.RecordPlanDraft, error) {
		t.Helper()
		return repo.Planning.SaveRecordPlanDraft(ctx, planningActor(editor), project.ID, root.ID, planningbiz.SaveRecordPlanDraftInput{
			Revision: revision, Changes: []planningbiz.RecordPlanDraftEdit{edit},
		})
	}
	emptyOld := readDraft()
	if !emptyOld.CanEdit || len(emptyOld.Changes) != 0 {
		t.Fatalf("expected an editable empty original projection: %+v", emptyOld)
	}
	for _, rowID := range []string{intake, milestone} {
		_, err = save(emptyOld.Revision, planningbiz.RecordPlanDraftEdit{
			RowID: rowID, Dates: &planningbiz.RecordPlanDraftDates{StartDate: "2027-01-12", DueDate: "2027-01-12"},
		})
		requireDomainError(t, err, http.StatusConflict, "record_plan_schedule_incomplete_scope")
	}

	nextConfig, err := editProjectDefinition(ctx, repo, admin, project.ID, func(definition *configmodel.ProjectDefinition) {
		definition.Workflows[0].NodeFlow.Nodes[1].Name = "新版里程碑"
	})
	must(t, err)
	migratePlanDraftRecord(t, repo, admin, project.ID, root, nextConfig.Revision)
	emptyCurrent := readDraft()
	if !emptyCurrent.CanEdit || len(emptyCurrent.Changes) != 0 || emptyCurrent.Revision == emptyOld.Revision {
		t.Fatalf("readable milestone did not fence the editable task draft after migration: %+v", emptyCurrent)
	}
	dependency := planningbiz.PlanActivityDependency{PredecessorID: milestone, Kind: "finish_to_start"}
	edit := planningbiz.RecordPlanDraftEdit{RowID: taskRow, Dependencies: &[]planningbiz.PlanActivityDependency{dependency}}
	_, err = save(emptyOld.Revision, edit)
	requireDomainError(t, err, http.StatusConflict, "stale_record_plan_draft_revision")
	staged, err := save(emptyCurrent.Revision, edit)
	must(t, err)
	if len(staged.Changes) != 1 || staged.Changes[0].RowID != taskRow || staged.Changes[0].Dependencies == nil ||
		len(*staged.Changes[0].Dependencies) != 1 || (*staged.Changes[0].Dependencies)[0] != dependency {
		t.Fatalf("current token did not stage the task's dependency on the readable milestone: %+v", staged)
	}
}

func migratePlanDraftRecord(t *testing.T, repo *projectfixture.World, admin testworld.Actor, projectID string, record workitemmodel.Record, revision int64) {
	t.Helper()
	ctx := t.Context()
	input := workitemmodel.RecordWorkflowMigrationInput{
		ExpectedConfigRevision: revision,
		Records: []workitemmodel.RecordWorkflowMigrationRecordInput{{
			RecordID: record.ID, ExpectedRevision: currentWorkItemRevision(t, repo, admin, projectID, record.ID),
		}},
	}
	preview, err := repo.WorkItems.PreviewRecordWorkflowMigration(ctx, workItemActor(admin), projectID, input)
	must(t, err)
	if !preview.CanApply {
		t.Fatalf("workflow revision fixture cannot migrate: %+v", preview.Items)
	}
	_, err = repo.WorkItems.ApplyRecordWorkflowMigration(ctx, workItemActor(admin), projectID, input, preview.PreviewHash)
	must(t, err)
}
