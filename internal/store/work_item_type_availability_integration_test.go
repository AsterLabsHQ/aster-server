package store_test

import (
	"net/http"
	"testing"

	"ones.local/backend/internal/store"
)

func TestIndependentTemplateTypeAvailabilityUpgradeOnPostgres(t *testing.T) {
	ctx := t.Context()
	repo := store.New(openProjectModelTestDB(t, ctx))
	owner := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	editor := store.Principal{TenantID: owner.TenantID, MemberID: "chen"}
	space, err := repo.CreateSpace(ctx, owner, "独立模板类型启停")
	must(t, err)
	identity, err := repo.CreateTemplate(ctx, owner, store.CreateTemplateInput{
		Name: "客户服务模板", SpaceID: space.ID, DraftOnly: true, IndependentDefinitions: true,
	})
	must(t, err)
	draft, err := repo.TemplateDraft(ctx, owner, identity.ID)
	must(t, err)
	definitions := draft.SpaceConfiguration
	definitions.Types = []store.SpaceType{{ID: "ticket", Key: "ticket", Name: "支持请求"}}
	modules := []store.Module{{ID: "tickets", TypeID: "ticket", Name: "支持请求"}}
	publish := func(revision int64) store.ProjectTemplateRelease {
		t.Helper()
		saved, err := repo.SaveTemplateDraft(ctx, owner, identity.ID, store.SaveProjectTemplateDraftInput{
			DraftRevision: revision, Name: identity.Name, SpaceConfiguration: definitions, Modules: &modules,
		})
		must(t, err)
		release, err := repo.PublishTemplateDraft(ctx, owner, identity.ID, saved.DraftRevision)
		must(t, err)
		return release
	}
	active := publish(draft.DraftRevision)
	project, err := repo.CreateProject(ctx, owner, store.CreateProjectInput{
		Name: "客服协作", SpaceID: space.ID, TemplateID: identity.ID, TemplateRevision: active.Revision,
	})
	must(t, err)
	_, err = repo.SetProjectMember(ctx, owner, project.ID, editor.MemberID, "editor")
	must(t, err)
	config, err := repo.Config(ctx, owner, project.ID)
	must(t, err)
	input := store.CreateRecordInput{TypeID: "ticket", Title: "此前已提交的请求"}
	record, err := repo.CreateRecord(ctx, editor, project.ID, input, "")
	must(t, err)

	definitions.Types[0].Disabled = true
	modules[0].Name = "新版请求模块"
	disabled := publish(active.DraftRevision)
	sibling, err := repo.CreateProject(ctx, owner, store.CreateProjectInput{
		Name: "从停用版本建项", SpaceID: space.ID, TemplateID: identity.ID, TemplateRevision: disabled.Revision,
	})
	must(t, err)
	_, err = repo.CreateRecord(ctx, owner, sibling.ID, input, "")
	requireDomainError(t, err, http.StatusConflict, "work_item_type_disabled")

	upgrade := func(revision int64, sections ...string) store.ProjectConfig {
		t.Helper()
		request := store.ProjectTemplateUpgradeInput{TemplateRevision: revision, ExpectedRevision: config.Revision, Sections: sections}
		plan, err := repo.PreviewProjectTemplateUpgrade(ctx, owner, project.ID, request)
		must(t, err)
		requireTemplateUpgradeReady(t, plan)
		result, err := repo.ApplyProjectTemplateUpgrade(ctx, owner, project.ID, request, plan.PreviewHash)
		must(t, err)
		return result
	}
	config = upgrade(disabled.Revision, "modules")
	_, err = repo.CreateRecordForm(ctx, editor, project.ID, input.TypeID)
	must(t, err)
	config = upgrade(disabled.Revision, "spaceConfiguration")
	permissions, err := repo.PreviewProjectPermissions(ctx, owner, project.ID, store.ProjectPermissionPreviewInput{
		MemberID: editor.MemberID, TypeID: input.TypeID, RecordID: record.ID,
	})
	must(t, err)
	if permissions.Create.Allowed || permissions.Create.Reason != "work_item_type_disabled" || !permissions.Record.Update.Allowed ||
		len(permissions.Modules) != 1 || permissions.Modules[0].Visible || permissions.Modules[0].Reason != "work_item_type_disabled" {
		t.Fatalf("unexpected permission and module decisions: %+v", permissions)
	}
	workspace, err := repo.Workspace(ctx, editor, project.ID)
	must(t, err)
	if len(workspace.Modules) != 0 || len(workspace.Records) != 1 || !workspace.Types[0].Disabled {
		t.Fatalf("unexpected disabled workspace: %+v", workspace)
	}

	config.Types[0].Disabled = false // Older project settings clients omit the property.
	config.Modules[0].Name = "本地请求模块"
	config, err = repo.PublishConfig(ctx, owner, project.ID, config)
	must(t, err)
	if !config.Types[0].Disabled {
		t.Fatal("project-side configuration bypassed the template's published availability")
	}

	definitions.Types[0].Disabled = false
	activeAgain := publish(disabled.DraftRevision)
	config = upgrade(activeAgain.Revision, "spaceConfiguration")
	_, err = repo.CreateRecord(ctx, editor, project.ID, input, "")
	must(t, err)
	workspace, err = repo.Workspace(ctx, editor, project.ID)
	must(t, err)
	if len(workspace.Modules) != 1 || workspace.Modules[0].Name != "本地请求模块" || config.Types[0].Disabled {
		t.Fatalf("re-enable did not restore the project module: %+v", workspace.Modules)
	}
}

