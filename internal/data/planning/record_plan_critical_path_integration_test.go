package planning_test

import (
	"errors"
	"net/http"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	planningbiz "github.com/AsterLabsHQ/aster-server/internal/biz/planning"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/planning"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestRecordPlanCriticalPathOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	repo := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID, RequestID: "cp-admin"}
	editor := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: "chen", RequestID: "cp-editor"}

	space, err := repo.Definition.CreateSpace(ctx, definitionActorForTest(admin), "关键路径空间")
	must(t, err)
	config := projectfixture.NodeFlowDefinition()
	config.Types = append(config.Types,
		configmodel.ProjectWorkItemType{ID: "open-task", Key: "open-task", Name: "公开任务", IsTask: true},
		configmodel.ProjectWorkItemType{ID: "secret-task", Key: "secret-task", Name: "受限任务", IsTask: true, Visibility: "participants"},
	)
	release := publishPlanTemplate(t, repo, admin, space.ID, config)
	projectA, err := repo.Definition.CreateProject(ctx, definitionActorForTest(admin), configmodel.CreateProjectInput{
		Name: "主计划项目", SpaceID: space.ID, TemplateID: release.ID, TemplateRevision: release.Revision})
	must(t, err)
	projectB, err := repo.Definition.CreateProject(ctx, definitionActorForTest(admin), configmodel.CreateProjectInput{
		Name: "外依赖项目", SpaceID: space.ID, TemplateID: release.ID, TemplateRevision: release.Revision})
	must(t, err)
	_, err = repo.Definition.SetProjectMember(ctx, definitionActorForTest(admin), projectA.ID, editor.MemberID, "editor")
	must(t, err)
	// Intentionally do NOT add editor to projectB yet, to test inaccessible cross-project peer!

	root, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(admin), projectA.ID, workitemmodel.CreateWorkItemInput{
		TypeID: "delivery", Title: "主需求",
	}, "")
	must(t, err)
	// Critical chain: t1 (06-01..06-02) -FS-> t2 (06-03..06-05)
	// Non-critical chain: t3 (06-01..06-01) -FF-> t4 (06-02..06-03)
	// Unscheduled: tUnsched
	// Hidden restricted task (only admin sees it): tSecret (06-01..06-12 -> much later end date!)
	t1, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(admin), projectA.ID, workitemmodel.CreateWorkItemInput{
		TypeID: "open-task", OwnerID: root.ID, Title: "关键一", Schedule: &workitemmodel.Schedule{StartDate: "2026-06-01", DueDate: "2026-06-02"},
	}, "")
	must(t, err)
	t2, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(admin), projectA.ID, workitemmodel.CreateWorkItemInput{
		TypeID: "open-task", OwnerID: root.ID, Title: "关键二", Schedule: &workitemmodel.Schedule{StartDate: "2026-06-03", DueDate: "2026-06-05"},
	}, "")
	must(t, err)
	t3, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(admin), projectA.ID, workitemmodel.CreateWorkItemInput{
		TypeID: "open-task", OwnerID: root.ID, Title: "支线一", Schedule: &workitemmodel.Schedule{StartDate: "2026-06-01", DueDate: "2026-06-01"},
	}, "")
	must(t, err)
	t4, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(admin), projectA.ID, workitemmodel.CreateWorkItemInput{
		TypeID: "open-task", OwnerID: root.ID, Title: "支线二", Schedule: &workitemmodel.Schedule{StartDate: "2026-06-02", DueDate: "2026-06-03"},
	}, "")
	must(t, err)
	tUnsched, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(admin), projectA.ID, workitemmodel.CreateWorkItemInput{
		TypeID: "open-task", OwnerID: root.ID, Title: "未排期任务",
	}, "")
	must(t, err)
	tSecret, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(admin), projectA.ID, workitemmodel.CreateWorkItemInput{
		TypeID: "secret-task", OwnerID: root.ID, Title: "机密任务", Schedule: &workitemmodel.Schedule{StartDate: "2026-06-01", DueDate: "2026-06-12"},
	}, "")
	must(t, err)

	_, err = repo.Planning.UpdateRecordPlanTaskDependencies(ctx, planningActor(admin), projectA.ID, root.ID, t2.ID, planningbiz.UpdateRecordPlanTaskDependenciesInput{
		Revision: planActivityRevisionFixture(t, repo, admin, projectA.ID, root.ID, "record:"+t2.ID),
		Set:      []planningbiz.TaskDependency{{PredecessorID: t1.ID, Kind: "finish_to_start"}},
	})
	must(t, err)
	_, err = repo.Planning.UpdateRecordPlanTaskDependencies(ctx, planningActor(admin), projectA.ID, root.ID, t4.ID, planningbiz.UpdateRecordPlanTaskDependenciesInput{
		Revision: planActivityRevisionFixture(t, repo, admin, projectA.ID, root.ID, "record:"+t4.ID),
		Set:      []planningbiz.TaskDependency{{PredecessorID: t3.ID, Kind: "finish_to_finish"}},
	})
	must(t, err)
	// Also link tSecret -> t2 so we verify hidden predecessor does NOT leak into editor's float!
	_, err = repo.Planning.UpdateRecordPlanTaskDependencies(ctx, planningActor(admin), projectA.ID, root.ID, t2.ID, planningbiz.UpdateRecordPlanTaskDependenciesInput{
		Revision: planActivityRevisionFixture(t, repo, admin, projectA.ID, root.ID, "record:"+t2.ID),
		Set:      []planningbiz.TaskDependency{{PredecessorID: tSecret.ID, Kind: "finish_to_start"}},
	})
	must(t, err)

	// Default RecordPlan does NOT compute criticalPath.
	plain, err := repo.Planning.RecordPlan(ctx, planningActor(admin), projectA.ID, root.ID)
	must(t, err)
	if plain.CriticalPath != nil {
		t.Fatalf("default RecordPlan should omit criticalPath, got %+v", plain.CriticalPath)
	}

	// Editor cannot see tSecret: partial=true, projectEndDate=2026-06-05 (NOT 2026-06-12!), t1->t2 float=0.
	editorPlan, err := repo.Planning.RecordPlanWithOptions(ctx, planningActor(editor), projectA.ID, root.ID, planningbiz.RecordPlanOptions{CriticalPath: true})
	must(t, err)
	if editorPlan.CriticalPath == nil || !editorPlan.CriticalPath.Partial {
		t.Fatalf("editor criticalPath must be partial due to hidden task: %+v", editorPlan.CriticalPath)
	}
	if editorPlan.CriticalPath.ProjectEndDate != "2026-06-05" {
		t.Fatalf("hidden task leaked into editor projectEndDate: got %q, want 2026-06-05", editorPlan.CriticalPath.ProjectEndDate)
	}
	editorRows := map[string]planningbiz.RecordPlanRow{}
	for _, row := range editorPlan.Rows {
		editorRows[row.ID] = row
	}
	if cp := editorRows["record:"+t1.ID].CriticalPath; cp == nil || !cp.Critical || *cp.TotalFloatWorkdays != 0 {
		t.Fatalf("expected t1 critical with 0 float for editor, got %+v", cp)
	}
	if cp := editorRows["record:"+t2.ID].CriticalPath; cp == nil || !cp.Critical || *cp.TotalFloatWorkdays != 0 {
		t.Fatalf("expected t2 critical with 0 float for editor, got %+v", cp)
	}
	if cp := editorRows["record:"+t4.ID].CriticalPath; cp == nil || cp.Critical || *cp.TotalFloatWorkdays != 2 {
		t.Fatalf("expected t4 non-critical with 2 float for editor, got %+v", cp)
	}
	if cp := editorRows["record:"+tUnsched.ID].CriticalPath; cp == nil || !cp.Skipped || cp.Critical {
		t.Fatalf("expected unscheduled task skipped, got %+v", cp)
	}

	// Now add a cross-project predecessor in projectB (ends 2026-06-04) -> FS -> t4 (2026-06-02..2026-06-03).
	peerRoot, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(admin), projectB.ID, workitemmodel.CreateWorkItemInput{
		TypeID: "delivery", Title: "外部主需求",
	}, "")
	must(t, err)
	peerTask, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(admin), projectB.ID, workitemmodel.CreateWorkItemInput{
		TypeID: "open-task", OwnerID: peerRoot.ID, Title: "外部前置任务", Schedule: &workitemmodel.Schedule{StartDate: "2026-06-01", DueDate: "2026-06-04"},
	}, "")
	must(t, err)
	linked := true
	_, err = repo.Planning.UpdateCrossProjectPlanDependency(ctx, planningActor(admin), projectA.ID, root.ID, planningbiz.UpdateCrossProjectPlanDependencyInput{
		Revision: planActivityRevisionFixture(t, repo, admin, projectA.ID, root.ID, "record:"+t4.ID),
		TargetID: "record:" + t4.ID,
		Predecessor: planning.CrossProjectPlanEndpoint{
			ProjectID: projectB.ID, RootRecordID: peerRoot.ID, ActivityID: "record:" + peerTask.ID,
		},
		Kind:           "finish_to_start",
		ScheduleLinked: &linked,
	})
	must(t, err)

	// Remove tSecret dependency from t2, then delete tSecret so we can isolate cross-project partial vs visible behavior.
	_, err = repo.Planning.UpdateRecordPlanTaskDependencies(ctx, planningActor(admin), projectA.ID, root.ID, t2.ID, planningbiz.UpdateRecordPlanTaskDependenciesInput{
		Revision: planActivityRevisionFixture(t, repo, admin, projectA.ID, root.ID, "record:"+t2.ID),
		Remove:   []string{tSecret.ID},
	})
	must(t, err)
	must(t, repo.WorkItems.DeleteRecord(ctx, workItemActor(admin), projectA.ID, tSecret.ID, lifecycleFixtureRevision(t, repo, admin, projectA.ID, tSecret.ID)))

	// Editor still cannot access projectB -> peer ignored, partial=true, t4 still has float=2.
	editorNoPeer, err := repo.Planning.RecordPlanWithOptions(ctx, planningActor(editor), projectA.ID, root.ID, planningbiz.RecordPlanOptions{CriticalPath: true})
	must(t, err)
	if !editorNoPeer.CriticalPath.Partial {
		t.Fatalf("expected partial=true when cross-project peer is inaccessible: %+v", editorNoPeer.CriticalPath)
	}

	// Grant editor read access to projectB -> peer participates as fixed constraint (ends 06-04, FS -> t4 pushed to 06-05..06-08 -> negative float -1 -> critical!), peer itself NOT in rows!
	// Because partial follows the permission-filtered convention (not hidden-row existence), non-admin editor still sees partial=true while admin sees partial=false.
	_, err = repo.Definition.SetProjectMember(ctx, definitionActorForTest(admin), projectB.ID, editor.MemberID, "viewer")
	must(t, err)
	editorWithPeer, err := repo.Planning.RecordPlanWithOptions(ctx, planningActor(editor), projectA.ID, root.ID, planningbiz.RecordPlanOptions{CriticalPath: true})
	must(t, err)
	if !editorWithPeer.CriticalPath.Partial {
		t.Fatalf("expected partial=true for permission-filtered non-admin reader even with no hidden rows: %+v", editorWithPeer.CriticalPath)
	}
	adminWithPeer, err := repo.Planning.RecordPlanWithOptions(ctx, planningActor(admin), projectA.ID, root.ID, planningbiz.RecordPlanOptions{CriticalPath: true})
	must(t, err)
	if adminWithPeer.CriticalPath.Partial {
		t.Fatalf("expected partial=false for project admin with full access to both projects: %+v", adminWithPeer.CriticalPath)
	}
	for _, row := range editorWithPeer.Rows {
		if row.ID == "record:"+peerTask.ID {
			t.Fatalf("cross-project peer must not appear in local plan rows")
		}
		if row.ID == "record:"+t4.ID {
			if row.CriticalPath == nil || !row.CriticalPath.Critical || *row.CriticalPath.TotalFloatWorkdays != -1 {
				t.Fatalf("expected visible cross-project peer to push t4 to critical (-1 float), got %+v", row.CriticalPath)
			}
		}
	}

	// Verify 409 plan_dependency_cycle if a cycle exists in DB (insert direct edge t2 -> t1).
	_, err = db.ExecContext(ctx, `INSERT INTO task_dependencies (tenant_id, project_id, task_id, predecessor_id, kind, schedule_linked)
		VALUES ($1, $2, $3, $4, 'finish_to_start', true)`, admin.TenantID, projectA.ID, t1.ID, t2.ID)
	must(t, err)
	_, err = repo.Planning.RecordPlanWithOptions(ctx, planningActor(editor), projectA.ID, root.ID, planningbiz.RecordPlanOptions{CriticalPath: true})
	var domain *errs.Error
	if !errors.As(err, &domain) || domain.Status != http.StatusConflict || domain.Code != "plan_dependency_cycle" {
		t.Fatalf("expected 409 plan_dependency_cycle, got %v", err)
	}
}
