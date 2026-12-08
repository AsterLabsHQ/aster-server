package store_test

import (
	"database/sql"
	"encoding/json"
	"net/http"
	"reflect"
	"slices"
	"testing"

	"ones.local/backend/internal/store"
)

func exerciseSpaceProjectTemplates(t *testing.T, db *sql.DB, repo *store.Store, owner, editor, cloner, projectOnly, foreign store.Principal) {
	t.Helper()
	ctx := t.Context()
	space, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(owner), "发布模板测试空间")
	must(t, err)
	publish := func(input store.ProjectDefinition) definitionVersion {
		t.Helper()
		saved, err := saveDefinitionFixtureDraft(ctx, repo, owner, space.ID, input)
		must(t, err)
		release, err := publishDefinitionFixtureDraft(ctx, repo, owner, space.ID, saved.Revision)
		must(t, err)
		return release
	}
	input := sampleProjectDefinition()
	input.Revision = 1
	input.Types = append(input.Types, store.ProjectWorkItemType{ID: "task", Key: "task", Name: "任务", IsTask: true})
	input.Workflows[1].InitialStatusID = "triage"
	input.Workflows[1].Statuses[0].ID = "triage"
	input.Workflows[1].Transitions[0].From = "triage"
	first := publish(input)
	source, err := createProjectFromDefinition(ctx, repo, owner, store.CreateProjectInput{Name: "模板来源", SpaceID: space.ID}, first.Revision)
	must(t, err)
	_, err = definitionServiceForTest(repo).SetSpaceMember(ctx, definitionActorForTest(owner), space.ID, editor.MemberID, "member")
	must(t, err)
	_, err = definitionServiceForTest(repo).SetSpaceMember(ctx, definitionActorForTest(owner), space.ID, cloner.MemberID, "admin")
	must(t, err)
	_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(owner), source.ID, editor.MemberID, "admin")
	must(t, err)
	_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(owner), source.ID, projectOnly.MemberID, "editor")
	must(t, err)
	_, err = definitionServiceForTest(repo).CreateTemplate(ctx, definitionActorForTest(editor), store.CreateTemplateInput{ProjectID: source.ID, Name: "仅项目管理员"})
	requireSpaceError(t, err, http.StatusForbidden, "space_admin_required")
	_, err = definitionServiceForTest(repo).CreateTemplate(ctx, definitionActorForTest(cloner), store.CreateTemplateInput{ProjectID: source.ID, Name: "仅空间管理员"})
	requireSpaceError(t, err, http.StatusNotFound, "project_not_found")
	_, err = definitionServiceForTest(repo).CreateTemplate(ctx, definitionActorForTest(projectOnly), store.CreateTemplateInput{ProjectID: source.ID, Name: "项目编辑员"})
	requireSpaceError(t, err, http.StatusForbidden, "project_admin_required")
	_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(owner), source.ID, projectOnly.MemberID, "admin")
	must(t, err)
	_, err = definitionServiceForTest(repo).CreateTemplate(ctx, definitionActorForTest(projectOnly), store.CreateTemplateInput{ProjectID: source.ID, Name: "无空间成员权限"})
	requireSpaceError(t, err, http.StatusNotFound, "space_not_found")

	columns := []string{"evidence", "__status"}
	portable, err := viewsServiceForTest(repo).CreateView(ctx, viewsActorForTest(owner), source.ID, store.ViewInput{Name: "紧急修复待分诊", TypeID: "bug", StatusID: "triage", Columns: &columns,
		Mode: "board", Visibility: "shared"})
	must(t, err)
	assignedView, err := viewsServiceForTest(repo).CreateView(ctx, viewsActorForTest(owner), source.ID, store.ViewInput{Name: "来源专属执行人", TypeID: "bug", AssigneeID: editor.MemberID,
		Mode: "list", Visibility: "shared"})
	must(t, err)
	_, err = viewsServiceForTest(repo).CreateView(ctx, viewsActorForTest(owner), source.ID, store.ViewInput{Name: "个人工作", Visibility: "private", Mode: "list"})
	must(t, err)
	sourceConfig, err := definitionServiceForTest(repo).Config(ctx, definitionActorForTest(owner), source.ID)
	must(t, err)
	sourceConfig.Modules = []store.Module{
		{ID: "hotfix-board", TypeID: "bug", Name: "紧急修复", Icon: "board", DefaultViewID: portable.ID},
		{ID: "assigned", TypeID: "bug", Name: "处理组", Hidden: true, DefaultViewID: assignedView.ID},
	}
	sourceConfig.TaskTemplates = []store.TaskTemplate{{ID: "triage-pack", Name: "问题复核", ParentTypeID: "bug", Items: []store.TaskTemplateItem{
		{ID: "inspect", Title: "核对", TypeID: "task"}, {ID: "report", Title: "反馈", TypeID: "task", DependsOn: []string{"inspect"}},
	}}}
	sourceConfig, err = definitionServiceForTest(repo).PublishConfig(ctx, definitionActorForTest(owner), source.ID, projectContent(sourceConfig))
	must(t, err)
	bug, err := createRecordForTest(repo, ctx, owner, source.ID, store.CreateRecordInput{TypeID: "bug", Title: "不可复制的项目数据", WorkflowID: "hotfix",
		AssigneeIDs: []string{editor.MemberID}, RoleAssignments: map[string][]string{"qa": {editor.MemberID}}}, "")
	must(t, err)
	requirement, err := createRecordForTest(repo, ctx, owner, source.ID, store.CreateRecordInput{TypeID: "requirement", Title: "已关联的来源记录",
		Values: map[string]json.RawMessage{"priority": json.RawMessage(`"urgent"`)}}, "")
	must(t, err)
	_, err = workItemServiceForTest(repo).CreateLink(ctx, workItemActorForTest(owner), source.ID, store.CreateLinkInput{RelationID: "issue_requirement", SourceID: bug.ID, TargetID: requirement.ID})
	must(t, err)

	draft, err := definitionFixtureDraft(ctx, repo, owner, space.ID)
	must(t, err)
	draft.Types[0].Name = "新版缺陷"
	draft.Types[0].FieldBindings[0].DefaultValue = json.RawMessage(`"normal"`)
	draft.Forms[0].Name = "新版验证表单"
	second := publish(draft)
	template, err := definitionServiceForTest(repo).CreateTemplate(ctx, definitionActorForTest(owner), store.CreateTemplateInput{ProjectID: source.ID, Name: "空间模板", Description: "使用首个发布版本"})
	must(t, err)
	if template.SpaceID != space.ID {
		t.Fatalf("template lost pinned space metadata: %+v", template)
	}

	destination, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(owner), "另一空间")
	must(t, err)
	projectOnlySpace, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(projectOnly), "项目成员自己的空间")
	must(t, err)
	foreignSpace, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(foreign), "其他租户空间")
	must(t, err)
	// Templates belong to their space: its members see them.
	for _, tc := range []struct {
		actor   store.Principal
		visible bool
	}{
		{owner, true}, {editor, true}, {cloner, true}, {projectOnly, false}, {foreign, false},
	} {
		templates, err := definitionServiceForTest(repo).Templates(ctx, definitionActorForTest(tc.actor))
		must(t, err)
		if slices.Contains(templates, template) != tc.visible {
			t.Fatalf("wrong template visibility for %+v: %+v", tc.actor, templates)
		}
	}
	_, err = definitionServiceForTest(repo).CreateProject(ctx, definitionActorForTest(owner), store.CreateProjectInput{Name: "缺少目标空间", TemplateID: template.ID})
	requireSpaceError(t, err, http.StatusBadRequest, "project_space_required")
	_, err = definitionServiceForTest(repo).CreateProject(ctx, definitionActorForTest(owner), store.CreateProjectInput{Name: "跨空间模板", TemplateID: template.ID, SpaceID: destination.ID})
	requireSpaceError(t, err, http.StatusBadRequest, "space_template_scope_mismatch")
	// Space members create projects in their space from its templates.
	memberProject, err := definitionServiceForTest(repo).CreateProject(ctx, definitionActorForTest(editor), store.CreateProjectInput{Name: "空间成员建项", TemplateID: template.ID, SpaceID: space.ID})
	must(t, err)
	if memberProject.SpaceID != space.ID || memberProject.TemplateID != template.ID {
		t.Fatalf("space member project lost its space or template: %+v", memberProject)
	}
	must(t, definitionServiceForTest(repo).RemoveSpaceMember(ctx, definitionActorForTest(owner), space.ID, editor.MemberID))
	afterRevocation, err := definitionServiceForTest(repo).Templates(ctx, definitionActorForTest(editor))
	must(t, err)
	if slices.Contains(afterRevocation, template) {
		t.Fatalf("space revocation changed the wrong template access: %+v", afterRevocation)
	}
	_, err = definitionServiceForTest(repo).CreateProject(ctx, definitionActorForTest(projectOnly), store.CreateProjectInput{Name: "无来源空间权限", TemplateID: template.ID, SpaceID: projectOnlySpace.ID})
	requireSpaceError(t, err, http.StatusNotFound, "template_not_found")
	_, err = definitionServiceForTest(repo).CreateProject(ctx, definitionActorForTest(foreign), store.CreateProjectInput{Name: "跨租户模板", TemplateID: template.ID, SpaceID: foreignSpace.ID})
	requireSpaceError(t, err, http.StatusNotFound, "template_not_found")

	sourceNow, err := publishDefinitionFixtureToProject(ctx, repo, owner, source.ID, sourceConfig.Revision, second.Revision)
	must(t, err)
	sourceNow.Modules[0].Name = "修改后的来源模块"
	sourceNow.TaskTemplates[0].Name = "修改后的来源任务模板"
	_, err = definitionServiceForTest(repo).PublishConfig(ctx, definitionActorForTest(owner), source.ID, projectContent(sourceNow))
	must(t, err)

	assertProjectTemplateRollback(t, db, repo, owner, space.ID, template.ID)
	clone, err := definitionServiceForTest(repo).CreateProject(ctx, definitionActorForTest(cloner), store.CreateProjectInput{Name: "复制固定版本", TemplateID: template.ID, SpaceID: space.ID})
	must(t, err)
	cloneConfig, err := definitionServiceForTest(repo).Config(ctx, definitionActorForTest(cloner), clone.ID)
	must(t, err)
	if clone.SpaceID != space.ID || cloneConfig.Revision != 1 || len(cloneConfig.Types) != 3 ||
		cloneConfig.Types[0].Name != first.Configuration.Types[0].Name || len(cloneConfig.Modules) != 2 ||
		cloneConfig.Modules[0].Name != "紧急修复" || !cloneConfig.Modules[1].Hidden || cloneConfig.Modules[1].DefaultViewID != "" ||
		!reflect.DeepEqual(cloneConfig.TaskTemplates, sourceConfig.TaskTemplates) {
		t.Fatalf("clone lost source snapshot or followed source's later changes: %+v", cloneConfig)
	}
	views, err := newTestViewsReader(t, db, repo).Views(ctx, cloner, clone.ID)
	must(t, err)
	if len(views) != 1 || views[0].ID == portable.ID || views[0].ID != cloneConfig.Modules[0].DefaultViewID ||
		views[0].StatusID != portable.StatusID || !reflect.DeepEqual(views[0].Columns, &columns) || views[0].Stale || views[0].AssigneeID != "" {
		t.Fatalf("clone lost or copied nonportable views: %+v", views)
	}
	workspace, err := readWorkItemWorkspace(repo, ctx, cloner, clone.ID)
	must(t, err)
	if len(workspace.Records) != 0 || len(workspace.Links) != 0 || len(workspace.Members) != 1 || workspace.Members[0].ID != cloner.MemberID {
		t.Fatalf("clone copied source project data or members: %+v", workspace)
	}
	clonedRecord, err := createRecordForTest(repo, ctx, cloner, clone.ID, store.CreateRecordInput{TypeID: "bug", Title: "新项目中的缺陷", WorkflowID: "hotfix"}, "")
	must(t, err)
	if clonedRecord.WorkflowID != "hotfix" || clonedRecord.Status != "triage" ||
		string(clonedRecord.Values["priority"]) != `"urgent"` || len(clonedRecord.FlowTransitions) != 1 || clonedRecord.FlowTransitions[0].Form == nil ||
		clonedRecord.FlowTransitions[0].Form.Name != "验证表单" || len(clonedRecord.RoleAssignments)+len(clonedRecord.AssigneeIDs) != 0 {
		t.Fatalf("new record did not use the pinned role/workflow definitions: %+v", clonedRecord)
	}
	var createdEvents int
	must(t, db.QueryRowContext(ctx, `SELECT COUNT(*) FROM event_outbox WHERE tenant_id = $1 AND project_id = $2
		AND event_type = 'project.created' AND payload->'data'->>'templateId' = $3 AND (payload->'data'->>'templateRevision')::bigint = $4`,
		owner.TenantID, clone.ID, template.ID, template.Revision).Scan(&createdEvents))
	if createdEvents != 1 {
		t.Fatalf("template creation did not record the template revision it copied: created=%d", createdEvents)
	}
}

