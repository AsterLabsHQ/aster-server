package definition_test

import (
	"encoding/json"
	"maps"
	"net/http"
	"slices"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	definitionmodel "github.com/AsterLabsHQ/aster-server/internal/biz/definition/model"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/definitionfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/planningfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/workitemfixture"
)

func TestBusinessLineRoleDefaultModesOnPostgres(t *testing.T) {
	ctx := t.Context()
	repo := projectfixture.New(pgfixture.Open(t, ctx))
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	editor := testworld.Actor{TenantID: admin.TenantID, MemberID: "chen"}
	source, err := repo.Definition.CreateSpace(ctx, definitionActorForTest(admin), "父子业务线角色配置来源")
	must(t, err)
	target, err := repo.Definition.CreateSpace(ctx, definitionActorForTest(admin), "采用父子业务线角色的空间")
	must(t, err)
	lines := []definitionmodel.BusinessLineDefinition{
		{ID: "company", Name: "公司业务", Active: true, RoutingKey: "top"},
		{ID: "branch", Name: "分部", ParentID: "company", Active: true, RoutingKey: "middle"},
		{ID: "division", Name: "分组", ParentID: "branch", Active: true},
		{ID: "delivery", Name: "交付", ParentID: "division", Active: true, RoutingKey: "leaf"},
		{ID: "different", Name: "其他业务", Active: true, RoutingKey: "different"},
	}
	writeDirectory := func(revision int64) definitionmodel.BusinessLineDirectory {
		t.Helper()
		saved, err := repo.Definition.ReplaceSpaceBusinessLines(ctx, definitionActorForTest(admin), target.ID, definitionfixture.ReplaceBusinessLineDirectoryInput{
			Revision: revision, Items: lines,
		})
		must(t, err)
		return saved
	}
	directory := writeDirectory(0)
	configuration := businessLineRoleDefaultModesTestConfiguration()
	template, err := repo.Definition.CreateTemplate(ctx, definitionActorForTest(admin), configmodel.CreateTemplateInput{
		Name: "父子业务线角色模板", SpaceID: source.ID, DraftOnly: true,
	})
	must(t, err)
	draft, err := repo.Definition.SaveTemplateDraft(ctx, definitionActorForTest(admin), template.ID, configmodel.SaveProjectTemplateDraftInput{
		DraftRevision: 1, Name: template.Name, Definition: &configuration,
	})
	must(t, err)
	_, err = repo.Definition.PublishTemplateDraft(ctx, definitionActorForTest(admin), template.ID, configmodel.PublishProjectTemplateDraftInput{DraftRevision: draft.DraftRevision})
	must(t, err)
	release := publishDefinitionTemplate(t, repo, admin, target.ID, configuration)
	dev := "developer"
	must(t, err)
	input := configmodel.CreateProjectInput{Name: "父子业务线协作项目", SpaceID: target.ID, TemplateID: release.ID, TemplateRevision: release.Revision}
	preview, err := previewProjectInOwnSpace(repo, ctx, admin, input)
	must(t, err)
	if !preview.CanCreate || preview.Dependencies.BusinessLineRouting == nil ||
		len(preview.Dependencies.BusinessLineRouting.Bindings) != 3 {
		t.Fatalf("project preview omitted the destination role rule aliases: %+v", preview)
	}
	input.PreviewHash = preview.PreviewHash
	project, err := repo.Definition.CreateProject(ctx, definitionActorForTest(admin), input)
	must(t, err)
	for _, memberID := range []string{editor.MemberID, "zhou"} {
		_, err = repo.Definition.SetProjectMember(ctx, definitionActorForTest(admin), project.ID, memberID, "editor")
		must(t, err)
	}
	projectConfig, err := repo.Definition.Config(ctx, definitionActorForTest(admin), project.ID)
	must(t, err)
	projectConfig.TaskTemplates = []configmodel.TaskTemplate{{
		ID: "delivery-pack", Name: "交付工序", ParentTypeID: "issue",
		Items: []configmodel.TaskTemplateItem{{ID: "deliver", TypeID: "task", Title: "交付验收"}},
	}}
	_, err = repo.Definition.PublishConfig(ctx, definitionActorForTest(admin), project.ID, projectContent(projectConfig))
	must(t, err)
	bindings, err := repo.WorkItems.ReplaceProjectRoleDefaultBindings(ctx, workItemActor(admin), project.ID, workitemfixture.ReplaceProjectRoleDefaultBindingsInput{
		Bindings: []workitemfixture.ProjectRoleDefaultBinding{
			{Key: "global-owner", MemberIDs: []string{admin.MemberID}},
			{Key: "parent-owner", MemberIDs: []string{editor.MemberID}},
			{Key: "child-owner", MemberIDs: []string{"zhou"}},
			{Key: "global-team", MemberIDs: []string{admin.MemberID}},
			{Key: "ancestor-team", MemberIDs: []string{editor.MemberID}},
			{Key: "parent-team", MemberIDs: []string{editor.MemberID, "zhou"}},
			{Key: "child-team", MemberIDs: []string{"zhou"}},
		},
	})
	must(t, err)
	form, err := repo.WorkItems.CreateRecordForm(ctx, workItemActor(editor), project.ID, "task")
	must(t, err)
	if form.CanAssignRoles || !maps.Equal(form.RoleDefaultBusinessLineModes, map[string]string{dev: "union"}) ||
		form.BusinessLine == nil || form.BusinessLine.DefaultBusinessLineID != "" || len(form.BusinessLine.Options) != 0 ||
		form.BusinessLine.EffectiveDefaultRoutingKey != "leaf" ||
		!slices.Equal(form.BusinessLine.EffectiveDefaultAncestorRoutingKeys, []string{"middle", "top"}) {
		t.Fatalf("the hidden default form did not project the active route hierarchy for the remapped role: %+v", form)
	}
	create := func(actor testworld.Actor, command workitemmodel.CreateWorkItemInput, key string) (workitemmodel.Record, error) {
		command.TypeID, command.Title = "issue", "按父子业务线分配人员"
		return repo.WorkItems.CreateWorkItem(ctx, workItemActor(actor), project.ID, command, key)
	}
	assertRoles := func(item workitemmodel.Record, qa string, team ...string) {
		t.Helper()
		if !slices.Equal(item.RoleAssignments["qa"], []string{qa}) ||
			!slices.Equal(item.RoleAssignments[dev], team) ||
			!slices.Equal(item.RoleAssignments["unbound-role"], []string{admin.MemberID}) {
			t.Fatalf("unexpected nearest, union or legacy role assignments for %s: %+v", item.Title, item.RoleAssignments)
		}
	}
	command := workitemmodel.CreateWorkItemInput{
		BusinessLineID: "delivery", ExpectedBusinessLineDirectoryRevision: &directory.Revision,
		ExpectedRoleDefaultsRevision: &bindings.Revision,
	}
	first, err := create(editor, command, "nested-role-defaults")
	must(t, err)
	assertRoles(first, "zhou", editor.MemberID, "zhou")
	stored, err := repo.WorkItems.Record(ctx, workItemActor(admin), project.ID, first.ID)
	must(t, err)
	assertRoles(stored, "zhou", editor.MemberID, "zhou")

	narrowed, err := create(editor, workitemmodel.CreateWorkItemInput{
		BusinessLineID: "delivery", Values: map[string]json.RawMessage{"switch": json.RawMessage("false")},
	}, "")
	must(t, err)
	assertRoles(narrowed, editor.MemberID, editor.MemberID, "zhou")
	generic, err := create(editor, workitemmodel.CreateWorkItemInput{BusinessLineID: "different"}, "")
	must(t, err)
	assertRoles(generic, admin.MemberID, admin.MemberID)
	unassigned, err := create(editor, workitemmodel.CreateWorkItemInput{}, "")
	must(t, err)
	assertRoles(unassigned, admin.MemberID, admin.MemberID)
	explicit, err := create(admin, workitemmodel.CreateWorkItemInput{
		BusinessLineID: "delivery", RoleAssignments: map[string][]string{"qa": {admin.MemberID}, dev: {}},
	}, "")
	must(t, err)
	assertRoles(explicit, admin.MemberID)

	applied, err := repo.Planning.ApplyTaskTemplate(ctx, planningActor(admin), project.ID, first.ID, "delivery-pack", planningfixture.ApplyTaskTemplateInput{
		ExpectedRoleDefaultsRevision: &bindings.Revision, ExpectedBusinessLineDirectoryRevision: &directory.Revision,
	})
	must(t, err)
	if len(applied.Items) != 1 || applied.Items[0].BusinessLineID != "delivery" ||
		!slices.Equal(applied.Items[0].RoleAssignments[dev], []string{editor.MemberID, "zhou"}) {
		t.Fatalf("the generated task did not apply the hidden directory default and union: %+v", applied)
	}

	lines[3].ParentID = "different"
	latest := writeDirectory(directory.Revision)
	_, err = create(editor, command, "stale-role-path")
	requireDomainError(t, err, http.StatusConflict, "stale_business_line_directory_revision")
	command.ExpectedBusinessLineDirectoryRevision = &latest.Revision
	current, err := create(editor, command, "stale-role-path")
	must(t, err)
	assertRoles(current, "zhou", "zhou")
	replay, err := create(editor, command, "nested-role-defaults")
	must(t, err)
	if first.ID != replay.ID {
		t.Fatalf("directory revision change invalidated the original idempotent result: %+v", replay)
	}
	assertRoles(replay, "zhou", editor.MemberID, "zhou")
}

