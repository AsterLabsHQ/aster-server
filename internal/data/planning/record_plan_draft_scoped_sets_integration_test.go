package planning_test

import (
	"encoding/json"
	"reflect"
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

func TestPlanDraftHiddenOnlySetsDoNotChangeScopedSaveOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	repo := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	editor := testworld.Actor{TenantID: admin.TenantID, MemberID: "chen"}
	space, err := repo.Definition.CreateSpace(ctx, definitionActorForTest(admin), "草稿可见集合")
	must(t, err)
	definition := projectfixture.NodeFlowDefinition()
	definition.Types = append(definition.Types,
		configmodel.ProjectWorkItemType{ID: "set-task", Key: "set-task", Name: "任务", IsTask: true},
		configmodel.ProjectWorkItemType{ID: "private-set-task", Key: "private-set-task", Name: "受限任务", IsTask: true, Visibility: "participants"},
		configmodel.ProjectWorkItemType{ID: "set-artifact", Key: "set-artifact", Name: "交付件", Visibility: "participants"},
	)
	port := configmodel.ProjectPlanDeliverableRelation{RelationID: "set-artifact-link", Direction: "outbound"}
	definition.Relations = append(definition.Relations, configmodel.Relation{ID: port.RelationID, Name: "交付件", ReverseName: "来源",
		SourceTypeID: "delivery", TargetTypeID: "set-artifact"})
	definition.Workflows[0].NodeFlow.Nodes[0].PlanDeliverables = &configmodel.ProjectPlanDeliverables{Relations: []configmodel.ProjectPlanDeliverableRelation{port}}
	release := publishPlanTemplate(t, repo, admin, space.ID, definition)
	project, err := repo.Definition.CreateProject(ctx, definitionActorForTest(admin), configmodel.CreateProjectInput{Name: "草稿可见集合", SpaceID: space.ID, TemplateID: release.ID, TemplateRevision: release.Revision})
	must(t, err)
	_, err = repo.Definition.SetProjectMember(ctx, definitionActorForTest(admin), project.ID, editor.MemberID, "editor")
	must(t, err)
	create := func(kind, title, owner string, members ...string) workitemmodel.Record {
		t.Helper()
		record, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(admin), project.ID, workitemmodel.CreateWorkItemInput{TypeID: kind, Title: title, OwnerID: owner, AssigneeIDs: members}, "")
		must(t, err)
		return record
	}
	root := create("delivery", "草稿来源", "")
	target := create("set-task", "受影响的任务", root.ID)
	oldTask, liveTask := create("set-task", "原可见前置", root.ID), create("set-task", "新可见前置", root.ID)
	hiddenTask, pendingTask := create("private-set-task", "受限前置", root.ID), create("private-set-task", "待发布受限前置", root.ID)
	oldLink := create("set-artifact", "原可见交付件", "", editor.MemberID)
	liveLink := create("set-artifact", "新可见交付件", "", editor.MemberID)
	hiddenLink, pendingLink := create("set-artifact", "受限交付件", ""), create("set-artifact", "待发布受限交付件", "")

	const finishStart = "finish_to_start"
	currentTask, err := repo.Planning.UpdateRecordPlanTaskDependencies(ctx, planningActor(admin), project.ID, root.ID, target.ID, planningbiz.UpdateRecordPlanTaskDependenciesInput{
		Revision: planActivityRevisionFixture(t, repo, admin, project.ID, root.ID, "record:"+target.ID), Set: []planningbiz.TaskDependency{{PredecessorID: oldTask.ID, Kind: finishStart}, {PredecessorID: hiddenTask.ID, Kind: finishStart}},
	})
	must(t, err)
	relation := func(record workitemmodel.Record) workitemmodel.Link {
		return workitemmodel.Link{RelationID: port.RelationID, SourceID: root.ID, TargetID: record.ID}
	}
	for _, record := range []workitemmodel.Record{oldLink, hiddenLink} {
		_, err := repo.WorkItems.CreateLink(ctx, workItemActor(admin), project.ID, relation(record))
		must(t, err)
	}
	editSets := func(tasks, records []workitemmodel.Record) []planningbiz.RecordPlanDraftEdit {
		dependencies := make([]planningbiz.PlanActivityDependency, 0, len(tasks))
		for _, record := range tasks {
			dependencies = append(dependencies, planningbiz.PlanActivityDependency{PredecessorID: "record:" + record.ID, Kind: finishStart})
		}
		targets := make([]string, 0, len(records))
		for _, record := range records {
			targets = append(targets, record.ID)
		}
		return []planningbiz.RecordPlanDraftEdit{
			{RowID: "record:" + target.ID, Dependencies: &dependencies},
			{RowID: "node:" + root.ID + ":intake", Deliverables: &planningbiz.RecordPlanDraftDeliverables{
				Links: []planningbiz.RecordPlanDraftDeliverableLink{{ProjectPlanDeliverableRelation: port, TargetIDs: targets}},
			}},
		}
	}
	read := func(actor testworld.Actor) planningbiz.RecordPlanDraft {
		t.Helper()
		result, err := repo.Planning.RecordPlanDraft(ctx, planningActor(actor), project.ID, root.ID)
		must(t, err)
		return result
	}
	save := func(actor testworld.Actor, token planningbiz.RecordPlanDraftRevision, edits []planningbiz.RecordPlanDraftEdit) planningbiz.RecordPlanDraft {
		t.Helper()
		result, err := repo.Planning.SaveRecordPlanDraft(ctx, planningActor(actor), project.ID, root.ID, planningbiz.SaveRecordPlanDraftInput{Revision: token, Changes: edits})
		must(t, err)
		return result
	}
	pending := save(admin, read(admin).Revision, editSets([]workitemmodel.Record{oldTask, pendingTask}, []workitemmodel.Record{oldLink, pendingLink}))
	if len(pending.Changes) != 2 || len(read(editor).Changes) != 0 {
		t.Fatalf("draft fixture did not stage just concealed differences for the editor: %+v", pending)
	}

	_, err = repo.Planning.UpdateRecordPlanTaskDependencies(ctx, planningActor(admin), project.ID, root.ID, target.ID, planningbiz.UpdateRecordPlanTaskDependenciesInput{
		Revision: currentTask.ActivityRevision, Set: []planningbiz.TaskDependency{{PredecessorID: liveTask.ID, Kind: finishStart}}, Remove: []string{oldTask.ID},
	})
	must(t, err)
	must(t, repo.WorkItems.DeleteLink(ctx, workItemActor(admin), project.ID, relation(oldLink)))
	_, err = repo.WorkItems.CreateLink(ctx, workItemActor(admin), project.ID, relation(liveLink))
	must(t, err)

	loadRawCells := func(t *testing.T) []byte {
		t.Helper()
		var result []byte
		must(t, db.QueryRowContext(ctx, `SELECT COALESCE(jsonb_agg(cell ORDER BY row_id),'[]'::jsonb) FROM record_plan_draft_cells
			WHERE (tenant_id,project_id,record_id)=($1,$2,$3)`, admin.TenantID, project.ID, root.ID).Scan(&result))
		return result
	}
	hiddenState := loadRawCells(t)
	restore := func(t *testing.T, raw []byte) {
		t.Helper()
		// Toggle only the invisible pending cells. Both observations retain the
		// same live work items, edges, actor, and route scope.
		_, err := db.ExecContext(ctx, `DELETE FROM record_plan_draft_cells WHERE (tenant_id,project_id,record_id)=($1,$2,$3)`,
			admin.TenantID, project.ID, root.ID)
		must(t, err)
		_, err = db.ExecContext(ctx, `INSERT INTO record_plan_draft_cells (tenant_id,project_id,record_id,row_id,cell)
			SELECT $1,$2,$3,cell #>> '{edit,rowId}',cell FROM jsonb_array_elements($4::jsonb) AS cells(cell)`,
			admin.TenantID, project.ID, root.ID, string(raw))
		must(t, err)
	}
	for _, test := range []struct {
		name       string
		task, link workitemmodel.Record
		want       int
		catchUp    bool
	}{
		{name: "submit new live sets", task: liveTask, link: liveLink},
		{name: "stage the previous public sets", task: oldTask, link: oldLink, want: 2},
		{name: "hidden live values catch up with hidden draft", task: liveTask, link: liveLink, catchUp: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			if test.catchUp {
				_, err = repo.Planning.UpdateRecordPlanTaskDependencies(ctx, planningActor(admin), project.ID, root.ID, target.ID, planningbiz.UpdateRecordPlanTaskDependenciesInput{
					Revision: planActivityRevisionFixture(t, repo, admin, project.ID, root.ID, "record:"+target.ID), Set: []planningbiz.TaskDependency{{PredecessorID: pendingTask.ID, Kind: finishStart}}, Remove: []string{hiddenTask.ID},
				})
				must(t, err)
				must(t, repo.WorkItems.DeleteLink(ctx, workItemActor(admin), project.ID, relation(hiddenLink)))
				_, err = repo.WorkItems.CreateLink(ctx, workItemActor(admin), project.ID, relation(pendingLink))
				must(t, err)
			}
			edits := editSets([]workitemmodel.Record{test.task}, []workitemmodel.Record{test.link})
			restore(t, []byte("[]"))
			plain := read(editor)
			plainSaved := save(editor, plain.Revision, edits)
			restore(t, hiddenState)
			mixed := read(editor)
			mixedSaved := save(editor, plain.Revision, edits)
			if !reflect.DeepEqual(plain, mixed) || !reflect.DeepEqual(plainSaved, mixedSaved) || len(plainSaved.Changes) != test.want {
				t.Fatalf("invisible draft changed the scoped result: simple %+v, mixed %+v", plainSaved, mixedSaved)
			}
			var persisted []struct {
				Edit, Base planningbiz.RecordPlanDraftEdit
			}
			must(t, json.Unmarshal(loadRawCells(t), &persisted))
			if len(persisted) != 2 {
				t.Fatalf("expected both private edits to be preserved: %+v", persisted)
			}
			for _, cell := range persisted {
				if cell.Edit.Dependencies != nil && (cell.Base.Dependencies == nil || !slices.ContainsFunc(*cell.Edit.Dependencies, func(edge planningbiz.PlanActivityDependency) bool {
					return edge.PredecessorID == "record:"+pendingTask.ID
				}) || !slices.ContainsFunc(*cell.Base.Dependencies, func(edge planningbiz.PlanActivityDependency) bool {
					return edge.PredecessorID == "record:"+hiddenTask.ID
				})) {
					t.Fatalf("save changed a concealed dependency: %+v", cell)
				}
				if cell.Edit.Deliverables != nil && (cell.Base.Deliverables == nil || len(cell.Edit.Deliverables.Links) != 1 ||
					len(cell.Base.Deliverables.Links) != 1 || !slices.Contains(cell.Edit.Deliverables.Links[0].TargetIDs, pendingLink.ID) ||
					!slices.Contains(cell.Base.Deliverables.Links[0].TargetIDs, hiddenLink.ID)) {
					t.Fatalf("save changed a concealed deliverable link: %+v", cell)
				}
			}
		})
	}
}
