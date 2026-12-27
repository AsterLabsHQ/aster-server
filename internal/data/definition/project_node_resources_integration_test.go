package definition_test

import (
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

func TestProjectNodeResourcesOnPostgres(t *testing.T) {
	ctx := t.Context()
	repo := projectfixture.New(pgfixture.Open(t, ctx))
	owner := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	editor := testworld.Actor{TenantID: owner.TenantID, MemberID: "chen"}
	source, err := repo.Definition.CreateSpace(ctx, definitionActorForTest(owner), "审核资源库")
	must(t, err)
	_, err = repo.Definition.SetSpaceMember(ctx, definitionActorForTest(owner), source.ID, editor.MemberID, "member")
	must(t, err)

	template, err := repo.Definition.CreateTemplate(ctx, definitionActorForTest(owner), configmodel.CreateTemplateInput{
		Name: "审核流程资源模板", SpaceID: source.ID, DraftOnly: true,
	})
	must(t, err)
	definition := projectfixture.RecordFlowDefinition()
	definition.Workflows[0] = resourceNodeWorkflow("ordinary", "first-review", "常规审核")
	definition.Workflows[1] = resourceNodeWorkflow("hotfix", "escalated-review", "紧急审核")
	rule := configmodel.ProjectNodeScheduleRule{
		SourceNodeID: "first-review", TargetNodeID: "finish-review", SourceDate: "finish", TargetDate: "start", OffsetWorkdays: 2,
	}
	ordinary := definition.Workflows[0].NodeFlow
	ordinary.Nodes = append(ordinary.Nodes, configmodel.ProjectWorkflowNode{
		ID: rule.TargetNodeID, Name: "归档审核", Completion: "any", RoleIDs: []string{"developer"},
	})
	ordinary.Edges = append(ordinary.Edges, configmodel.ProjectNodeEdge{From: rule.SourceNodeID, To: rule.TargetNodeID})
	ordinary.ScheduleRules = []configmodel.ProjectNodeScheduleRule{rule}
	definition.NodeResources = []configmodel.ProjectNodeResource{{ID: "review", Key: "review", Name: "共享审核节点", Completion: "all", RoleIDs: []string{"qa"}, FormID: "qa-form"}}
	invalidResourceDuration, invalidNodeDuration := 0, 367
	definition.NodeResources[0].BaseDurationWorkdays = &invalidResourceDuration
	_, err = repo.Definition.SaveTemplateDraft(ctx, definitionActorForTest(owner), template.ID, configmodel.SaveProjectTemplateDraftInput{
		DraftRevision: 1, Name: template.Name, Definition: &definition,
	})
	requireDomainError(t, err, http.StatusBadRequest, "invalid_project_node_base_duration")
	firstDuration := 3
	definition.NodeResources[0].BaseDurationWorkdays = &firstDuration
	standalone := &definition.Workflows[1].NodeFlow.Nodes[0]
	standalone.ResourceID, standalone.BaseDurationWorkdays = "", &invalidNodeDuration
	_, err = repo.Definition.SaveTemplateDraft(ctx, definitionActorForTest(owner), template.ID, configmodel.SaveProjectTemplateDraftInput{
		DraftRevision: 1, Name: template.Name, Definition: &definition,
	})
	requireDomainError(t, err, http.StatusBadRequest, "invalid_project_node_base_duration")
	standalone.ResourceID, standalone.BaseDurationWorkdays = "review", nil
	save := func(revision int64) configmodel.ProjectTemplateDraft {
		t.Helper()
		draft, err := repo.Definition.SaveTemplateDraft(ctx, definitionActorForTest(owner), template.ID, configmodel.SaveProjectTemplateDraftInput{
			DraftRevision: revision, Name: template.Name, Definition: &definition,
		})
		must(t, err)
		return draft
	}
	publish := func(draft configmodel.ProjectTemplateDraft) configmodel.ProjectTemplateRelease {
		t.Helper()
		release, err := repo.Definition.PublishTemplateDraft(ctx, definitionActorForTest(owner), template.ID, configmodel.PublishProjectTemplateDraftInput{DraftRevision: draft.DraftRevision})
		must(t, err)
		return release
	}
	assertNode := func(config configmodel.ProjectDefinition, workflowID, name, sharedID, completion, roleID, formID string, duration int) {
		t.Helper()
		for _, workflow := range config.Workflows {
			if workflow.ID != workflowID {
				continue
			}
			node := workflow.NodeFlow.Nodes[0]
			if node.Name != name || node.ResourceID != sharedID || node.Completion != completion || node.FormID != formID ||
				!slices.Equal(node.RoleIDs, []string{roleID}) || node.BaseDurationWorkdays == nil || *node.BaseDurationWorkdays != duration {
				t.Fatalf("unexpected linked node after edit/projection: %+v", node)
			}
			return
		}
		t.Fatalf("workflow %q was omitted", workflowID)
	}

	definition.NodeResources[0].RoleIDs = []string{"undefined-role"}
	draft := save(1)
	preview, err := repo.Definition.ValidateTemplateDraftPublication(ctx, definitionActorForTest(owner), template.ID, draft.DraftRevision)
	must(t, err)
	if preview.CanPublish || !slices.ContainsFunc(preview.Issues, func(issue configmodel.TemplatePublicationIssue) bool {
		return issue.Code == "invalid_project_node_resource" && issue.Location != nil &&
			issue.Location.Section == "nodeResources" && issue.Location.ID == "review"
	}) {
		t.Fatalf("publication did not locate an invalid resource: %+v", preview.Issues)
	}

	definition.NodeResources[0].RoleIDs = []string{"qa"}
	draft = save(draft.DraftRevision)
	assertNode(*draft.Definition, "ordinary", "常规审核", "review", "all", "qa", "qa-form", firstDuration)
	assertNode(*draft.Definition, "hotfix", "紧急审核", "review", "all", "qa", "qa-form", firstDuration)
	first := publish(draft)
	limited, err := repo.Definition.TemplateRelease(ctx, definitionActorForTest(editor), template.ID, first.Revision)
	must(t, err)
	if len(limited.Definition.NodeResources) != 0 {
		t.Fatalf("space member received the authoring library: %+v", limited.Definition.NodeResources)
	}
	assertNode(*limited.Definition, "ordinary", "常规审核", "", "all", "qa", "qa-form", firstDuration)

	project, err := repo.Definition.CreateProject(ctx, definitionActorForTest(owner), configmodel.CreateProjectInput{
		Name: "采用首个审核模板", SpaceID: source.ID, TemplateID: template.ID, TemplateRevision: first.Revision,
	})
	must(t, err)
	_, err = repo.WorkItems.CreateWorkItem(ctx, workItemActor(owner), project.ID, workitemmodel.CreateWorkItemInput{Title: "旧流程实例", TypeID: "issue"}, "")
	must(t, err)
}

func resourceNodeWorkflow(workflowID, nodeID, name string) configmodel.ProjectWorkflow {
	return configmodel.ProjectWorkflow{ID: workflowID, Key: workflowID, Name: name, InitialStatusID: "todo",
		Statuses: []configmodel.WorkflowStatus{
			{ID: "todo", Name: "待审核", Category: "todo"}, {ID: "active", Name: "审核中", Category: "in_progress"},
			{ID: "closed", Name: "已审核", Category: "done"},
		}, NodeFlow: &configmodel.ProjectNodeFlow{
			StartNodeID: nodeID, InProgressStatusID: "active", CompletedStatusID: "closed",
			Nodes: []configmodel.ProjectWorkflowNode{{ID: nodeID, ResourceID: "review", Name: name, Completion: "any", RoleIDs: []string{"developer"}}},
		}}
}
