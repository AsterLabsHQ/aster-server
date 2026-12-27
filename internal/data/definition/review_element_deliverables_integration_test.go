package definition_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	planningmodel "github.com/AsterLabsHQ/aster-server/internal/biz/planning/model"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestReviewElementDeliverablesOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	repo := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID, RequestID: "elements-admin"}
	space, err := repo.Definition.CreateSpace(ctx, definitionActorForTest(admin), "评审要素空间")
	must(t, err)

	for name, change := range map[string]struct {
		code   string
		mutate func(*configmodel.ProjectPlanDeliverableGeneration)
	}{
		"unbound condition field": {"invalid_project_plan_deliverable_condition", func(entry *configmodel.ProjectPlanDeliverableGeneration) {
			entry.Conditions = []configmodel.ProjectNodeCondition{{FieldID: "checklist", Equals: json.RawMessage("true")}}
		}},
		"value for another type": {"invalid_project_plan_deliverable_values", func(entry *configmodel.ProjectPlanDeliverableGeneration) {
			entry.Values = map[string]json.RawMessage{"highload": json.RawMessage("true")}
		}},
	} {
		t.Run(name, func(t *testing.T) {
			// Each case uses its own space because saving a draft advances its revision.
			scratch, err := repo.Definition.CreateSpace(ctx, definitionActorForTest(admin), name)
			must(t, err)
			invalid := projectfixture.ReviewElementDefinition()
			change.mutate(&invalid.Workflows[0].NodeFlow.Nodes[0].PlanDeliverables.Generate[2])
			draft, err := saveNamedTemplateFixture(ctx, repo, admin, configmodel.CreateTemplateInput{SpaceID: scratch.ID, Name: "校验评审配置"}, invalid)
			must(t, err)
			_, err = repo.Definition.PublishTemplateDraft(ctx, definitionActorForTest(admin), draft.ID, configmodel.PublishProjectTemplateDraftInput{DraftRevision: draft.DraftRevision})
			requireDomainError(t, err, http.StatusBadRequest, change.code)
		})
	}
	_, err = saveNamedTemplateFixture(ctx, repo, admin, configmodel.CreateTemplateInput{SpaceID: space.ID, Name: "校验评审配置"}, configmodel.ProjectDefinition{Revision: 1, Workflows: []configmodel.ProjectWorkflow{{
		ID: "bad", Key: "bad", Name: "非法条件", InitialStatusID: "draft",
		Statuses: []configmodel.WorkflowStatus{{ID: "draft", Name: "待开始", Category: "todo"}},
		NodeFlow: &configmodel.ProjectNodeFlow{StartNodeID: "n", Nodes: []configmodel.ProjectWorkflowNode{{ID: "n", Name: "n", Completion: "any",
			PlanDeliverables: &configmodel.ProjectPlanDeliverables{Generate: []configmodel.ProjectPlanDeliverableGeneration{{ID: "x", TargetTypeID: "element",
				Title: "x", Conditions: []configmodel.ProjectNodeCondition{{FieldID: "highload", Equals: json.RawMessage("42")}}}}}}}},
	}}})
	requireDomainError(t, err, http.StatusBadRequest, "invalid_project_plan_deliverable_generation")

	release := publishDefinitionTemplate(t, repo, admin, space.ID, projectfixture.ReviewElementDefinition())
	project, err := repo.Definition.CreateProject(ctx, definitionActorForTest(admin), configmodel.CreateProjectInput{Name: "评审要素项目", SpaceID: space.ID, TemplateID: release.ID, TemplateRevision: release.Revision})
	must(t, err)
	create := func(title string, highload bool) workitemmodel.Record {
		t.Helper()
		item, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(admin), project.ID, workitemmodel.CreateWorkItemInput{TypeID: "requirement", Title: title,
			Values:          map[string]json.RawMessage{"highload": json.RawMessage(map[bool]string{true: "true", false: "false"}[highload])},
			RoleAssignments: map[string][]string{"pm": {admin.MemberID}}}, "")
		must(t, err)
		return item
	}
	elements := func(item workitemmodel.Record) []planningmodel.RecordPlanGeneratedDeliverable {
		t.Helper()
		plan, err := repo.Planning.RecordPlan(ctx, planningActor(admin), project.ID, item.ID)
		must(t, err)
		for _, row := range plan.Rows {
			if row.Kind == "node" && row.NodeID == "review" {
				return row.GeneratedDeliverables
			}
		}
		t.Fatalf("review node row missing from plan: %+v", plan.Rows)
		return nil
	}
	bindings := func(items []planningmodel.RecordPlanGeneratedDeliverable) []string {
		ids := make([]string, len(items))
		for i, item := range items {
			ids[i] = item.BindingID
		}
		return ids
	}

	ordinary := create("普通需求", false)
	highload := create("大促需求", true)
	ordinaryElements := elements(ordinary)
	if got := bindings(ordinaryElements); !slices.Equal(got, []string{"api", "ux"}) {
		t.Fatalf("ordinary requirement generated %v", got)
	}
	if got := bindings(elements(highload)); !slices.Equal(got, []string{"api", "perf", "ux"}) {
		t.Fatalf("high-load requirement generated %v", got)
	}
	api, err := repo.WorkItems.Record(ctx, workItemActor(admin), project.ID, ordinaryElements[0].RecordID)
	must(t, err)
	if string(api.Values["checklist"]) != `"契约、错误码、兼容性"` || api.Title != "接口设计" {
		t.Fatalf("generated element lost its prefilled values: %+v", api)
	}

	reviewNode := func(item workitemmodel.Record) configmodel.RecordNodeFlow {
		t.Helper()
		flow, err := repo.Nodes.RecordNodeFlow(ctx, workItemActor(admin), project.ID, item.ID)
		must(t, err)
		return flow
	}
	completeReview := func(item workitemmodel.Record) error {
		flow := reviewNode(item)
		_, err := repo.Nodes.ActOnRecordNode(ctx, workItemActor(admin), project.ID, item.ID, "review", workitemmodel.RecordNodeActionInput{
			Revision: nodeActionFixtureRevision(t, repo.Nodes, admin, project.ID, item.ID, "review"), Attempt: requireNodeState(t, flow, "review", "active").Attempt, Action: "confirm"})
		return err
	}
	requireDomainError(t, completeReview(ordinary), http.StatusConflict, "plan_deliverable_incomplete")

	// Each element owner records Go / Not go on the element; the review node reads them from the plan.
	_, err = repo.WorkItems.UpdateRecord(ctx, workItemActor(admin), project.ID, api.ID, workitemtx.UpdateRecordTxInput{Revision: api.Revision,
		RoleAssignments: map[string][]string{"owner": {admin.MemberID}}})
	must(t, err)
	elementFlow, err := repo.Nodes.RecordNodeFlow(ctx, workItemActor(admin), project.ID, api.ID)
	must(t, err)
	_, err = repo.Nodes.ActOnRecordNode(ctx, workItemActor(admin), project.ID, api.ID, "decide", workitemmodel.RecordNodeActionInput{Revision: nodeActionFixtureRevision(t, repo.Nodes, admin, project.ID, api.ID, "decide"),
		Attempt: requireNodeState(t, elementFlow, "decide", "active").Attempt, Action: "confirm", ConclusionID: "risk", Comment: "错误码待补充"})
	must(t, err)
	ordinaryElements = elements(ordinary)
	if conclusion := ordinaryElements[0].Conclusion; conclusion == nil || *conclusion != (planningmodel.RecordPlanDeliverableConclusion{
		NodeID: "decide", NodeName: "部门结论", OptionID: "risk", OptionName: "Go with risk", Outcome: configmodel.NodeConclusionPassed}) {
		t.Fatalf("element conclusion = %+v", ordinaryElements[0].Conclusion)
	}
	if ordinaryElements[1].Conclusion != nil {
		t.Fatalf("unreviewed element reported a conclusion: %+v", ordinaryElements[1])
	}

	// The skipped conditional element never blocks the ordinary requirement; the high-load one still waits for it.
	must(t, completeReview(ordinary))
	if flow := reviewNode(ordinary); flow.State != "completed" {
		t.Fatalf("ordinary review did not complete: %+v", flow)
	}
	requireDomainError(t, completeReview(highload), http.StatusConflict, "plan_deliverable_incomplete")
}
