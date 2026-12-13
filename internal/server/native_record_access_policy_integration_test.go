package server_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	definitionmodel "github.com/AsterLabsHQ/aster-server/internal/biz/definition/model"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestRecordAccessPolicyAdoptionOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openViewIntegrationDB(t, ctx)
	repo := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID, RequestID: "integration"}
	t.Run("published changes cannot hide a field driving retained record routes", func(t *testing.T) {
		ctx := t.Context()
		space, err := repo.Definition.CreateSpace(ctx, definitionActorForAPITest(t, admin), "分支隐私兼容性")
		must(t, err)
		initial := projectfixture.NodeFlowDefinition()
		first := publishViewFixtureTemplate(t, repo, admin, space.ID, initial)
		createProject := func(name string) definitionmodel.Project {
			project, err := createViewFixtureProjectFromTemplate(ctx, repo, definitionActorForAPITest(t, admin), configmodel.CreateProjectInput{
				Name: name, SpaceID: space.ID}, first)
			must(t, err)
			return project
		}
		retained, unused := createProject("已有节点实例"), createProject("无节点实例")
		_, err = createAPITestRecord(t, repo.WorkItems, ctx, admin, retained.ID, workitemmodel.CreateWorkItemInput{TypeID: "delivery", Title: "固定原始分支"}, "")
		must(t, err)

		draft, err := viewFixtureCurrentDefinition(ctx, repo, definitionActorForAPITest(t, admin), retained.ID)
		must(t, err)
		draft.Types[0].FieldBindings[0].ReadRoleIDs = []string{"lead"}
		_, err = projectfixture.PublishTemplate(ctx, repo.Definition, definitionActorForAPITest(t, admin), space.ID, draft)
		requireDomainError(t, err, http.StatusBadRequest, "restricted_node_condition_field")

		for index := range draft.Workflows[0].NodeFlow.Edges {
			edge := &draft.Workflows[0].NodeFlow.Edges[index]
			edge.Condition, edge.Otherwise = nil, false
		}
		target := publishViewFixtureTemplate(t, repo, admin, space.ID, draft)
		preview, err := previewViewFixtureTemplateForProject(t, ctx, repo, admin, retained.ID, target)
		must(t, err)
		if !slices.ContainsFunc(preview.Issues, func(issue configmodel.ProjectDefinitionPublishIssue) bool {
			return issue.Code == "restricted_pinned_node_condition_field"
		}) {
			t.Fatalf("adoption did not detect the original pinned condition: %+v", preview)
		}
		_, err = publishViewFixtureTemplateToProject(t, ctx, repo, admin, retained.ID, target)
		requireDomainError(t, err, http.StatusConflict, "restricted_pinned_node_condition_field")
		adopted, err := publishViewFixtureTemplateToProject(t, ctx, repo, admin, unused.ID, target)
		must(t, err)
		if !slices.Equal(adopted.Types[0].Fields[0].ReadRoleIDs, []string{"lead"}) {
			t.Fatalf("unused workflow version prevented or lost the restrictive binding: %+v", adopted)
		}
	})

	t.Run("retired fields keep their last published role policy", func(t *testing.T) {
		ctx := t.Context()
		space, err := repo.Definition.CreateSpace(ctx, definitionActorForAPITest(t, admin), "已退役字段权限")
		must(t, err)
		initial := projectfixture.SampleDefinition()
		initial.Revision = 1
		first := publishViewFixtureTemplate(t, repo, admin, space.ID, initial)
		project, err := createViewFixtureProjectFromTemplate(ctx, repo, definitionActorForAPITest(t, admin), configmodel.CreateProjectInput{
			Name: "历史字段项目", SpaceID: space.ID}, first)
		must(t, err)
		editor := testworld.Actor{TenantID: admin.TenantID, MemberID: "zhou"}
		_, err = repo.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, admin), project.ID, editor.MemberID, "editor")
		must(t, err)
		const historicalEvidence = `"retained protected evidence"`
		record, err := createAPITestRecord(t, repo.WorkItems, ctx, admin, project.ID, workitemmodel.CreateWorkItemInput{
			TypeID: "bug", Title: "保留历史值", Values: map[string]json.RawMessage{"evidence": json.RawMessage(historicalEvidence)},
		}, "")
		must(t, err)

		draft, err := viewFixtureCurrentDefinition(ctx, repo, definitionActorForAPITest(t, admin), project.ID)
		must(t, err)
		draft.Types[1].FieldBindings[0].ReadRoleIDs = []string{"developer"}
		_, err = projectfixture.PublishTemplate(ctx, repo.Definition, definitionActorForAPITest(t, admin), space.ID, draft)
		requireDomainError(t, err, http.StatusBadRequest, "restricted_relation_field")

		draft.Types[1].FieldBindings[0].ReadRoleIDs = nil
		draft.Types[0].FieldBindings[1].ReadRoleIDs = []string{"qa"}
		second := publishViewFixtureTemplate(t, repo, admin, space.ID, draft)
		_, err = publishViewFixtureTemplateToProject(t, ctx, repo, admin, project.ID, second)
		must(t, err)

		draft, err = viewFixtureCurrentDefinition(ctx, repo, definitionActorForAPITest(t, admin), project.ID)
		must(t, err)
		draft.Types[0].FieldBindings = draft.Types[0].FieldBindings[:1]
		draft.Forms = nil
		draft.Workflows[1].Transitions[0].FormID = ""
		third := publishViewFixtureTemplate(t, repo, admin, space.ID, draft)
		_, err = publishViewFixtureTemplateToProject(t, ctx, repo, admin, project.ID, third)
		must(t, err)

		visible, err := repo.WorkItems.Record(ctx, workItemActorForAPITest(t, editor), project.ID, record.ID)
		must(t, err)
		if _, exists := visible.Values["evidence"]; exists {
			t.Fatal("retiring the field removed its latest role restriction")
		}
		history, err := repo.WorkItems.RecordHistory(ctx, workItemActorForAPITest(t, editor), project.ID, record.ID, workitemmodel.RecordPageQuery{})
		must(t, err)
		for _, item := range history.Items {
			if slices.ContainsFunc(item.Changes, func(change workitemmodel.RecordHistoryChange) bool { return change.FieldID == "evidence" }) {
				t.Fatal("retired restricted history was visible outside the last bound role")
			}
		}
		_, err = updateAPITestRecord(t, repo.WorkItems, ctx, admin, project.ID, record.ID, workitemtx.UpdateRecordTxInput{
			Revision: record.Revision, RoleAssignments: map[string][]string{"qa": {editor.MemberID}},
		})
		must(t, err)
		visible, err = repo.WorkItems.Record(ctx, workItemActorForAPITest(t, editor), project.ID, record.ID)
		must(t, err)
		if string(visible.Values["evidence"]) != historicalEvidence {
			t.Fatalf("last bound role could not read the retained field: %+v", visible.Values)
		}
	})
}
