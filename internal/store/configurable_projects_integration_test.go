package store_test

import (
	"database/sql"
	"encoding/json"
	"net/http"
	"testing"

	"ones.local/backend/internal/store"
)

func exerciseConfigurableProjects(t *testing.T, db *sql.DB, repo *store.Store, actor store.Principal) {
	t.Helper()
	ctx := t.Context()
	project, err := createProjectInOwnSpace(repo, ctx, actor, store.CreateProjectInput{Name: "研发项目 A"})
	must(t, err)
	config, err := definitionServiceForTest(repo).Config(ctx, definitionActorForTest(actor), project.ID)
	must(t, err)
	config.Types = []store.Type{
		{ID: "requirement", Key: "requirement", Name: "需求", Fields: []store.Field{
			{ID: "priority", Key: "priority", Name: "优先级", Kind: "select", Required: true,
				Options: []store.Option{{ID: "high", Label: "高"}, {ID: "normal", Label: "普通"}}},
		}, Workflow: &store.Workflow{
			InitialStatusID: "backlog",
			Statuses: []store.WorkflowStatus{
				{ID: "backlog", Name: "待排期", Category: "todo"},
				{ID: "implementing", Name: "开发中", Category: "in_progress"},
				{ID: "released", Name: "已发布", Category: "done"},
			},
			Transitions: []store.WorkflowTransition{{From: "backlog", To: "implementing"}, {From: "implementing", To: "released"}},
		}},
		{ID: "bug", Key: "bug", Name: "缺陷"},
		{ID: "task", Key: "task", Name: "任务", IsTask: true},
	}
	config.Relations = []store.Relation{{
		ID: "requirement-bugs", Name: "关联缺陷", ReverseName: "关联需求", SourceTypeID: "requirement", TargetTypeID: "bug",
	}}
	config, err = publishRuntimeTypeFixture(ctx, repo, actor, project.ID, config)
	must(t, err)
	_, err = createRecordForTest(repo, ctx, actor, project.ID, store.CreateRecordInput{TypeID: "requirement", Title: "缺少必填字段"}, "")
	requireStatus(t, err, http.StatusBadRequest)
	input := store.CreateRecordInput{
		TypeID: "requirement", Title: "支付页改版", Values: map[string]json.RawMessage{"priority": json.RawMessage(`"high"`)},
		AssigneeIDs: []string{actor.MemberID},
	}
	requirement, err := createRecordForTest(repo, ctx, actor, project.ID, input, "")
	must(t, err)
	if requirement.Status != "backlog" || len(requirement.AssigneeIDs) != 1 {
		t.Fatalf("wrong configured status or assignment: %+v", requirement)
	}
	bug, err := createRecordForTest(repo, ctx, actor, project.ID, store.CreateRecordInput{TypeID: "bug", Title: "按钮不可用"}, "")
	must(t, err)
	_, err = workItemServiceForTest(repo).CreateLink(ctx, workItemActorForTest(actor), project.ID, store.Link{RelationID: "requirement-bugs", SourceID: requirement.ID, TargetID: bug.ID})
	must(t, err)
	_, err = createRecordForTest(repo, ctx, actor, project.ID, store.CreateRecordInput{TypeID: "task", Title: "独立任务"}, "")
	must(t, err)

	portable, err := viewsServiceForTest(repo).CreateView(ctx, viewsActorForTest(actor), project.ID, store.ViewInput{
		Name: "待排期需求", Visibility: "shared", TypeID: "requirement", Mode: "board", StatusID: "backlog",
	})
	must(t, err)
	_, err = viewsServiceForTest(repo).CreateView(ctx, viewsActorForTest(actor), project.ID, store.ViewInput{Name: "个人笔记", Visibility: "private", Mode: "list"})
	must(t, err)
	_, err = viewsServiceForTest(repo).CreateView(ctx, viewsActorForTest(actor), project.ID, store.ViewInput{
		Name: "指定执行人的工作", Visibility: "shared", Mode: "list", AssigneeID: actor.MemberID,
	})
	must(t, err)
	template, err := definitionServiceForTest(repo).CreateTemplate(ctx, definitionActorForTest(actor), store.CreateTemplateInput{ProjectID: project.ID, Name: "研发模板复验"})
	must(t, err)
	projectB, err := definitionServiceForTest(repo).CreateProject(ctx, definitionActorForTest(actor), store.CreateProjectInput{Name: "研发项目 B", SpaceID: project.SpaceID, TemplateID: template.ID})
	must(t, err)
	workspace, err := readWorkItemWorkspace(repo, ctx, actor, projectB.ID)
	must(t, err)
	if len(workspace.Records) != 0 || len(workspace.Links) != 0 || len(workspace.Types) != 3 || len(workspace.Relations) != 1 {
		t.Fatalf("wrong copied project configuration: %+v", workspace)
	}
	copiedViews, err := newTestViewsReader(t, db, repo).Views(ctx, actor, projectB.ID)
	must(t, err)
	if len(copiedViews) != 1 || copiedViews[0].ID == portable.ID || copiedViews[0].Name != portable.Name ||
		copiedViews[0].Mode != "board" || copiedViews[0].StatusID != "backlog" || copiedViews[0].Stale {
		t.Fatalf("expected only the portable shared view with a new identity: %+v", copiedViews)
	}

	oldRevision := config.Revision
	var editable *store.Type
	for i := range config.Types {
		if config.Types[i].ID == "requirement" {
			editable = &config.Types[i]
		}
	}
	if editable == nil {
		t.Fatal("published configuration omitted the requirement type")
	}
	editable.Workflow.Statuses = append(editable.Workflow.Statuses, store.WorkflowStatus{ID: "review", Name: "待评审", Category: "in_progress"})
	editable.Workflow.Transitions = []store.WorkflowTransition{{From: "backlog", To: "review"}, {From: "review", To: "implementing"}, {From: "implementing", To: "released"}}
	config, err = publishRuntimeTypeFixture(ctx, repo, actor, project.ID, config)
	must(t, err)
	newRecord, err := createRecordForTest(repo, ctx, actor, project.ID, input, "")
	must(t, err)
	implementing := "implementing"
	_, err = updateRecordForTest(repo, ctx, actor, project.ID, newRecord.ID, store.UpdateRecordInput{Revision: newRecord.Revision, Status: &implementing})
	requireStatus(t, err, http.StatusConflict)
	updated, err := updateRecordForTest(repo, ctx, actor, project.ID, requirement.ID, store.UpdateRecordInput{Revision: requirement.Revision, Status: &implementing,
		Values: map[string]json.RawMessage{"priority": json.RawMessage(`"normal"`)}})
	must(t, err)
	if updated.Status != implementing || string(updated.Values["priority"]) != `"normal"` {
		t.Fatalf("pinned transition or field update did not persist: %+v", updated)
	}
	config.Revision = oldRevision
	_, err = publishRuntimeTypeFixture(ctx, repo, actor, project.ID, config)
	requireStatus(t, err, http.StatusConflict)
	_, err = workItemServiceForTest(repo).CreateLink(ctx, workItemActorForTest(actor), projectB.ID, store.Link{RelationID: "requirement-bugs", SourceID: requirement.ID, TargetID: bug.ID})
	requireStatus(t, err, http.StatusNotFound)
}