func assertProjectTemplateRollback(t *testing.T, db *sql.DB, repo *store.Store, actor store.Principal, spaceID, templateID string) {
	t.Helper()
	ctx := t.Context()
	count := func() int {
		t.Helper()
		var rows int
		must(t, db.QueryRowContext(ctx, `SELECT count(*) FROM event_outbox
			WHERE tenant_id = $1 AND event_type = 'project.created' AND payload->'data'->>'templateId' = $2`, actor.TenantID, templateID).Scan(&rows))
		return rows
	}
	before := count()
	_, err := db.ExecContext(ctx, `ALTER TABLE event_outbox ADD CONSTRAINT reject_managed_template_event
		CHECK (event_type <> 'project.created') NOT VALID`)
	must(t, err)
	_, createErr := definitionServiceForTest(repo).CreateProject(ctx, definitionActorForTest(actor), store.CreateProjectInput{Name: "必须随事件回滚的项目", SpaceID: spaceID, TemplateID: templateID})
	_, err = db.ExecContext(ctx, `ALTER TABLE event_outbox DROP CONSTRAINT reject_managed_template_event`)
	must(t, err)
	if createErr == nil {
		t.Fatal("template instantiated even though its creation event failed")
	}
	var leakedProjects int
	must(t, db.QueryRowContext(ctx, `SELECT count(*) FROM projects WHERE tenant_id = $1 AND space_id = $2 AND name = '必须随事件回滚的项目'`,
		actor.TenantID, spaceID).Scan(&leakedProjects))
	if count() != before || leakedProjects != 0 {
		t.Fatal("failed managed template instantiation left a project or creation event")
	}
}
