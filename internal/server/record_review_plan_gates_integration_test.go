package server_test

import (
	"slices"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configengine"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	planningbiz "github.com/AsterLabsHQ/aster-server/internal/biz/planning"
	planningmodel "github.com/AsterLabsHQ/aster-server/internal/biz/planning/model"
	reviewmodel "github.com/AsterLabsHQ/aster-server/internal/biz/review/model"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestRecordReviewPlanGateStatesAndVisibleCountsOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	repo := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	viewer := testworld.Actor{TenantID: admin.TenantID, MemberID: "chen"}
	project, err := createAPITestProjectInOwnSpace(t, repo, admin, configmodel.CreateProjectInput{Name: "计划表评审门禁"})
	must(t, err)
	_, err = repo.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, admin), project.ID, viewer.MemberID, "viewer")
	must(t, err)

	definition := projectfixture.ReviewElementDefinition()
	private := definition.Types[1]
	private.ID, private.Key, private.Name, private.Visibility = "private-element", "private-element", "受限要素", "participants"
	definition.Types = append(definition.Types, private)
	definition.ReviewElements = []configmodel.ProjectReviewElementDefinition{
		{Key: "accepted", TargetTypeID: "element", WorkflowID: "element-flow", Title: "已通过", RequireCompletion: true,
			ConclusionNodeID: "decide", RequireConclusion: configengine.PlanDeliverableConclusionPassed},
		{Key: "failed", TargetTypeID: "element", WorkflowID: "element-flow", Title: "未通过", RequireCompletion: true,
			ConclusionNodeID: "decide", RequireConclusion: configengine.PlanDeliverableConclusionPassed},
		{Key: "pending", TargetTypeID: "element", Title: "未提交", RequireCompletion: true},
		{Key: "trimmed", TargetTypeID: "element", Title: "可裁剪", RequireCompletion: true, Trimmable: true},
		{Key: "private", TargetTypeID: "private-element", Title: "受限要素"},
	}
	node := &definition.Workflows[0].NodeFlow.Nodes[0]
	node.PlanDeliverables.Generate = nil
	for _, item := range definition.ReviewElements {
		node.PlanDeliverables.Generate = append(node.PlanDeliverables.Generate,
			configmodel.ProjectPlanDeliverableGeneration{ID: item.Key + "-slot", ElementKey: item.Key})
	}
	_, err = publishAPITestDefinition(ctx, repo.Definition, definitionActorForAPITest(t, admin), project.ID, definition)
	must(t, err)

	createReview := func(title string) workitemmodel.Record {
		t.Helper()
		record, err := createAPITestRecord(t, repo.WorkItems, ctx, admin, project.ID, workitemmodel.CreateWorkItemInput{
			TypeID: "requirement", Title: title, RoleAssignments: map[string][]string{"pm": {admin.MemberID}},
		}, "")
		must(t, err)
		return record
	}
	bindingID := func(sourceID, key string) string {
		t.Helper()
		var id string
		must(t, db.QueryRowContext(ctx, `SELECT deliverable_id FROM record_plan_generated_deliverables
			WHERE (tenant_id,project_id,source_id,source_node_id,element_key)=($1,$2,$3,'review',$4)`,
			admin.TenantID, project.ID, sourceID, key).Scan(&id))
		return id
	}
	decide := func(sourceID, key, outcome string) {
		t.Helper()
		id := bindingID(sourceID, key)
		record, err := repo.WorkItems.Record(ctx, workItemActorForAPITest(t, admin), project.ID, id)
		must(t, err)
		_, err = updateAPITestRecord(t, repo.WorkItems, ctx, admin, project.ID, id, workitemtx.UpdateRecordTxInput{
			Revision: record.Revision, RoleAssignments: map[string][]string{"owner": {admin.MemberID}},
		})
		must(t, err)
		flow, err := repo.Nodes.RecordNodeFlow(ctx, workItemActorForAPITest(t, admin), project.ID, id)
		must(t, err)
		_, err = repo.Nodes.ActOnRecordNode(ctx, workItemActorForAPITest(t, admin), project.ID, id, "decide", workitemmodel.RecordNodeActionInput{
			Revision: requireNodeState(t, flow, "decide", "active").ActionRevision, Attempt: 1, Action: "confirm", ConclusionID: outcome,
		})
		must(t, err)
	}
	readNode := func(actor testworld.Actor, id string) planningbiz.RecordPlanRow {
		t.Helper()
		plan, err := repo.Planning.RecordPlan(ctx, planningActorForAPITest(t, actor), project.ID, id)
		must(t, err)
		index := slices.IndexFunc(plan.Rows, func(row planningbiz.RecordPlanRow) bool { return row.NodeID == "review" })
		if index < 0 {
			t.Fatalf("review node missing for %s", id)
		}
		return plan.Rows[index]
	}
	details := func(row planningbiz.RecordPlanRow, key string) planningmodel.RecordPlanGeneratedDeliverable {
		t.Helper()
		index := slices.IndexFunc(row.GeneratedDeliverables, func(item planningmodel.RecordPlanGeneratedDeliverable) bool {
			return item.ElementKey == key
		})
		if index < 0 {
			t.Fatalf("missing element %s: %+v", key, row.GeneratedDeliverables)
		}
		return row.GeneratedDeliverables[index]
	}
	assertCounts := func(row planningbiz.RecordPlanRow, total, satisfied, blocking int) {
		t.Helper()
		if row.ElementsTotal == nil || *row.ElementsTotal != total ||
			row.ElementsSatisfied == nil || *row.ElementsSatisfied != satisfied ||
			row.ElementsBlocking == nil || *row.ElementsBlocking != blocking {
			t.Fatalf("review node counts differ from visible rows: want %d/%d/%d, record %s: %+v",
				total, satisfied, blocking, row.RecordID, row.GeneratedDeliverables)
		}
	}

	source := createReview("接口评审")
	decide(source.ID, "accepted", "go")
	decide(source.ID, "failed", "nogo")
	_, err = repo.Reviews.TrimRecordReviewElement(ctx, reviewTestActor(t, admin), project.ID, source.ID, "review", reviewmodel.TrimRecordReviewElementInput{
		Revision: reviewNodeFixture(t, repo, admin, project.ID, source.ID, "review").TrimReviewElementRevision,
		Attempt:  1, DeliverableID: bindingID(source.ID, "trimmed"),
	})
	must(t, err)
	full := readNode(admin, source.ID)
	assertCounts(full, 5, 1, 2)
	for key, want := range map[string]string{"accepted": "satisfied", "failed": "unmet", "pending": "pending", "trimmed": "trimmed"} {
		if item := details(full, key); item.GateState != want {
			t.Fatalf("element %s gate = %q, want %q", key, item.GateState, want)
		}
	}
	passed := details(full, "accepted")
	if passed.RequireConclusion != configengine.PlanDeliverableConclusionPassed || passed.ConclusionNodeID != "decide" {
		t.Fatalf("missing fixed conclusion requirements: %+v", passed)
	}
	limited := readNode(viewer, source.ID)
	assertCounts(limited, 3, 1, 2)

	// An archived element that still gates the node stays visible to a reader who can
	// read it, as an unmet requirement.
	lifecycle := createReview("归档要素")
	archived, err := repo.WorkItems.Record(ctx, workItemActorForAPITest(t, admin), project.ID, bindingID(lifecycle.ID, "pending"))
	must(t, err)
	_, err = repo.WorkItems.SetRecordArchived(ctx, workItemActorForAPITest(t, admin), project.ID, archived.ID, lifecycleFixtureRevision(t, repo, admin, project.ID, archived.ID), true)
	must(t, err)
	lifecycleRow := readNode(admin, lifecycle.ID)
	assertCounts(lifecycleRow, 5, 0, 4)
	if item := details(lifecycleRow, "pending"); item.GateState != "unmet" || !item.Archived {
		t.Fatalf("archived element gate = %+v, want an archived unmet requirement", item)
	}
	if slices.ContainsFunc(limited.GeneratedDeliverables, func(item planningmodel.RecordPlanGeneratedDeliverable) bool {
		return item.ElementKey == "private" || item.ElementKey == "trimmed"
	}) {
		t.Fatalf("record without read or recycle permission is visible: %+v", limited.GeneratedDeliverables)
	}

	_, err = editAPITestProjectDefinition(t, repo, admin, project.ID, func(definition *configmodel.ProjectDefinition) {
		definition.Workflows[1].NodeFlow.Nodes[0].Restricted = true
	})
	must(t, err)
	restricted := createReview("受限结论")
	for _, hasOutcome := range []bool{false, true} {
		if hasOutcome {
			decide(restricted.ID, "accepted", "go")
		}
		limited = readNode(viewer, restricted.ID)
		assertCounts(limited, 4, 0, 2)
		item := details(limited, "accepted")
		if item.GateState != "" || item.Conclusion != nil || item.ConclusionNodeID != "" {
			t.Fatalf("restricted child conclusion leaked with decided=%t: %+v", hasOutcome, item)
		}
	}
}
