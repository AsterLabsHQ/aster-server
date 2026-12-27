package server_test

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	viewsmodel "github.com/AsterLabsHQ/aster-server/internal/biz/views/model"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestConfigurableProjectsOnPostgres(t *testing.T) {
	ctx := t.Context()
	world := projectfixture.New(pgfixture.Open(t, ctx))
	actor := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID, RequestID: "integration"}
	project, err := createAPITestProjectInOwnSpace(t, world, actor, configmodel.CreateProjectInput{Name: "研发项目 A"})
	must(t, err)
	definition := configmodel.ProjectDefinition{
		Types: []configmodel.ProjectWorkItemType{
			{ID: "requirement", Key: "requirement", Name: "需求", DefaultWorkflowID: "requirement-flow", WorkflowIDs: []string{"requirement-flow"},
				FieldBindings: []configmodel.ProjectFieldBinding{{FieldID: "priority", Required: true}}},
			{ID: "bug", Key: "bug", Name: "缺陷"},
			{ID: "task", Key: "task", Name: "任务", IsTask: true},
		},
		Fields: []configmodel.ProjectField{{
			ID: "priority", Key: "priority", Name: "优先级", Kind: "select",
			Options: []configmodel.Option{{ID: "high", Label: "高"}, {ID: "normal", Label: "普通"}},
		}},
		Workflows: []configmodel.ProjectWorkflow{{
			ID: "requirement-flow", Key: "requirement-flow", Name: "需求流程", InitialStatusID: "backlog",
			Statuses: []configmodel.WorkflowStatus{
				{ID: "backlog", Name: "待排期", Category: "todo"},
				{ID: "implementing", Name: "开发中", Category: "in_progress"},
				{ID: "released", Name: "已发布", Category: "done"},
			},
			Transitions: []configmodel.ProjectWorkflowTransition{{From: "backlog", To: "implementing"}, {From: "implementing", To: "released"}},
		}},
		Relations: []configmodel.Relation{{
			ID: "requirement-bugs", Name: "关联缺陷", ReverseName: "关联需求", SourceTypeID: "requirement", TargetTypeID: "bug",
		}},
	}
	published, err := publishAPITestDefinition(ctx, world.Definition, definitionActorForAPITest(t, actor), project.ID, definition)
	must(t, err)
	_, err = createAPITestRecord(t, world.WorkItems, ctx, actor, project.ID, workitemmodel.CreateWorkItemInput{TypeID: "requirement", Title: "缺少必填字段"}, "")
	requireStatus(t, err, http.StatusBadRequest)
	input := workitemmodel.CreateWorkItemInput{
		TypeID: "requirement", Title: "支付页改版", Values: map[string]json.RawMessage{"priority": json.RawMessage(`"high"`)},
		AssigneeIDs: []string{actor.MemberID},
	}
	requirement, err := createAPITestRecord(t, world.WorkItems, ctx, actor, project.ID, input, "")
	must(t, err)
	if requirement.Status != "backlog" || len(requirement.AssigneeIDs) != 1 {
		t.Fatalf("wrong configured status or assignment: %+v", requirement)
	}
	bug, err := createAPITestRecord(t, world.WorkItems, ctx, actor, project.ID, workitemmodel.CreateWorkItemInput{TypeID: "bug", Title: "按钮不可用"}, "")
	must(t, err)
	_, err = world.WorkItems.CreateLink(ctx, workItemActorForAPITest(t, actor), project.ID, workitemmodel.Link{RelationID: "requirement-bugs", SourceID: requirement.ID, TargetID: bug.ID})
	must(t, err)
	_, err = createAPITestRecord(t, world.WorkItems, ctx, actor, project.ID, workitemmodel.CreateWorkItemInput{TypeID: "task", Title: "独立任务"}, "")
	must(t, err)

	portable, err := world.Views.CreateView(ctx, viewsActorForAPITest(t, actor), project.ID, viewsmodel.ViewInput{
		Name: "待排期需求", Visibility: "shared", TypeID: "requirement", Mode: "board", StatusID: "backlog",
	})
	must(t, err)
	_, err = world.Views.CreateView(ctx, viewsActorForAPITest(t, actor), project.ID, viewsmodel.ViewInput{Name: "个人笔记", Visibility: "private", Mode: "list"})
	must(t, err)
	_, err = world.Views.CreateView(ctx, viewsActorForAPITest(t, actor), project.ID, viewsmodel.ViewInput{
		Name: "指定执行人的工作", Visibility: "shared", Mode: "list", AssigneeID: actor.MemberID,
	})
	must(t, err)
	template, err := projectfixture.CaptureTemplate(ctx, world.Definition, definitionActorForAPITest(t, actor), configmodel.CreateTemplateInput{ProjectID: project.ID, Name: "研发模板复验"})
	must(t, err)
	projectB, err := world.Definition.CreateProject(ctx, definitionActorForAPITest(t, actor), configmodel.CreateProjectInput{Name: "研发项目 B", SpaceID: project.SpaceID, TemplateID: template.ID})
	must(t, err)
	workspace, err := world.WorkItems.Workspace(ctx, workItemActorForAPITest(t, actor), projectB.ID)
	must(t, err)
	projectRecords, err := world.ProjectRecords(ctx, workItemActorForAPITest(t, actor), projectB.ID)
	must(t, err)
	if len(projectRecords) != 0 || len(workspace.Types) != 3 || len(workspace.Relations) != 1 {
		t.Fatalf("wrong copied project configuration or data: workspace=%+v records=%+v", workspace, projectRecords)
	}
	copiedViews, err := world.ViewsRead.Views(ctx, identityTestSubject(t, actor), projectB.ID)
	must(t, err)
	if len(copiedViews) != 1 || copiedViews[0].ID == portable.ID || copiedViews[0].Name != portable.Name ||
		copiedViews[0].Mode != "board" || copiedViews[0].StatusID != "backlog" || copiedViews[0].Stale {
		t.Fatalf("expected only the portable shared view with a new identity: %+v", copiedViews)
	}

	oldRevision := published.Revision
	workflow := &definition.Workflows[0]
	workflow.Statuses = append(workflow.Statuses, configmodel.WorkflowStatus{ID: "review", Name: "待评审", Category: "in_progress"})
	workflow.Transitions = []configmodel.ProjectWorkflowTransition{{From: "backlog", To: "review"}, {From: "review", To: "implementing"}, {From: "implementing", To: "released"}}
	_, err = publishAPITestDefinition(ctx, world.Definition, definitionActorForAPITest(t, actor), project.ID, definition)
	must(t, err)
	newRecord, err := createAPITestRecord(t, world.WorkItems, ctx, actor, project.ID, input, "")
	must(t, err)
	implementing := "implementing"
	_, err = updateAPITestRecord(t, world.WorkItems, ctx, actor, project.ID, newRecord.ID, workitemtx.UpdateRecordTxInput{Revision: newRecord.Revision, Status: &implementing})
	requireStatus(t, err, http.StatusConflict)
	updated, err := updateAPITestRecord(t, world.WorkItems, ctx, actor, project.ID, requirement.ID, workitemtx.UpdateRecordTxInput{Revision: requirement.Revision, Status: &implementing,
		Values: map[string]json.RawMessage{"priority": json.RawMessage(`"normal"`)}})
	must(t, err)
	if updated.Status != implementing || string(updated.Values["priority"]) != `"normal"` {
		t.Fatalf("pinned transition or field update did not persist: %+v", updated)
	}
	draft, err := world.Definition.ProjectDefinitionDraft(ctx, definitionActorForAPITest(t, actor), project.ID)
	must(t, err)
	_, err = world.Definition.SaveProjectDefinitionDraft(ctx, definitionActorForAPITest(t, actor), project.ID, configmodel.SaveProjectDefinitionDraftInput{
		Revision: draft.Revision, BaseProjectRevision: oldRevision, Configuration: definition,
	})
	requireStatus(t, err, http.StatusConflict)
	_, err = world.WorkItems.CreateLink(ctx, workItemActorForAPITest(t, actor), projectB.ID, workitemmodel.Link{RelationID: "requirement-bugs", SourceID: requirement.ID, TargetID: bug.ID})
	requireStatus(t, err, http.StatusNotFound)
}

