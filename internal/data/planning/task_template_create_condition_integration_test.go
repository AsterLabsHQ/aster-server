package planning_test

import (
	"database/sql"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/identityfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func exerciseTaskTemplateCreateConditions(t *testing.T, db *sql.DB, repo *projectfixture.World, admin testworld.Actor) {
	t.Helper()
	ctx := t.Context()
	grouped := testworld.Actor{TenantID: admin.TenantID, MemberID: "zhou"}
	ungrouped := testworld.Actor{TenantID: admin.TenantID, MemberID: "lin"}
	must(t, repo.BootstrapTenantAdmin(ctx, admin.TenantID, admin.MemberID))
	group, err := repo.Identity.CreateTenantPermissionGroup(ctx, testSubject(admin), admin.RequestID, identityfixture.CreateTenantPermissionGroupInput{
		Name: "保密工序权限组", MemberIDs: []string{grouped.MemberID},
	})
	must(t, err)
	space, err := repo.Definition.CreateSpace(ctx, definitionActorForTest(admin), "按资产分类选择工序")
	must(t, err)
	parent := configmodel.ProjectWorkItemType{ID: "asset", Key: "asset", Name: "资产", CreateFormID: "asset-create", FieldBindings: []configmodel.ProjectFieldBinding{
		{FieldID: "category", DefaultValue: json.RawMessage(`"character"`)},
		{FieldID: "clearance", DefaultValue: json.RawMessage(`"restricted"`), ReadGroupIDs: []string{group.ID}},
		{FieldID: "direction", DefaultValue: json.RawMessage(`"special"`)},
		{FieldID: "note"},
	}}
	definition := configmodel.ProjectDefinition{
		Types: []configmodel.ProjectWorkItemType{parent, {ID: "scene", Key: "scene", Name: "场景"}, {ID: "task", Key: "task", Name: "工序", IsTask: true},
			{ID: "hidden-task", Key: "hidden_task", Name: "仅权限组可读工序", IsTask: true, ReadGroupIDs: []string{group.ID}}},
		Fields: []configmodel.ProjectField{
			{ID: "category", Key: "category", Name: "资产分类", Kind: "select", Options: []configmodel.Option{
				{ID: "character", Label: "角色"}, {ID: "prop", Label: "道具"}, {ID: "background", Label: "背景"},
			}},
			{ID: "clearance", Key: "clearance", Name: "保密级别", Kind: "select", Options: []configmodel.Option{
				{ID: "restricted", Label: "保密"}, {ID: "ordinary", Label: "公开"},
			}},
			{ID: "direction", Key: "direction", Name: "方向", Kind: "select", Options: []configmodel.Option{{ID: "special", Label: "特殊"}}},
			{ID: "note", Key: "note", Name: "说明", Kind: "text"},
		},
		Forms: []configmodel.ProjectForm{{ID: "asset-create", Key: "asset_create", Name: "资产录入", TypeID: "asset", Context: "create",
			Fields: []configmodel.ProjectFormField{{FieldID: "note"}}}},
	}
	template, err := repo.Definition.CreateTemplate(ctx, definitionActorForTest(admin), configmodel.CreateTemplateInput{
		SpaceID: space.ID, Name: "资产工序模板", DraftOnly: true,
	})
	must(t, err)
	draft, err := repo.Definition.TemplateDraft(ctx, definitionActorForTest(admin), template.ID)
	must(t, err)
	pack := func(id, title, taskType string, condition *configmodel.TaskTemplateCreateCondition) configmodel.TaskTemplate {
		return configmodel.TaskTemplate{ID: id, Name: title, ParentTypeID: "asset", CreateCondition: condition,
			Items: []configmodel.TaskTemplateItem{{ID: "step", TypeID: taskType, Title: title}}}
	}
	tasks := []configmodel.TaskTemplate{
		pack("prop", "道具制作", "task", &configmodel.TaskTemplateCreateCondition{FieldID: "category", OptionID: "prop", Priority: 40}),
		pack("secret", "保密交付", "task", &configmodel.TaskTemplateCreateCondition{FieldID: "clearance", OptionID: "restricted", Priority: 10}),
		pack("character", "角色制作", "task", &configmodel.TaskTemplateCreateCondition{FieldID: "category", OptionID: "character", Priority: 30}),
		pack("hidden", "权限组角色制作", "hidden-task", &configmodel.TaskTemplateCreateCondition{FieldID: "direction", OptionID: "special", Priority: 20}),
		pack("fallback", "其他制作", "task", nil),
		{ID: "scene-fallback", Name: "受限场景工序", ParentTypeID: "scene", DefaultOnCreate: true,
			Items: []configmodel.TaskTemplateItem{{ID: "step", TypeID: "hidden-task", Title: "制作受限场景"}}},
	}
	tasks[4].DefaultOnCreate = true
	draft, err = repo.Definition.SaveTemplateDraft(ctx, definitionActorForTest(admin), template.ID, configmodel.SaveProjectTemplateDraftInput{
		Name: draft.Name, DraftRevision: draft.DraftRevision, Definition: &definition, TaskTemplates: &tasks,
	})
	must(t, err)
	release, err := repo.Definition.PublishTemplateDraft(ctx, definitionActorForTest(admin), template.ID, configmodel.PublishProjectTemplateDraftInput{DraftRevision: draft.DraftRevision})
	must(t, err)
	project, err := repo.Definition.CreateProject(ctx, definitionActorForTest(admin), configmodel.CreateProjectInput{
		Name: "分类工序验收", SpaceID: space.ID, TemplateID: template.ID, TemplateRevision: release.Revision,
	})
	must(t, err)
	for _, member := range []testworld.Actor{grouped, ungrouped} {
		_, err := repo.Definition.SetProjectMember(ctx, definitionActorForTest(admin), project.ID, member.MemberID, "editor")
		must(t, err)
	}
	scopes := []string{"work_items:read", "work_items:write"}
	credential := installLinkTestApplication(t, repo, admin, project, "资产创建应用", "editor", scopes)
	app := issueEventTestPrincipal(t, repo, credential, scopes)
	assertSelectorProjection := func(actor testworld.Actor, allowed bool) {
		t.Helper()
		catalog, err := repo.Planning.TaskTemplateCatalog(ctx, planningActor(actor), project.ID)
		must(t, err)
		var public, protected *configmodel.TaskTemplate
		for i := range catalog.Items {
			entry := &catalog.Items[i]
			switch entry.ID {
			case "secret":
				protected = entry
			case "character":
				public = entry
			}
		}
		if public == nil || public.CreateCondition == nil || protected == nil || (protected.CreateCondition != nil) != allowed {
			t.Fatalf("wrong readable selector metadata: %+v", catalog.Items)
		}
		form, err := repo.WorkItems.CreateRecordForm(ctx, workItemActor(actor), project.ID, "asset")
		must(t, err)
		if len(form.Fields) != 1 || form.Fields[0].ID != "note" || string(form.ConditionValues["category"]) != `"character"` ||
			(form.ConditionValues["clearance"] != nil) != allowed || (form.ConditionValues["direction"] != nil) != allowed {
			t.Fatalf("selector defaults were not projected authoritatively for custom create form: %+v", form)
		}
	}
	assertSelectorProjection(grouped, true)
	assertSelectorProjection(ungrouped, false)
	assertSelectorProjection(app, false)
	create := func(actor testworld.Actor, title, templateID string, values map[string]json.RawMessage, key string) workitemmodel.Record {
		t.Helper()
		record, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(actor), project.ID, workitemmodel.CreateWorkItemInput{
			TypeID: "asset", Title: title, Values: values, TaskTemplate: &workitemmodel.CreateRecordTaskTemplateInput{ExpectedTemplateID: &templateID},
		}, key)
		must(t, err)
		requireCreatedTaskPack(t, record, templateID, 1)
		return record
	}
	secret := create(grouped, "按授权默认生成", "secret", nil, "secret-conditioned")
	create(grouped, "清空默认保密级别", "hidden", map[string]json.RawMessage{"clearance": json.RawMessage(`null`)}, "")
	create(ungrouped, "采用可见的默认规则", "character", nil, "")
	create(app, "应用创建角色", "character", nil, "")
	create(ungrouped, "道具使用专属工序", "prop", map[string]json.RawMessage{"category": json.RawMessage(`"prop"`)}, "")
	create(ungrouped, "背景使用兜底工序", "fallback", map[string]json.RawMessage{"category": json.RawMessage(`"background"`)}, "")
	manual := workitemmodel.CreateWorkItemInput{TypeID: "asset", Title: "手动覆盖条件", TaskTemplate: &workitemmodel.CreateRecordTaskTemplateInput{ID: "prop"}}
	record, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(ungrouped), project.ID, manual, "")
	must(t, err)
	requireCreatedTaskPack(t, record, "prop", 1)
	manual.Title, manual.TaskTemplate = "明确跳过全部工序", &workitemmodel.CreateRecordTaskTemplateInput{Skip: true}
	record, err = repo.WorkItems.CreateWorkItem(ctx, workItemActor(grouped), project.ID, manual, "")
	must(t, err)
	if record.TaskTemplateApplication != nil {
		t.Fatal("skip unexpectedly applied a task template")
	}
	empty := ""
	record, err = repo.WorkItems.CreateWorkItem(ctx, workItemActor(grouped), project.ID, workitemmodel.CreateWorkItemInput{
		TypeID: "task", Title: "预期无自动工序", TaskTemplate: &workitemmodel.CreateRecordTaskTemplateInput{ExpectedTemplateID: &empty},
	}, "expect-no-pack")
	must(t, err)
	if record.TaskTemplateApplication != nil {
		t.Fatal("empty expectation unexpectedly applied a task template")
	}
	hiddenFallback := workitemmodel.CreateWorkItemInput{TypeID: "scene", Title: "跳过不可见的默认工序"}
	_, err = repo.WorkItems.CreateWorkItem(ctx, workItemActor(ungrouped), project.ID, hiddenFallback, "")
	requireDomainError(t, err, http.StatusNotFound, "task_template_not_found")
	hiddenFallback.TaskTemplate = &workitemmodel.CreateRecordTaskTemplateInput{ExpectedTemplateID: &empty}
	withoutPack, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(ungrouped), project.ID, hiddenFallback, "")
	must(t, err)
	if withoutPack.TaskTemplateApplication != nil {
		t.Fatal("empty expectation applied a hidden fallback")
	}
	hiddenFallback.TaskTemplate.AnchorDate = "2026-11-26"
	_, err = repo.WorkItems.CreateWorkItem(ctx, workItemActor(ungrouped), project.ID, hiddenFallback, "")
	requireDomainError(t, err, http.StatusNotFound, "task_template_not_found")
	sceneFallbackID := "scene-fallback"
	hiddenFallback.TaskTemplate = &workitemmodel.CreateRecordTaskTemplateInput{ExpectedTemplateID: &sceneFallbackID}
	visibleFallback, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(grouped), project.ID, hiddenFallback, "")
	must(t, err)
	requireCreatedTaskPack(t, visibleFallback, sceneFallbackID, 1)
	_, err = repo.Identity.UpdateTenantPermissionGroup(ctx, testSubject(admin), admin.RequestID, group.ID, identityfixture.UpdateTenantPermissionGroupInput{
		Name: group.Name, Revision: group.Revision, Active: false, MemberIDs: []string{grouped.MemberID},
	})
	must(t, err)
	assertSelectorProjection(grouped, false)
	expected := "secret"
	request := workitemmodel.CreateWorkItemInput{TypeID: "asset", Title: "按授权默认生成", TaskTemplate: &workitemmodel.CreateRecordTaskTemplateInput{ExpectedTemplateID: &expected}}
	replayed, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(grouped), project.ID, request, "secret-conditioned")
	must(t, err)
	if replayed.ID != secret.ID || replayed.TaskTemplateApplication != nil || replayed.Values["clearance"] != nil {
		t.Fatalf("conditional receipt leaked after revoke: %+v", replayed)
	}
	counts := func() [4]int {
		t.Helper()
		var counts [4]int
		must(t, db.QueryRowContext(ctx, `SELECT
			(SELECT count(*) FROM records WHERE tenant_id = $1 AND project_id = $2),
			(SELECT count(*) FROM task_template_applications WHERE tenant_id = $1 AND project_id = $2),
			(SELECT count(*) FROM audit_events WHERE tenant_id = $1 AND project_id = $2),
			(SELECT count(*) FROM event_outbox WHERE tenant_id = $1 AND project_id = $2)`, admin.TenantID, project.ID).
			Scan(&counts[0], &counts[1], &counts[2], &counts[3]))
		return counts
	}
	before := counts()
	_, err = repo.WorkItems.CreateWorkItem(ctx, workItemActor(grouped), project.ID, hiddenFallback, "stale-hidden-fallback")
	requireDomainError(t, err, http.StatusConflict, "stale_task_template_selection")
	request.Title = "过期预览不能提交"
	_, err = repo.WorkItems.CreateWorkItem(ctx, workItemActor(grouped), project.ID, request, "stale-selector")
	requireDomainError(t, err, http.StatusConflict, "stale_task_template_selection")
	if after := counts(); before != after {
		t.Fatalf("stale selection committed records, applications, audits or events: %v -> %v", before, after)
	}
}
