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
	root, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(actor), project.ID, workitemmodel.CreateWorkItemInput{TypeID: "delivery", Title: "计划"}, "")
	must(t, err)
	create := func(title string) workitemmodel.Record {
		t.Helper()
		result, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(actor), project.ID, workitemmodel.CreateWorkItemInput{TypeID: "draft-task", Title: title, OwnerID: root.ID}, "")
		must(t, err)
		return result
	}
	left, right := create("制备"), create("装配")
	leftRow, rightRow := "record:"+left.ID, "record:"+right.ID
	const finishToStart = "finish_to_start"
	_, err = repo.Planning.UpdateRecordPlanTaskDependencies(ctx, planningActor(actor), project.ID, root.ID, right.ID, planningbiz.UpdateRecordPlanTaskDependenciesInput{
		Revision: planActivityRevisionFixture(t, repo, actor, project.ID, root.ID, "record:"+right.ID), Set: []planningbiz.TaskDependency{{PredecessorID: left.ID, Kind: finishToStart}},
	})
	must(t, err)
	save := func(revision planningbiz.RecordPlanDraftRevision, edits ...planningbiz.RecordPlanDraftEdit) planningbiz.RecordPlanDraft {
		t.Helper()
		result, err := repo.Planning.SaveRecordPlanDraft(ctx, planningActor(actor), project.ID, root.ID, planningbiz.SaveRecordPlanDraftInput{Revision: revision, Changes: edits})
		must(t, err)
		return result
	}
	preview := func(revision planningbiz.RecordPlanDraftRevision) (planningbiz.RecordPlanDraftPreview, error) {
		return repo.Planning.PreviewRecordPlanDraft(ctx, planningActor(actor), project.ID, root.ID, planningbiz.PreviewRecordPlanDraftInput{Revision: revision})
	}
	load := func() planningbiz.RecordPlan {
		t.Helper()
		plan, err := repo.Planning.RecordPlan(ctx, planningActor(actor), project.ID, root.ID)
		must(t, err)
		return plan
	}
	initialDraft, err := repo.Planning.RecordPlanDraft(ctx, planningActor(actor), project.ID, root.ID)
	must(t, err)
	first := save(initialDraft.Revision, planningbiz.RecordPlanDraftEdit{
		RowID: leftRow, Dependencies: &[]planningbiz.PlanActivityDependency{{PredecessorID: rightRow, Kind: finishToStart}},
	})
	_, err = preview(first.Revision)
	requireDomainError(t, err, http.StatusConflict, "plan_activity_dependency_cycle")
	second := save(first.Revision, planningbiz.RecordPlanDraftEdit{RowID: rightRow, Dependencies: &[]planningbiz.PlanActivityDependency{}})
	proposal, err := preview(second.Revision)
	must(t, err)
	for _, row := range load().Rows {
		if row.ID == rightRow && (len(row.TaskDependencies) != 1 || row.TaskDependencies[0].PredecessorID != left.ID) {
			t.Fatalf("draft preview changed the live graph: %+v", row.TaskDependencies)
		}
	}
	published, err := repo.PlanSchedule.PublishRecordPlanDraft(ctx, planningActor(actor), project.ID, root.ID, planningbiz.PublishRecordPlanDraftInput{
		PreviewRecordPlanDraftInput: planningbiz.PreviewRecordPlanDraftInput{Revision: second.Revision}, PreviewHash: proposal.PreviewHash,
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
	rules := []planningbiz.RecordPlanDateRule{{SourceRowID: rightRow, SourceDate: "finish", TargetRowID: intake, TargetDate: "start"}}
	_, err = repo.Planning.UpdateRecordPlanDateRules(ctx, planningActor(actor), project.ID, root.ID, planningbiz.UpdateRecordPlanDateRulesInput{
		RecordRevision: plan.WorkItemRevision, Revision: planSettingsRevisionValueFixture(plan), Rules: &rules,
	})
	must(t, err)
	third := save(published.Revision, planningbiz.RecordPlanDraftEdit{RowID: rightRow, Dependencies: &[]planningbiz.PlanActivityDependency{{PredecessorID: intake, Kind: finishToStart}}})
	_, err = preview(third.Revision)
	requireDomainError(t, err, http.StatusConflict, "record_plan_schedule_cycle")
	executionOnly := false
	fourth := save(third.Revision, planningbiz.RecordPlanDraftEdit{RowID: rightRow, Dependencies: &[]planningbiz.PlanActivityDependency{{PredecessorID: intake, Kind: finishToStart, ScheduleLinked: &executionOnly}}})
	proposal, err = preview(fourth.Revision)
	must(t, err)
	published, err = repo.PlanSchedule.PublishRecordPlanDraft(ctx, planningActor(actor), project.ID, root.ID, planningbiz.PublishRecordPlanDraftInput{
		PreviewRecordPlanDraftInput: planningbiz.PreviewRecordPlanDraftInput{Revision: fourth.Revision}, PreviewHash: proposal.PreviewHash,
	})
	must(t, err)
	for _, row := range load().Rows {
		if row.ID == rightRow && (len(row.ActivityDependencies) != 1 || row.ActivityDependencies[0].PredecessorID != intake ||
			row.ActivityDependencies[0].ScheduleLinked == nil || *row.ActivityDependencies[0].ScheduleLinked) {
			t.Fatalf("execution-only node dependency did not publish: %+v", row.ActivityDependencies)
		}
	}
	plan = load()
	_, err = repo.Planning.UpdateRecordPlanDateRules(ctx, planningActor(actor), project.ID, root.ID, planningbiz.UpdateRecordPlanDateRulesInput{
		RecordRevision: plan.WorkItemRevision, Revision: planSettingsRevisionValueFixture(plan), Rules: &[]planningbiz.RecordPlanDateRule{},
	})
	must(t, err)
	for _, row := range plan.Rows {
		if row.ID == leftRow {
			_, err = repo.Planning.UpdateRecordPlanTaskDependencies(ctx, planningActor(actor), project.ID, root.ID, left.ID, planningbiz.UpdateRecordPlanTaskDependenciesInput{
				Revision: planActivityRevisionFixture(t, repo, actor, project.ID, root.ID, "record:"+left.ID), Remove: []string{right.ID},
			})
			must(t, err)
		}
	}
	fifth := save(published.Revision,
		planningbiz.RecordPlanDraftEdit{RowID: leftRow, Dependencies: &[]planningbiz.PlanActivityDependency{{PredecessorID: rightRow, Kind: finishToStart}}},
		planningbiz.RecordPlanDraftEdit{RowID: rightRow, Dates: &planningbiz.RecordPlanDraftDates{StartDate: "2027-01-11", DueDate: "2027-01-11"}})
	request := planningbiz.PreviewRecordPlanDraftInput{Revision: fifth.Revision, Direction: "forward"}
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
	_, err = repo.PlanSchedule.PublishRecordPlanDraft(ctx, planningActor(actor), project.ID, root.ID, planningbiz.PublishRecordPlanDraftInput{
		PreviewRecordPlanDraftInput: request, PreviewHash: proposal.PreviewHash,
	})
	must(t, err)
}
