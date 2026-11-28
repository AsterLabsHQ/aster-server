package store_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"testing"

	"ones.local/backend/internal/store"
)

func exerciseRecordAccessPolicyAdoption(t *testing.T, repo *store.Store, admin store.Principal) {
	t.Helper()
	t.Run("published changes cannot hide a field driving retained record routes", func(t *testing.T) {
		ctx := t.Context()
		space, err := repo.CreateSpace(ctx, admin, "分支隐私兼容性")
		must(t, err)
		initial := nodeFlowConfiguration()
		first := publishAccessPolicyRelease(t, repo, admin, space.ID, initial)
		createProject := func(name string) store.Project {
			project, err := repo.CreateProject(ctx, admin, store.CreateProjectInput{
				Name: name, SpaceID: space.ID, SpaceReleaseRevision: first.Revision,
			})
			must(t, err)
			return project
		}
		retained, unused := createProject("已有节点实例"), createProject("无节点实例")
		_, err = repo.CreateRecord(ctx, admin, retained.ID, store.CreateRecordInput{TypeID: "delivery", Title: "固定原始分支"}, "")
		must(t, err)

		draft, err := repo.SpaceDraft(ctx, admin, space.ID)
		must(t, err)
		draft.Types[0].FieldBindings[0].ReadRoleIDs = []string{"lead"}
		draft, err = repo.SaveSpaceDraft(ctx, admin, space.ID, draft)
		must(t, err)
		_, err = repo.PublishSpaceDraft(ctx, admin, space.ID, draft.Revision)
		requireDomainError(t, err, http.StatusBadRequest, "restricted_node_condition_field")

		for index := range draft.Workflows[0].NodeFlow.Edges {
			edge := &draft.Workflows[0].NodeFlow.Edges[index]
			edge.Condition, edge.Otherwise = nil, false
		}
		target := publishAccessPolicyRelease(t, repo, admin, space.ID, draft)
		preview, err := repo.PreviewProjectSpaceRelease(ctx, admin, retained.ID, target.Revision)
		must(t, err)
		if !slices.ContainsFunc(preview.Issues, func(issue store.ProjectSpaceReleaseIssue) bool {
			return issue.Code == "restricted_pinned_node_condition_field"
		}) {
			t.Fatalf("adoption did not detect the original pinned condition: %+v", preview)
		}
		_, err = repo.AdoptProjectSpaceRelease(ctx, admin, retained.ID, 1, target.Revision)
		requireDomainError(t, err, http.StatusConflict, "restricted_pinned_node_condition_field")
		adopted, err := repo.AdoptProjectSpaceRelease(ctx, admin, unused.ID, 1, target.Revision)
		must(t, err)
		if adopted.SpaceReleaseRevision != target.Revision || !slices.Equal(adopted.Types[0].Fields[0].ReadRoleIDs, []string{"lead"}) {
			t.Fatalf("unused workflow version prevented or lost the restrictive binding: %+v", adopted)
		}
	})

	t.Run("retired fields keep their last published role policy", func(t *testing.T) {
		ctx := t.Context()
		space, err := repo.CreateSpace(ctx, admin, "已退役字段权限")
		must(t, err)
		initial := sampleSpaceConfiguration()
		initial.Revision = 1
		first := publishAccessPolicyRelease(t, repo, admin, space.ID, initial)
		project, err := repo.CreateProject(ctx, admin, store.CreateProjectInput{
			Name: "历史字段项目", SpaceID: space.ID, SpaceReleaseRevision: first.Revision,
		})
		must(t, err)
		editor := store.Principal{TenantID: admin.TenantID, MemberID: "zhou"}
		_, err = repo.SetProjectMember(ctx, admin, project.ID, editor.MemberID, "editor")
		must(t, err)
		const historicalEvidence = `"retained protected evidence"`
		record, err := repo.CreateRecord(ctx, admin, project.ID, store.CreateRecordInput{
			TypeID: "bug", Title: "保留历史值", Values: map[string]json.RawMessage{"evidence": json.RawMessage(historicalEvidence)},
		}, "")
		must(t, err)

		draft, err := repo.SpaceDraft(ctx, admin, space.ID)
		must(t, err)
		draft.Types[1].FieldBindings[0].ReadRoleIDs = []string{"developer"}
		draft, err = repo.SaveSpaceDraft(ctx, admin, space.ID, draft)
		must(t, err)
		_, err = repo.PublishSpaceDraft(ctx, admin, space.ID, draft.Revision)
		requireDomainError(t, err, http.StatusBadRequest, "restricted_relation_field")

		draft.Types[1].FieldBindings[0].ReadRoleIDs = nil
		draft.Types[0].FieldBindings[1].ReadRoleIDs = []string{"qa"}
		second := publishAccessPolicyRelease(t, repo, admin, space.ID, draft)
		config, err := repo.AdoptProjectSpaceRelease(ctx, admin, project.ID, 1, second.Revision)
		must(t, err)

		draft, err = repo.SpaceDraft(ctx, admin, space.ID)
		must(t, err)
		draft.Types[0].FieldBindings = draft.Types[0].FieldBindings[:1]
		draft.Forms = nil
		draft.Workflows[1].Transitions[0].FormID = ""
		third := publishAccessPolicyRelease(t, repo, admin, space.ID, draft)
		_, err = repo.AdoptProjectSpaceRelease(ctx, admin, project.ID, config.Revision, third.Revision)
		must(t, err)

		visible, err := repo.Record(ctx, editor, project.ID, record.ID)
		must(t, err)
		if _, exists := visible.Values["evidence"]; exists {
			t.Fatal("retiring the field removed its latest role restriction")
		}
		history, err := repo.RecordHistory(ctx, editor, project.ID, record.ID, store.RecordPageQuery{})
		must(t, err)
		for _, item := range history.Items {
			if slices.ContainsFunc(item.Changes, func(change store.RecordHistoryChange) bool { return change.FieldID == "evidence" }) {
				t.Fatal("retired restricted history was visible outside the last bound role")
			}
		}
		_, err = repo.UpdateRecord(ctx, admin, project.ID, record.ID, store.UpdateRecordInput{
			Revision: record.Revision, RoleAssignments: map[string][]string{"qa": {editor.MemberID}},
		})
		must(t, err)
		visible, err = repo.Record(ctx, editor, project.ID, record.ID)
		must(t, err)
		if string(visible.Values["evidence"]) != historicalEvidence {
			t.Fatalf("last bound role could not read the retained field: %+v", visible.Values)
		}
	})
}

func publishAccessPolicyRelease(t *testing.T, repo *store.Store, actor store.Principal, spaceID string, draft store.SpaceConfiguration) store.SpaceRelease {
	t.Helper()
	saved, err := repo.SaveSpaceDraft(t.Context(), actor, spaceID, draft)
	must(t, err)
	release, err := repo.PublishSpaceDraft(t.Context(), actor, spaceID, saved.Revision)
	must(t, err)
	return release
}
