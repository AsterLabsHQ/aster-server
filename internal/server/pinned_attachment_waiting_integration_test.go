package server_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	definitionmodel "github.com/AsterLabsHQ/aster-server/internal/biz/definition/model"
	planningmodel "github.com/AsterLabsHQ/aster-server/internal/biz/planning/model"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestPinnedAttachmentWaitingForPlanPrerequisiteOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	repo := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	for _, tc := range []struct {
		name        string
		selected    string
		proofNeeded bool
	}{
		{name: "selected attachment form blocks retirement", selected: "verify", proofNeeded: true},
		{name: "skipped attachment form allows retirement", selected: "quick"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			space, err := repo.Definition.CreateSpace(ctx, definitionActorForAPITest(t, admin), tc.name)
			must(t, err)
			config := projectfixture.NodeFlowDefinition()
			config.Types = append(config.Types, configmodel.ProjectWorkItemType{ID: "step", Key: "step", Name: "上游工序", IsTask: true})
			config.Fields[1].Kind = "attachment"
			config.Workflows[0].NodeFlow = &configmodel.ProjectNodeFlow{
				StartNodeID: "intake", InProgressStatusID: "building", CompletedStatusID: "released",
				Nodes: []configmodel.ProjectWorkflowNode{
					{ID: "intake", Name: "选择审核路径", Completion: "any", RoleIDs: []string{"lead"}, FormID: "routing-form"},
					{ID: "verify", Name: "证据审核", Completion: "any", RoleIDs: []string{"lead"}, FormID: "verification-form"},
					{ID: "quick", Name: "快速检查", Completion: "any", RoleIDs: []string{"lead"}},
				},
				Edges: []configmodel.ProjectNodeEdge{
					{From: "intake", To: "verify", Condition: &configmodel.ProjectNodeCondition{FieldID: "extended", Equals: json.RawMessage(`true`)}},
					{From: "intake", To: "quick", Otherwise: true},
				},
			}
			release := publishAPITestTemplate(t, repo, admin, space.ID, config)
			createProject := func(name string) definitionmodel.Project {
				t.Helper()
				project, err := createAPITestProjectFromTemplate(t, ctx, repo, admin, configmodel.CreateProjectInput{
					Name: name, SpaceID: space.ID}, release)
				must(t, err)
				return project
			}
			upstream, project := createProject("上游流程"), createProject("证据验收")
			source, err := repo.WorkItems.CreateWorkItem(ctx, workItemActorForAPITest(t, admin), upstream.ID, workitemmodel.CreateWorkItemInput{TypeID: "step", Title: "尚未完成的上游工序"}, "")
			must(t, err)
			item, err := repo.WorkItems.CreateWorkItem(ctx, workItemActorForAPITest(t, admin), project.ID, workitemmodel.CreateWorkItemInput{TypeID: "delivery", Title: "按审核路径收集证据",
				RoleAssignments: map[string][]string{"lead": {admin.MemberID}}}, "")
			must(t, err)
			_, err = repo.Planning.UpdateCrossProjectPlanDependency(ctx, planningActorForAPITest(t, admin), project.ID, item.ID, planningmodel.UpdateCrossProjectPlanDependencyInput{
				Revision: notificationPlanActivityRevision(t, repo, admin, project.ID, item.ID, "node:"+item.ID+":"+tc.selected), Kind: "finish_to_start", TargetID: "node:" + item.ID + ":" + tc.selected,
				Predecessor: planningmodel.CrossProjectPlanEndpoint{ProjectID: upstream.ID, RootRecordID: source.ID, ActivityID: "record:" + source.ID},
			})
			must(t, err)
			branch, err := json.Marshal(tc.proofNeeded)
			must(t, err)
			waiting, err := repo.Nodes.ActOnRecordNode(ctx, workItemActorForAPITest(t, admin), project.ID, item.ID, "intake", workitemmodel.RecordNodeActionInput{
				Revision: automationNodeActionRevision(t, repo, admin, project.ID, item.ID, "intake"), Attempt: 1, Action: "confirm", Values: map[string]json.RawMessage{"extended": branch},
			})
			must(t, err)
			open := requireNodeState(t, waiting, tc.selected, "waiting")
			if open.Attempt != 0 || slices.ContainsFunc(waiting.Nodes, func(node configmodel.RecordNode) bool { return node.State == "active" }) {
				t.Fatalf("expected a selected node waiting without an attempt or any active node: %+v", waiting)
			}
			if !tc.proofNeeded {
				requireNodeState(t, waiting, "verify", "skipped")
			}

			config = fieldTemplateDefinition(t, repo, admin, release)
			evidence := slices.IndexFunc(config.Fields, func(field configmodel.ProjectField) bool { return field.ID == "evidence" })
			if evidence < 0 {
				t.Fatal("published draft no longer contains the evidence field")
			}
			config.Fields[evidence].Kind = "text"
			candidate := publishAPITestTemplate(t, repo, admin, space.ID, config)
			preview, err := previewFieldTemplate(t, ctx, repo, admin, project.ID, candidate)
			must(t, err)
			const blockedCode = "pinned_attachment_field_in_use"
			blocked := slices.ContainsFunc(preview.Issues, func(issue configmodel.ProjectDefinitionPublishIssue) bool { return issue.Code == blockedCode })
			if blocked != tc.proofNeeded {
				t.Fatalf("preview disagreed with the settled branch (needs proof=%t): %+v", tc.proofNeeded, preview)
			}
			_, err = adoptFieldTemplate(t, ctx, repo, admin, project.ID, preview.BaseProjectRevision, candidate)
			if tc.proofNeeded {
				requireDomainError(t, err, http.StatusConflict, blockedCode)
			} else {
				must(t, err)
			}
			_, err = repo.Definition.Config(ctx, definitionActorForAPITest(t, admin), project.ID)
			must(t, err)
		})
	}
}
