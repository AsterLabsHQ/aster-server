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
	repo := store.New(db)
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
			space, err := repo.CreateSpace(ctx, admin, tc.name)
			must(t, err)
			config := nodeFlowConfiguration()
			config.Types = append(config.Types, store.SpaceType{ID: "step", Key: "step", Name: "上游工序", IsTask: true})
			config.Fields[1].Kind = "attachment"
			config.Workflows[0].NodeFlow = &store.SpaceNodeFlow{
				StartNodeID: "intake", InProgressStatusID: "building", CompletedStatusID: "released",
				Nodes: []store.SpaceWorkflowNode{
					{ID: "intake", Name: "选择审核路径", Completion: "any", RoleIDs: []string{"lead"}, FormID: "routing-form"},
					{ID: "verify", Name: "证据审核", Completion: "any", RoleIDs: []string{"lead"}, FormID: "verification-form"},
					{ID: "quick", Name: "快速检查", Completion: "any", RoleIDs: []string{"lead"}},
				},
				Edges: []store.SpaceNodeEdge{
					{From: "intake", To: "verify", Condition: &store.SpaceNodeCondition{FieldID: "extended", Equals: json.RawMessage(`true`)}},
					{From: "intake", To: "quick", Otherwise: true},
				},
			}
			release := publishAccessPolicyRelease(t, repo, admin, space.ID, config)
			createProject := func(name string) store.Project {
				t.Helper()
				project, err := repo.CreateProject(ctx, admin, store.CreateProjectInput{
					Name: name, SpaceID: space.ID, SpaceReleaseRevision: release.Revision,
				})
				must(t, err)
				return project
			}
			upstream, project := createProject("上游流程"), createProject("证据验收")
			source, err := repo.CreateRecord(ctx, admin, upstream.ID, store.CreateRecordInput{TypeID: "step", Title: "尚未完成的上游工序"}, "")
			must(t, err)
			item, err := repo.CreateRecord(ctx, admin, project.ID, store.CreateRecordInput{TypeID: "delivery", Title: "按审核路径收集证据",
				RoleAssignments: map[string][]string{"lead": {admin.MemberID}}}, "")
			must(t, err)
			dependency, err := repo.UpdateCrossProjectPlanDependency(ctx, admin, project.ID, item.ID, store.UpdateCrossProjectPlanDependencyInput{
				Revision: item.Revision, Kind: "finish_to_start", TargetID: "node:" + item.ID + ":" + tc.selected,
				Predecessor: store.CrossProjectPlanEndpoint{ProjectID: upstream.ID, RootRecordID: source.ID, ActivityID: "record:" + source.ID},
			})
			must(t, err)
			branch, err := json.Marshal(tc.proofNeeded)
			must(t, err)
			waiting, err := repo.ActOnRecordNode(ctx, admin, project.ID, item.ID, "intake", store.RecordNodeActionInput{
				Revision: dependency.Revision, Attempt: 1, Action: "confirm", Values: map[string]json.RawMessage{"extended": branch},
			})
			must(t, err)
			open := requireNodeState(t, waiting, tc.selected, "waiting")
			if open.Attempt != 0 || slices.ContainsFunc(waiting.Nodes, func(node store.RecordNode) bool { return node.State == "active" }) {
				t.Fatalf("expected a selected node waiting without an attempt or any active node: %+v", waiting)
			}
			if !tc.proofNeeded {
				requireNodeState(t, waiting, "verify", "skipped")
			}

			config, err = repo.SpaceDraft(ctx, admin, space.ID)
			must(t, err)
			evidence := slices.IndexFunc(config.Fields, func(field store.SpaceField) bool { return field.ID == "evidence" })
			if evidence < 0 {
				t.Fatal("published draft no longer contains the evidence field")
			}
			config.Fields[evidence].Kind = "text"
			candidate := publishAccessPolicyRelease(t, repo, admin, space.ID, config)
			preview, err := repo.PreviewProjectSpaceRelease(ctx, admin, project.ID, candidate.Revision)
			must(t, err)
			const blockedCode = "pinned_attachment_field_in_use"
			blocked := slices.ContainsFunc(preview.Issues, func(issue store.ProjectSpaceReleaseIssue) bool { return issue.Code == blockedCode })
			if blocked != tc.proofNeeded {
				t.Fatalf("preview disagreed with the settled branch (needs proof=%t): %+v", tc.proofNeeded, preview)
			}
			_, err = repo.AdoptProjectSpaceRelease(ctx, admin, project.ID, preview.ProjectRevision, candidate.Revision)
			wantRelease := candidate.Revision
			if tc.proofNeeded {
				requireDomainError(t, err, http.StatusConflict, blockedCode)
				wantRelease = release.Revision
			} else {
				must(t, err)
			}
			current, err := repo.Config(ctx, admin, project.ID)
			must(t, err)
			if current.SpaceReleaseRevision != wantRelease {
				t.Fatalf("adoption changed the release incorrectly: got %d, want %d", current.SpaceReleaseRevision, wantRelease)
			}
		})
	}
}
