package definition_test

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configengine"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

// reviewRoutingConfiguration routes a failed review to rework and gates it on the API element's
// own conclusion. The element flow's sign-off node also concludes, after the element's decision,
// so the gate must read the configured decision node rather than the latest conclusion.
func reviewRoutingConfiguration() configmodel.ProjectDefinition {
	config := projectfixture.ReviewElementDefinition()
	flow := config.Workflows[0].NodeFlow
	review := &flow.Nodes[0]
	review.Conclusion = &configmodel.ProjectNodeConclusion{Options: []configmodel.ProjectNodeConclusionOption{
		{ID: "go", Name: "通过", Outcome: configmodel.NodeConclusionPassed},
		{ID: "nogo", Name: "不通过", Outcome: configmodel.NodeConclusionFailed},
	}}
	review.PlanDeliverables.Generate[0].RequireConclusion = configengine.PlanDeliverableConclusionPassed
	review.PlanDeliverables.Generate[0].WorkflowID = "element-flow"
	flow.Nodes = append(flow.Nodes,
		configmodel.ProjectWorkflowNode{ID: "rework", Name: "返修", Completion: "any", RoleIDs: []string{"pm"}},
		configmodel.ProjectWorkflowNode{ID: "ship", Name: "排期", Completion: "any", RoleIDs: []string{"pm"}})
	flow.Edges = []configmodel.ProjectNodeEdge{
		{From: "review", To: "rework", ConclusionIDs: []string{"nogo"}},
		{From: "review", To: "ship", Otherwise: true},
	}
	element := config.Workflows[1].NodeFlow
	element.Nodes = append(element.Nodes, configmodel.ProjectWorkflowNode{ID: "signoff", Name: "签字", Completion: "any", RoleIDs: []string{"owner"},
		Conclusion: &configmodel.ProjectNodeConclusion{Options: []configmodel.ProjectNodeConclusionOption{{ID: "ok", Name: "确认", Outcome: configmodel.NodeConclusionPassed},
			{ID: "hold", Name: "暂缓", Outcome: configmodel.NodeConclusionNeutral}}}})
	element.Edges = []configmodel.ProjectNodeEdge{{From: "decide", To: "signoff"}}
	return config
}

func TestReviewConclusionRoutingAndElementGateOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	repo := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID, RequestID: "review-routing-admin"}

	for name, change := range map[string]struct {
		status int
		code   string
		mutate func(*configmodel.ProjectDefinition)
	}{
		"branch with otherwise": {http.StatusBadRequest, "invalid_project_node_edge_conclusion", func(config *configmodel.ProjectDefinition) {
			config.Workflows[0].NodeFlow.Edges[0].Otherwise = true
		}},
		"conclusion without required completion": {http.StatusBadRequest, "invalid_project_plan_deliverable_conclusion", func(config *configmodel.ProjectDefinition) {
			config.Workflows[0].NodeFlow.Nodes[0].PlanDeliverables.Generate[0].RequireCompletion = false
		}},
		"branch from a node without conclusion": {0, "invalid_project_node_edge_conclusion", func(config *configmodel.ProjectDefinition) {
			config.Workflows[0].NodeFlow.Nodes[0].Conclusion = nil
		}},
		"unknown branch conclusion": {0, "invalid_project_node_edge_conclusion", func(config *configmodel.ProjectDefinition) {
			config.Workflows[0].NodeFlow.Edges[0].ConclusionIDs = []string{"maybe"}
		}},
		"element workflow cannot conclude": {0, "invalid_project_plan_deliverable_conclusion", func(config *configmodel.ProjectDefinition) {
			config.Workflows[1].NodeFlow.Nodes[0].Conclusion = nil
		}},
		"conclusion requirement without a node": {http.StatusBadRequest, "invalid_project_plan_deliverable_conclusion", func(config *configmodel.ProjectDefinition) {
			config.Workflows[0].NodeFlow.Nodes[0].PlanDeliverables.Generate[0].ConclusionNodeID = ""
		}},
		"unknown conclusion node": {0, "invalid_project_plan_deliverable_conclusion", func(config *configmodel.ProjectDefinition) {
			config.Workflows[0].NodeFlow.Nodes[0].PlanDeliverables.Generate[0].ConclusionNodeID = "approve"
		}},
		// The perf element is generated only for high-load requirements.
		"restricted generation condition": {0, "restricted_plan_deliverable_condition_field", func(config *configmodel.ProjectDefinition) {
			config.Types[0].FieldBindings[0].ReadRoleIDs = []string{"pm"}
		}},
	} {
		t.Run(name, func(t *testing.T) {
			scratch, err := repo.Definition.CreateSpace(ctx, definitionActorForTest(admin), name)
			must(t, err)
			invalid := reviewRoutingConfiguration()
			change.mutate(&invalid)
			draft, err := saveNamedTemplateFixture(ctx, repo, admin, configmodel.CreateTemplateInput{SpaceID: scratch.ID, Name: "校验评审配置"}, invalid)
			if change.status != 0 {
				requireDomainError(t, err, change.status, change.code)
				return
			}
			must(t, err)
			_, err = repo.Definition.PublishTemplateDraft(ctx, definitionActorForTest(admin), draft.ID, configmodel.PublishProjectTemplateDraftInput{DraftRevision: draft.DraftRevision})
			requireDomainError(t, err, http.StatusBadRequest, change.code)
		})
	}

	space, err := repo.Definition.CreateSpace(ctx, definitionActorForTest(admin), "评审分支空间")
	must(t, err)
	release := publishDefinitionTemplate(t, repo, admin, space.ID, reviewRoutingConfiguration())
	project, err := repo.Definition.CreateProject(ctx, definitionActorForTest(admin), configmodel.CreateProjectInput{Name: "评审分支项目", SpaceID: space.ID, TemplateID: release.ID, TemplateRevision: release.Revision})
	must(t, err)

	nodeFlow := func(id string) configmodel.RecordNodeFlow {
		t.Helper()
		flow, err := repo.Nodes.RecordNodeFlow(ctx, workItemActor(admin), project.ID, id)
		must(t, err)
		return flow
	}
	act := func(id, nodeID, conclusionID string) error {
		flow := nodeFlow(id)
		_, err := repo.Nodes.ActOnRecordNode(ctx, workItemActor(admin), project.ID, id, nodeID, workitemmodel.RecordNodeActionInput{Revision: nodeActionFixtureRevision(t, repo.Nodes, admin, project.ID, id, nodeID),
			Attempt: requireNodeState(t, flow, nodeID, "active").Attempt, Action: "confirm", ConclusionID: conclusionID})
		return err
	}
	// requirement creates a review whose API element has already concluded with elementConclusion.
	requirement := func(title, elementConclusion string) workitemmodel.Record {
		t.Helper()
		item, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(admin), project.ID, workitemmodel.CreateWorkItemInput{TypeID: "requirement", Title: title,
			Values:          map[string]json.RawMessage{"highload": json.RawMessage("false")},
			RoleAssignments: map[string][]string{"pm": {admin.MemberID}}}, "")
		must(t, err)
		plan, err := repo.Planning.RecordPlan(ctx, planningActor(admin), project.ID, item.ID)
		must(t, err)
		for _, row := range plan.Rows {
			if row.Kind != "node" || row.NodeID != "review" {
				continue
			}
			for _, element := range row.GeneratedDeliverables {
				if element.BindingID != "api" {
					continue
				}
				record, err := repo.WorkItems.Record(ctx, workItemActor(admin), project.ID, element.RecordID)
				must(t, err)
				_, err = repo.WorkItems.UpdateRecord(ctx, workItemActor(admin), project.ID, record.ID, workitemtx.UpdateRecordTxInput{Revision: record.Revision,
					RoleAssignments: map[string][]string{"owner": {admin.MemberID}}})
				must(t, err)
				must(t, act(record.ID, "decide", elementConclusion))
				must(t, act(record.ID, "signoff", "ok"))
				return item
			}
		}
		t.Fatalf("API element missing from review plan: %+v", plan.Rows)
		return workitemmodel.Record{}
	}

	// A completed element whose decision failed keeps the review open even though it is done and
	// its later sign-off passed.
	blocked := requirement("要素未通过", "nogo")
	requireDomainError(t, act(blocked.ID, "review", "go"), http.StatusConflict, "plan_deliverable_conclusion_unmet")
	requireNodeState(t, nodeFlow(blocked.ID), "review", "active")
	plan, err := repo.Planning.RecordPlan(ctx, planningActor(admin), project.ID, blocked.ID)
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
