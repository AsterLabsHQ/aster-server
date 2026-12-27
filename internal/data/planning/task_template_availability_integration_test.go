package planning_test

import (
	"encoding/json"
	"slices"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	planningbiz "github.com/AsterLabsHQ/aster-server/internal/biz/planning"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/identityfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func exerciseTaskTemplateAvailability(t *testing.T, repo *projectfixture.World, admin testworld.Actor) {
	t.Helper()
	ctx := t.Context()
	grouped := testworld.Actor{TenantID: admin.TenantID, MemberID: "zhou"}
	ungrouped := testworld.Actor{TenantID: admin.TenantID, MemberID: "lin"}
	must(t, repo.BootstrapTenantAdmin(ctx, admin.TenantID, admin.MemberID))
	group, err := repo.Identity.CreateTenantPermissionGroup(ctx, testSubject(admin), admin.RequestID, identityfixture.CreateTenantPermissionGroupInput{
		Name: "任务模板证据组", MemberIDs: []string{grouped.MemberID},
	})
	must(t, err)
	space, err := repo.Definition.CreateSpace(ctx, definitionActorForTest(admin), "任务模板必填权限")
	must(t, err)
	protected := configmodel.ProjectFieldBinding{FieldID: "proof", ReadGroupIDs: []string{group.ID}, WriteGroupIDs: []string{group.ID}}
	mandatory := protected
	mandatory.Required = true
	release := publishPlanTemplate(t, repo, admin, space.ID, configmodel.ProjectDefinition{
		Revision: 1,
		Types: []configmodel.ProjectWorkItemType{
			{ID: "parent", Key: "parent", Name: "父工作项"},
			{ID: "required-child", Key: "required-child", Name: "必填证据子任务", IsTask: true, FieldBindings: []configmodel.ProjectFieldBinding{mandatory}},
			{ID: "optional-child", Key: "optional-child", Name: "选填证据子任务", IsTask: true, FieldBindings: []configmodel.ProjectFieldBinding{protected}},
		},
		Fields: []configmodel.ProjectField{{ID: "proof", Key: "proof", Name: "受限证据", Kind: "text"}},
	})
	project, err := repo.Definition.CreateProject(ctx, definitionActorForTest(admin), configmodel.CreateProjectInput{
		Name: "任务模板可用性检查", SpaceID: space.ID, TemplateID: release.ID, TemplateRevision: release.Revision})
	must(t, err)
	for _, member := range []testworld.Actor{grouped, ungrouped} {
		_, err := repo.Definition.SetProjectMember(ctx, definitionActorForTest(admin), project.ID, member.MemberID, "editor")
		must(t, err)
	}
	config, err := repo.Definition.Config(ctx, definitionActorForTest(admin), project.ID)
	must(t, err)
	config.TaskTemplates = []configmodel.TaskTemplate{
		{ID: "required-pack", Name: "必填证据模板", ParentTypeID: "parent", Items: []configmodel.TaskTemplateItem{
			{ID: "require-proof", TypeID: "required-child", Title: "填写证据", InputFieldIDs: []string{"proof"}},
		}},
		{ID: "optional-pack", Name: "选填证据模板", ParentTypeID: "parent", Items: []configmodel.TaskTemplateItem{
			{ID: "optional-proof", TypeID: "optional-child", Title: "补充证据", InputFieldIDs: []string{"proof"}},
		}},
	}
	config, err = repo.Definition.PublishConfig(ctx, definitionActorForTest(admin), project.ID, projectContent(config))
	must(t, err)
	assertCatalog := func(actor testworld.Actor, canEnterProof bool) {
		t.Helper()
		catalog, err := repo.Planning.TaskTemplateCatalog(ctx, planningActor(actor), project.ID)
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
	createParent := func(title string) workitemmodel.Record {
		t.Helper()
		parent, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(admin), project.ID, workitemmodel.CreateWorkItemInput{TypeID: "parent", Title: title}, "")
		must(t, err)
		return parent
	}
	result, err := repo.Planning.ApplyTaskTemplate(ctx, planningActor(ungrouped), project.ID, createParent("选填证据验收").ID, "optional-pack", planningbiz.ApplyTaskTemplateInput{
		ExpectedConfigRevision: &config.Revision,
	})
	must(t, err)
	if len(result.Items) != 1 || result.Items[0].Values["proof"] != nil {
		t.Fatalf("optional protected input must not prevent application: %+v", result)
	}
	result, err = repo.Planning.ApplyTaskTemplate(ctx, planningActor(grouped), project.ID, createParent("有权提交必填证据").ID, "required-pack", planningbiz.ApplyTaskTemplateInput{
		ExpectedConfigRevision: &config.Revision, ItemValues: map[string]map[string]json.RawMessage{
			"require-proof": {"proof": json.RawMessage(`"提交证据"`)},
		},
	})
	must(t, err)
	if len(result.Items) != 1 || string(result.Items[0].Values["proof"]) != `"提交证据"` {
		t.Fatalf("authorized member could not apply the required-input template: %+v", result)
	}
	_, err = repo.Identity.UpdateTenantPermissionGroup(ctx, testSubject(admin), admin.RequestID, group.ID, identityfixture.UpdateTenantPermissionGroupInput{
		Name: group.Name, Revision: group.Revision, Active: false, MemberIDs: []string{grouped.MemberID},
	})
	must(t, err)
	assertCatalog(grouped, false)
	assertCatalog(admin, true)
}
