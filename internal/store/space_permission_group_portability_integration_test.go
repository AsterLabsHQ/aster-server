package store_test

import (
	"net/http"
	"slices"
	"testing"

	"ones.local/backend/internal/store"
)

func TestSpaceGroupReferencePortabilityOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := store.New(db)
	actor := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	must(t, repo.GrantTenantAdmin(ctx, actor.TenantID, actor.MemberID))
	source, err := repo.CreateSpace(ctx, actor, "权限组来源空间")
	must(t, err)
	target, err := repo.CreateSpace(ctx, actor, "权限组目标空间")
	must(t, err)
	createLocal := func(spaceID, name string) store.TenantPermissionGroup {
		t.Helper()
		group, err := repo.CreateSpaceUserGroup(ctx, actor, spaceID, store.CreateTenantPermissionGroupInput{Name: name, MemberIDs: []string{actor.MemberID}})
		must(t, err)
		return group
	}
	sourceGroup := createLocal(source.ID, "来源自定义组")
	targetGroup := createLocal(target.ID, "目标自定义组")
	global, err := repo.CreateTenantPermissionGroup(ctx, actor, store.CreateTenantPermissionGroupInput{Name: "可映射租户组"})
	must(t, err)

	definition := sampleSpaceConfiguration()
	definition.Revision = 1
	definition.Types[0].ReadGroupIDs = []string{sourceGroup.ID}
	definition.Types[0].FieldBindings[1].WriteGroupIDs = []string{sourceGroup.ID}
	definition.Types[0].ActionPolicy = &store.WorkItemActionPolicy{Create: &store.WorkItemActionRule{GroupIDs: []string{sourceGroup.ID}}}
	release := publishAccessPolicyRelease(t, repo, actor, source.ID, definition)
	input := store.CreateProjectInput{Name: "来源空间项目", SpaceID: source.ID, SpaceReleaseRevision: release.Revision}
	preview, err := repo.PreviewProjectCreation(ctx, actor, input)
	must(t, err)
	if !preview.CanCreate || !slices.ContainsFunc(preview.Dependencies.PermissionGroups, func(group store.TenantPermissionGroupSummary) bool {
		return group.ID == sourceGroup.ID && group.SpaceID == source.ID
	}) {
		t.Fatalf("own local group rejected during creation preview: %+v", preview)
	}
	project, err := repo.CreateProject(ctx, actor, input)
	must(t, err)
	input.GroupMappings = map[string]string{sourceGroup.ID: targetGroup.ID}
	preview, err = repo.PreviewProjectCreation(ctx, actor, input)
	must(t, err)
	if preview.CanCreate || len(preview.Dependencies.PermissionGroupBindings) != 1 ||
		preview.Dependencies.PermissionGroupBindings[0].TargetAvailable || preview.Dependencies.PermissionGroupBindings[0].TargetName != "" {
		t.Fatalf("foreign local group was accepted or disclosed: %+v", preview)
	}

	cfg, err := repo.Config(ctx, actor, project.ID)
	must(t, err)
	cfg.Modules = []store.Module{{ID: "bug-module", TypeID: "bug", Name: "私有缺陷", VisibleGroupIDs: []string{targetGroup.ID}}}
	_, err = repo.PublishConfig(ctx, actor, project.ID, cfg)
	requireDomainError(t, err, http.StatusBadRequest, "invalid_module_visibility")
	cfg.Modules[0].VisibleGroupIDs = []string{sourceGroup.ID}
	_, err = repo.PublishConfig(ctx, actor, project.ID, cfg)
	must(t, err)
	template, err := repo.CreateTemplate(ctx, actor, store.CreateTemplateInput{Name: "来源空间模板", ProjectID: project.ID})
	must(t, err)

	copyInput := store.TemplateSpaceCopyInput{Name: "使用租户映射的新空间"}
	copyPreview, err := repo.PreviewTemplateSpaceCopy(ctx, actor, template.ID, template.Revision, copyInput)
	must(t, err)
	if len(copyPreview.PermissionGroups) != 1 || !copyPreview.PermissionGroups[0].MappingRequired ||
		copyPreview.PermissionGroups[0].SourceGroupID != sourceGroup.ID || copyPreview.PermissionGroups[0].TargetGroupID != "" {
		t.Fatalf("pending local remap was not discoverable: %+v", copyPreview.PermissionGroups)
	}
	_, err = repo.CopyTemplateToSpace(ctx, actor, template.ID, template.Revision, copyInput, "")
	requireDomainError(t, err, http.StatusBadRequest, "invalid_template_group_mapping")
	copyInput.GroupMappings = map[string]string{sourceGroup.ID: sourceGroup.ID}
	_, err = repo.PreviewTemplateSpaceCopy(ctx, actor, template.ID, template.Revision, copyInput)
	requireDomainError(t, err, http.StatusBadRequest, "invalid_template_group_mapping")
	copyInput.GroupMappings[sourceGroup.ID] = global.ID
	copied, err := repo.CopyTemplateToSpace(ctx, actor, template.ID, template.Revision, copyInput, "")
	must(t, err)
	copiedRelease, err := repo.SpaceRelease(ctx, actor, copied.Space.ID, copied.Template.SpaceReleaseRevision)
	must(t, err)
	kind := copiedRelease.Configuration.Types[0]
	if !slices.Equal(kind.ReadGroupIDs, []string{global.ID}) ||
		!slices.Equal(kind.FieldBindings[1].WriteGroupIDs, []string{global.ID}) ||
		!slices.Equal(kind.ActionPolicy.Create.GroupIDs, []string{global.ID}) {
		t.Fatalf("copy did not rewrite all local group references: %+v", kind)
	}

	_, err = repo.CopySpaceFromRelease(ctx, actor, store.CopySpaceFromReleaseInput{
		Name: "不得直接复制的配置", SourceSpaceID: source.ID, SourceReleaseRevision: release.Revision,
	}, "")
	requireDomainError(t, err, http.StatusBadRequest, "space_copy_requires_group_mapping")
	imported, err := repo.PreviewSpaceTemplateImport(ctx, actor, target.ID, store.SpaceTemplateImportInput{
		SourceTemplateID: template.ID, SourceTemplateRevision: template.Revision, ExpectedDraftRevision: 1,
		Selections: []store.SpaceDefinitionRef{{Kind: "type", ID: "bug"}},
	})
	must(t, err)
	if imported.CanImport || imported.ValidationIssue == nil || imported.ValidationIssue.Code != "invalid_work_item_action_policy" {
		t.Fatalf("cross-space component import copied a source group: %+v", imported)
	}

	draft, err := repo.SaveSpaceDraft(ctx, actor, target.ID, definition)
	must(t, err)
	_, err = repo.PublishSpaceDraft(ctx, actor, target.ID, draft.Revision)
	requireDomainError(t, err, http.StatusBadRequest, "invalid_work_item_action_policy")
}
