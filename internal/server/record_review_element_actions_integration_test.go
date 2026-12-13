package server_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	reviewmodel "github.com/AsterLabsHQ/aster-server/internal/biz/review/model"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/workitemfixture"
)

func TestRecordReviewElementTrimAndRestoreOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	repo := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	owner := testworld.Actor{TenantID: admin.TenantID, MemberID: "chen"}
	trimmer := testworld.Actor{TenantID: admin.TenantID, MemberID: "lin"}
	other := testworld.Actor{TenantID: admin.TenantID, MemberID: "zhou"}
	project, err := createAPITestProjectInOwnSpace(t, repo, admin, configmodel.CreateProjectInput{Name: "评审要素裁剪"})
	must(t, err)
	for _, actor := range []testworld.Actor{owner, trimmer, other} {
		_, err := repo.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, admin), project.ID, actor.MemberID, "editor")
		must(t, err)
	}

	definition := projectfixture.ReviewElementDefinition()
	definition.Roles = append(definition.Roles, configmodel.ProjectRoleDefinition{ID: "trimmer", Key: "trimmer", Name: "可裁剪角色"})
	definition.Types[0].RoleIDs = append(definition.Types[0].RoleIDs, "trimmer")
	definition.ReviewElements = []configmodel.ProjectReviewElementDefinition{
		{Key: "required", TargetTypeID: "element", Title: "必须提交", RequireCompletion: true, Trimmable: true},
		{Key: "fixed", TargetTypeID: "element", Title: "固定要素"},
		{Key: "decided", TargetTypeID: "element", WorkflowID: "element-flow", Title: "已有结论", Trimmable: true, ConclusionNodeID: "decide"},
		{Key: "supplement", TargetTypeID: "element", Title: "补充材料", RequireCompletion: true, Trimmable: true},
		{Key: "conditional", TargetTypeID: "element", Title: "高并发评审", Trimmable: true,
			Conditions: []configmodel.ProjectNodeCondition{{FieldID: "highload", Equals: json.RawMessage("true")}}},
	}
	graph := definition.Workflows[0].NodeFlow
	graph.Nodes[0].TrimRoleIDs = []string{"trimmer"}
	graph.Nodes[0].PlanDeliverables = &configmodel.ProjectPlanDeliverables{Generate: []configmodel.ProjectPlanDeliverableGeneration{
		{ID: "required-slot", ElementKey: "required"}, {ID: "fixed-slot", ElementKey: "fixed"}, {ID: "decided-slot", ElementKey: "decided"},
	}}
	graph.Nodes = append(graph.Nodes, configmodel.ProjectWorkflowNode{
		ID: "followup", Name: "后续确认", Completion: "any", RoleIDs: []string{"pm"}, ReturnToNodeIDs: []string{"review"},
	})
	graph.Edges = []configmodel.ProjectNodeEdge{{From: "review", To: "followup"}}
	definition.Workflows[1].NodeFlow.Nodes[0].Conclusion.RequirePass = true
	_, err = publishAPITestDefinition(ctx, repo.Definition, definitionActorForAPITest(t, admin), project.ID, definition)
	must(t, err)

	parent, err := createAPITestRecord(t, repo.WorkItems, ctx, admin, project.ID, workitemmodel.CreateWorkItemInput{
		TypeID: "requirement", Title: "申请评审", Values: map[string]json.RawMessage{"highload": json.RawMessage("false")},
		RoleAssignments: map[string][]string{"pm": {owner.MemberID}, "trimmer": {trimmer.MemberID}},
	}, "")
	must(t, err)
	readFlow := func() configmodel.RecordNodeFlow {
		t.Helper()
		flow, err := repo.Nodes.RecordNodeFlow(ctx, workItemActorForAPITest(t, admin), project.ID, parent.ID)
		must(t, err)
		return flow
	}
	readBinding := func(key, expected string) string {
		t.Helper()
		var id, state string
		must(t, db.QueryRowContext(ctx, `SELECT deliverable_id,binding_state FROM record_plan_generated_deliverables
			WHERE (tenant_id,project_id,source_id,source_node_id,element_key)=($1,$2,$3,'review',$4)`,
			admin.TenantID, project.ID, parent.ID, key).Scan(&id, &state))
		if state != expected {
			t.Fatalf("binding %s has state %s, want %s", key, state, expected)
		}
		return id
	}
	trim := func(actor testworld.Actor, id string) error {
		t.Helper()
		node := reviewNodeFixture(t, repo, actor, project.ID, parent.ID, "review")
		revision := node.TrimReviewElementRevision
		if revision == "" {
			revision = unmatchedReviewNodeRevision // The denied or inactive command still receives a well-formed token.
		}
		_, err := repo.Reviews.TrimRecordReviewElement(ctx, reviewTestActor(t, actor), project.ID, parent.ID, "review",
			reviewmodel.TrimRecordReviewElementInput{Revision: revision, Attempt: 1, DeliverableID: id})
		return err
	}
	add := func(actor testworld.Actor, key string) error {
		t.Helper()
		node := reviewNodeFixture(t, repo, actor, project.ID, parent.ID, "review")
		_, err := repo.Reviews.AddRecordReviewElement(ctx, reviewTestActor(t, actor), project.ID, parent.ID, "review",
			reviewmodel.AddRecordReviewElementInput{Revision: node.AddReviewElementRevision, Attempt: 1, ElementKey: key})
		return err
	}
	restore := func(id string) {
		t.Helper()
		page, err := repo.WorkItems.RecordRecycleBin(ctx, workItemActorForAPITest(t, admin), project.ID, workitemmodel.RecordPageQuery{})
		must(t, err)
		index := slices.IndexFunc(page.Items, func(item workitemfixture.RecordRecycleBinEntry) bool { return item.ID == id })
		if index < 0 {
			t.Fatalf("element %s was not in the recycle bin: %+v", id, page)
		}
		_, err = repo.WorkItems.RestoreRecordFromRecycleBin(ctx, workItemActorForAPITest(t, admin), project.ID, id, page.Items[index].Revision)
		must(t, err)
	}
	confirm := func(attempt int) error {
		t.Helper()
		node := reviewNodeFixture(t, repo, owner, project.ID, parent.ID, "review")
		_, err := repo.Nodes.ActOnRecordNode(ctx, workItemActorForAPITest(t, owner), project.ID, parent.ID, "review",
			workitemmodel.RecordNodeActionInput{Revision: node.ActionRevision, Attempt: attempt, Action: "confirm"})
		return err
	}

	requiredID := readBinding("required", "attached")
	requireDomainError(t, repo.WorkItems.DeleteRecord(ctx, workItemActorForAPITest(t, admin), project.ID, requiredID, lifecycleFixtureRevision(t, repo, admin, project.ID, requiredID)),
		http.StatusConflict, "record_delete_blocked")
	requireDomainError(t, trim(other, requiredID), http.StatusForbidden, "record_lifecycle_topology_authority_required")
	requireDomainError(t, trim(admin, readBinding("fixed", "attached")), http.StatusConflict, "review_element_not_trimmable")
	requireDomainError(t, confirm(1), http.StatusConflict, "plan_deliverable_incomplete")

	decidedID := readBinding("decided", "attached")
	decided, err := repo.WorkItems.Record(ctx, workItemActorForAPITest(t, admin), project.ID, decidedID)
	must(t, err)
	_, err = updateAPITestRecord(t, repo.WorkItems, ctx, admin, project.ID, decidedID, workitemtx.UpdateRecordTxInput{Revision: decided.Revision,
		RoleAssignments: map[string][]string{"owner": {admin.MemberID}}})
	must(t, err)
	decision, err := repo.Nodes.RecordNodeFlow(ctx, workItemActorForAPITest(t, admin), project.ID, decidedID)
	must(t, err)
	_, err = repo.Nodes.ActOnRecordNode(ctx, workItemActorForAPITest(t, admin), project.ID, decidedID, "decide", workitemmodel.RecordNodeActionInput{
		Revision: requireNodeState(t, decision, "decide", "active").ActionRevision, Attempt: 1, Action: "confirm", ConclusionID: "nogo",
	})
	must(t, err)
	requireDomainError(t, trim(admin, decidedID), http.StatusConflict, "review_element_already_concluded")

	if node := reviewNodeFixture(t, repo, trimmer, project.ID, parent.ID, "review"); node.TrimReviewElementRevision != "" {
		t.Fatal("node trim role exposed a proof for an ungranted complete operation")
	}
	requireDomainError(t, trim(trimmer, requiredID), http.StatusForbidden, "record_lifecycle_topology_authority_required")
	beforeTrim := reviewNodeFixture(t, repo, admin, project.ID, parent.ID, "review").TrimReviewElementRevision
	if !beforeTrim.Valid() {
		t.Fatal("complete administrator has no trim proof")
	}
	wrongPurpose := reviewNodeFixture(t, repo, admin, project.ID, parent.ID, "review").AddReviewElementRevision
	if !wrongPurpose.Valid() {
		t.Fatal("complete administrator has no add proof")
	}
	_, err = repo.Reviews.TrimRecordReviewElement(ctx, reviewTestActor(t, admin), project.ID, parent.ID, "review",
		reviewmodel.TrimRecordReviewElementInput{Revision: wrongPurpose, Attempt: 1, DeliverableID: requiredID})
	requireDomainError(t, err, http.StatusConflict, "stale_revision")
	_, err = db.ExecContext(ctx, `ALTER TABLE audit_events ADD CONSTRAINT reject_review_element_trim_receipt
		CHECK (event_type <> 'work_item.review_element_trimmed') NOT VALID`)
	must(t, err)
	if err := trim(admin, requiredID); err == nil {
		t.Fatal("expected the trim receipt failure to roll back the action")
	}
	readBinding("required", "attached")
	_, err = repo.WorkItems.Record(ctx, workItemActorForAPITest(t, admin), project.ID, requiredID)
	must(t, err)
	if reviewNodeFixture(t, repo, admin, project.ID, parent.ID, "review").TrimReviewElementRevision != beforeTrim {
		t.Fatal("failed trim advanced the operation proof")
	}
	_, err = db.ExecContext(ctx, `ALTER TABLE audit_events DROP CONSTRAINT reject_review_element_trim_receipt`)
	must(t, err)

	must(t, trim(admin, requiredID))
	readBinding("required", "trimmed")
	requireDomainError(t, add(admin, "required"), http.StatusConflict, "review_element_already_generated")
	restore(requiredID)
	readBinding("required", "attached")
	_, err = repo.Reviews.TrimRecordReviewElement(ctx, reviewTestActor(t, admin), project.ID, parent.ID, "review",
		reviewmodel.TrimRecordReviewElementInput{Revision: beforeTrim, Attempt: 1, DeliverableID: requiredID})
	requireDomainError(t, err, http.StatusConflict, "stale_revision")
	requireDomainError(t, confirm(1), http.StatusConflict, "plan_deliverable_incomplete")

	must(t, trim(admin, requiredID))
	requireDomainError(t, add(admin, "conditional"), http.StatusConflict, "review_element_condition_unmet")
	must(t, add(admin, "supplement"))
	supplementID := readBinding("supplement", "attached")
	requireDomainError(t, confirm(1), http.StatusConflict, "plan_deliverable_incomplete")
	must(t, trim(admin, supplementID))
	must(t, confirm(1))
	requireDomainError(t, trim(admin, decidedID), http.StatusConflict, "node_not_active")

	followup := reviewNodeFixture(t, repo, admin, project.ID, parent.ID, "followup")
	_, err = repo.Reviews.AddRecordReviewElement(ctx, reviewTestActor(t, admin), project.ID, parent.ID, "followup",
		reviewmodel.AddRecordReviewElementInput{Revision: followup.AddReviewElementRevision, Attempt: 1, ElementKey: "supplement"})
	must(t, err)
	ownerFollowup := reviewNodeFixture(t, repo, owner, project.ID, parent.ID, "followup")
	_, err = repo.Nodes.ActOnRecordNode(ctx, workItemActorForAPITest(t, owner), project.ID, parent.ID, "followup", workitemmodel.RecordNodeActionInput{
		Revision: ownerFollowup.ActionRevision, Attempt: 1, Action: "confirm",
	})
	requireDomainError(t, err, http.StatusConflict, "plan_deliverable_incomplete")
	_, err = repo.Nodes.ActOnRecordNode(ctx, workItemActorForAPITest(t, owner), project.ID, parent.ID, "followup", workitemmodel.RecordNodeActionInput{
		Revision: ownerFollowup.ActionRevision, Attempt: 1, Action: "return", TargetNodeID: "review", Reason: "复核",
	})
	must(t, err)
	requireNodeState(t, readFlow(), "review", "active")
	restore(requiredID)
	readBinding("required", "detached")
	_, err = repo.WorkItems.Record(ctx, workItemActorForAPITest(t, admin), project.ID, requiredID)
	must(t, err)
	plan, err := repo.Planning.RecordPlan(ctx, planningActorForAPITest(t, admin), project.ID, parent.ID)
	must(t, err)
	for _, row := range plan.Rows {
		for _, item := range row.GeneratedDeliverables {
			if item.RecordID == requiredID {
				t.Fatalf("detached record still appears as a live deliverable: %+v", item)
			}
		}
	}
	must(t, confirm(2))

	_, err = editAPITestProjectDefinition(t, repo, admin, project.ID, func(definition *configmodel.ProjectDefinition) {
		definition.Types[1].Visibility = "participants"
	})
	must(t, err)
	privateSource, err := createAPITestRecord(t, repo.WorkItems, ctx, admin, project.ID, workitemmodel.CreateWorkItemInput{
		TypeID: "requirement", Title: "仅参与人可看要素",
		RoleAssignments: map[string][]string{"pm": {owner.MemberID}, "trimmer": {trimmer.MemberID}},
	}, "")
	must(t, err)
	trimmerNode := reviewNodeFixture(t, repo, trimmer, project.ID, privateSource.ID, "review")
	if trimmerNode.TrimReviewElementRevision != "" || trimmerNode.AddReviewElementRevision != "" {
		t.Fatalf("trim role received incorrect review capabilities: %+v", trimmerNode)
	}
	_, err = repo.Reviews.AddRecordReviewElement(ctx, reviewTestActor(t, trimmer), project.ID, privateSource.ID, "review",
		reviewmodel.AddRecordReviewElementInput{Revision: unmatchedReviewNodeRevision, Attempt: 1, ElementKey: "required"})
	requireDomainError(t, err, http.StatusForbidden, "review_element_add_authority_required")
}

