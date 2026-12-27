package planning_test

import (
	"net/http"
	"slices"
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

func TestRecordPlanNodeStartRuntimeOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	repo := projectfixture.New(db)
	actor := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID, RequestID: "plan-node-start"}
	space, err := repo.Definition.CreateSpace(ctx, definitionActorForTest(actor), "节点等待运行")
	must(t, err)
	config := batchWorkflowMigrationConfiguration()
	config.Types[0].IsTask, config.Types[1].IsTask = true, true
	flow := config.Workflows[0].NodeFlow
	flow.Nodes[1].ReturnToNodeIDs = []string{"intake"}
	flow.Nodes = append(flow.Nodes, configmodel.ProjectWorkflowNode{ID: "proof", Name: "检查", Completion: "any", RoleIDs: []string{"lead"}})
	flow.Edges = append(flow.Edges, configmodel.ProjectNodeEdge{From: "intake", To: "proof"})
	config.Workflows[1].Transitions = append(config.Workflows[1].Transitions, configmodel.ProjectWorkflowTransition{From: "closed", To: "open"})
	release := publishPlanTemplate(t, repo, actor, space.ID, config)
	project, err := repo.Definition.CreateProject(ctx, definitionActorForTest(actor), configmodel.CreateProjectInput{Name: "节点等待运行项目", SpaceID: space.ID, TemplateID: release.ID, TemplateRevision: release.Revision})
	must(t, err)
	create := func(kind, title, ownerID string) workitemmodel.Record {
		t.Helper()
		in := workitemmodel.CreateWorkItemInput{TypeID: kind, Title: title, OwnerID: ownerID}
		if kind == "delivery" {
			in.RoleAssignments = map[string][]string{"lead": {actor.MemberID}, "qa": {actor.MemberID}}
		}
		result, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(actor), project.ID, in, "")
		must(t, err)
		return result
	}
	read := func(record workitemmodel.Record) configmodel.RecordNodeFlow {
		t.Helper()
		result, err := repo.Nodes.RecordNodeFlow(ctx, workItemActor(actor), project.ID, record.ID)
		must(t, err)
		return result
	}
	confirm := func(current configmodel.RecordNodeFlow, node string, attempt int) configmodel.RecordNodeFlow {
		t.Helper()
		result, err := repo.Nodes.ActOnRecordNode(ctx, workItemActor(actor), project.ID, current.RecordID, node, workitemmodel.RecordNodeActionInput{
			Revision: nodeActionFixtureRevision(t, repo.Nodes, actor, project.ID, current.RecordID, node), Attempt: attempt, Action: "confirm",
		})
		must(t, err)
		return result
	}
	move := func(record workitemmodel.Record, status string) workitemmodel.Record {
		t.Helper()
		result, err := repo.WorkItems.UpdateRecord(ctx, workItemActor(actor), project.ID, record.ID, workitemtx.UpdateRecordTxInput{Revision: record.Revision, Status: &status})
		must(t, err)
		return result
	}
	link := func(root configmodel.RecordNodeFlow, target string, predecessors ...string) {
		t.Helper()
		set := make([]planningbiz.PlanActivityDependency, 0, len(predecessors))
		for _, predecessor := range predecessors {
			set = append(set, planningbiz.PlanActivityDependency{PredecessorID: predecessor, Kind: "finish_to_start"})
		}
		_, err := repo.Planning.UpdateRecordPlanActivityDependencies(ctx, planningActor(actor), project.ID, root.RecordID, planningbiz.UpdateRecordPlanActivityDependenciesInput{
			Revision: planActivityRevisionFixture(t, repo, actor, project.ID, root.RecordID, "node:"+root.RecordID+":"+target), TargetID: "node:" + root.RecordID + ":" + target, Set: set,
		})
		must(t, err)
	}
	assertState := func(current configmodel.RecordNodeFlow, status, id, state string, attempt int) {
		t.Helper()
		index := slices.IndexFunc(current.Nodes, func(node configmodel.RecordNode) bool { return node.NodeID == id })
		if current.Status != status || index < 0 || current.Nodes[index].State != state || current.Nodes[index].Attempt != attempt {
			t.Fatalf("wanted status and node %s/%s:%s:%d, got %+v", status, id, state, attempt, current)
		}
	}
	activationEvents := func(recordID, node string, attempt int, revision int64) int {
		t.Helper()
		var count int
		must(t, db.QueryRowContext(ctx, `SELECT count(*) FROM event_outbox WHERE tenant_id=$1 AND project_id=$2
			AND event_type='work_item.node_activated' AND payload->'resource'->>'id'=$3 AND payload->'data'->>'nodeId'=$4
			AND (payload->'data'->>'attempt')::integer=$5 AND (payload->'resource'->>'revision')::bigint=$6`,
			actor.TenantID, project.ID, recordID, node, attempt, revision).Scan(&count))
		return count
	}

	root := create("delivery", "同流程前置", "")
	prerequisite := create("issue", "可重新打开的前置任务", root.ID)
	link(read(root), "review", "record:"+prerequisite.ID, "node:"+root.ID+":proof")
	current := confirm(read(root), "intake", 1)
	assertState(current, "building", "review", "waiting", 0)
	if slices.ContainsFunc(current.Attempts, func(attempt configmodel.RecordNodeAttempt) bool { return attempt.NodeID == "review" }) {
		t.Fatal("waiting node acquired an attempt")
	}
	_, err = repo.Nodes.ActOnRecordNode(ctx, workItemActor(actor), project.ID, root.ID, "review", workitemmodel.RecordNodeActionInput{
		Revision: unrelatedNodeFixtureRevision, Attempt: 1, Action: "confirm",
	})
	requireDomainError(t, err, http.StatusConflict, "node_not_active")
	prerequisite = move(move(prerequisite, "reviewing"), "closed")
	if got := read(root); got.Revision != current.Revision {
		t.Fatalf("one of two prerequisites changed the dependent revision: %+v", got)
	}
	activated := confirm(current, "proof", 1)
	assertState(activated, "building", "review", "active", 1)
	attempt := workflowBatchAttempt(t, activated, "review", 1)
	proof := workflowBatchAttempt(t, activated, "proof", 1)
	if activated.Revision != current.Revision+1 || proof.ClosedAt == nil || attempt.OpenedAt.Before(*proof.ClosedAt) ||
		activationEvents(root.ID, "review", 1, activated.Revision) != 1 {
		t.Fatalf("candidate completion and dependent activation were not committed together: %+v", activated)
	}

	link(activated, "intake", "record:"+prerequisite.ID)
	prerequisite = move(prerequisite, "open")
	current = read(root)
	returned, err := repo.Nodes.ActOnRecordNode(ctx, workItemActor(actor), project.ID, root.ID, "review", workitemmodel.RecordNodeActionInput{
		Revision: nodeActionFixtureRevision(t, repo.Nodes, actor, project.ID, root.ID, "review"), Attempt: 1, Action: "return", TargetNodeID: "intake", Reason: "等待重新验证",
	})
	must(t, err)
	assertState(returned, "draft", "intake", "waiting", 0)
	assertState(read(root), "draft", "intake", "waiting", 0)
	if workflowBatchAttempt(t, returned, "intake", 1).InvalidatedAt == nil || activationEvents(root.ID, "intake", 2, returned.Revision) != 0 {
		t.Fatalf("return wait did not invalidate the previous attempt cleanly: %+v", returned)
	}
	move(move(prerequisite, "reviewing"), "closed")
	current = read(root)
	assertState(current, "draft", "intake", "active", 2)
	if current.Revision != returned.Revision+1 || activationEvents(root.ID, "intake", 2, current.Revision) != 1 {
		t.Fatalf("task completion did not resume the returned workflow exactly once: %+v", current)
	}

	root = create("delivery", "由子流程放行", "")
	upstream := create("delivery", "前置子流程", root.ID)
	link(read(root), "review", "record:"+upstream.ID)
	current = confirm(read(root), "intake", 1)
	assertState(current, "building", "review", "waiting", 0)
	source := confirm(read(upstream), "intake", 1)
	source = confirm(source, "proof", 1)
	assertState(read(root), "building", "review", "waiting", 0)
	source = confirm(source, "review", 1)
	assertState(source, "released", "review", "completed", 1)
	resumed := read(root)
	assertState(resumed, "building", "review", "active", 1)
	if resumed.Revision != current.Revision+1 || activationEvents(root.ID, "review", 1, resumed.Revision) != 1 {
		t.Fatalf("completion of the prerequisite node-workflow task did not wake the owner: %+v", resumed)
	}
}
