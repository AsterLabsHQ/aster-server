package store_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"testing"

	"ones.local/backend/internal/store"
)

func reviewElementConfiguration() store.ProjectDefinition {
	statuses := []store.WorkflowStatus{{ID: "draft", Name: "待开始", Category: "todo"},
		{ID: "active", Name: "评审中", Category: "in_progress"}, {ID: "done", Name: "已完成", Category: "done"}}
	elementConclusion := &store.ProjectNodeConclusion{Options: []store.ProjectNodeConclusionOption{
		{ID: "go", Name: "Go", Outcome: store.NodeConclusionPassed},
		{ID: "risk", Name: "Go with risk", Outcome: store.NodeConclusionPassed},
		{ID: "nogo", Name: "Not go", Outcome: store.NodeConclusionFailed},
	}}
	return store.ProjectDefinition{
		Revision: 1,
		Types: []store.ProjectWorkItemType{
			{ID: "requirement", Key: "requirement", Name: "需求", RoleIDs: []string{"pm"},
				FieldBindings: []store.ProjectFieldBinding{{FieldID: "highload"}},
				WorkflowIDs:   []string{"requirement-review"}, DefaultWorkflowID: "requirement-review"},
			{ID: "element", Key: "element", Name: "评审要素", RoleIDs: []string{"owner"},
				FieldBindings: []store.ProjectFieldBinding{{FieldID: "checklist"}},
				WorkflowIDs:   []string{"element-flow"}, DefaultWorkflowID: "element-flow"},
		},
		Fields: []store.ProjectField{
			{ID: "highload", Key: "highload", Name: "高并发场景", Kind: "boolean"},
			{ID: "checklist", Key: "checklist", Name: "评审清单", Kind: "text"},
		},
		Roles: []store.ProjectRoleDefinition{{ID: "pm", Key: "pm", Name: "产品经理"}, {ID: "owner", Key: "owner", Name: "要素负责人"}},
		Workflows: []store.ProjectWorkflow{
			{ID: "requirement-review", Key: "requirement-review", Name: "需求评审", InitialStatusID: "draft", Statuses: statuses,
				NodeFlow: &store.ProjectNodeFlow{StartNodeID: "review", InProgressStatusID: "active", CompletedStatusID: "done",
					Nodes: []store.ProjectWorkflowNode{{ID: "review", Name: "评审会", Completion: "any", RoleIDs: []string{"pm"},
						PlanDeliverables: &store.ProjectPlanDeliverables{Generate: []store.ProjectPlanDeliverableGeneration{
							{ID: "api", TargetTypeID: "element", WorkflowID: "element-flow", ConclusionNodeID: "decide", Title: "接口设计", RequireCompletion: true,
								Values: map[string]json.RawMessage{"checklist": json.RawMessage(`"契约、错误码、兼容性"`)}},
							{ID: "perf", TargetTypeID: "element", Title: "容量评估", RequireCompletion: true,
								Conditions: []store.ProjectNodeCondition{{FieldID: "highload", Equals: json.RawMessage("true")}}},
							{ID: "ux", TargetTypeID: "element", Title: "交互走查"},
						}}}}}},
			{ID: "element-flow", Key: "element-flow", Name: "要素结论", InitialStatusID: "draft", Statuses: statuses,
				NodeFlow: &store.ProjectNodeFlow{StartNodeID: "decide", InProgressStatusID: "active", CompletedStatusID: "done",
					Nodes: []store.ProjectWorkflowNode{{ID: "decide", Name: "部门结论", Completion: "any", RoleIDs: []string{"owner"},
						Conclusion: elementConclusion}}}},
		},
	}
}

func TestReviewElementDeliverablesOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := newDefinitionTestStore(db)
	admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID, RequestID: "elements-admin"}
	space, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(admin), "评审要素空间")
	must(t, err)

	for name, change := range map[string]struct {
		code   string
		mutate func(*store.ProjectPlanDeliverableGeneration)
	}{
		"unbound condition field": {"invalid_project_plan_deliverable_condition", func(entry *store.ProjectPlanDeliverableGeneration) {
			entry.Conditions = []store.ProjectNodeCondition{{FieldID: "checklist", Equals: json.RawMessage("true")}}
		}},
		"value for another type": {"invalid_project_plan_deliverable_values", func(entry *store.ProjectPlanDeliverableGeneration) {
			entry.Values = map[string]json.RawMessage{"highload": json.RawMessage("true")}
		}},
	} {
		t.Run(name, func(t *testing.T) {
			// Each case uses its own space because saving a draft advances its revision.
			scratch, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(admin), name)
			must(t, err)
			invalid := reviewElementConfiguration()
			change.mutate(&invalid.Workflows[0].NodeFlow.Nodes[0].PlanDeliverables.Generate[2])
			draft, err := saveDefinitionFixtureDraft(ctx, repo, admin, scratch.ID, invalid)
			must(t, err)
			_, err = publishDefinitionFixtureDraft(ctx, repo, admin, scratch.ID, draft.Revision)
			requireDomainError(t, err, http.StatusBadRequest, change.code)
		})
	}
	_, err = saveDefinitionFixtureDraft(ctx, repo, admin, space.ID, store.ProjectDefinition{Revision: 1, Workflows: []store.ProjectWorkflow{{
		ID: "bad", Key: "bad", Name: "非法条件", InitialStatusID: "draft",
		Statuses: []store.WorkflowStatus{{ID: "draft", Name: "待开始", Category: "todo"}},
		NodeFlow: &store.ProjectNodeFlow{StartNodeID: "n", Nodes: []store.ProjectWorkflowNode{{ID: "n", Name: "n", Completion: "any",
			PlanDeliverables: &store.ProjectPlanDeliverables{Generate: []store.ProjectPlanDeliverableGeneration{{ID: "x", TargetTypeID: "element",
				Title: "x", Conditions: []store.ProjectNodeCondition{{FieldID: "highload", Equals: json.RawMessage("42")}}}}}}}},
	}}})
	requireDomainError(t, err, http.StatusBadRequest, "invalid_project_plan_deliverable_generation")

	release := publishDefinitionFixture(t, repo, admin, space.ID, reviewElementConfiguration())
	project, err := createProjectFromDefinition(ctx, repo, admin, store.CreateProjectInput{Name: "评审要素项目", SpaceID: space.ID}, release.Revision)
	must(t, err)
	create := func(title string, highload bool) store.Record {
		t.Helper()
		item, err := createRecordForTest(repo, ctx, admin, project.ID, store.CreateRecordInput{TypeID: "requirement", Title: title,
			Values:          map[string]json.RawMessage{"highload": json.RawMessage(map[bool]string{true: "true", false: "false"}[highload])},
			RoleAssignments: map[string][]string{"pm": {admin.MemberID}}}, "")
		must(t, err)
		return item
	}
	elements := func(item store.Record) []store.RecordPlanGeneratedDeliverable {
		t.Helper()
		plan, err := store.PlanningForTest(repo).RecordPlan(ctx, admin, project.ID, item.ID)
		must(t, err)
		for _, row := range plan.Rows {
			if row.Kind == "node" && row.NodeID == "review" {
				return row.GeneratedDeliverables
			}
		}
		t.Fatalf("review node row missing from plan: %+v", plan.Rows)
		return nil
	}
	bindings := func(items []store.RecordPlanGeneratedDeliverable) []string {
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
	api, err := readWorkItemRecord(repo, ctx, admin, project.ID, ordinaryElements[0].RecordID)
	must(t, err)
	if string(api.Values["checklist"]) != `"契约、错误码、兼容性"` || api.Title != "接口设计" {
		t.Fatalf("generated element lost its prefilled values: %+v", api)
	}

	reviewNode := func(item store.Record) store.RecordNodeFlow {
		t.Helper()
		flow, err := repo.RecordNodeFlow(ctx, admin, project.ID, item.ID)
		must(t, err)
		return flow
	}
	completeReview := func(item store.Record) error {
		flow := reviewNode(item)
		_, err := repo.ActOnRecordNode(ctx, admin, project.ID, item.ID, "review", store.RecordNodeActionInput{
			Revision: nodeActionFixtureRevision(t, repo, admin, project.ID, item.ID, "review"), Attempt: requireNodeState(t, flow, "review", "active").Attempt, Action: "confirm"})
		return err
	}
	requireDomainError(t, completeReview(ordinary), http.StatusConflict, "plan_deliverable_incomplete")

	// Each element owner records Go / Not go on the element; the review node reads them from the plan.
	_, err = updateRecordForTest(repo, ctx, admin, project.ID, api.ID, store.UpdateRecordInput{Revision: api.Revision,
		RoleAssignments: map[string][]string{"owner": {admin.MemberID}}})
	must(t, err)
	elementFlow, err := repo.RecordNodeFlow(ctx, admin, project.ID, api.ID)
	must(t, err)
	_, err = repo.ActOnRecordNode(ctx, admin, project.ID, api.ID, "decide", store.RecordNodeActionInput{Revision: nodeActionFixtureRevision(t, repo, admin, project.ID, api.ID, "decide"),
		Attempt: requireNodeState(t, elementFlow, "decide", "active").Attempt, Action: "confirm", ConclusionID: "risk", Comment: "错误码待补充"})
	must(t, err)
	ordinaryElements = elements(ordinary)
	if conclusion := ordinaryElements[0].Conclusion; conclusion == nil || *conclusion != (store.RecordPlanDeliverableConclusion{
		NodeID: "decide", NodeName: "部门结论", OptionID: "risk", OptionName: "Go with risk", Outcome: store.NodeConclusionPassed}) {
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