func TestProjectConfiguredTypeAvailabilityImportOnPostgres(t *testing.T) {
	ctx := t.Context()
	repo := store.New(openProjectModelTestDB(t, ctx))
	owner := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	space, err := repo.CreateSpace(ctx, owner, "导入旧项目配置")
	must(t, err)
	project, err := repo.CreateProject(ctx, owner, store.CreateProjectInput{Name: "旧项目", SpaceID: space.ID})
	must(t, err)
	config, err := repo.Config(ctx, owner, project.ID)
	must(t, err)
	config.Types = []store.Type{{ID: "task", Key: "task", Name: "项目任务", Disabled: true}}
	config, err = repo.PublishConfig(ctx, owner, project.ID, config)
	must(t, err)
	config.Types[0].Disabled = false
	config.Types[0].Name = "旧客户端改名"
	config.TypeAvailabilitySpecified = map[int]bool{}
	config, err = repo.PublishConfig(ctx, owner, project.ID, config)
	must(t, err)
	if !config.Types[0].Disabled || config.Types[0].Name != "旧客户端改名" || config.TypeAvailabilitySpecified != nil {
		t.Fatalf("omitting the field changed availability or lost the edit: %+v", config)
	}
	record := store.CreateRecordInput{TypeID: "task", Title: "尝试创建"}
	_, err = repo.CreateRecord(ctx, owner, project.ID, record, "")
	requireDomainError(t, err, http.StatusConflict, "work_item_type_disabled")
	draft, err := repo.SpaceDraft(ctx, owner, space.ID)
	must(t, err)
	imported, err := repo.ImportProjectSpaceDraft(ctx, owner, space.ID, project.ID, draft.Revision)
	must(t, err)
	if len(imported.Types) != 1 || !imported.Types[0].Disabled {
		t.Fatalf("space import lost the legacy project's availability: %+v", imported.Types)
	}
	config.Types[0].Disabled = false
	config.TypeAvailabilitySpecified = map[int]bool{0: true}
	config, err = repo.PublishConfig(ctx, owner, project.ID, config)
	must(t, err)
	if config.Types[0].Disabled {
		t.Fatalf("explicit false did not re-enable the legacy type: %+v", config.Types[0])
	}
	_, err = repo.CreateRecord(ctx, owner, project.ID, record, "")
	must(t, err)
}
