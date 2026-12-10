package store_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"testing"

	"ones.local/backend/internal/store"
)

func TestPinnedAttachmentWaitingForPlanPrerequisiteOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := newDefinitionTestStore(db)
	admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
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
			space, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(admin), tc.name)
			must(t, err)
			config := nodeFlowConfiguration()
			config.Types = append(config.Types, store.ProjectWorkItemType{ID: "step", Key: "step", Name: "上游工序", IsTask: true})
			config.Fields[1].Kind = "attachment"
			config.Workflows[0].NodeFlow = &store.ProjectNodeFlow{
				StartNodeID: "intake", InProgressStatusID: "building", CompletedStatusID: "released",
				Nodes: []store.ProjectWorkflowNode{
					{ID: "intake", Name: "选择审核路径", Completion: "any", RoleIDs: []string{"lead"}, FormID: "routing-form"},
					{ID: "verify", Name: "证据审核", Completion: "any", RoleIDs: []string{"lead"}, FormID: "verification-form"},
					{ID: "quick", Name: "快速检查", Completion: "any", RoleIDs: []string{"lead"}},
				},
				Edges: []store.ProjectNodeEdge{
					{From: "intake", To: "verify", Condition: &store.ProjectNodeCondition{FieldID: "extended", Equals: json.RawMessage(`true`)}},
					{From: "intake", To: "quick", Otherwise: true},
				},
			}
			release := publishDefinitionFixture(t, repo, admin, space.ID, config)
			createProject := func(name string) store.Project {
				t.Helper()
				project, err := createProjectFromDefinition(ctx, repo, admin, store.CreateProjectInput{
					Name: name, SpaceID: space.ID}, release.Revision)
				must(t, err)
				return project
			}
			upstream, project := createProject("上游流程"), createProject("证据验收")
			source, err := createRecordForTest(repo, ctx, admin, upstream.ID, store.CreateRecordInput{TypeID: "step", Title: "尚未完成的上游工序"}, "")
			must(t, err)
			item, err := createRecordForTest(repo, ctx, admin, project.ID, store.CreateRecordInput{TypeID: "delivery", Title: "按审核路径收集证据",
				RoleAssignments: map[string][]string{"lead": {admin.MemberID}}}, "")
			must(t, err)
			_, err = store.PlanningForTest(repo).UpdateCrossProjectPlanDependency(ctx, admin, project.ID, item.ID, store.UpdateCrossProjectPlanDependencyInput{
				Revision: planActivityRevisionFixture(t, repo, admin, project.ID, item.ID, "node:"+item.ID+":"+tc.selected), Kind: "finish_to_start", TargetID: "node:" + item.ID + ":" + tc.selected,
				Predecessor: store.CrossProjectPlanEndpoint{ProjectID: upstream.ID, RootRecordID: source.ID, ActivityID: "record:" + source.ID},
			})
			must(t, err)
			branch, err := json.Marshal(tc.proofNeeded)
			must(t, err)
			waiting, err := repo.ActOnRecordNode(ctx, admin, project.ID, item.ID, "intake", store.RecordNodeActionInput{
				Revision: nodeActionFixtureRevision(t, repo, admin, project.ID, item.ID, "intake"), Attempt: 1, Action: "confirm", Values: map[string]json.RawMessage{"extended": branch},
			})
			must(t, err)
			open := requireNodeState(t, waiting, tc.selected, "waiting")
			if open.Attempt != 0 || slices.ContainsFunc(waiting.Nodes, func(node store.RecordNode) bool { return node.State == "active" }) {
				t.Fatalf("expected a selected node waiting without an attempt or any active node: %+v", waiting)
			}
			if !tc.proofNeeded {
				requireNodeState(t, waiting, "verify", "skipped")
			}

			config, err = definitionFixtureDraft(ctx, repo, admin, space.ID)
			must(t, err)
			evidence := slices.IndexFunc(config.Fields, func(field store.ProjectField) bool { return field.ID == "evidence" })
			if evidence < 0 {
				t.Fatal("published draft no longer contains the evidence field")
			}
			config.Fields[evidence].Kind = "text"
			candidate := publishDefinitionFixture(t, repo, admin, space.ID, config)
			preview, err := previewDefinitionFixturePublication(ctx, repo, admin, project.ID, candidate.Revision)
			must(t, err)
			const blockedCode = "pinned_attachment_field_in_use"
			blocked := slices.ContainsFunc(preview.Issues, func(issue store.ConfigurationIssue) bool { return issue.Code == blockedCode })
			if blocked != tc.proofNeeded {
				t.Fatalf("preview disagreed with the settled branch (needs proof=%t): %+v", tc.proofNeeded, preview)
			}
			_, err = publishDefinitionFixtureToProject(ctx, repo, admin, project.ID, preview.ProjectRevision, candidate.Revision)
			if tc.proofNeeded {
				requireDomainError(t, err, http.StatusConflict, blockedCode)
			} else {
				must(t, err)
			}
			_, err = definitionServiceForTest(repo).Config(ctx, definitionActorForTest(admin), project.ID)
			must(t, err)
		})
	}
}
