package server_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestPinnedAttachmentUnrelatedReturnOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	repo := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	space, err := repo.Definition.CreateSpace(ctx, definitionActorForAPITest(t, admin), "保留另一条已选分支")
	must(t, err)
	config := projectfixture.NodeFlowDefinition()
	config.Fields[1].Kind = "attachment"
	config.Workflows[0].NodeFlow = &configmodel.ProjectNodeFlow{
		StartNodeID: "start", InProgressStatusID: "building", CompletedStatusID: "released",
		Nodes: []configmodel.ProjectWorkflowNode{
			{ID: "start", Name: "分派", Completion: "any", RoleIDs: []string{"lead"}},
			{ID: "x", Name: "选择验证路径", Completion: "any", RoleIDs: []string{"lead"}, FormID: "routing-form"},
			{ID: "f", Name: "提交附件", Completion: "any", RoleIDs: []string{"lead"}, FormID: "verification-form"},
			{ID: "s", Name: "快速检查", Completion: "any", RoleIDs: []string{"lead"}},
			{ID: "y", Name: "实施准备", Completion: "any", RoleIDs: []string{"lead"}},
			{ID: "r", Name: "实施复核", Completion: "any", RoleIDs: []string{"lead"}, ReturnToNodeIDs: []string{"y"}},
			{ID: "join", Name: "汇合", Completion: "any", RoleIDs: []string{"lead"}, ReturnToNodeIDs: []string{"x"}},
		},
		Edges: []configmodel.ProjectNodeEdge{
			{From: "start", To: "x"}, {From: "start", To: "y"},
			{From: "x", To: "f", Condition: &configmodel.ProjectNodeCondition{FieldID: "extended", Equals: json.RawMessage(`true`)}},
			{From: "x", To: "s", Otherwise: true},
			{From: "f", To: "join"}, {From: "y", To: "r"}, {From: "r", To: "join"},
		},
	}
	release := publishAPITestTemplate(t, repo, admin, space.ID, config)
	project, err := createAPITestProjectFromTemplate(t, ctx, repo, admin, configmodel.CreateProjectInput{
		Name: "带并行验证的交付", SpaceID: space.ID}, release)
	must(t, err)
	item, err := repo.WorkItems.CreateWorkItem(ctx, workItemActorForAPITest(t, admin), project.ID, workitemmodel.CreateWorkItemInput{
		TypeID: "delivery", Title: "走过快速检查的交付", RoleAssignments: map[string][]string{"lead": {admin.MemberID}},
	}, "")
	must(t, err)
	flow, err := repo.Nodes.RecordNodeFlow(ctx, workItemActorForAPITest(t, admin), project.ID, item.ID)
	must(t, err)
	confirm := func(node string, values map[string]json.RawMessage) {
		t.Helper()
		active := requireNodeState(t, flow, node, "active")
		flow, err = repo.Nodes.ActOnRecordNode(ctx, workItemActorForAPITest(t, admin), project.ID, item.ID, node, workitemmodel.RecordNodeActionInput{
			Revision: automationNodeActionRevision(t, repo, admin, project.ID, item.ID, node), Attempt: active.Attempt, Action: "confirm", Values: values,
		})
		must(t, err)
	}
	confirm("start", nil)
	confirm("x", map[string]json.RawMessage{"extended": json.RawMessage(`false`)})
	confirm("s", nil)
	confirm("y", nil)
	returning := requireNodeState(t, flow, "r", "active")
	flow, err = repo.Nodes.ActOnRecordNode(ctx, workItemActorForAPITest(t, admin), project.ID, item.ID, "r", workitemmodel.RecordNodeActionInput{
		Revision: automationNodeActionRevision(t, repo, admin, project.ID, item.ID, "r"), Attempt: returning.Attempt, Action: "return", TargetNodeID: "y", Reason: "重新复核实施",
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

	draft := fieldTemplateDefinition(t, repo, admin, release)
	evidence := slices.IndexFunc(draft.Fields, func(field configmodel.ProjectField) bool { return field.ID == "evidence" })
	if evidence < 0 {
		t.Fatal("published draft no longer contains the evidence field")
	}
	draft.Fields[evidence].Kind = "text"
	candidate := publishAPITestTemplate(t, repo, admin, space.ID, draft)
	preview, err := previewFieldTemplate(t, ctx, repo, admin, project.ID, candidate)
	must(t, err)
	if len(preview.Issues) != 0 {
		t.Fatalf("an unrelated return prevented retiring the skipped attachment: %+v", preview)
	}
	_, err = adoptFieldTemplate(t, ctx, repo, admin, project.ID, preview.BaseProjectRevision, candidate)
	must(t, err)

	confirm("r", nil)
	join := requireNodeState(t, flow, "join", "active")
	_, err = repo.Nodes.ActOnRecordNode(ctx, workItemActorForAPITest(t, admin), project.ID, item.ID, "join", workitemmodel.RecordNodeActionInput{
		Revision: automationNodeActionRevision(t, repo, admin, project.ID, item.ID, "join"), Attempt: join.Attempt, Action: "return", TargetNodeID: "x", Reason: "尝试改变已结束的验证分支",
	})
	requireDomainError(t, err, http.StatusConflict, "invalid_node_return")
	confirm("join", nil)
	if flow.Status != "released" {
		t.Fatalf("the pinned workflow did not complete after configuration adoption: %+v", flow)
	}
}
