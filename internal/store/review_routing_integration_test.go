package store_test

import (
	"encoding/json"
	"net/http"
	"testing"

	"ones.local/backend/internal/store"
)

// reviewRoutingConfiguration routes a failed review to rework and gates it on the API element's
// own conclusion.
func reviewRoutingConfiguration() store.SpaceConfiguration {
	config := reviewElementConfiguration()
	flow := config.Workflows[0].NodeFlow
	review := &flow.Nodes[0]
	review.Conclusion = &store.SpaceNodeConclusion{Options: []store.SpaceNodeConclusionOption{
		{ID: "go", Name: "通过", Outcome: store.NodeConclusionPassed},
		{ID: "nogo", Name: "不通过", Outcome: store.NodeConclusionFailed},
	}}
	review.PlanDeliverables.Generate[0].RequireConclusion = store.PlanDeliverableConclusionPassed
	review.PlanDeliverables.Generate[0].WorkflowID = "element-flow"
	flow.Nodes = append(flow.Nodes,
		store.SpaceWorkflowNode{ID: "rework", Name: "返修", Completion: "any", RoleIDs: []string{"pm"}},
		store.SpaceWorkflowNode{ID: "ship", Name: "排期", Completion: "any", RoleIDs: []string{"pm"}})
	flow.Edges = []store.SpaceNodeEdge{
		{From: "review", To: "rework", ConclusionIDs: []string{"nogo"}},
		{From: "review", To: "ship", Otherwise: true},
	}
	return config
}

func TestReviewConclusionRoutingAndElementGateOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := store.New(db)
	admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID, RequestID: "review-routing-admin"}

	for name, change := range map[string]struct {
		status int
		code   string
		mutate func(*store.SpaceConfiguration)
	}{
		"branch with otherwise": {http.StatusBadRequest, "invalid_space_node_edge_conclusion", func(config *store.SpaceConfiguration) {
			config.Workflows[0].NodeFlow.Edges[0].Otherwise = true
		}},
		"conclusion without required completion": {http.StatusBadRequest, "invalid_space_plan_deliverable_conclusion", func(config *store.SpaceConfiguration) {
			config.Workflows[0].NodeFlow.Nodes[0].PlanDeliverables.Generate[0].RequireCompletion = false
		}},
		"branch from a node without conclusion": {0, "invalid_space_node_edge_conclusion", func(config *store.SpaceConfiguration) {
			config.Workflows[0].NodeFlow.Nodes[0].Conclusion = nil
		}},
		"unknown branch conclusion": {0, "invalid_space_node_edge_conclusion", func(config *store.SpaceConfiguration) {
			config.Workflows[0].NodeFlow.Edges[0].ConclusionIDs = []string{"maybe"}
		}},
		"element workflow cannot conclude": {0, "invalid_space_plan_deliverable_conclusion", func(config *store.SpaceConfiguration) {
			config.Workflows[1].NodeFlow.Nodes[0].Conclusion = nil
		}},
	} {
		t.Run(name, func(t *testing.T) {
			scratch, err := repo.CreateSpace(ctx, admin, name)
			must(t, err)
			invalid := reviewRoutingConfiguration()
			change.mutate(&invalid)
			draft, err := repo.SaveSpaceDraft(ctx, admin, scratch.ID, invalid)
			if change.status != 0 {
				requireDomainError(t, err, change.status, change.code)
				return
			}
			must(t, err)
			_, err = repo.PublishSpaceDraft(ctx, admin, scratch.ID, draft.Revision)
			requireDomainError(t, err, http.StatusBadRequest, change.code)
		})
	}

	space, err := repo.CreateSpace(ctx, admin, "评审分支空间")
	must(t, err)
	release := publishAccessPolicyRelease(t, repo, admin, space.ID, reviewRoutingConfiguration())
	project, err := repo.CreateProject(ctx, admin, store.CreateProjectInput{Name: "评审分支项目", SpaceID: space.ID, SpaceReleaseRevision: release.Revision})
	must(t, err)

	nodeFlow := func(id string) store.RecordNodeFlow {
		t.Helper()
		flow, err := repo.RecordNodeFlow(ctx, admin, project.ID, id)
		must(t, err)
		return flow
	}
	act := func(id, nodeID, conclusionID string) error {
		flow := nodeFlow(id)
		_, err := repo.ActOnRecordNode(ctx, admin, project.ID, id, nodeID, store.RecordNodeActionInput{Revision: flow.Revision,
			Attempt: requireNodeState(t, flow, nodeID, "active").Attempt, Action: "confirm", ConclusionID: conclusionID})
		return err
	}
	// requirement creates a review whose API element has already concluded with elementConclusion.
	requirement := func(title, elementConclusion string) store.Record {
		t.Helper()
		item, err := repo.CreateRecord(ctx, admin, project.ID, store.CreateRecordInput{TypeID: "requirement", Title: title,
			Values:          map[string]json.RawMessage{"highload": json.RawMessage("false")},
			RoleAssignments: map[string][]string{"pm": {admin.MemberID}}}, "")
		must(t, err)
		plan, err := repo.RecordPlan(ctx, admin, project.ID, item.ID)
		must(t, err)
		for _, row := range plan.Rows {
			if row.Kind != "node" || row.NodeID != "review" {
				continue
			}
			for _, element := range row.GeneratedDeliverables {
				if element.BindingID != "api" {
					continue
				}
				record, err := repo.Record(ctx, admin, project.ID, element.RecordID)
				must(t, err)
				_, err = repo.UpdateRecord(ctx, admin, project.ID, record.ID, store.UpdateRecordInput{Revision: record.Revision,
					RoleAssignments: map[string][]string{"owner": {admin.MemberID}}})
				must(t, err)
				must(t, act(record.ID, "decide", elementConclusion))
				return item
			}
		}
		t.Fatalf("API element missing from review plan: %+v", plan.Rows)
		return store.Record{}
	}

	// A completed element whose conclusion failed keeps the review open even though it is done.
	blocked := requirement("要素未通过", "nogo")
	requireDomainError(t, act(blocked.ID, "review", "go"), http.StatusConflict, "plan_deliverable_conclusion_unmet")
	requireNodeState(t, nodeFlow(blocked.ID), "review", "active")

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
