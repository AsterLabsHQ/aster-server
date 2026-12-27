package definition_test

import (
	"database/sql"
	"encoding/json"
	"net/http"
	"reflect"
	"slices"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func exerciseSpaceProjectTemplates(t *testing.T, db *sql.DB, repo *projectfixture.World, owner, editor, cloner, projectOnly, foreign testworld.Actor) {
	t.Helper()
	ctx := t.Context()
	space, err := repo.Definition.CreateSpace(ctx, definitionActorForTest(owner), "发布模板测试空间")
	must(t, err)
	input := projectfixture.SampleDefinition()
	input.Revision = 1
	input.Types = append(input.Types, configmodel.ProjectWorkItemType{ID: "task", Key: "task", Name: "任务", IsTask: true})
	input.Workflows[1].InitialStatusID = "triage"
	input.Workflows[1].Statuses[0].ID = "triage"
	input.Workflows[1].Transitions[0].From = "triage"
	first := publishDefinitionTemplate(t, repo, owner, space.ID, input)
	source, err := repo.Definition.CreateProject(ctx, definitionActorForTest(owner), configmodel.CreateProjectInput{Name: "模板来源", SpaceID: space.ID, TemplateID: first.ID, TemplateRevision: first.Revision})
	must(t, err)
	_, err = repo.Definition.SetSpaceMember(ctx, definitionActorForTest(owner), space.ID, editor.MemberID, "member")
	must(t, err)
	_, err = repo.Definition.SetSpaceMember(ctx, definitionActorForTest(owner), space.ID, cloner.MemberID, "admin")
	must(t, err)
	_, err = repo.Definition.SetProjectMember(ctx, definitionActorForTest(owner), source.ID, editor.MemberID, "admin")
	must(t, err)
	_, err = repo.Definition.SetProjectMember(ctx, definitionActorForTest(owner), source.ID, projectOnly.MemberID, "editor")
	must(t, err)
	ownerPreview, err := repo.Definition.PreviewProjectTemplateCapture(ctx, definitionActorForTest(owner), source.ID)
	must(t, err)
	_, err = repo.Definition.CreateTemplate(ctx, definitionActorForTest(editor), configmodel.CreateTemplateInput{ProjectID: source.ID, Name: "仅项目管理员", CapturePreviewHash: ownerPreview.PreviewHash})
	requireDomainError(t, err, http.StatusForbidden, "space_admin_required")
	_, err = repo.Definition.CreateTemplate(ctx, definitionActorForTest(cloner), configmodel.CreateTemplateInput{ProjectID: source.ID, Name: "仅空间管理员", CapturePreviewHash: ownerPreview.PreviewHash})
	requireDomainError(t, err, http.StatusNotFound, "project_not_found")
	_, err = repo.Definition.CreateTemplate(ctx, definitionActorForTest(projectOnly), configmodel.CreateTemplateInput{ProjectID: source.ID, Name: "项目编辑员", CapturePreviewHash: ownerPreview.PreviewHash})
	requireDomainError(t, err, http.StatusForbidden, "project_admin_required")
	_, err = repo.Definition.SetProjectMember(ctx, definitionActorForTest(owner), source.ID, projectOnly.MemberID, "admin")
	must(t, err)
	_, err = repo.Definition.CreateTemplate(ctx, definitionActorForTest(projectOnly), configmodel.CreateTemplateInput{ProjectID: source.ID, Name: "无空间成员权限", CapturePreviewHash: ownerPreview.PreviewHash})
	requireDomainError(t, err, http.StatusNotFound, "space_not_found")

	columns := []string{"evidence", "__status"}
	portable, err := repo.Views.CreateView(ctx, viewActor(owner), source.ID, configmodel.ViewInput{Name: "紧急修复待分诊", TypeID: "bug", StatusID: "triage", Columns: &columns,
		Mode: "board", Visibility: "shared"})
	must(t, err)
	assignedView, err := repo.Views.CreateView(ctx, viewActor(owner), source.ID, configmodel.ViewInput{Name: "来源专属执行人", TypeID: "bug", AssigneeID: editor.MemberID,
		Mode: "list", Visibility: "shared"})
	must(t, err)
	_, err = repo.Views.CreateView(ctx, viewActor(owner), source.ID, configmodel.ViewInput{Name: "个人工作", Visibility: "private", Mode: "list"})
	must(t, err)
	sourceConfig, err := repo.Definition.Config(ctx, definitionActorForTest(owner), source.ID)
	must(t, err)
	sourceConfig.Modules = []configmodel.Module{
		{ID: "hotfix-board", TypeID: "bug", Name: "紧急修复", Icon: "board", DefaultViewID: portable.ID},
		{ID: "assigned", TypeID: "bug", Name: "处理组", Hidden: true, DefaultViewID: assignedView.ID},
	}
	sourceConfig.TaskTemplates = []configmodel.TaskTemplate{{ID: "triage-pack", Name: "问题复核", ParentTypeID: "bug", Items: []configmodel.TaskTemplateItem{
		{ID: "inspect", Title: "核对", TypeID: "task"}, {ID: "report", Title: "反馈", TypeID: "task", DependsOn: []string{"inspect"}},
	}}}
	sourceConfig, err = repo.Definition.PublishConfig(ctx, definitionActorForTest(owner), source.ID, projectContent(sourceConfig))
	must(t, err)
	bug, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(owner), source.ID, workitemmodel.CreateWorkItemInput{TypeID: "bug", Title: "不可复制的项目数据", WorkflowID: "hotfix",
		AssigneeIDs: []string{editor.MemberID}, RoleAssignments: map[string][]string{"qa": {editor.MemberID}}}, "")
	must(t, err)
	requirement, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(owner), source.ID, workitemmodel.CreateWorkItemInput{TypeID: "requirement", Title: "已关联的来源记录",
		Values: map[string]json.RawMessage{"priority": json.RawMessage(`"urgent"`)}}, "")
	must(t, err)
	_, err = repo.WorkItems.CreateLink(ctx, workItemActor(owner), source.ID, workitemmodel.CreateLinkInput{RelationID: "issue_requirement", SourceID: bug.ID, TargetID: requirement.ID})
	must(t, err)

	sourceRelease, err := repo.Definition.TemplateRelease(ctx, definitionActorForTest(owner), first.ID, first.Revision)
	must(t, err)
	draft := *sourceRelease.Definition
	draft.Types[0].Name = "新版缺陷"
	draft.Types[0].FieldBindings[0].DefaultValue = json.RawMessage(`"normal"`)
	draft.Forms[0].Name = "新版验证表单"
	savedDefinition, err := saveTemplateFixture(ctx, repo, definitionActorForTest(owner), first.ID, draft)
	must(t, err)
	second, err := repo.Definition.PublishTemplateDraft(ctx, definitionActorForTest(owner), first.ID, configmodel.PublishProjectTemplateDraftInput{
		DraftRevision: savedDefinition.DraftRevision,
	})
	must(t, err)
	template, err := projectfixture.CaptureTemplate(ctx, repo.Definition, definitionActorForTest(owner), configmodel.CreateTemplateInput{ProjectID: source.ID, Name: "空间模板", Description: "使用首个发布版本"})
	must(t, err)
	if template.SpaceID != space.ID {
		t.Fatalf("template lost pinned space metadata: %+v", template)
	}

	destination, err := repo.Definition.CreateSpace(ctx, definitionActorForTest(owner), "另一空间")
	must(t, err)
	projectOnlySpace, err := repo.Definition.CreateSpace(ctx, definitionActorForTest(projectOnly), "项目成员自己的空间")
	must(t, err)
	foreignSpace, err := repo.Definition.CreateSpace(ctx, definitionActorForTest(foreign), "其他租户空间")
	must(t, err)
	// Templates belong to their space: its members see them.
	for _, tc := range []struct {
		actor   testworld.Actor
		visible bool
	}{
		{owner, true}, {editor, true}, {cloner, true}, {projectOnly, false}, {foreign, false},
	} {
		templates, err := repo.Definition.Templates(ctx, definitionActorForTest(tc.actor))
		must(t, err)
		if slices.Contains(templates, template) != tc.visible {
			t.Fatalf("wrong template visibility for %+v: %+v", tc.actor, templates)
		}
	}
	_, err = repo.Definition.CreateProject(ctx, definitionActorForTest(owner), configmodel.CreateProjectInput{Name: "缺少目标空间", TemplateID: template.ID})
	requireDomainError(t, err, http.StatusBadRequest, "project_space_required")
	_, err = repo.Definition.CreateProject(ctx, definitionActorForTest(owner), configmodel.CreateProjectInput{Name: "跨空间模板", TemplateID: template.ID, SpaceID: destination.ID})
	requireDomainError(t, err, http.StatusBadRequest, "space_template_scope_mismatch")
	// Space members create projects in their space from its templates.
	memberProject, err := repo.Definition.CreateProject(ctx, definitionActorForTest(editor), configmodel.CreateProjectInput{Name: "空间成员建项", TemplateID: template.ID, SpaceID: space.ID})
	must(t, err)
	if memberProject.SpaceID != space.ID || memberProject.TemplateID != template.ID {
		t.Fatalf("space member project lost its space or template: %+v", memberProject)
	}
	must(t, repo.Definition.RemoveSpaceMember(ctx, definitionActorForTest(owner), space.ID, editor.MemberID))
	afterRevocation, err := repo.Definition.Templates(ctx, definitionActorForTest(editor))
	must(t, err)
	if slices.Contains(afterRevocation, template) {
		t.Fatalf("space revocation changed the wrong template access: %+v", afterRevocation)
	}
	_, err = repo.Definition.CreateProject(ctx, definitionActorForTest(projectOnly), configmodel.CreateProjectInput{Name: "无来源空间权限", TemplateID: template.ID, SpaceID: projectOnlySpace.ID})
	requireDomainError(t, err, http.StatusNotFound, "template_not_found")
	_, err = repo.Definition.CreateProject(ctx, definitionActorForTest(foreign), configmodel.CreateProjectInput{Name: "跨租户模板", TemplateID: template.ID, SpaceID: foreignSpace.ID})
	requireDomainError(t, err, http.StatusNotFound, "template_not_found")

	sourceNow, err := adoptDefinitionFixture(ctx, repo, owner, source.ID, sourceConfig.Revision, *second.Definition)
	must(t, err)
	sourceNow.Modules[0].Name = "修改后的来源模块"
	sourceNow.TaskTemplates[0].Name = "修改后的来源任务模板"
	_, err = repo.Definition.PublishConfig(ctx, definitionActorForTest(owner), source.ID, projectContent(sourceNow))
	must(t, err)

	assertProjectTemplateRollback(t, db, repo, owner, space.ID, template.ID)
	clone, err := repo.Definition.CreateProject(ctx, definitionActorForTest(cloner), configmodel.CreateProjectInput{Name: "复制固定版本", TemplateID: template.ID, SpaceID: space.ID})
	must(t, err)
	cloneConfig, err := repo.Definition.Config(ctx, definitionActorForTest(cloner), clone.ID)
	must(t, err)
	if clone.SpaceID != space.ID || cloneConfig.Revision != 1 || len(cloneConfig.Types) != 3 ||
		cloneConfig.Types[0].Name != first.Configuration.Types[0].Name || len(cloneConfig.Modules) != 2 ||
		cloneConfig.Modules[0].Name != "紧急修复" || !cloneConfig.Modules[1].Hidden || cloneConfig.Modules[1].DefaultViewID != "" ||
		!reflect.DeepEqual(cloneConfig.TaskTemplates, sourceConfig.TaskTemplates) {
		t.Fatalf("clone lost source snapshot or followed source's later changes: %+v", cloneConfig)
	}
	views, err := repo.ViewsRead.Views(ctx, testSubject(cloner), clone.ID)
	must(t, err)
	if len(views) != 1 || views[0].ID == portable.ID || views[0].ID != cloneConfig.Modules[0].DefaultViewID ||
		views[0].StatusID != portable.StatusID || !reflect.DeepEqual(views[0].Columns, &columns) || views[0].Stale || views[0].AssigneeID != "" {
		t.Fatalf("clone lost or copied nonportable views: %+v", views)
	}
	projectRecords, err := repo.ProjectRecords(ctx, workItemActor(cloner), clone.ID)
	must(t, err)
	projectMembers, err := repo.Definition.ProjectMembers(ctx, definitionActorForTest(cloner), clone.ID)
	must(t, err)
	if len(projectRecords) != 0 || len(projectMembers) != 1 || projectMembers[0].ID != cloner.MemberID {
		t.Fatalf("clone copied source project data or members: records=%+v members=%+v", projectRecords, projectMembers)
	}
	clonedRecord, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(cloner), clone.ID, workitemmodel.CreateWorkItemInput{TypeID: "bug", Title: "新项目中的缺陷", WorkflowID: "hotfix"}, "")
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

func assertProjectTemplateRollback(t *testing.T, db *sql.DB, repo *projectfixture.World, actor testworld.Actor, spaceID, templateID string) {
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
	_, createErr := repo.Definition.CreateProject(ctx, definitionActorForTest(actor), configmodel.CreateProjectInput{Name: "必须随事件回滚的项目", SpaceID: spaceID, TemplateID: templateID})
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
