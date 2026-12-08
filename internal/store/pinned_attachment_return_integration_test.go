package store_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"testing"

	"ones.local/backend/internal/store"
)

func TestPinnedAttachmentUnrelatedReturnOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := newDefinitionTestStore(db)
	admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	space, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(admin), "保留另一条已选分支")
	must(t, err)
	config := nodeFlowConfiguration()
	config.Fields[1].Kind = "attachment"
	config.Workflows[0].NodeFlow = &store.ProjectNodeFlow{
		StartNodeID: "start", InProgressStatusID: "building", CompletedStatusID: "released",
		Nodes: []store.ProjectWorkflowNode{
			{ID: "start", Name: "分派", Completion: "any", RoleIDs: []string{"lead"}},
			{ID: "x", Name: "选择验证路径", Completion: "any", RoleIDs: []string{"lead"}, FormID: "routing-form"},
			{ID: "f", Name: "提交附件", Completion: "any", RoleIDs: []string{"lead"}, FormID: "verification-form"},
			{ID: "s", Name: "快速检查", Completion: "any", RoleIDs: []string{"lead"}},
			{ID: "y", Name: "实施准备", Completion: "any", RoleIDs: []string{"lead"}},
			{ID: "r", Name: "实施复核", Completion: "any", RoleIDs: []string{"lead"}, ReturnToNodeIDs: []string{"y"}},
			{ID: "join", Name: "汇合", Completion: "any", RoleIDs: []string{"lead"}, ReturnToNodeIDs: []string{"x"}},
		},
		Edges: []store.ProjectNodeEdge{
			{From: "start", To: "x"}, {From: "start", To: "y"},
			{From: "x", To: "f", Condition: &store.ProjectNodeCondition{FieldID: "extended", Equals: json.RawMessage(`true`)}},
			{From: "x", To: "s", Otherwise: true},
			{From: "f", To: "join"}, {From: "y", To: "r"}, {From: "r", To: "join"},
		},
	}
	release := publishDefinitionFixture(t, repo, admin, space.ID, config)
	project, err := createProjectFromDefinition(ctx, repo, admin, store.CreateProjectInput{
		Name: "带并行验证的交付", SpaceID: space.ID}, release.Revision)
	must(t, err)
	item, err := createRecordForTest(repo, ctx, admin, project.ID, store.CreateRecordInput{
		TypeID: "delivery", Title: "走过快速检查的交付", RoleAssignments: map[string][]string{"lead": {admin.MemberID}},
	}, "")
	must(t, err)
	flow, err := repo.RecordNodeFlow(ctx, admin, project.ID, item.ID)
	must(t, err)
	confirm := func(node string, values map[string]json.RawMessage) {
		t.Helper()
		active := requireNodeState(t, flow, node, "active")
		flow, err = repo.ActOnRecordNode(ctx, admin, project.ID, item.ID, node, store.RecordNodeActionInput{
			Revision: nodeActionFixtureRevision(t, repo, admin, project.ID, item.ID, node), Attempt: active.Attempt, Action: "confirm", Values: values,
		})
		must(t, err)
	}
	confirm("start", nil)
	confirm("x", map[string]json.RawMessage{"extended": json.RawMessage(`false`)})
	confirm("s", nil)
	confirm("y", nil)
	returning := requireNodeState(t, flow, "r", "active")
	flow, err = repo.ActOnRecordNode(ctx, admin, project.ID, item.ID, "r", store.RecordNodeActionInput{
		Revision: nodeActionFixtureRevision(t, repo, admin, project.ID, item.ID, "r"), Attempt: returning.Attempt, Action: "return", TargetNodeID: "y", Reason: "重新复核实施",
	})
	must(t, err)
	confirm("y", nil)
	if reopened := requireNodeState(t, flow, "r", "active"); reopened.Attempt != returning.Attempt+1 {
		t.Fatalf("return did not reopen the review in a new attempt: %+v", reopened)
	}
	choice := requireNodeAttempt(t, flow, "x", 1)
	if choice.InvalidatedAt != nil || !slices.Equal(choice.SelectedSuccessorIDs, []string{"s"}) ||
		requireNodeState(t, flow, "f", "skipped").Attempt != 1 {
		t.Fatalf("return changed the other branch's completed choice or skipped attachment: %+v", flow)
	}

	draft, err := definitionFixtureDraft(ctx, repo, admin, space.ID)
	must(t, err)
	evidence := slices.IndexFunc(draft.Fields, func(field store.ProjectField) bool { return field.ID == "evidence" })
	if evidence < 0 {
		t.Fatal("published draft no longer contains the evidence field")
	}
	draft.Fields[evidence].Kind = "text"
	candidate := publishDefinitionFixture(t, repo, admin, space.ID, draft)
	preview, err := previewDefinitionFixturePublication(ctx, repo, admin, project.ID, candidate.Revision)
	must(t, err)
	if len(preview.Issues) != 0 {
		t.Fatalf("an unrelated return prevented retiring the skipped attachment: %+v", preview)
	}
	_, err = publishDefinitionFixtureToProject(ctx, repo, admin, project.ID, preview.ProjectRevision, candidate.Revision)
	must(t, err)

	confirm("r", nil)
	join := requireNodeState(t, flow, "join", "active")
	_, err = repo.ActOnRecordNode(ctx, admin, project.ID, item.ID, "join", store.RecordNodeActionInput{
		Revision: nodeActionFixtureRevision(t, repo, admin, project.ID, item.ID, "join"), Attempt: join.Attempt, Action: "return", TargetNodeID: "x", Reason: "尝试改变已结束的验证分支",
	})
	requireDomainError(t, err, http.StatusConflict, "invalid_node_return")
	confirm("join", nil)
	if flow.Status != "released" {
		t.Fatalf("the pinned workflow did not complete after configuration adoption: %+v", flow)
	}
}