func exerciseContentTemplate(t *testing.T, repo *store.Store, actor store.Principal) {
	t.Helper()
	ctx := t.Context()
	project, err := createProjectInOwnSpace(repo, ctx, actor, store.CreateProjectInput{Name: "制作项目", TemplateID: "content"})
	must(t, err)
	shot, err := createRecordForTest(repo, ctx, actor, project.ID, store.CreateRecordInput{TypeID: "shot", Title: "SH100"}, "")
	must(t, err)
	cast, err := createRecordForTest(repo, ctx, actor, project.ID, store.CreateRecordInput{
		TypeID: "asset", Title: "主角", Values: map[string]json.RawMessage{"asset_class": json.RawMessage(`"character"`)},
	}, "")
	must(t, err)
	link := store.Link{RelationID: "cast", SourceID: shot.ID, TargetID: cast.ID}
	_, err = workItemServiceForTest(repo).CreateLink(ctx, workItemActorForTest(actor), project.ID, link)
	must(t, err)
	edit := store.UpdateRecordInput{Revision: cast.Revision, Values: map[string]json.RawMessage{"asset_class": json.RawMessage(`"prop"`)}}
	_, err = updateRecordForTest(repo, ctx, actor, project.ID, cast.ID, edit)
	requireStatus(t, err, http.StatusConflict)
	must(t, workItemServiceForTest(repo).DeleteLink(ctx, workItemActorForTest(actor), project.ID, link))
	must(t, workItemServiceForTest(repo).DeleteLink(ctx, workItemActorForTest(actor), project.ID, link))
	prop, err := updateRecordForTest(repo, ctx, actor, project.ID, cast.ID, edit)
	must(t, err)
	_, err = workItemServiceForTest(repo).CreateLink(ctx, workItemActorForTest(actor), project.ID, store.Link{RelationID: "props", SourceID: shot.ID, TargetID: prop.ID})
	must(t, err)
	task, err := createRecordForTest(repo, ctx, actor, project.ID, store.CreateRecordInput{
		TypeID: "task", Title: "制作道具", OwnerID: prop.ID, AssigneeIDs: []string{actor.MemberID},
	}, "")
	must(t, err)
	if task.OwnerID != prop.ID || len(task.AssigneeIDs) != 1 {
		t.Fatalf("task owner or assignment did not persist: %+v", task)
	}
}
