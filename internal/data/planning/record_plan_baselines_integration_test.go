package planning_test

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	planningbiz "github.com/AsterLabsHQ/aster-server/internal/biz/planning"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestRecordPlanBaselineConfigAndLifecycleOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	repo := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID, RequestID: "baseline-admin"}
	roleEditor := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: "chen", RequestID: "baseline-role"}
	viewer := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: "lin", RequestID: "baseline-viewer"}

	space, err := repo.Definition.CreateSpace(ctx, definitionActorForTest(admin), "基线配置空间")
	must(t, err)
	config := projectfixture.NodeFlowDefinition()
	// Add a baseline editor role and bind it to delivery.
	config.Roles = append(config.Roles, configmodel.ProjectRoleDefinition{ID: "pm", Key: "pm", Name: "项目经理"})
	config.Types[0].RoleIDs = append(config.Types[0].RoleIDs, "pm")
	config.Types[0].Baseline = &configmodel.ProjectWorkItemBaselinePolicy{Enabled: true, EditorRoleIDs: []string{"pm"}}
	config.Types = append(config.Types,
		configmodel.ProjectWorkItemType{ID: "disabled-item", Key: "disabled-item", Name: "未启用基线需求"},
		configmodel.ProjectWorkItemType{ID: "open-task", Key: "open-task", Name: "公开任务", IsTask: true},
		configmodel.ProjectWorkItemType{ID: "secret-task", Key: "secret-task", Name: "受限任务", IsTask: true, Visibility: "participants"},
	)

	// Invalid unbound role in baseline.editorRoleIds must fail validation.
	badConfig := config
	badTypes := append([]configmodel.ProjectWorkItemType(nil), config.Types...)
	badTypes[0].Baseline = &configmodel.ProjectWorkItemBaselinePolicy{Enabled: true, EditorRoleIDs: []string{"nonexistent-role"}}
	badConfig.Types = badTypes
	badProject, err := repo.Definition.CreateProject(ctx, definitionActorForTest(admin), configmodel.CreateProjectInput{Name: "校验失败项目", SpaceID: space.ID})
	must(t, err)
	badProjCfg, err := repo.Definition.Config(ctx, definitionActorForTest(admin), badProject.ID)
	must(t, err)
	badDraft, err := repo.Definition.SaveProjectDefinitionDraft(ctx, definitionActorForTest(admin), badProject.ID, configmodel.SaveProjectDefinitionDraftInput{
		BaseProjectRevision: badProjCfg.Revision, Revision: 0, Configuration: badConfig,
	})
	must(t, err)
	_, err = repo.Definition.PublishProjectDefinitionDraft(ctx, definitionActorForTest(admin), badProject.ID, configmodel.PublishProjectDefinitionDraftInput{
		BaseProjectRevision: badProjCfg.Revision, Revision: badDraft.Revision,
	})
	requireDomainError(t, err, http.StatusBadRequest, "invalid_baseline_policy_roles")

	release := publishPlanTemplate(t, repo, admin, space.ID, config)
	project, err := repo.Definition.CreateProject(ctx, definitionActorForTest(admin), configmodel.CreateProjectInput{
		Name: "基线管理项目", SpaceID: space.ID, TemplateID: release.ID, TemplateRevision: release.Revision})
	must(t, err)
	_, err = repo.Definition.SetProjectMember(ctx, definitionActorForTest(admin), project.ID, roleEditor.MemberID, "editor")
	must(t, err)
	_, err = repo.Definition.SetProjectMember(ctx, definitionActorForTest(admin), project.ID, viewer.MemberID, "viewer")
	must(t, err)

	// Verify template import rewrites baseline.editorRoleIds when role is renamed.
	captured, err := projectfixture.CaptureTemplate(ctx, repo.Definition, definitionActorForTest(admin), configmodel.CreateTemplateInput{
		ProjectID: project.ID, Name: "基线模板",
	})
	must(t, err)
	targetDraft, err := repo.Definition.CreateTemplate(ctx, definitionActorForTest(admin), configmodel.CreateTemplateInput{
		SpaceID: space.ID, Name: "导入目标模板", DraftOnly: true,
	})
	must(t, err)
	importInput := configmodel.ProjectTemplateImportInput{
		SourceTemplateID:       captured.ID,
		SourceTemplateRevision: captured.Revision,
		ExpectedDraftRevision:  1,
		Selections: []configmodel.ProjectTemplateImportReference{
			{Kind: "type", ID: "delivery"},
		},
		Renames: []configmodel.ProjectTemplateImportRename{
			{
				ProjectTemplateImportReference: configmodel.ProjectTemplateImportReference{Kind: "role", ID: "pm"},
				TargetKey:                      "plan_pm",
				TargetName:                     "计划经理",
			},
		},
	}
	previewImport, err := repo.Definition.PreviewProjectTemplateImport(ctx, definitionActorForTest(admin), targetDraft.ID, importInput)
	must(t, err)
	var remappedRoleID string
	for _, item := range previewImport.Items {
		if item.Kind == "role" && item.ID == "pm" {
			remappedRoleID = item.TargetID
		}
	}
	imported, err := repo.Definition.ImportProjectTemplate(ctx, definitionActorForTest(admin), targetDraft.ID, importInput, previewImport.PreviewHash)
	must(t, err)
	var importedDelivery *configmodel.ProjectWorkItemType
	for i := range imported.Definition.Types {
		if imported.Definition.Types[i].ID == "delivery" {
			importedDelivery = &imported.Definition.Types[i]
		}
	}
	if importedDelivery == nil || importedDelivery.Baseline == nil || !importedDelivery.Baseline.Enabled ||
		len(importedDelivery.Baseline.EditorRoleIDs) != 1 || importedDelivery.Baseline.EditorRoleIDs[0] != remappedRoleID {
		t.Fatalf("template import did not rewrite baseline editorRoleIds (want %q): %+v", remappedRoleID, importedDelivery)
	}

	// Disabled type rejects baseline creation.
	disabledRec, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(admin), project.ID, workitemmodel.CreateWorkItemInput{
		TypeID: "disabled-item", Title: "普通需求",
	}, "")
	must(t, err)
	_, err = repo.Planning.CreateRecordPlanBaseline(ctx, planningActor(admin), project.ID, disabledRec.ID, planningbiz.CreateRecordPlanBaselineInput{Name: "V1"})
	requireDomainError(t, err, http.StatusConflict, "plan_baseline_disabled")

	// Create enabled record with public task + restricted task.
	root, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(admin), project.ID, workitemmodel.CreateWorkItemInput{
		TypeID:          "delivery",
		Title:           "核心计划需求",
		RoleAssignments: map[string][]string{"pm": {roleEditor.MemberID}},
	}, "")
	must(t, err)
	openTask, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(admin), project.ID, workitemmodel.CreateWorkItemInput{
		TypeID: "open-task", OwnerID: root.ID, Title: "原始任务标题",
		Schedule: &workitemmodel.Schedule{StartDate: "2026-06-01", DueDate: "2026-06-03"},
	}, "")
	must(t, err)
	secretTask, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(admin), project.ID, workitemmodel.CreateWorkItemInput{
		TypeID: "secret-task", OwnerID: root.ID, Title: "绝密任务标题",
		Schedule: &workitemmodel.Schedule{StartDate: "2026-06-02", DueDate: "2026-06-04"},
	}, "")
	must(t, err)

	// Viewer cannot create baseline; roleEditor (holds pm) and admin CAN.
	_, err = repo.Planning.CreateRecordPlanBaseline(ctx, planningActor(viewer), project.ID, root.ID, planningbiz.CreateRecordPlanBaselineInput{Name: "非法基线"})
	requireDomainError(t, err, http.StatusForbidden, "plan_baseline_forbidden")

	b1, err := repo.Planning.CreateRecordPlanBaseline(ctx, planningActor(roleEditor), project.ID, root.ID, planningbiz.CreateRecordPlanBaselineInput{
		Name: "基线 1", Description: "初版排期",
	})
	must(t, err)
	if b1.Name != "基线 1" || b1.Description != "初版排期" || b1.RecordRevision != root.Revision {
		t.Fatalf("unexpected created baseline: %+v", b1)
	}

	// Verify DB JSONB snapshot does NOT persist task titles!
	var storedJSON string
	must(t, db.QueryRowContext(ctx, `SELECT rows::text FROM record_plan_baselines WHERE id = $1`, b1.ID).Scan(&storedJSON))
	if strings.Contains(storedJSON, "原始任务标题") || strings.Contains(storedJSON, "绝密任务标题") {
		t.Fatalf("baseline DB snapshot must not store titles: %s", storedJSON)
	}

	// Rename openTask and verify live-projected title & live-permission partial filtering for viewer!
	updatedTitle := "更新后任务标题"
	_, err = repo.WorkItems.UpdateRecord(ctx, workItemActor(admin), project.ID, openTask.ID, workitemtx.UpdateRecordTxInput{
		Revision: openTask.Revision, Title: &updatedTitle,
	})
	must(t, err)
	viewerRead, err := repo.Planning.RecordPlanBaseline(ctx, planningActor(viewer), project.ID, root.ID, b1.ID)
	must(t, err)
	if !viewerRead.Partial {
		t.Fatalf("expected partial=true for viewer who cannot see secretTask")
	}
	foundUpdatedTitle := false
	for _, row := range viewerRead.Rows {
		if row.RecordID == secretTask.ID {
			t.Fatalf("viewer saw hidden secretTask in baseline: %+v", row)
		}
		if row.RecordID == openTask.ID {
			if row.Title != "更新后任务标题" {
				t.Fatalf("expected live updated title, got %q", row.Title)
			}
			foundUpdatedTitle = true
		}
	}
	if !foundUpdatedTitle {
		t.Fatalf("openTask missing from viewer baseline read")
	}

	// Admin sees all rows with partial=false.
	adminRead, err := repo.Planning.RecordPlanBaseline(ctx, planningActor(admin), project.ID, root.ID, b1.ID)
	must(t, err)
	if adminRead.Partial {
		t.Fatalf("admin should not see partial=true")
	}

	// Viewer cannot rename or delete; roleEditor CAN rename and delete.
	newName := "基线 1 改名"
	_, err = repo.Planning.UpdateRecordPlanBaseline(ctx, planningActor(viewer), project.ID, root.ID, b1.ID, planningbiz.UpdateRecordPlanBaselineInput{Name: &newName})
	requireDomainError(t, err, http.StatusForbidden, "plan_baseline_forbidden")
	renamed, err := repo.Planning.UpdateRecordPlanBaseline(ctx, planningActor(roleEditor), project.ID, root.ID, b1.ID, planningbiz.UpdateRecordPlanBaselineInput{Name: &newName})
	must(t, err)
	if renamed.Name != newName {
		t.Fatalf("rename failed: %+v", renamed)
	}

	// Create 9 more baselines -> total 10; 11th must fail with 409 plan_baseline_limit.
	for i := 2; i <= 10; i++ {
		_, err := repo.Planning.CreateRecordPlanBaseline(ctx, planningActor(admin), project.ID, root.ID, planningbiz.CreateRecordPlanBaselineInput{
			Name: fmt.Sprintf("基线 %d", i),
		})
		must(t, err)
	}
	_, err = repo.Planning.CreateRecordPlanBaseline(ctx, planningActor(admin), project.ID, root.ID, planningbiz.CreateRecordPlanBaselineInput{Name: "超出上限"})
	requireDomainError(t, err, http.StatusConflict, "plan_baseline_limit")

	// Delete b1 frees slot and emits work_item.plan_baseline_deleted.
	must(t, repo.Planning.DeleteRecordPlanBaseline(ctx, planningActor(roleEditor), project.ID, root.ID, b1.ID))
	var createdEvents, deletedEvents int
	must(t, db.QueryRowContext(ctx, `SELECT count(*) FILTER (WHERE event_type='work_item.plan_baseline_created'),
		count(*) FILTER (WHERE event_type='work_item.plan_baseline_deleted')
		FROM event_outbox WHERE (tenant_id,project_id)=($1,$2) AND payload->'data'->>'baselineId'=$3`,
		admin.TenantID, project.ID, b1.ID).Scan(&createdEvents, &deletedEvents))
	if createdEvents != 1 || deletedEvents != 1 {
		t.Fatalf("expected 1 created and 1 deleted baseline event for %s, got created=%d deleted=%d", b1.ID, createdEvents, deletedEvents)
	}

	// Archive preserves baselines; delete removes baselines.
	openNow, err := repo.WorkItems.Record(ctx, workItemActor(admin), project.ID, openTask.ID)
	must(t, err)
	archivedOpen, err := repo.WorkItems.SetRecordArchived(ctx, workItemActor(admin), project.ID, openNow.ID, lifecycleFixtureRevision(t, repo, admin, project.ID, openNow.ID), true)
	must(t, err)
	archivedSecret, err := repo.WorkItems.SetRecordArchived(ctx, workItemActor(admin), project.ID, secretTask.ID, lifecycleFixtureRevision(t, repo, admin, project.ID, secretTask.ID), true)
	must(t, err)
	rootNow, err := repo.WorkItems.Record(ctx, workItemActor(admin), project.ID, root.ID)
	must(t, err)
	archivedRoot, err := repo.WorkItems.SetRecordArchived(ctx, workItemActor(admin), project.ID, rootNow.ID, lifecycleFixtureRevision(t, repo, admin, project.ID, rootNow.ID), true)
	must(t, err)
	keptPlan, err := repo.Planning.RecordPlan(ctx, planningActor(admin), project.ID, root.ID)
	must(t, err)
	if keptPlan.CanEdit {
		t.Fatal("the plan of an archived work item can be edited")
	}
	var afterArchive int
	must(t, db.QueryRowContext(ctx, `SELECT count(*) FROM record_plan_baselines WHERE (tenant_id,project_id,record_id)=($1,$2,$3)`,
		admin.TenantID, project.ID, root.ID).Scan(&afterArchive))
	if afterArchive != 9 {
		t.Fatalf("archiving record must retain baselines, got %d", afterArchive)
	}
	// Restore and delete tasks + root -> baselines must be deleted!
	restoredRoot, err := repo.WorkItems.SetRecordArchived(ctx, workItemActor(admin), project.ID, archivedRoot.ID, lifecycleFixtureRevision(t, repo, admin, project.ID, archivedRoot.ID), false)
	must(t, err)
	must(t, repo.WorkItems.DeleteRecord(ctx, workItemActor(admin), project.ID, archivedOpen.ID, lifecycleFixtureRevision(t, repo, admin, project.ID, archivedOpen.ID)))
	must(t, repo.WorkItems.DeleteRecord(ctx, workItemActor(admin), project.ID, archivedSecret.ID, lifecycleFixtureRevision(t, repo, admin, project.ID, archivedSecret.ID)))
	must(t, repo.WorkItems.DeleteRecord(ctx, workItemActor(admin), project.ID, restoredRoot.ID, lifecycleFixtureRevision(t, repo, admin, project.ID, restoredRoot.ID)))
	var afterDelete int
	must(t, db.QueryRowContext(ctx, `SELECT count(*) FROM record_plan_baselines WHERE (tenant_id,project_id,record_id)=($1,$2,$3)`,
		admin.TenantID, project.ID, root.ID).Scan(&afterDelete))
	if afterDelete != 0 {
		t.Fatalf("deleting record must remove its baselines, got %d remaining", afterDelete)
	}
}

