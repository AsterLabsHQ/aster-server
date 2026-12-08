package store_test

import (
	"encoding/json"
	"net/http"
	"testing"

	"ones.local/backend/internal/store"
)

// reviewRoutingConfiguration routes a failed review to rework and gates it on the API element's
// own conclusion. The element flow's sign-off node also concludes, after the element's decision,
// so the gate must read the configured decision node rather than the latest conclusion.
func reviewRoutingConfiguration() store.ProjectDefinition {
	config := reviewElementConfiguration()
	flow := config.Workflows[0].NodeFlow
	review := &flow.Nodes[0]
	review.Conclusion = &store.ProjectNodeConclusion{Options: []store.ProjectNodeConclusionOption{
		{ID: "go", Name: "通过", Outcome: store.NodeConclusionPassed},
		{ID: "nogo", Name: "不通过", Outcome: store.NodeConclusionFailed},
	}}
	review.PlanDeliverables.Generate[0].RequireConclusion = store.PlanDeliverableConclusionPassed
	review.PlanDeliverables.Generate[0].WorkflowID = "element-flow"
	flow.Nodes = append(flow.Nodes,
		store.ProjectWorkflowNode{ID: "rework", Name: "返修", Completion: "any", RoleIDs: []string{"pm"}},
		store.ProjectWorkflowNode{ID: "ship", Name: "排期", Completion: "any", RoleIDs: []string{"pm"}})
	flow.Edges = []store.ProjectNodeEdge{
		{From: "review", To: "rework", ConclusionIDs: []string{"nogo"}},
		{From: "review", To: "ship", Otherwise: true},
	}
	element := config.Workflows[1].NodeFlow
	element.Nodes = append(element.Nodes, store.ProjectWorkflowNode{ID: "signoff", Name: "签字", Completion: "any", RoleIDs: []string{"owner"},
		Conclusion: &store.ProjectNodeConclusion{Options: []store.ProjectNodeConclusionOption{{ID: "ok", Name: "确认", Outcome: store.NodeConclusionPassed},
			{ID: "hold", Name: "暂缓", Outcome: store.NodeConclusionNeutral}}}})
	element.Edges = []store.ProjectNodeEdge{{From: "decide", To: "signoff"}}
	return config
}

func TestReviewConclusionRoutingAndElementGateOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := newDefinitionTestStore(db)
	admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID, RequestID: "review-routing-admin"}

	for name, change := range map[string]struct {
		status int
		code   string
		mutate func(*store.ProjectDefinition)
	}{
		"branch with otherwise": {http.StatusBadRequest, "invalid_project_node_edge_conclusion", func(config *store.ProjectDefinition) {
			config.Workflows[0].NodeFlow.Edges[0].Otherwise = true
		}},
		"conclusion without required completion": {http.StatusBadRequest, "invalid_project_plan_deliverable_conclusion", func(config *store.ProjectDefinition) {
			config.Workflows[0].NodeFlow.Nodes[0].PlanDeliverables.Generate[0].RequireCompletion = false
		}},
		"branch from a node without conclusion": {0, "invalid_project_node_edge_conclusion", func(config *store.ProjectDefinition) {
			config.Workflows[0].NodeFlow.Nodes[0].Conclusion = nil
		}},
		"unknown branch conclusion": {0, "invalid_project_node_edge_conclusion", func(config *store.ProjectDefinition) {
			config.Workflows[0].NodeFlow.Edges[0].ConclusionIDs = []string{"maybe"}
		}},
		"element workflow cannot conclude": {0, "invalid_project_plan_deliverable_conclusion", func(config *store.ProjectDefinition) {
			config.Workflows[1].NodeFlow.Nodes[0].Conclusion = nil
		}},
		"conclusion requirement without a node": {http.StatusBadRequest, "invalid_project_plan_deliverable_conclusion", func(config *store.ProjectDefinition) {
			config.Workflows[0].NodeFlow.Nodes[0].PlanDeliverables.Generate[0].ConclusionNodeID = ""
		}},
		"unknown conclusion node": {0, "invalid_project_plan_deliverable_conclusion", func(config *store.ProjectDefinition) {
			config.Workflows[0].NodeFlow.Nodes[0].PlanDeliverables.Generate[0].ConclusionNodeID = "approve"
		}},
		// The perf element is generated only for high-load requirements.
		"restricted generation condition": {0, "restricted_plan_deliverable_condition_field", func(config *store.ProjectDefinition) {
			config.Types[0].FieldBindings[0].ReadRoleIDs = []string{"pm"}
		}},
	} {
		t.Run(name, func(t *testing.T) {
			scratch, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(admin), name)
			must(t, err)
			invalid := reviewRoutingConfiguration()
			change.mutate(&invalid)
			draft, err := saveDefinitionFixtureDraft(ctx, repo, admin, scratch.ID, invalid)
			if change.status != 0 {
				requireDomainError(t, err, change.status, change.code)
				return
			}
			must(t, err)
			_, err = publishDefinitionFixtureDraft(ctx, repo, admin, scratch.ID, draft.Revision)
			requireDomainError(t, err, http.StatusBadRequest, change.code)
		})
	}

	space, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(admin), "评审分支空间")
	must(t, err)
	release := publishDefinitionFixture(t, repo, admin, space.ID, reviewRoutingConfiguration())
	project, err := createProjectFromDefinition(ctx, repo, admin, store.CreateProjectInput{Name: "评审分支项目", SpaceID: space.ID}, release.Revision)
	must(t, err)

	nodeFlow := func(id string) store.RecordNodeFlow {
		t.Helper()
		flow, err := repo.RecordNodeFlow(ctx, admin, project.ID, id)
		must(t, err)
		return flow
	}
	act := func(id, nodeID, conclusionID string) error {
		flow := nodeFlow(id)
		_, err := repo.ActOnRecordNode(ctx, admin, project.ID, id, nodeID, store.RecordNodeActionInput{Revision: nodeActionFixtureRevision(t, repo, admin, project.ID, id, nodeID),
			Attempt: requireNodeState(t, flow, nodeID, "active").Attempt, Action: "confirm", ConclusionID: conclusionID})
		return err
	}
	// requirement creates a review whose API element has already concluded with elementConclusion.
	requirement := func(title, elementConclusion string) store.Record {
		t.Helper()
		item, err := createRecordForTest(repo, ctx, admin, project.ID, store.CreateRecordInput{TypeID: "requirement", Title: title,
			Values:          map[string]json.RawMessage{"highload": json.RawMessage("false")},
			RoleAssignments: map[string][]string{"pm": {admin.MemberID}}}, "")
		must(t, err)
		plan, err := store.PlanningForTest(repo).RecordPlan(ctx, admin, project.ID, item.ID)
		must(t, err)
		for _, row := range plan.Rows {
			if row.Kind != "node" || row.NodeID != "review" {
				continue
			}
			for _, element := range row.GeneratedDeliverables {
				if element.BindingID != "api" {
					continue
				}
				record, err := readWorkItemRecord(repo, ctx, admin, project.ID, element.RecordID)
				must(t, err)
				_, err = updateRecordForTest(repo, ctx, admin, project.ID, record.ID, store.UpdateRecordInput{Revision: record.Revision,
					RoleAssignments: map[string][]string{"owner": {admin.MemberID}}})
				must(t, err)
				must(t, act(record.ID, "decide", elementConclusion))
				must(t, act(record.ID, "signoff", "ok"))
				return item
			}
		}
		t.Fatalf("API element missing from review plan: %+v", plan.Rows)
		return store.Record{}
	}

	// A completed element whose decision failed keeps the review open even though it is done and
	// its later sign-off passed.
	blocked := requirement("要素未通过", "nogo")
	requireDomainError(t, act(blocked.ID, "review", "go"), http.StatusConflict, "plan_deliverable_conclusion_unmet")
	requireNodeState(t, nodeFlow(blocked.ID), "review", "active")
	plan, err := store.PlanningForTest(repo).RecordPlan(ctx, admin, project.ID, blocked.ID)
	must(t, err)
	for _, row := range plan.Rows {
		for _, element := range row.GeneratedDeliverables {
			if element.BindingID == "api" && (element.Conclusion == nil || element.Conclusion.NodeID != "decide" ||
				element.Conclusion.OptionID != "nogo") {
				t.Fatalf("API element shows %+v instead of its decision", element.Conclusion)
			}
		}
	}

	// A failed review takes the rework branch; a passed one takes the otherwise branch.
	rework := requirement("评审不通过", "risk")
	must(t, act(rework.ID, "review", "nogo"))
	flow := nodeFlow(rework.ID)
	requireNodeState(t, flow, "rework", "active")
	requireNodeState(t, flow, "ship", "skipped")

	ship := requirement("评审通过", "go")
	must(t, act(ship.ID, "review", "go"))
	flow = nodeFlow(ship.ID)
	requireNodeState(t, flow, "ship", "active")
	requireNodeState(t, flow, "rework", "skipped")
}
