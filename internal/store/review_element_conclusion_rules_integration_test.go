package store_test

import (
	"slices"
	"testing"

	"ones.local/backend/internal/store"
	"ones.local/backend/internal/testworld/reviewfixture"
)

func TestReviewElementRulesUsePrivateEvidenceAndResolvedVotesOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := store.New(db)
	admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	owner := store.Principal{TenantID: admin.TenantID, MemberID: "chen"}
	project, err := createProjectInOwnSpace(repo, ctx, admin, store.CreateProjectInput{Name: "共享要素结论汇总"})
	must(t, err)
	_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), project.ID, owner.MemberID, "editor")
	must(t, err)

	definition := reviewElementConfiguration()
	private := definition.Types[1]
	private.ID, private.Key, private.Name, private.Visibility = "private-element", "private-element", "受限要素", "participants"
	definition.Types = append(definition.Types, private)
	definition.ReviewElements = []store.ProjectReviewElementDefinition{
		{Key: "published-proof", TargetTypeID: "element", WorkflowID: "element-flow", Title: "公开证据", ConclusionNodeID: "decide"},
		{Key: "private-proof", TargetTypeID: "private-element", WorkflowID: "element-flow", Title: "内部证据", ConclusionNodeID: "decide", Trimmable: true},
		{Key: "extra-proof", TargetTypeID: "element", WorkflowID: "element-flow", Title: "追加证据", ConclusionNodeID: "decide"},
	}
	node := &definition.Workflows[0].NodeFlow.Nodes[0]
	node.Completion = "all"
	node.PlanDeliverables.Generate = []store.ProjectPlanDeliverableGeneration{
		{ID: "public-slot", ElementKey: "published-proof"}, {ID: "private-slot", ElementKey: "private-proof"},
	}
	percent, quorum := 100, 1
	node.Conclusion = &store.ProjectNodeConclusion{
		Overall: store.NodeConclusionOverallRule, RequirePass: true, FallbackOptionID: "rework",
		Options: []store.ProjectNodeConclusionOption{
			{ID: "approved", Name: "全部通过", Outcome: store.NodeConclusionPassed},
			{ID: "partial", Name: "已有结论均通过", Outcome: store.NodeConclusionNeutral},
			{ID: "rework", Name: "返工", Outcome: store.NodeConclusionFailed},
		},
		Rules: []store.ProjectNodeConclusionRule{
			{Source: "elements", Comparison: "veto", OptionID: "rework", WhenOptionIDs: []string{"failed"}},
			{Source: "elements", Comparison: "unanimous", OptionID: "approved", WhenOptionIDs: []string{"passed"}, Quorum: &quorum},
			{Source: "elements", Comparison: "at_least", OptionID: "partial", WhenOptionIDs: []string{"passed"}, Percent: &percent},
		},
	}
	definition.Workflows[1].NodeFlow.Nodes[0].Conclusion.RequirePass = true
	_, err = publishProjectDefinition(ctx, repo, admin, project.ID, definition)
	must(t, err)

	create := func(title string) store.Record {
		t.Helper()
		record, err := createRecordForTest(repo, ctx, admin, project.ID, store.CreateRecordInput{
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
	decide := func(id, option string) store.RecordNodeFlow {
		t.Helper()
		record, err := readWorkItemRecord(repo, ctx, admin, project.ID, id)
		must(t, err)
		if !slices.Contains(record.RoleAssignments["owner"], admin.MemberID) {
			_, err = updateRecordForTest(repo, ctx, admin, project.ID, id, store.UpdateRecordInput{
				Revision: record.Revision, RoleAssignments: map[string][]string{"owner": {admin.MemberID}},
			})
			must(t, err)
		}
		flow, err := repo.RecordNodeFlow(ctx, admin, project.ID, id)
		must(t, err)
		flow, err = repo.ActOnRecordNode(ctx, admin, project.ID, id, "decide", store.RecordNodeActionInput{
			Revision: requireNodeState(t, flow, "decide", "active").ActionRevision, Attempt: 1, Action: "confirm", ConclusionID: option,
		})
		must(t, err)
		return flow
	}
	flowFor := func(id string) store.RecordNodeFlow {
		t.Helper()
		flow, err := repo.RecordNodeFlow(ctx, owner, project.ID, id)
		must(t, err)
		return flow
	}
	confirm := func(id string) store.RecordNodeFlow {
		t.Helper()
		current := flowFor(id)
		flow, err := repo.ActOnRecordNode(ctx, owner, project.ID, id, "review", store.RecordNodeActionInput{
			Revision: requireNodeState(t, current, "review", "active").ActionRevision, Attempt: 1, Action: "confirm", ConclusionID: "approved",
		})
		must(t, err)
		return flow
	}
	assertConclusion := func(flow store.RecordNodeFlow, state, option string) {
		t.Helper()
		node := requireNodeState(t, flow, "review", state)
		if node.Conclusion == nil || node.Conclusion.OptionID != option || node.Conclusion.Source != store.NodeConclusionSourceRule {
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
	plan, err := store.PlanningForTest(repo).RecordPlan(ctx, owner, project.ID, subject.ID)
	must(t, err)
	for _, row := range plan.Rows {
		if slices.ContainsFunc(row.GeneratedDeliverables, func(item store.RecordPlanGeneratedDeliverable) bool { return item.RecordID == privateID }) {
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

	_, err = setWorkItemArchived(repo, ctx, admin, project.ID, privateID, lifecycleFixtureRevision(t, repo, admin, project.ID, privateID), true)
	must(t, err)
	if node := requireNodeState(t, flowFor(subject.ID), "review", "active"); !node.CanSubmit || node.SubmissionRevision != votedNode.SubmissionRevision {
		t.Fatalf("archiving private evidence changed submission authority: %+v", node)
	}
	_, err = setWorkItemArchived(repo, ctx, admin, project.ID, privateID, lifecycleFixtureRevision(t, repo, admin, project.ID, privateID), false)
	must(t, err)
	decide(privateID, "go")
	ready := requireNodeState(t, flowFor(subject.ID), "review", "active")
	if !ready.CanSubmit || ready.SubmissionRevision != votedNode.SubmissionRevision {
		t.Fatalf("new private evidence changed submission authority: %+v", ready)
	}
	assertConclusion(confirm(subject.ID), "completed", "approved")

	trimPrivate := func(id string) store.RecordNodeFlow {
		t.Helper()
		current, err := repo.RecordNodeFlow(ctx, admin, project.ID, id)
		must(t, err)
		flow, err := store.ReviewForTest(repo).TrimRecordReviewElement(ctx, admin, project.ID, id, "review", reviewfixture.TrimRecordReviewElementInput{
			Revision: requireNodeState(t, current, "review", "active").TrimReviewElementRevision, Attempt: 1, DeliverableID: childID(id, "private-proof"),
		})
		must(t, err)
		return flow
	}
	trimmed := create("裁剪项退出全票计算")
	decide(childID(trimmed.ID, "published-proof"), "go")
	trimPrivate(trimmed.ID)
	assertConclusion(confirm(trimmed.ID), "completed", "approved")

	supplemented := create("追加项进入全票计算")
	decide(childID(supplemented.ID, "published-proof"), "go")
	flow := trimPrivate(supplemented.ID)
	_, err = store.ReviewForTest(repo).AddRecordReviewElement(ctx, admin, project.ID, supplemented.ID, "review", reviewfixture.AddRecordReviewElementInput{
		Revision: requireNodeState(t, flow, "review", "active").AddReviewElementRevision, Attempt: 1, ElementKey: "extra-proof",
	})
	must(t, err)
	assertConclusion(confirm(supplemented.ID), "completed", "partial")
}