func TestRecordPlanBaselineDraftPublishAndBatchCreateOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	repo := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID, RequestID: "baseline-draft"}

	space, err := repo.Definition.CreateSpace(ctx, definitionActorForTest(admin), "草稿与批量基线空间")
	must(t, err)
	config := projectfixture.NodeFlowDefinition()
	config.Types[0].Baseline = &configmodel.ProjectWorkItemBaselinePolicy{Enabled: true}
	config.Types = append(config.Types,
		configmodel.ProjectWorkItemType{ID: "no-baseline", Key: "no-baseline", Name: "无基线类型"},
		configmodel.ProjectWorkItemType{ID: "sub-task", Key: "sub-task", Name: "子任务", IsTask: true},
	)
	release := publishPlanTemplate(t, repo, admin, space.ID, config)
	project, err := repo.Definition.CreateProject(ctx, definitionActorForTest(admin), configmodel.CreateProjectInput{
		Name: "草稿与批量基线项目", SpaceID: space.ID, TemplateID: release.ID, TemplateRevision: release.Revision})
	must(t, err)

	r1, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(admin), project.ID, workitemmodel.CreateWorkItemInput{TypeID: "delivery", Title: "需求一"}, "")
	must(t, err)
	r2, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(admin), project.ID, workitemmodel.CreateWorkItemInput{TypeID: "no-baseline", Title: "需求二"}, "")
	must(t, err)
	t1, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(admin), project.ID, workitemmodel.CreateWorkItemInput{
		TypeID: "sub-task", OwnerID: r1.ID, Title: "任务一",
		Schedule: &workitemmodel.Schedule{StartDate: "2026-06-01", DueDate: "2026-06-02"},
	}, "")
	must(t, err)

	// Save plan draft changing t1 dates -> preview -> publish WITH createBaseline in same tx!
	initialDraft, err := repo.Planning.RecordPlanDraft(ctx, planningActor(admin), project.ID, r1.ID)
	must(t, err)
	draft, err := repo.Planning.SaveRecordPlanDraft(ctx, planningActor(admin), project.ID, r1.ID, planningbiz.SaveRecordPlanDraftInput{
		Revision: initialDraft.Revision,
		Changes: []planningbiz.RecordPlanDraftEdit{{
			RowID: "record:" + t1.ID,
			Dates: &planningbiz.RecordPlanDraftDates{StartDate: "2026-06-08", DueDate: "2026-06-10"},
		}},
	})
	must(t, err)
	preview, err := repo.Planning.PreviewRecordPlanDraft(ctx, planningActor(admin), project.ID, r1.ID, planningbiz.PreviewRecordPlanDraftInput{
		Revision: draft.Revision,
	})
	must(t, err)
	published, err := repo.PlanSchedule.PublishRecordPlanDraft(ctx, planningActor(admin), project.ID, r1.ID, planningbiz.PublishRecordPlanDraftInput{
		PreviewRecordPlanDraftInput: planningbiz.PreviewRecordPlanDraftInput{Revision: draft.Revision},
		PreviewHash:                 preview.PreviewHash,
		CreateBaseline:              &planningbiz.CreateRecordPlanBaselineInput{Name: "发布快照", Description: "随草稿发布"},
	})
	must(t, err)
	if published.Baseline == nil || published.Baseline.Name != "发布快照" {
		t.Fatalf("expected baseline created during draft publish, got %+v", published)
	}
	detail, err := repo.Planning.RecordPlanBaseline(ctx, planningActor(admin), project.ID, r1.ID, published.Baseline.ID)
	must(t, err)
	foundNewDates := false
	for _, row := range detail.Rows {
		if row.RecordID == t1.ID && row.Schedule != nil && row.Schedule.StartDate == "2026-06-08" && row.Schedule.DueDate == "2026-06-10" {
			foundNewDates = true
		}
	}
	if !foundNewDates {
		t.Fatalf("baseline created on draft publish did not capture newly published dates: %+v", detail.Rows)
	}

	// Fill r1 to 10 baselines, then verify draft publish with createBaseline rolls back atomically!
	for i := 2; i <= 10; i++ {
		_, err := repo.Planning.CreateRecordPlanBaseline(ctx, planningActor(admin), project.ID, r1.ID, planningbiz.CreateRecordPlanBaselineInput{
			Name: fmt.Sprintf("基线 %d", i),
		})
		must(t, err)
	}
	draft2, err := repo.Planning.SaveRecordPlanDraft(ctx, planningActor(admin), project.ID, r1.ID, planningbiz.SaveRecordPlanDraftInput{
		Revision: published.Revision,
		Changes: []planningbiz.RecordPlanDraftEdit{{
			RowID: "record:" + t1.ID,
			Dates: &planningbiz.RecordPlanDraftDates{StartDate: "2026-06-15", DueDate: "2026-06-17"},
		}},
	})
	must(t, err)
	preview2, err := repo.Planning.PreviewRecordPlanDraft(ctx, planningActor(admin), project.ID, r1.ID, planningbiz.PreviewRecordPlanDraftInput{
		Revision: draft2.Revision,
	})
	must(t, err)
	_, err = repo.PlanSchedule.PublishRecordPlanDraft(ctx, planningActor(admin), project.ID, r1.ID, planningbiz.PublishRecordPlanDraftInput{
		PreviewRecordPlanDraftInput: planningbiz.PreviewRecordPlanDraftInput{Revision: draft2.Revision},
		PreviewHash:                 preview2.PreviewHash,
		CreateBaseline:              &planningbiz.CreateRecordPlanBaselineInput{Name: "超限回滚"},
	})
	requireDomainError(t, err, http.StatusConflict, "plan_baseline_limit")
	// Verify task schedule was NOT updated (whole transaction rolled back)!
	t1After, err := repo.WorkItems.Record(ctx, workItemActor(admin), project.ID, t1.ID)
	must(t, err)
	if t1After.Schedule.StartDate != "2026-06-08" {
		t.Fatalf("draft publish did not roll back when createBaseline failed: %+v", t1After.Schedule)
	}
	stillStaged, err := repo.Planning.RecordPlanDraft(ctx, planningActor(admin), project.ID, r1.ID)
	must(t, err)
	if stillStaged.Revision != draft2.Revision || len(stillStaged.Changes) != 1 {
		t.Fatalf("failed baseline creation discarded or modified the staged draft: %+v", stillStaged)
	}

	// Batch create: r3 (ok), r1 (plan_baseline_limit), r2 (plan_baseline_disabled).
	r3, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(admin), project.ID, workitemmodel.CreateWorkItemInput{TypeID: "delivery", Title: "需求三"}, "")
	must(t, err)
	batch, err := repo.Planning.BatchCreateRecordPlanBaselines(ctx, planningActor(admin), project.ID, planningbiz.BatchCreateRecordPlanBaselinesInput{
		RecordIDs: []string{r3.ID, r1.ID, r2.ID},
		Name:      "批量基线",
	})
	must(t, err)
	if len(batch.Items) != 3 {
		t.Fatalf("expected 3 batch results, got %+v", batch)
	}
	if batch.Items[0].Baseline == nil || batch.Items[0].ErrorCode != "" {
		t.Fatalf("expected r3 success, got %+v", batch.Items[0])
	}
	if batch.Items[1].ErrorCode != "plan_baseline_limit" || batch.Items[1].Baseline != nil {
		t.Fatalf("expected r1 plan_baseline_limit, got %+v", batch.Items[1])
	}
	if batch.Items[2].ErrorCode != "plan_baseline_disabled" || batch.Items[2].Baseline != nil {
		t.Fatalf("expected r2 plan_baseline_disabled, got %+v", batch.Items[2])
	}
}
