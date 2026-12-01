package store_test

import (
	"testing"

	"ones.local/backend/internal/store"
)

func TestRecordPlanBaselineCompareAndOverlayOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := store.New(db)
	admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID, RequestID: "cmp-admin"}
	viewer := store.Principal{TenantID: store.DemoTenantID, MemberID: "lin", RequestID: "cmp-viewer"}

	space, err := repo.CreateSpace(ctx, admin, "基线对比空间")
	must(t, err)
	config := nodeFlowConfiguration()
	config.Types[0].Baseline = &store.ProjectWorkItemBaselinePolicy{Enabled: true}
	config.Types = append(config.Types,
		store.ProjectWorkItemType{ID: "open-task", Key: "open-task", Name: "公开任务", IsTask: true},
		store.ProjectWorkItemType{ID: "secret-task", Key: "secret-task", Name: "受限任务", IsTask: true, Visibility: "participants"},
	)
	release := publishDefinitionFixture(t, repo, admin, space.ID, config)
	project, err := createProjectFromDefinition(ctx, repo, admin, store.CreateProjectInput{
		Name: "基线对比项目", SpaceID: space.ID,
	}, release.Revision)
	must(t, err)
	_, err = repo.SetProjectMember(ctx, admin, project.ID, viewer.MemberID, "viewer")
	must(t, err)
	_, err = repo.SetProjectMember(ctx, admin, project.ID, "zhou", "editor")
	must(t, err)
	_, err = repo.SetProjectMember(ctx, admin, project.ID, "chen", "editor")
	must(t, err)

	root, err := repo.CreateRecord(ctx, admin, project.ID, store.CreateRecordInput{
		TypeID: "delivery", Title: "对比主需求",
	}, "")
	must(t, err)
	est120 := 120
	tKeep, err := repo.CreateRecord(ctx, admin, project.ID, store.CreateRecordInput{
		TypeID: "open-task", OwnerID: root.ID, Title: "主线任务",
		Schedule:    &store.Schedule{StartDate: "2026-06-01", DueDate: "2026-06-05", EstimateMinutes: &est120},
		AssigneeIDs: []string{"zhou"},
	}, "")
	must(t, err)
	tRemove, err := repo.CreateRecord(ctx, admin, project.ID, store.CreateRecordInput{
		TypeID: "open-task", OwnerID: root.ID, Title: "待归档任务",
		Schedule: &store.Schedule{StartDate: "2026-06-01", DueDate: "2026-06-02"},
	}, "")
	must(t, err)
	tSecret, err := repo.CreateRecord(ctx, admin, project.ID, store.CreateRecordInput{
		TypeID: "secret-task", OwnerID: root.ID, Title: "机密任务",
		Schedule: &store.Schedule{StartDate: "2026-06-01", DueDate: "2026-06-19"},
	}, "")
	must(t, err)

	// Capture Baseline 1.
	b1, err := repo.CreateRecordPlanBaseline(ctx, admin, project.ID, root.ID, store.CreateRecordPlanBaselineInput{Name: "初版基线"})
	must(t, err)

	// Mutate live plan: delay tKeep to 06-02..06-09 (+2d due, +60m est, assignee changed), archive tRemove (becomes removed), add tNew (added).
	est180 := 180
	_, err = repo.UpdateRecord(ctx, admin, project.ID, tKeep.ID, store.UpdateRecordInput{
		Revision:    tKeep.Revision,
		Schedule:    &store.Schedule{StartDate: "2026-06-02", DueDate: "2026-06-09", EstimateMinutes: &est180},
		AssigneeIDs: []string{"zhou", "chen"},
	})
	must(t, err)
	_, err = repo.SetRecordArchived(ctx, admin, project.ID, tRemove.ID, tRemove.Revision, true)
	must(t, err)
	tNew, err := repo.CreateRecord(ctx, admin, project.ID, store.CreateRecordInput{
		TypeID: "open-task", OwnerID: root.ID, Title: "新增任务",
		Schedule: &store.Schedule{StartDate: "2026-06-04", DueDate: "2026-06-05"},
	}, "")
	must(t, err)

	// Capture Baseline 2.
	b2, err := repo.CreateRecordPlanBaseline(ctx, admin, project.ID, root.ID, store.CreateRecordPlanBaselineInput{Name: "调整后基线"})
	must(t, err)

	// Viewer (no edit permission) CAN compare b1 vs current plan and b1 vs b2; hidden tSecret omitted with partial=true!
	vsLive, err := repo.CompareRecordPlanBaselines(ctx, viewer, project.ID, root.ID, store.CompareRecordPlanBaselinesInput{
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
	vsB2, err := repo.CompareRecordPlanBaselines(ctx, viewer, project.ID, root.ID, store.CompareRecordPlanBaselinesInput{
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
	plan, err := repo.RecordPlanWithOptions(ctx, viewer, project.ID, root.ID, store.RecordPlanOptions{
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
}
