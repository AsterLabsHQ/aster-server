package planning_test

import (
	"net/http"
	"testing"

	"ones.local/backend/internal/contracts/workitemcontract"
	"ones.local/backend/internal/domain/planning"
	"ones.local/backend/internal/kernel/configmodel"
	"ones.local/backend/internal/platform/schema"
	"ones.local/backend/internal/tools/testworld"
	"ones.local/backend/internal/tools/testworld/pgfixture"
	"ones.local/backend/internal/tools/testworld/projectfixture"
)

func TestRecordPlanDraftReplacesDependenciesAsOneGraphOnPostgres(t *testing.T) {
	ctx := t.Context()
	repo := projectfixture.New(pgfixture.Open(t, ctx))
	actor := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	space, err := repo.Definition.CreateSpace(ctx, definitionActorForTest(actor), "草稿依赖")
	must(t, err)
	configuration := projectfixture.NodeFlowDefinition()
	configuration.Types = append(configuration.Types, configmodel.ProjectWorkItemType{ID: "draft-task", Key: "draft_task", Name: "任务", IsTask: true})
	release := publishPlanTemplate(t, repo, actor, space.ID, configuration)
	project, err := repo.Definition.CreateProject(ctx, definitionActorForTest(actor), configmodel.CreateProjectInput{Name: "草稿依赖", SpaceID: space.ID, TemplateID: release.ID, TemplateRevision: release.Revision})
	must(t, err)
	root, err := repo.WorkItems.CreateRecord(ctx, workItemActor(actor), project.ID, workitemcontract.CreateWorkItemInput{TypeID: "delivery", Title: "计划"}, "")
	must(t, err)
	create := func(title string) workitemcontract.Record {
		t.Helper()
		result, err := repo.WorkItems.CreateRecord(ctx, workItemActor(actor), project.ID, workitemcontract.CreateWorkItemInput{TypeID: "draft-task", Title: title, OwnerID: root.ID}, "")
		must(t, err)
		return result
	}
	left, right := create("制备"), create("装配")
	leftRow, rightRow := "record:"+left.ID, "record:"+right.ID
	const finishToStart = "finish_to_start"
	_, err = repo.Planning.UpdateRecordPlanTaskDependencies(ctx, planningActor(actor), project.ID, root.ID, right.ID, planning.UpdateRecordPlanTaskDependenciesInput{
		Revision: planActivityRevisionFixture(t, repo, actor, project.ID, root.ID, "record:"+right.ID), Set: []planning.TaskDependency{{PredecessorID: left.ID, Kind: finishToStart}},
	})
	must(t, err)
	save := func(revision planning.RecordPlanDraftRevision, edits ...planning.RecordPlanDraftEdit) planning.RecordPlanDraft {
		t.Helper()
		result, err := repo.Planning.SaveRecordPlanDraft(ctx, planningActor(actor), project.ID, root.ID, planning.SaveRecordPlanDraftInput{Revision: revision, Changes: edits})
		must(t, err)
		return result
	}
	preview := func(revision planning.RecordPlanDraftRevision) (planning.RecordPlanDraftPreview, error) {
		return repo.Planning.PreviewRecordPlanDraft(ctx, planningActor(actor), project.ID, root.ID, planning.PreviewRecordPlanDraftInput{Revision: revision})
	}
	load := func() planning.RecordPlan {
		t.Helper()
		plan, err := repo.Planning.RecordPlan(ctx, planningActor(actor), project.ID, root.ID)
		must(t, err)
		return plan
	}
	initialDraft, err := repo.Planning.RecordPlanDraft(ctx, planningActor(actor), project.ID, root.ID)
	must(t, err)
	first := save(initialDraft.Revision, planning.RecordPlanDraftEdit{
		RowID: leftRow, Dependencies: &[]planning.PlanActivityDependency{{PredecessorID: rightRow, Kind: finishToStart}},
	})
	_, err = preview(first.Revision)
	requireDomainError(t, err, http.StatusConflict, "plan_activity_dependency_cycle")
	second := save(first.Revision, planning.RecordPlanDraftEdit{RowID: rightRow, Dependencies: &[]planning.PlanActivityDependency{}})
	proposal, err := preview(second.Revision)
	must(t, err)
	for _, row := range load().Rows {
		if row.ID == rightRow && (len(row.TaskDependencies) != 1 || row.TaskDependencies[0].PredecessorID != left.ID) {
			t.Fatalf("draft preview changed the live graph: %+v", row.TaskDependencies)
		}
	}
	published, err := repo.PlanSchedule.PublishRecordPlanDraft(ctx, planningActor(actor), project.ID, root.ID, planning.PublishRecordPlanDraftInput{
		PreviewRecordPlanDraftInput: planning.PreviewRecordPlanDraftInput{Revision: second.Revision}, PreviewHash: proposal.PreviewHash,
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
	rules := []planning.RecordPlanDateRule{{SourceRowID: rightRow, SourceDate: "finish", TargetRowID: intake, TargetDate: "start"}}
	_, err = repo.Planning.UpdateRecordPlanDateRules(ctx, planningActor(actor), project.ID, root.ID, planning.UpdateRecordPlanDateRulesInput{
		RecordRevision: plan.WorkItemRevision, Revision: planSettingsRevisionValueFixture(plan), Rules: &rules,
	})
	must(t, err)
	third := save(published.Revision, planning.RecordPlanDraftEdit{RowID: rightRow, Dependencies: &[]planning.PlanActivityDependency{{PredecessorID: intake, Kind: finishToStart}}})
	_, err = preview(third.Revision)
	requireDomainError(t, err, http.StatusConflict, "record_plan_schedule_cycle")
	executionOnly := false
	fourth := save(third.Revision, planning.RecordPlanDraftEdit{RowID: rightRow, Dependencies: &[]planning.PlanActivityDependency{{PredecessorID: intake, Kind: finishToStart, ScheduleLinked: &executionOnly}}})
	proposal, err = preview(fourth.Revision)
	must(t, err)
	published, err = repo.PlanSchedule.PublishRecordPlanDraft(ctx, planningActor(actor), project.ID, root.ID, planning.PublishRecordPlanDraftInput{
		PreviewRecordPlanDraftInput: planning.PreviewRecordPlanDraftInput{Revision: fourth.Revision}, PreviewHash: proposal.PreviewHash,
	})
	must(t, err)
	for _, row := range load().Rows {
		if row.ID == rightRow && (len(row.ActivityDependencies) != 1 || row.ActivityDependencies[0].PredecessorID != intake ||
			row.ActivityDependencies[0].ScheduleLinked == nil || *row.ActivityDependencies[0].ScheduleLinked) {
			t.Fatalf("execution-only node dependency did not publish: %+v", row.ActivityDependencies)
		}
	}
	plan = load()
	_, err = repo.Planning.UpdateRecordPlanDateRules(ctx, planningActor(actor), project.ID, root.ID, planning.UpdateRecordPlanDateRulesInput{
		RecordRevision: plan.WorkItemRevision, Revision: planSettingsRevisionValueFixture(plan), Rules: &[]planning.RecordPlanDateRule{},
	})
	must(t, err)
	for _, row := range plan.Rows {
		if row.ID == leftRow {
			_, err = repo.Planning.UpdateRecordPlanTaskDependencies(ctx, planningActor(actor), project.ID, root.ID, left.ID, planning.UpdateRecordPlanTaskDependenciesInput{
				Revision: planActivityRevisionFixture(t, repo, actor, project.ID, root.ID, "record:"+left.ID), Remove: []string{right.ID},
			})
			must(t, err)
		}
	}
	fifth := save(published.Revision,
		planning.RecordPlanDraftEdit{RowID: leftRow, Dependencies: &[]planning.PlanActivityDependency{{PredecessorID: rightRow, Kind: finishToStart}}},
		planning.RecordPlanDraftEdit{RowID: rightRow, Dates: &planning.RecordPlanDraftDates{StartDate: "2027-01-11", DueDate: "2027-01-11"}})
	request := planning.PreviewRecordPlanDraftInput{Revision: fifth.Revision, Direction: "forward"}
	proposal, err = repo.Planning.PreviewRecordPlanDraft(ctx, planningActor(actor), project.ID, root.ID, request)
	must(t, err)
	if len(proposal.Items) != 2 {
		t.Fatalf("linked preview did not include downstream draft dependency: %+v", proposal.Items)
	}
	for _, item := range proposal.Items {
		if item.RowID == leftRow && item.Schedule.StartDate != "2027-01-12" {
			t.Fatalf("staged predecessor did not move dependent date: %+v", item.Schedule)
		}
	}
	_, err = repo.PlanSchedule.PublishRecordPlanDraft(ctx, planningActor(actor), project.ID, root.ID, planning.PublishRecordPlanDraftInput{
		PreviewRecordPlanDraftInput: request, PreviewHash: proposal.PreviewHash,
	})
	must(t, err)
}