func businessLineRoleDefaultModesTestConfiguration() configmodel.ProjectDefinition {
	config := projectfixture.RecordFlowDefinition()
	issue, task := &config.Types[0], &config.Types[1]
	issue.BusinessLineForm = &configmodel.ProjectBusinessLineForm{CreateMode: "optional"}
	issue.RoleIDs = append(issue.RoleIDs, "unbound-role")
	issue.RoleDefaultBusinessLineModes = map[string]string{"qa": "nearest", "developer": "union"}
	issue.RoleDefaultRules = []configmodel.RoleDefaultRule{
		{ID: "generic-owner", RoleID: "qa", BindingKey: "global-owner"},
		{ID: "root-owner", RoleID: "qa", BusinessLineKey: "top", BindingKey: "global-owner"},
		{ID: "parent-other-workflow", RoleID: "qa", BusinessLineKey: "middle", WorkflowID: "hotfix", BindingKey: "global-owner"},
		{ID: "parent-first-owner", RoleID: "qa", BusinessLineKey: "middle", BindingKey: "parent-owner"},
		{ID: "parent-second-owner", RoleID: "qa", BusinessLineKey: "middle", BindingKey: "global-owner"},
		{ID: "child-owner", RoleID: "qa", BusinessLineKey: "leaf", BindingKey: "child-owner",
			Conditions: []configmodel.ProjectFormCondition{{FieldID: "switch", Equals: json.RawMessage("true")}}},
		{ID: "legacy-generic", RoleID: "unbound-role", BindingKey: "global-owner"},
		{ID: "legacy-direct", RoleID: "unbound-role", BusinessLineKey: "leaf", BindingKey: "child-owner"},
	}
	teamRules := []configmodel.RoleDefaultRule{
		{ID: "generic-team", RoleID: "developer", BindingKey: "global-team"},
		{ID: "root-team", RoleID: "developer", BusinessLineKey: "top", BindingKey: "ancestor-team"},
		{ID: "parent-team", RoleID: "developer", BusinessLineKey: "middle", BindingKey: "parent-team"},
		{ID: "child-team", RoleID: "developer", BusinessLineKey: "leaf", BindingKey: "child-team"},
	}
	issue.RoleDefaultRules = append(issue.RoleDefaultRules, teamRules...)
	task.BusinessLineForm = &configmodel.ProjectBusinessLineForm{CreateMode: "hidden", DefaultRoutingKey: "leaf"}
	task.RoleDefaultBusinessLineModes = map[string]string{"developer": "union"}
	task.RoleDefaultRules = slices.Clone(teamRules)
	return config
}