func TestContentTemplateRelationConstraintsOnPostgres(t *testing.T) {
	ctx := t.Context()
	world := projectfixture.New(pgfixture.Open(t, ctx))
	actor := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID, RequestID: "integration"}
	project, err := createAPITestProjectInOwnSpace(t, world, actor, configmodel.CreateProjectInput{Name: "制作项目", TemplateID: "content"})
	must(t, err)
	shot, err := createAPITestRecord(t, world.WorkItems, ctx, actor, project.ID, workitemmodel.CreateWorkItemInput{TypeID: "shot", Title: "SH100"}, "")
	must(t, err)
	cast, err := createAPITestRecord(t, world.WorkItems, ctx, actor, project.ID, workitemmodel.CreateWorkItemInput{
		TypeID: "asset", Title: "主角", Values: map[string]json.RawMessage{"asset_class": json.RawMessage(`"character"`)},
	}, "")
	must(t, err)
	link := workitemmodel.Link{RelationID: "cast", SourceID: shot.ID, TargetID: cast.ID}
	_, err = world.WorkItems.CreateLink(ctx, workItemActorForAPITest(t, actor), project.ID, link)
	must(t, err)
	edit := workitemtx.UpdateRecordTxInput{Revision: cast.Revision, Values: map[string]json.RawMessage{"asset_class": json.RawMessage(`"prop"`)}}
	_, err = updateAPITestRecord(t, world.WorkItems, ctx, actor, project.ID, cast.ID, edit)
	requireStatus(t, err, http.StatusConflict)
	must(t, world.WorkItems.DeleteLink(ctx, workItemActorForAPITest(t, actor), project.ID, link))
	must(t, world.WorkItems.DeleteLink(ctx, workItemActorForAPITest(t, actor), project.ID, link))
	prop, err := updateAPITestRecord(t, world.WorkItems, ctx, actor, project.ID, cast.ID, edit)
	must(t, err)
	_, err = world.WorkItems.CreateLink(ctx, workItemActorForAPITest(t, actor), project.ID, workitemmodel.Link{RelationID: "props", SourceID: shot.ID, TargetID: prop.ID})
	must(t, err)
	task, err := createAPITestRecord(t, world.WorkItems, ctx, actor, project.ID, workitemmodel.CreateWorkItemInput{
		TypeID: "task", Title: "制作道具", OwnerID: prop.ID, AssigneeIDs: []string{actor.MemberID},
	}, "")
	must(t, err)
	if task.OwnerID != prop.ID || len(task.AssigneeIDs) != 1 {
		t.Fatalf("task owner or assignment did not persist: %+v", task)
	}
}
