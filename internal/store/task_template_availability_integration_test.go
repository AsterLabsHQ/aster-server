package store_test

import (
	"encoding/json"
	"slices"
	"testing"

	"ones.local/backend/internal/store"
)

func exerciseTaskTemplateAvailability(t *testing.T, repo *store.Store, admin store.Principal) {
	t.Helper()
	ctx := t.Context()
	grouped := store.Principal{TenantID: admin.TenantID, MemberID: "zhou"}
	ungrouped := store.Principal{TenantID: admin.TenantID, MemberID: "lin"}
	must(t, identityServiceForTest(repo).GrantTenantAdmin(ctx, admin.TenantID, admin.MemberID))
	group, err := identityServiceForTest(repo).CreateTenantPermissionGroup(ctx, identitySubjectForTest(admin), admin.RequestID, store.CreateTenantPermissionGroupInput{
		Name: "任务模板证据组", MemberIDs: []string{grouped.MemberID},
	})
	must(t, err)
	space, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(admin), "任务模板必填权限")
	must(t, err)
	protected := store.ProjectFieldBinding{FieldID: "proof", ReadGroupIDs: []string{group.ID}, WriteGroupIDs: []string{group.ID}}
	mandatory := protected
	mandatory.Required = true
	release := publishDefinitionFixture(t, repo, admin, space.ID, store.ProjectDefinition{
		Revision: 1,
		Types: []store.ProjectWorkItemType{
			{ID: "parent", Key: "parent", Name: "父工作项"},
			{ID: "required-child", Key: "required-child", Name: "必填证据子任务", IsTask: true, FieldBindings: []store.ProjectFieldBinding{mandatory}},
			{ID: "optional-child", Key: "optional-child", Name: "选填证据子任务", IsTask: true, FieldBindings: []store.ProjectFieldBinding{protected}},
		},
		Fields: []store.ProjectField{{ID: "proof", Key: "proof", Name: "受限证据", Kind: "text"}},
	})
	project, err := createProjectFromDefinition(ctx, repo, admin, store.CreateProjectInput{
		Name: "任务模板可用性检查", SpaceID: space.ID}, release.Revision)
	must(t, err)
	for _, member := range []store.Principal{grouped, ungrouped} {
		_, err := definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), project.ID, member.MemberID, "editor")
		must(t, err)
	}
	config, err := definitionServiceForTest(repo).Config(ctx, definitionActorForTest(admin), project.ID)
	must(t, err)
	config.TaskTemplates = []store.TaskTemplate{
		{ID: "required-pack", Name: "必填证据模板", ParentTypeID: "parent", Items: []store.TaskTemplateItem{
			{ID: "require-proof", TypeID: "required-child", Title: "填写证据", InputFieldIDs: []string{"proof"}},
		}},
		{ID: "optional-pack", Name: "选填证据模板", ParentTypeID: "parent", Items: []store.TaskTemplateItem{
			{ID: "optional-proof", TypeID: "optional-child", Title: "补充证据", InputFieldIDs: []string{"proof"}},
		}},
	}
	config, err = definitionServiceForTest(repo).PublishConfig(ctx, definitionActorForTest(admin), project.ID, projectContent(config))
	must(t, err)
	assertCatalog := func(actor store.Principal, canEnterProof bool) {
		t.Helper()
		catalog, err := store.PlanningForTest(repo).TaskTemplateCatalog(ctx, actor, project.ID)
		must(t, err)
		if catalog.ConfigRevision != config.Revision || len(catalog.Items) != 2 {
			t.Fatalf("unexpected catalog revision or visibility: %+v", catalog)
		}
		var unavailable, inputs []string
		if canEnterProof {
			inputs = []string{"proof"}
		} else {
			unavailable = []string{"required-pack"}
		}
		if !slices.Equal(catalog.UnavailableTemplateIDs, unavailable) {
			t.Fatalf("wrong unavailable templates for member %s: got %v, want %v", actor.MemberID, catalog.UnavailableTemplateIDs, unavailable)
		}
		for _, template := range catalog.Items {
			if len(template.Items) != 1 || !slices.Equal(template.Items[0].InputFieldIDs, inputs) {
				t.Fatalf("runtime input visibility for member %s and template %s: got %+v, want %v", actor.MemberID, template.ID, template.Items, inputs)
			}
		}
	}
	assertCatalog(admin, true)
	assertCatalog(grouped, true)
	assertCatalog(ungrouped, false)
	createParent := func(title string) store.Record {
		t.Helper()
		parent, err := createRecordForTest(repo, ctx, admin, project.ID, store.CreateRecordInput{TypeID: "parent", Title: title}, "")
		must(t, err)
		return parent
	}
	result, err := store.PlanningForTest(repo).ApplyTaskTemplate(ctx, ungrouped, project.ID, createParent("选填证据验收").ID, "optional-pack", store.ApplyTaskTemplateInput{
		ExpectedConfigRevision: &config.Revision,
	})
	must(t, err)
	if len(result.Items) != 1 || result.Items[0].Values["proof"] != nil {
		t.Fatalf("optional protected input must not prevent application: %+v", result)
	}
	result, err = store.PlanningForTest(repo).ApplyTaskTemplate(ctx, grouped, project.ID, createParent("有权提交必填证据").ID, "required-pack", store.ApplyTaskTemplateInput{
		ExpectedConfigRevision: &config.Revision, ItemValues: map[string]map[string]json.RawMessage{
			"require-proof": {"proof": json.RawMessage(`"提交证据"`)},
		},
	})
	must(t, err)
	if len(result.Items) != 1 || string(result.Items[0].Values["proof"]) != `"提交证据"` {
		t.Fatalf("authorized member could not apply the required-input template: %+v", result)
	}
	_, err = identityServiceForTest(repo).UpdateTenantPermissionGroup(ctx, identitySubjectForTest(admin), admin.RequestID, group.ID, store.UpdateTenantPermissionGroupInput{
		Name: group.Name, Revision: group.Revision, Active: false, MemberIDs: []string{grouped.MemberID},
	})
	must(t, err)
	assertCatalog(grouped, false)
	assertCatalog(admin, true)
}
