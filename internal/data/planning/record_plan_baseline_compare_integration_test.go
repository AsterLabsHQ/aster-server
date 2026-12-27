package planning_test

import (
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

func TestRecordPlanBaselineCompareAndOverlayOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	repo := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID, RequestID: "cmp-admin"}
	viewer := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: "lin", RequestID: "cmp-viewer"}

	space, err := repo.Definition.CreateSpace(ctx, definitionActorForTest(admin), "基线对比空间")
	must(t, err)
	config := projectfixture.NodeFlowDefinition()
	config.Types[0].Baseline = &configmodel.ProjectWorkItemBaselinePolicy{Enabled: true}
	config.Types = append(config.Types,
		configmodel.ProjectWorkItemType{ID: "open-task", Key: "open-task", Name: "公开任务", IsTask: true},
		configmodel.ProjectWorkItemType{ID: "secret-task", Key: "secret-task", Name: "受限任务", IsTask: true, Visibility: "participants"},
	)
	release := publishPlanTemplate(t, repo, admin, space.ID, config)
	project, err := repo.Definition.CreateProject(ctx, definitionActorForTest(admin), configmodel.CreateProjectInput{
		Name: "基线对比项目", SpaceID: space.ID, TemplateID: release.ID, TemplateRevision: release.Revision})
	must(t, err)
	_, err = repo.Definition.SetProjectMember(ctx, definitionActorForTest(admin), project.ID, viewer.MemberID, "viewer")
	must(t, err)
	_, err = repo.Definition.SetProjectMember(ctx, definitionActorForTest(admin), project.ID, "zhou", "editor")
	must(t, err)
	_, err = repo.Definition.SetProjectMember(ctx, definitionActorForTest(admin), project.ID, "chen", "editor")
	must(t, err)

	root, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(admin), project.ID, workitemmodel.CreateWorkItemInput{
		TypeID: "delivery", Title: "对比主需求",
	}, "")
	must(t, err)
	est120 := 120
	tKeep, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(admin), project.ID, workitemmodel.CreateWorkItemInput{
		TypeID: "open-task", OwnerID: root.ID, Title: "主线任务",
		Schedule:    &workitemmodel.Schedule{StartDate: "2026-06-01", DueDate: "2026-06-05", EstimateMinutes: &est120},
		AssigneeIDs: []string{"zhou"},
	}, "")
	must(t, err)
	tRemove, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(admin), project.ID, workitemmodel.CreateWorkItemInput{
		TypeID: "open-task", OwnerID: root.ID, Title: "待归档任务",
		Schedule: &workitemmodel.Schedule{StartDate: "2026-06-01", DueDate: "2026-06-02"},
	}, "")
	must(t, err)
	tSecret, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(admin), project.ID, workitemmodel.CreateWorkItemInput{
		TypeID: "secret-task", OwnerID: root.ID, Title: "机密任务",
		Schedule: &workitemmodel.Schedule{StartDate: "2026-06-01", DueDate: "2026-06-19"},
	}, "")
	must(t, err)

	// Capture Baseline 1.
	b1, err := repo.Planning.CreateRecordPlanBaseline(ctx, planningActor(admin), project.ID, root.ID, planningbiz.CreateRecordPlanBaselineInput{Name: "初版基线"})
	must(t, err)

	// Mutate live plan: delay tKeep to 06-02..06-09 (+2d due, +60m est, assignee changed), archive tRemove (becomes removed), add tNew (added).
	est180 := 180
	_, err = repo.WorkItems.UpdateRecord(ctx, workItemActor(admin), project.ID, tKeep.ID, workitemtx.UpdateRecordTxInput{
		Revision:    tKeep.Revision,
		Schedule:    &workitemmodel.Schedule{StartDate: "2026-06-02", DueDate: "2026-06-09", EstimateMinutes: &est180},
		AssigneeIDs: []string{"zhou", "chen"},
	})
	must(t, err)
	_, err = repo.WorkItems.SetRecordArchived(ctx, workItemActor(admin), project.ID, tRemove.ID, lifecycleFixtureRevision(t, repo, admin, project.ID, tRemove.ID), true)
	must(t, err)
	tNew, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(admin), project.ID, workitemmodel.CreateWorkItemInput{
		TypeID: "open-task", OwnerID: root.ID, Title: "新增任务",
		Schedule: &workitemmodel.Schedule{StartDate: "2026-06-04", DueDate: "2026-06-05"},
	}, "")
	must(t, err)

	// Capture Baseline 2.
	b2, err := repo.Planning.CreateRecordPlanBaseline(ctx, planningActor(admin), project.ID, root.ID, planningbiz.CreateRecordPlanBaselineInput{Name: "调整后基线"})
	must(t, err)

	// Viewer (no edit permission) CAN compare b1 vs current plan and b1 vs b2; hidden tSecret omitted with partial=true!
	vsLive, err := repo.Planning.CompareRecordPlanBaselines(ctx, planningActor(viewer), project.ID, root.ID, planningbiz.CompareRecordPlanBaselinesInput{
		BaselineID: b1.ID,
	})
	must(t, err)
	if !vsLive.Partial {
		t.Fatalf("expected partial=true for viewer due to hidden secretTask")
	}
	if vsLive.TargetBaseline != nil {
		t.Fatalf("expected nil targetBaseline when comparing against live plan")
	}
	// Viewer's visible project end date goes from 2026-06-05 -> 2026-06-09 (+2 workdays), NOT affected by tSecret's 2026-06-19!
	if vsLive.Summary.BaseProjectEndDate != "2026-06-05" || vsLive.Summary.TargetProjectEndDate != "2026-06-09" ||
		vsLive.Summary.ProjectEndVarianceWorkdays == nil || *vsLive.Summary.ProjectEndVarianceWorkdays != 2 {
		t.Fatalf("hidden task leaked into viewer compare summary: %+v", vsLive.Summary)
	}
	if vsLive.Summary.AddedRowCount != 1 || vsLive.Summary.RemovedRowCount != 1 || vsLive.Summary.DelayedRowCount != 1 {
		t.Fatalf("unexpected compare summary counts: %+v", vsLive.Summary)
	}
	for _, row := range vsLive.Rows {
		if row.RecordID == tSecret.ID {
			t.Fatalf("viewer saw hidden task in compare rows: %+v", row)
		}
		if row.RecordID == tKeep.ID {
			if row.Status != "changed" || *row.StartVarianceWorkdays != 1 || *row.DueVarianceWorkdays != 2 ||
				*row.EstimateMinutesDelta != 60 || !row.AssigneesChanged {
				t.Fatalf("unexpected tKeep comparison row: %+v", row)
			}
		}
		if row.RecordID == tNew.ID && row.Status != "added" {
			t.Fatalf("expected tNew added, got %+v", row)
		}
		if row.RecordID == tRemove.ID && row.Status != "removed" {
			t.Fatalf("expected tRemove removed, got %+v", row)
		}
	}

	// Compare baseline1 vs baseline2 with filters.
	min2 := 2
	vsB2, err := repo.Planning.CompareRecordPlanBaselines(ctx, planningActor(viewer), project.ID, root.ID, planningbiz.CompareRecordPlanBaselinesInput{
		BaselineID:          b1.ID,
		TargetBaselineID:    b2.ID,
		ChangedOnly:         true,
		MinVarianceWorkdays: &min2,
		RowKinds:            []string{"task"},
	})
	must(t, err)
	if vsB2.TargetBaseline == nil || vsB2.TargetBaseline.ID != b2.ID || !vsB2.Partial {
		t.Fatalf("unexpected b1 vs b2 metadata: %+v", vsB2)
	}
	if len(vsB2.Rows) != 1 || vsB2.Rows[0].RecordID != tKeep.ID {
		t.Fatalf("expected only tKeep after compare filters, got %+v", vsB2.Rows)
	}

	// Read plan with baselineId overlay + criticalPath=true together!
	plan, err := repo.Planning.RecordPlanWithOptions(ctx, planningActor(viewer), project.ID, root.ID, planningbiz.RecordPlanOptions{
		CriticalPath: true,
		BaselineID:   b1.ID,
	})
	must(t, err)
	if plan.Baseline == nil || plan.Baseline.ID != b1.ID || !plan.BaselinePartial || plan.CriticalPath == nil {
		t.Fatalf("expected baseline overlay and criticalPath on plan: baseline=%+v partial=%t cp=%+v", plan.Baseline, plan.BaselinePartial, plan.CriticalPath)
	}
	foundOverlay := false
	for _, row := range plan.Rows {
		if row.RecordID == tKeep.ID {
			if row.Schedule == nil || row.Schedule.DueDate != "2026-06-09" ||
				row.BaselineSchedule == nil || row.BaselineSchedule.StartDate != "2026-06-01" || row.BaselineSchedule.DueDate != "2026-06-05" {
				t.Fatalf("expected live and baseline dates on tKeep row: sched=%+v baseline=%+v", row.Schedule, row.BaselineSchedule)
			}
			foundOverlay = true
		}
	}
	if !foundOverlay {
		t.Fatalf("tKeep missing from plan with baseline overlay")
	}

	// Review fix #2 & #3:
	// 1) Deleting (soft-deleting into recycle bin) a visible task after baseline creation keeps it visible in the baseline and marks it "removed" in comparison.
	// 2) Deleting a restricted task that viewer cannot see MUST NOT expose it to viewer, while admin still sees it as "removed".
	// 3) Non-admin viewer sees partial=true even when all snapshotted rows are visible (no hidden-row oracle); physically purging a record marks partial=true even for admin.
	tDelVisible, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(admin), project.ID, workitemmodel.CreateWorkItemInput{
		TypeID: "open-task", OwnerID: root.ID, Title: "删进回收站的公开任务",
		Schedule: &workitemmodel.Schedule{StartDate: "2026-06-01", DueDate: "2026-06-02"},
	}, "")
	must(t, err)
	b3, err := repo.Planning.CreateRecordPlanBaseline(ctx, planningActor(admin), project.ID, root.ID, planningbiz.CreateRecordPlanBaselineInput{Name: "删除前基线"})
	must(t, err)

	// Delete both the visible task and the restricted secret task into recycle bin.
	must(t, repo.WorkItems.DeleteRecord(ctx, workItemActor(admin), project.ID, tDelVisible.ID, lifecycleFixtureRevision(t, repo, admin, project.ID, tDelVisible.ID)))
	must(t, repo.WorkItems.DeleteRecord(ctx, workItemActor(admin), project.ID, tSecret.ID, lifecycleFixtureRevision(t, repo, admin, project.ID, tSecret.ID)))

	viewerAfterDel, err := repo.Planning.CompareRecordPlanBaselines(ctx, planningActor(viewer), project.ID, root.ID, planningbiz.CompareRecordPlanBaselinesInput{
		BaselineID: b3.ID,
	})
	must(t, err)
	if !viewerAfterDel.Partial {
		t.Fatalf("expected partial=true for permission-filtered viewer")
	}
	sawDeletedVisibleAsRemoved := false
	for _, row := range viewerAfterDel.Rows {
		if row.RecordID == tSecret.ID {
			t.Fatalf("restricted deleted task leaked to viewer in baseline compare: %+v", row)
		}
		if row.RecordID == tDelVisible.ID {
			if row.Status != "removed" || row.Title != "删进回收站的公开任务" {
				t.Fatalf("expected soft-deleted visible task as removed with live title, got %+v", row)
			}
			sawDeletedVisibleAsRemoved = true
		}
	}
	if !sawDeletedVisibleAsRemoved {
		t.Fatalf("soft-deleted visible task did not appear as removed in baseline compare")
	}

	adminAfterDel, err := repo.Planning.CompareRecordPlanBaselines(ctx, planningActor(admin), project.ID, root.ID, planningbiz.CompareRecordPlanBaselinesInput{
		BaselineID: b3.ID,
	})
	must(t, err)
	if adminAfterDel.Partial {
		t.Fatalf("expected partial=false for admin while deleted tasks still exist in recycle bin")
	}
	sawAdminSecretRemoved := false
	for _, row := range adminAfterDel.Rows {
		if row.RecordID == tSecret.ID && row.Status == "removed" {
			sawAdminSecretRemoved = true
		}
	}
	if !sawAdminSecretRemoved {
		t.Fatalf("admin should see soft-deleted secret task as removed")
	}

	// Permanently purge tDelVisible from records -> omitted and sets partial=true even for admin!
	_, err = db.ExecContext(ctx, `DELETE FROM tasks WHERE (tenant_id,project_id,id)=($1,$2,$3)`, admin.TenantID, project.ID, tDelVisible.ID)
	must(t, err)
	_, err = db.ExecContext(ctx, `DELETE FROM records WHERE (tenant_id,project_id,id)=($1,$2,$3)`, admin.TenantID, project.ID, tDelVisible.ID)
	must(t, err)
	adminAfterPurge, err := repo.Planning.CompareRecordPlanBaselines(ctx, planningActor(admin), project.ID, root.ID, planningbiz.CompareRecordPlanBaselinesInput{
		BaselineID: b3.ID,
	})
	must(t, err)
	if !adminAfterPurge.Partial {
		t.Fatalf("expected partial=true for admin after a snapshotted record was permanently purged")
	}
	for _, row := range adminAfterPurge.Rows {
		if row.RecordID == tDelVisible.ID {
			t.Fatalf("permanently purged task should be omitted from baseline compare: %+v", row)
		}
	}
}
