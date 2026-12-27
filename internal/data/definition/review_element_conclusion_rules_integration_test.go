package definition_test

import (
	"encoding/json"
	"slices"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configengine"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	planningmodel "github.com/AsterLabsHQ/aster-server/internal/biz/planning/model"
	reviewmodel "github.com/AsterLabsHQ/aster-server/internal/biz/review/model"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestReviewElementRulesUsePrivateEvidenceAndResolvedVotesOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	repo := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	owner := testworld.Actor{TenantID: admin.TenantID, MemberID: "chen"}
	project, err := createDefinitionProject(ctx, repo, admin, configmodel.CreateProjectInput{Name: "共享要素结论汇总"})
	must(t, err)
	_, err = repo.Definition.SetProjectMember(ctx, definitionActorForTest(admin), project.ID, owner.MemberID, "editor")
	must(t, err)

	definition := projectfixture.ReviewElementDefinition()
	private := definition.Types[1]
	private.ID, private.Key, private.Name, private.Visibility = "private-element", "private-element", "受限要素", "participants"
	definition.Types = append(definition.Types, private)
	definition.ReviewElements = []configmodel.ProjectReviewElementDefinition{
		{Key: "published-proof", TargetTypeID: "element", WorkflowID: "element-flow", Title: "公开证据", ConclusionNodeID: "decide"},
		{Key: "private-proof", TargetTypeID: "private-element", WorkflowID: "element-flow", Title: "内部证据", ConclusionNodeID: "decide", Trimmable: true},
		{Key: "extra-proof", TargetTypeID: "element", WorkflowID: "element-flow", Title: "追加证据", ConclusionNodeID: "decide"},
	}
	node := &definition.Workflows[0].NodeFlow.Nodes[0]
	node.Completion = "all"
	node.PlanDeliverables.Generate = []configmodel.ProjectPlanDeliverableGeneration{
		{ID: "public-slot", ElementKey: "published-proof"}, {ID: "private-slot", ElementKey: "private-proof"},
	}
	percent, quorum := 100, 1
	node.Conclusion = &configmodel.ProjectNodeConclusion{
		Overall: configengine.NodeConclusionOverallRule, RequirePass: true, FallbackOptionID: "rework",
		Options: []configmodel.ProjectNodeConclusionOption{
			{ID: "approved", Name: "全部通过", Outcome: configmodel.NodeConclusionPassed},
			{ID: "partial", Name: "已有结论均通过", Outcome: configmodel.NodeConclusionNeutral},
			{ID: "rework", Name: "返工", Outcome: configmodel.NodeConclusionFailed},
		},
		Rules: []configmodel.ProjectNodeConclusionRule{
			{Source: "elements", Comparison: "veto", OptionID: "rework", WhenOptionIDs: []string{"failed"}},
			{Source: "elements", Comparison: "unanimous", OptionID: "approved", WhenOptionIDs: []string{"passed"}, Quorum: &quorum},
			{Source: "elements", Comparison: "at_least", OptionID: "partial", WhenOptionIDs: []string{"passed"}, Percent: &percent},
		},
	}
	definition.Workflows[1].NodeFlow.Nodes[0].Conclusion.RequirePass = true
	_, err = publishProjectDefinition(ctx, repo, admin, project.ID, definition)
	must(t, err)

	create := func(title string) workitemmodel.Record {
		t.Helper()
		record, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(admin), project.ID, workitemmodel.CreateWorkItemInput{
			TypeID: "requirement", Title: title, RoleAssignments: map[string][]string{"pm": {owner.MemberID}},
		}, "")
		must(t, err)
		return record
	}
	childID := func(sourceID, key string) string {
		t.Helper()
		var id string
		must(t, db.QueryRowContext(ctx, `SELECT deliverable_id FROM record_plan_generated_deliverables
			WHERE (tenant_id,project_id,source_id,source_node_id,element_key)=($1,$2,$3,'review',$4)`,
			admin.TenantID, project.ID, sourceID, key).Scan(&id))
		return id
	}
	decide := func(id, option string) configmodel.RecordNodeFlow {
		t.Helper()
		record, err := repo.WorkItems.Record(ctx, workItemActor(admin), project.ID, id)
		must(t, err)
		if !slices.Contains(record.RoleAssignments["owner"], admin.MemberID) {
			_, err = repo.WorkItems.UpdateRecord(ctx, workItemActor(admin), project.ID, id, workitemtx.UpdateRecordTxInput{
				Revision: record.Revision, RoleAssignments: map[string][]string{"owner": {admin.MemberID}},
			})
			must(t, err)
		}
		flow, err := repo.Nodes.RecordNodeFlow(ctx, workItemActor(admin), project.ID, id)
		must(t, err)
		flow, err = repo.Nodes.ActOnRecordNode(ctx, workItemActor(admin), project.ID, id, "decide", workitemmodel.RecordNodeActionInput{
			Revision: requireNodeState(t, flow, "decide", "active").ActionRevision, Attempt: 1, Action: "confirm", ConclusionID: option,
		})
		must(t, err)
		return flow
	}
	flowFor := func(id string) configmodel.RecordNodeFlow {
		t.Helper()
		flow, err := repo.Nodes.RecordNodeFlow(ctx, workItemActor(owner), project.ID, id)
		must(t, err)
		return flow
	}
	confirm := func(id string) configmodel.RecordNodeFlow {
		t.Helper()
		current := flowFor(id)
		flow, err := repo.Nodes.ActOnRecordNode(ctx, workItemActor(owner), project.ID, id, "review", workitemmodel.RecordNodeActionInput{
			Revision: requireNodeState(t, current, "review", "active").ActionRevision, Attempt: 1, Action: "confirm", ConclusionID: "approved",
		})
		must(t, err)
		return flow
	}
	assertConclusion := func(flow configmodel.RecordNodeFlow, state, option string) {
		t.Helper()
		node := requireNodeState(t, flow, "review", state)
		if node.Conclusion == nil || node.Conclusion.OptionID != option || node.Conclusion.Source != workitemmodel.NodeConclusionSourceRule {
			t.Fatalf("incorrect aggregate rule result: %+v", node)
		}
	}

	partiallyReviewed := create("尚有要素待评审")
	decide(childID(partiallyReviewed.ID, "published-proof"), "go")
	assertConclusion(confirm(partiallyReviewed.ID), "completed", "partial")

	subject := create("内部证据也参与")
	publicID, privateID := childID(subject.ID, "published-proof"), childID(subject.ID, "private-proof")
	decide(publicID, "go")
	initial := requireNodeState(t, flowFor(subject.ID), "review", "active")
	if !initial.CanSubmit || !initial.SubmissionRevision.Valid() {
		t.Fatalf("the assigned reviewer did not receive submission authority: %+v", initial)
	}
	privateFlow := decide(privateID, "nogo")
	if node := requireNodeState(t, privateFlow, "decide", "active"); node.Conclusion == nil || !node.Conclusion.Blocked {
		t.Fatalf("expected a persisted negative decision on the still-active child: %+v", node)
	}
	plan, err := repo.Planning.RecordPlan(ctx, planningActor(owner), project.ID, subject.ID)
	must(t, err)
	for _, row := range plan.Rows {
		if slices.ContainsFunc(row.GeneratedDeliverables, func(item planningmodel.RecordPlanGeneratedDeliverable) bool { return item.RecordID == privateID }) {
			t.Fatalf("the reviewer learned the private evidence: %+v", row)
		}
	}
	blocked := requireNodeState(t, flowFor(subject.ID), "review", "active")
	if !blocked.CanSubmit || blocked.SubmissionRevision != initial.SubmissionRevision || blocked.BlockingReason != "" {
		t.Fatalf("a private veto changed the public submission capability: %+v", blocked)
	}
	voted := confirm(subject.ID)
	assertConclusion(voted, "active", "rework")
	votedNode := requireNodeState(t, voted, "review", "active")

	_, err = repo.WorkItems.SetRecordArchived(ctx, workItemActor(admin), project.ID, privateID, lifecycleFixtureRevision(t, repo, admin, project.ID, privateID), true)
	must(t, err)
	if node := requireNodeState(t, flowFor(subject.ID), "review", "active"); !node.CanSubmit || node.SubmissionRevision != votedNode.SubmissionRevision {
		t.Fatalf("archiving private evidence changed submission authority: %+v", node)
	}
	_, err = repo.WorkItems.SetRecordArchived(ctx, workItemActor(admin), project.ID, privateID, lifecycleFixtureRevision(t, repo, admin, project.ID, privateID), false)
	must(t, err)
	decide(privateID, "go")
	ready := requireNodeState(t, flowFor(subject.ID), "review", "active")
	if !ready.CanSubmit || ready.SubmissionRevision != votedNode.SubmissionRevision {
		t.Fatalf("new private evidence changed submission authority: %+v", ready)
	}
	assertConclusion(confirm(subject.ID), "completed", "approved")

	trimPrivate := func(id string) configmodel.RecordNodeFlow {
		t.Helper()
		current, err := repo.Nodes.RecordNodeFlow(ctx, workItemActor(admin), project.ID, id)
		must(t, err)
		raw, err := repo.Reviews.TrimRecordReviewElement(ctx, reviewActor(admin), project.ID, id, "review", reviewmodel.TrimRecordReviewElementInput{
			Revision: requireNodeState(t, current, "review", "active").TrimReviewElementRevision, Attempt: 1, DeliverableID: childID(id, "private-proof"),
		})
		must(t, err)
		var flow configmodel.RecordNodeFlow
		must(t, json.Unmarshal(raw, &flow))
		return flow
	}
	trimmed := create("裁剪项退出全票计算")
	decide(childID(trimmed.ID, "published-proof"), "go")
	trimPrivate(trimmed.ID)
	assertConclusion(confirm(trimmed.ID), "completed", "approved")

	supplemented := create("追加项进入全票计算")
	decide(childID(supplemented.ID, "published-proof"), "go")
	flow := trimPrivate(supplemented.ID)
	_, err = repo.Reviews.AddRecordReviewElement(ctx, reviewActor(admin), project.ID, supplemented.ID, "review", reviewmodel.AddRecordReviewElementInput{
		Revision: requireNodeState(t, flow, "review", "active").AddReviewElementRevision, Attempt: 1, ElementKey: "extra-proof",
	})
	must(t, err)
	assertConclusion(confirm(supplemented.ID), "completed", "partial")
}