func TestRecordReviewElementTrimUnblocksAutomaticNodeOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	repo := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	project, err := createAPITestProjectInOwnSpace(t, repo, admin, configmodel.CreateProjectInput{Name: "自动评审裁剪"})
	must(t, err)
	definition := projectfixture.ReviewElementDefinition()
	definition.ReviewElements = []configmodel.ProjectReviewElementDefinition{
		{Key: "proof", TargetTypeID: "element", Title: "待提交证明", RequireCompletion: true, Trimmable: true},
	}
	node := &definition.Workflows[0].NodeFlow.Nodes[0]
	node.RoleIDs, node.Completion, node.AutoCompleteOnDeliverables = nil, "automatic", true
	node.PlanDeliverables = &configmodel.ProjectPlanDeliverables{Generate: []configmodel.ProjectPlanDeliverableGeneration{{ID: "proof-slot", ElementKey: "proof"}}}
	_, err = publishAPITestDefinition(ctx, repo.Definition, definitionActorForAPITest(t, admin), project.ID, definition)
	must(t, err)
	root, err := createAPITestRecord(t, repo.WorkItems, ctx, admin, project.ID, workitemmodel.CreateWorkItemInput{TypeID: "requirement", Title: "自动评审"}, "")
	must(t, err)
	var childID string
	must(t, db.QueryRowContext(ctx, `SELECT deliverable_id FROM record_plan_generated_deliverables
		WHERE (tenant_id,project_id,source_id,element_key)=($1,$2,$3,'proof')`,
		admin.TenantID, project.ID, root.ID).Scan(&childID))
	flow, err := decodeReviewNodeFlow(repo.Reviews.TrimRecordReviewElement(ctx, reviewTestActor(t, admin), project.ID, root.ID, "review",
		reviewmodel.TrimRecordReviewElementInput{Revision: reviewNodeFixture(t, repo, admin, project.ID, root.ID, "review").TrimReviewElementRevision, Attempt: 1, DeliverableID: childID}))
	must(t, err)
	if flow.State != "completed" {
		t.Fatalf("trimming the last required binding left the automatic node blocked: %+v", flow)
	}
}
