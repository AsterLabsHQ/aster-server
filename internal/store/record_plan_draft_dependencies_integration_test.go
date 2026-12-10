package store_test

import (
	"net/http"
	"testing"

	"ones.local/backend/internal/store"
)

func TestRecordPlanDraftReplacesDependenciesAsOneGraphOnPostgres(t *testing.T) {
	ctx := t.Context()
	repo := newDefinitionTestStore(openProjectModelTestDB(t, ctx))
	actor := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	space, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(actor), "草稿依赖")
	must(t, err)
	configuration := nodeFlowConfiguration()
	configuration.Types = append(configuration.Types, store.ProjectWorkItemType{ID: "draft-task", Key: "draft_task", Name: "任务", IsTask: true})
	release := publishDefinitionFixture(t, repo, actor, space.ID, configuration)
	project, err := createProjectFromDefinition(ctx, repo, actor, store.CreateProjectInput{Name: "草稿依赖", SpaceID: space.ID}, release.Revision)
	must(t, err)
	root, err := createRecordForTest(repo, ctx, actor, project.ID, store.CreateRecordInput{TypeID: "delivery", Title: "计划"}, "")
	must(t, err)
	create := func(title string) store.Record {
		t.Helper()
		result, err := createRecordForTest(repo, ctx, actor, project.ID, store.CreateRecordInput{TypeID: "draft-task", Title: title, OwnerID: root.ID}, "")
		must(t, err)
		return result
	}
	left, right := create("制备"), create("装配")
	leftRow, rightRow := "record:"+left.ID, "record:"+right.ID
	const finishToStart = "finish_to_start"
	_, err = store.PlanningForTest(repo).UpdateRecordPlanTaskDependencies(ctx, actor, project.ID, root.ID, right.ID, store.UpdateRecordPlanTaskDependenciesInput{
		Revision: planActivityRevisionFixture(t, repo, actor, project.ID, root.ID, "record:"+right.ID), Set: []store.TaskDependency{{PredecessorID: left.ID, Kind: finishToStart}},
	})
	must(t, err)
	save := func(revision store.RecordPlanDraftRevision, edits ...store.RecordPlanDraftEdit) store.RecordPlanDraft {
		t.Helper()
		result, err := store.PlanningForTest(repo).SaveRecordPlanDraft(ctx, actor, project.ID, root.ID, store.SaveRecordPlanDraftInput{Revision: revision, Changes: edits})
		must(t, err)
		return result
	}
	preview := func(revision store.RecordPlanDraftRevision) (store.RecordPlanDraftPreview, error) {
		return store.PlanningForTest(repo).PreviewRecordPlanDraft(ctx, actor, project.ID, root.ID, store.PreviewRecordPlanDraftInput{Revision: revision})
	}
	load := func() store.RecordPlan {
		t.Helper()
		plan, err := store.PlanningForTest(repo).RecordPlan(ctx, actor, project.ID, root.ID)
		must(t, err)
		return plan
	}
	initialDraft, err := store.PlanningForTest(repo).RecordPlanDraft(ctx, actor, project.ID, root.ID)
	must(t, err)
	first := save(initialDraft.Revision, store.RecordPlanDraftEdit{
		RowID: leftRow, Dependencies: &[]store.PlanActivityDependency{{PredecessorID: rightRow, Kind: finishToStart}},
	})
	_, err = preview(first.Revision)
	requireDomainError(t, err, http.StatusConflict, "plan_activity_dependency_cycle")
	second := save(first.Revision, store.RecordPlanDraftEdit{RowID: rightRow, Dependencies: &[]store.PlanActivityDependency{}})
	proposal, err := preview(second.Revision)
	must(t, err)
	for _, row := range load().Rows {
		if row.ID == rightRow && (len(row.TaskDependencies) != 1 || row.TaskDependencies[0].PredecessorID != left.ID) {
			t.Fatalf("draft preview changed the live graph: %+v", row.TaskDependencies)
		}
	}
	published, err := store.PlanningForTest(repo).PublishRecordPlanDraft(ctx, actor, project.ID, root.ID, store.PublishRecordPlanDraftInput{
		PreviewRecordPlanDraftInput: store.PreviewRecordPlanDraftInput{Revision: second.Revision}, PreviewHash: proposal.PreviewHash,
	})
	must(t, err)
	if published.ChangedCount != 2 {
		t.Fatalf("dependency reversal changed %d activities, expected two", published.ChangedCount)
	}
	plan := load()
	for _, row := range plan.Rows {
		if (row.ID == rightRow && len(row.TaskDependencies) != 0) || (row.ID == leftRow &&
			(len(row.TaskDependencies) != 1 || row.TaskDependencies[0].PredecessorID != right.ID)) {
			t.Fatalf("incorrect published reversal: %+v", row.TaskDependencies)
		}
	}
	intake := "node:" + root.ID + ":intake"
	rules := []store.RecordPlanDateRule{{SourceRowID: rightRow, SourceDate: "finish", TargetRowID: intake, TargetDate: "start"}}
	_, err = store.PlanningForTest(repo).UpdateRecordPlanDateRules(ctx, actor, project.ID, root.ID, store.UpdateRecordPlanDateRulesInput{
		RecordRevision: plan.WorkItemRevision, Revision: planSettingsRevisionValueFixture(plan), Rules: &rules,
	})
	must(t, err)
	third := save(published.Revision, store.RecordPlanDraftEdit{RowID: rightRow, Dependencies: &[]store.PlanActivityDependency{{PredecessorID: intake, Kind: finishToStart}}})
	_, err = preview(third.Revision)
	requireDomainError(t, err, http.StatusConflict, "record_plan_schedule_cycle")
	executionOnly := false
	fourth := save(third.Revision, store.RecordPlanDraftEdit{RowID: rightRow, Dependencies: &[]store.PlanActivityDependency{{PredecessorID: intake, Kind: finishToStart, ScheduleLinked: &executionOnly}}})
	proposal, err = preview(fourth.Revision)
	must(t, err)
	published, err = store.PlanningForTest(repo).PublishRecordPlanDraft(ctx, actor, project.ID, root.ID, store.PublishRecordPlanDraftInput{
		PreviewRecordPlanDraftInput: store.PreviewRecordPlanDraftInput{Revision: fourth.Revision}, PreviewHash: proposal.PreviewHash,
	})
	must(t, err)
	for _, row := range load().Rows {
		if row.ID == rightRow && (len(row.ActivityDependencies) != 1 || row.ActivityDependencies[0].PredecessorID != intake ||
			row.ActivityDependencies[0].ScheduleLinked == nil || *row.ActivityDependencies[0].ScheduleLinked) {
			t.Fatalf("execution-only node dependency did not publish: %+v", row.ActivityDependencies)
		}
	}
	plan = load()
	_, err = store.PlanningForTest(repo).UpdateRecordPlanDateRules(ctx, actor, project.ID, root.ID, store.UpdateRecordPlanDateRulesInput{
		RecordRevision: plan.WorkItemRevision, Revision: planSettingsRevisionValueFixture(plan), Rules: &[]store.RecordPlanDateRule{},
	})
	must(t, err)
	for _, row := range plan.Rows {
		if row.ID == leftRow {
			_, err = store.PlanningForTest(repo).UpdateRecordPlanTaskDependencies(ctx, actor, project.ID, root.ID, left.ID, store.UpdateRecordPlanTaskDependenciesInput{
				Revision: planActivityRevisionFixture(t, repo, actor, project.ID, root.ID, "record:"+left.ID), Remove: []string{right.ID},
			})
			must(t, err)
		}
	}
	fifth := save(published.Revision,
		store.RecordPlanDraftEdit{RowID: leftRow, Dependencies: &[]store.PlanActivityDependency{{PredecessorID: rightRow, Kind: finishToStart}}},
		store.RecordPlanDraftEdit{RowID: rightRow, Dates: &store.RecordPlanDraftDates{StartDate: "2027-01-11", DueDate: "2027-01-11"}})
	request := store.PreviewRecordPlanDraftInput{Revision: fifth.Revision, Direction: "forward"}
	proposal, err = store.PlanningForTest(repo).PreviewRecordPlanDraft(ctx, actor, project.ID, root.ID, request)
	must(t, err)
	if len(proposal.Items) != 2 {
		t.Fatalf("linked preview did not include downstream draft dependency: %+v", proposal.Items)
	}
	for _, item := range proposal.Items {
		if item.RowID == leftRow && item.Schedule.StartDate != "2027-01-12" {
			t.Fatalf("staged predecessor did not move dependent date: %+v", item.Schedule)
		}
	}
	_, err = store.PlanningForTest(repo).PublishRecordPlanDraft(ctx, actor, project.ID, root.ID, store.PublishRecordPlanDraftInput{
		PreviewRecordPlanDraftInput: request, PreviewHash: proposal.PreviewHash,
	})
	must(t, err)
}
