package store_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"testing"

	"ones.local/backend/internal/store"
	"ones.local/backend/internal/testworld/reviewfixture"
	"ones.local/backend/internal/testworld/workitemfixture"
)

func TestRecordReviewElementTrimAndRestoreOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := store.New(db)
	admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	owner := store.Principal{TenantID: admin.TenantID, MemberID: "chen"}
	trimmer := store.Principal{TenantID: admin.TenantID, MemberID: "lin"}
	other := store.Principal{TenantID: admin.TenantID, MemberID: "zhou"}
	project, err := createProjectInOwnSpace(repo, ctx, admin, store.CreateProjectInput{Name: "评审要素裁剪"})
	must(t, err)
	for _, actor := range []store.Principal{owner, trimmer, other} {
		_, err := definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), project.ID, actor.MemberID, "editor")
		must(t, err)
	}

	definition := reviewElementConfiguration()
	definition.Roles = append(definition.Roles, store.ProjectRoleDefinition{ID: "trimmer", Key: "trimmer", Name: "可裁剪角色"})
	definition.Types[0].RoleIDs = append(definition.Types[0].RoleIDs, "trimmer")
	definition.ReviewElements = []store.ProjectReviewElementDefinition{
		{Key: "required", TargetTypeID: "element", Title: "必须提交", RequireCompletion: true, Trimmable: true},
		{Key: "fixed", TargetTypeID: "element", Title: "固定要素"},
		{Key: "decided", TargetTypeID: "element", WorkflowID: "element-flow", Title: "已有结论", Trimmable: true, ConclusionNodeID: "decide"},
		{Key: "supplement", TargetTypeID: "element", Title: "补充材料", RequireCompletion: true, Trimmable: true},
		{Key: "conditional", TargetTypeID: "element", Title: "高并发评审", Trimmable: true,
			Conditions: []store.ProjectNodeCondition{{FieldID: "highload", Equals: json.RawMessage("true")}}},
	}
	graph := definition.Workflows[0].NodeFlow
	graph.Nodes[0].TrimRoleIDs = []string{"trimmer"}
	graph.Nodes[0].PlanDeliverables = &store.ProjectPlanDeliverables{Generate: []store.ProjectPlanDeliverableGeneration{
		{ID: "required-slot", ElementKey: "required"}, {ID: "fixed-slot", ElementKey: "fixed"}, {ID: "decided-slot", ElementKey: "decided"},
	}}
	graph.Nodes = append(graph.Nodes, store.ProjectWorkflowNode{
		ID: "followup", Name: "后续确认", Completion: "any", RoleIDs: []string{"pm"}, ReturnToNodeIDs: []string{"review"},
	})
	graph.Edges = []store.ProjectNodeEdge{{From: "review", To: "followup"}}
	definition.Workflows[1].NodeFlow.Nodes[0].Conclusion.RequirePass = true
	_, err = publishProjectDefinition(ctx, repo, admin, project.ID, definition)
	must(t, err)

	parent, err := createRecordForTest(repo, ctx, admin, project.ID, store.CreateRecordInput{
		TypeID: "requirement", Title: "申请评审", Values: map[string]json.RawMessage{"highload": json.RawMessage("false")},
		RoleAssignments: map[string][]string{"pm": {owner.MemberID}, "trimmer": {trimmer.MemberID}},
	}, "")
	must(t, err)
	readFlow := func() store.RecordNodeFlow {
		t.Helper()
		flow, err := repo.RecordNodeFlow(ctx, admin, project.ID, parent.ID)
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
	trim := func(actor store.Principal, id string) error {
		t.Helper()
		node := reviewNodeFixture(t, repo, actor, project.ID, parent.ID, "review")
		revision := node.TrimReviewElementRevision
		if revision == "" {
			revision = unmatchedReviewNodeRevision // The denied or inactive command still receives a well-formed token.
		}
		_, err := store.ReviewForTest(repo).TrimRecordReviewElement(ctx, actor, project.ID, parent.ID, "review",
			reviewfixture.TrimRecordReviewElementInput{Revision: revision, Attempt: 1, DeliverableID: id})
		return err
	}
	add := func(actor store.Principal, key string) error {
		t.Helper()
		node := reviewNodeFixture(t, repo, actor, project.ID, parent.ID, "review")
		_, err := store.ReviewForTest(repo).AddRecordReviewElement(ctx, actor, project.ID, parent.ID, "review",
			reviewfixture.AddRecordReviewElementInput{Revision: node.AddReviewElementRevision, Attempt: 1, ElementKey: key})
		return err
	}
	restore := func(id string) {
		t.Helper()
		page, err := readWorkItemRecycleBin(repo, ctx, admin, project.ID, store.RecordPageQuery{})
		must(t, err)
		index := slices.IndexFunc(page.Items, func(item workitemfixture.RecordRecycleBinEntry) bool { return item.ID == id })
		if index < 0 {
			t.Fatalf("element %s was not in the recycle bin: %+v", id, page)
		}
		_, err = restoreWorkItemFromRecycleBin(repo, ctx, admin, project.ID, id, page.Items[index].Revision)
		must(t, err)
	}
	confirm := func(attempt int) error {
		t.Helper()
		node := reviewNodeFixture(t, repo, owner, project.ID, parent.ID, "review")
		_, err := repo.ActOnRecordNode(ctx, owner, project.ID, parent.ID, "review",
			store.RecordNodeActionInput{Revision: node.ActionRevision, Attempt: attempt, Action: "confirm"})
		return err
	}

	requiredID := readBinding("required", "attached")
	requireDomainError(t, deleteWorkItemRecord(repo, ctx, admin, project.ID, requiredID, lifecycleFixtureRevision(t, repo, admin, project.ID, requiredID)),
		http.StatusConflict, "record_delete_blocked")
	requireDomainError(t, trim(other, requiredID), http.StatusForbidden, "record_lifecycle_topology_authority_required")
	requireDomainError(t, trim(admin, readBinding("fixed", "attached")), http.StatusConflict, "review_element_not_trimmable")
	requireDomainError(t, confirm(1), http.StatusConflict, "plan_deliverable_incomplete")

	decidedID := readBinding("decided", "attached")
	decided, err := readWorkItemRecord(repo, ctx, admin, project.ID, decidedID)
	must(t, err)
	_, err = updateRecordForTest(repo, ctx, admin, project.ID, decidedID, store.UpdateRecordInput{Revision: decided.Revision,
		RoleAssignments: map[string][]string{"owner": {admin.MemberID}}})
	must(t, err)
	decision, err := repo.RecordNodeFlow(ctx, admin, project.ID, decidedID)
	must(t, err)
	_, err = repo.ActOnRecordNode(ctx, admin, project.ID, decidedID, "decide", store.RecordNodeActionInput{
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
	_, err = store.ReviewForTest(repo).TrimRecordReviewElement(ctx, admin, project.ID, parent.ID, "review",
		reviewfixture.TrimRecordReviewElementInput{Revision: wrongPurpose, Attempt: 1, DeliverableID: requiredID})
	requireDomainError(t, err, http.StatusConflict, "stale_revision")
	_, err = db.ExecContext(ctx, `ALTER TABLE audit_events ADD CONSTRAINT reject_review_element_trim_receipt
		CHECK (event_type <> 'work_item.review_element_trimmed') NOT VALID`)
	must(t, err)
	if err := trim(admin, requiredID); err == nil {
		t.Fatal("expected the trim receipt failure to roll back the action")
	}
	readBinding("required", "attached")
	_, err = readWorkItemRecord(repo, ctx, admin, project.ID, requiredID)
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
	_, err = store.ReviewForTest(repo).TrimRecordReviewElement(ctx, admin, project.ID, parent.ID, "review",
		reviewfixture.TrimRecordReviewElementInput{Revision: beforeTrim, Attempt: 1, DeliverableID: requiredID})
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
	_, err = store.ReviewForTest(repo).AddRecordReviewElement(ctx, admin, project.ID, parent.ID, "followup",
		reviewfixture.AddRecordReviewElementInput{Revision: followup.AddReviewElementRevision, Attempt: 1, ElementKey: "supplement"})
	must(t, err)
	ownerFollowup := reviewNodeFixture(t, repo, owner, project.ID, parent.ID, "followup")
	_, err = repo.ActOnRecordNode(ctx, owner, project.ID, parent.ID, "followup", store.RecordNodeActionInput{
		Revision: ownerFollowup.ActionRevision, Attempt: 1, Action: "confirm",
	})
	requireDomainError(t, err, http.StatusConflict, "plan_deliverable_incomplete")
	_, err = repo.ActOnRecordNode(ctx, owner, project.ID, parent.ID, "followup", store.RecordNodeActionInput{
		Revision: ownerFollowup.ActionRevision, Attempt: 1, Action: "return", TargetNodeID: "review", Reason: "复核",
	})
	must(t, err)
	requireNodeState(t, readFlow(), "review", "active")
	restore(requiredID)
	readBinding("required", "detached")
	_, err = readWorkItemRecord(repo, ctx, admin, project.ID, requiredID)
	must(t, err)
	plan, err := store.PlanningForTest(repo).RecordPlan(ctx, admin, project.ID, parent.ID)
	must(t, err)
	for _, row := range plan.Rows {
		for _, item := range row.GeneratedDeliverables {
			if item.RecordID == requiredID {
				t.Fatalf("detached record still appears as a live deliverable: %+v", item)
			}
		}
	}
	must(t, confirm(2))

	_, err = editProjectDefinition(ctx, repo, admin, project.ID, func(definition *store.ProjectDefinition) {
		definition.Types[1].Visibility = "participants"
	})
	must(t, err)
	privateSource, err := createRecordForTest(repo, ctx, admin, project.ID, store.CreateRecordInput{
		TypeID: "requirement", Title: "仅参与人可看要素",
		RoleAssignments: map[string][]string{"pm": {owner.MemberID}, "trimmer": {trimmer.MemberID}},
	}, "")
	must(t, err)
	trimmerNode := reviewNodeFixture(t, repo, trimmer, project.ID, privateSource.ID, "review")
	if trimmerNode.TrimReviewElementRevision != "" || trimmerNode.AddReviewElementRevision != "" {
		t.Fatalf("trim role received incorrect review capabilities: %+v", trimmerNode)
	}
	_, err = store.ReviewForTest(repo).AddRecordReviewElement(ctx, trimmer, project.ID, privateSource.ID, "review",
		reviewfixture.AddRecordReviewElementInput{Revision: unmatchedReviewNodeRevision, Attempt: 1, ElementKey: "required"})
	requireDomainError(t, err, http.StatusForbidden, "review_element_add_authority_required")
}

func TestRecordReviewElementTrimUnblocksAutomaticNodeOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := store.New(db)
	admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	project, err := createProjectInOwnSpace(repo, ctx, admin, store.CreateProjectInput{Name: "自动评审裁剪"})
	must(t, err)
	definition := reviewElementConfiguration()
	definition.ReviewElements = []store.ProjectReviewElementDefinition{
		{Key: "proof", TargetTypeID: "element", Title: "待提交证明", RequireCompletion: true, Trimmable: true},
	}
	node := &definition.Workflows[0].NodeFlow.Nodes[0]
	node.RoleIDs, node.Completion, node.AutoCompleteOnDeliverables = nil, "automatic", true
	node.PlanDeliverables = &store.ProjectPlanDeliverables{Generate: []store.ProjectPlanDeliverableGeneration{{ID: "proof-slot", ElementKey: "proof"}}}
	_, err = publishProjectDefinition(ctx, repo, admin, project.ID, definition)
	must(t, err)
	root, err := createRecordForTest(repo, ctx, admin, project.ID, store.CreateRecordInput{TypeID: "requirement", Title: "自动评审"}, "")
	must(t, err)
	var childID string
	must(t, db.QueryRowContext(ctx, `SELECT deliverable_id FROM record_plan_generated_deliverables
		WHERE (tenant_id,project_id,source_id,element_key)=($1,$2,$3,'proof')`,
		admin.TenantID, project.ID, root.ID).Scan(&childID))
	flow, err := store.ReviewForTest(repo).TrimRecordReviewElement(ctx, admin, project.ID, root.ID, "review",
		reviewfixture.TrimRecordReviewElementInput{Revision: reviewNodeFixture(t, repo, admin, project.ID, root.ID, "review").TrimReviewElementRevision, Attempt: 1, DeliverableID: childID})
	must(t, err)
	if flow.State != "completed" {
		t.Fatalf("trimming the last required binding left the automatic node blocked: %+v", flow)
	}
}
