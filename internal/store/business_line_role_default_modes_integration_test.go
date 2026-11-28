package store_test

import (
	"encoding/json"
	"maps"
	"net/http"
	"slices"
	"testing"

	"ones.local/backend/internal/store"
)

func TestBusinessLineRoleDefaultModesOnPostgres(t *testing.T) {
	ctx := t.Context()
	repo := store.New(openProjectModelTestDB(t, ctx))
	admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	editor := store.Principal{TenantID: admin.TenantID, MemberID: "chen"}
	source, err := repo.CreateSpace(ctx, admin, "父子业务线角色配置来源")
	must(t, err)
	target, err := repo.CreateSpace(ctx, admin, "采用父子业务线角色的空间")
	must(t, err)
	lines := []store.BusinessLineDefinition{
		{ID: "company", Name: "公司业务", Active: true, RoutingKey: "top"},
		{ID: "branch", Name: "分部", ParentID: "company", Active: true, RoutingKey: "middle"},
		{ID: "division", Name: "分组", ParentID: "branch", Active: true},
		{ID: "delivery", Name: "交付", ParentID: "division", Active: true, RoutingKey: "leaf"},
		{ID: "different", Name: "其他业务", Active: true, RoutingKey: "different"},
	}
	writeDirectory := func(revision int64) store.BusinessLineDirectory {
		t.Helper()
		saved, err := repo.ReplaceSpaceBusinessLines(ctx, admin, target.ID, store.ReplaceBusinessLineDirectoryInput{
			Revision: revision, Items: lines,
		})
		must(t, err)
		return saved
	}
	directory := writeDirectory(0)
	configuration := businessLineRoleDefaultModesTestConfiguration()
	template, err := repo.CreateTemplate(ctx, admin, store.CreateTemplateInput{
		Name: "父子业务线角色模板", SpaceID: source.ID, DraftOnly: true, IndependentDefinitions: true,
	})
	must(t, err)
	draft, err := repo.SaveTemplateDraft(ctx, admin, template.ID, store.SaveProjectTemplateDraftInput{
		DraftRevision: 1, Name: template.Name, SpaceConfiguration: &configuration,
	})
	must(t, err)
	published, err := repo.PublishTemplateDraft(ctx, admin, template.ID, draft.DraftRevision)
	must(t, err)
	targetDraft, err := repo.SpaceDraft(ctx, admin, target.ID)
	must(t, err)
	importInput := store.SpaceTemplateImportInput{
		SourceTemplateID: template.ID, SourceTemplateRevision: published.Revision, ExpectedDraftRevision: targetDraft.Revision,
		Selections: []store.SpaceDefinitionRef{{Kind: "type", ID: "issue"}, {Kind: "type", ID: "task"}},
		Renames: []store.SpaceTemplateImportRename{{
			SpaceDefinitionRef: store.SpaceDefinitionRef{Kind: "role", ID: "developer"},
			TargetKey:          "delivery-team", TargetName: "交付协作者",
		}},
	}
	importPreview, err := repo.PreviewSpaceTemplateImport(ctx, admin, target.ID, importInput)
	must(t, err)
	if !importPreview.CanImport {
		t.Fatalf("the target could not import the types and roles: %+v", importPreview)
	}
	dev := ""
	for _, item := range importPreview.Items {
		if item.Kind == "role" && item.ID == "developer" {
			dev = item.TargetID
		}
	}
	if dev == "" || dev == "developer" {
		t.Fatalf("expected import to remap the developer role: %+v", importPreview.Items)
	}
	imported, err := repo.ImportSpaceTemplate(ctx, admin, target.ID, importInput, importPreview.PreviewHash)
	must(t, err)
	for _, kind := range imported.Types {
		if kind.RoleDefaultBusinessLineModes[dev] != "union" || kind.RoleDefaultBusinessLineModes["developer"] != "" {
			t.Fatalf("the role policy kept the source role ID after import: %+v", kind)
		}
	}
	release, err := repo.PublishSpaceDraft(ctx, admin, target.ID, imported.Revision)
	must(t, err)
	input := store.CreateProjectInput{Name: "父子业务线协作项目", SpaceID: target.ID, SpaceReleaseRevision: release.Revision}
	preview, err := repo.PreviewProjectCreation(ctx, admin, input)
	must(t, err)
	if !preview.CanCreate || preview.Dependencies.BusinessLineRouting == nil ||
		len(preview.Dependencies.BusinessLineRouting.Bindings) != 3 {
		t.Fatalf("project preview omitted the destination role rule aliases: %+v", preview)
	}
	input.PreviewHash = preview.PreviewHash
	project, err := repo.CreateProject(ctx, admin, input)
	must(t, err)
	for _, memberID := range []string{editor.MemberID, "zhou"} {
		_, err = repo.SetProjectMember(ctx, admin, project.ID, memberID, "editor")
		must(t, err)
	}
	projectConfig, err := repo.Config(ctx, admin, project.ID)
	must(t, err)
	projectConfig.TaskTemplates = []store.TaskTemplate{{
		ID: "delivery-pack", Name: "交付工序", ParentTypeID: "issue",
		Items: []store.TaskTemplateItem{{ID: "deliver", TypeID: "task", Title: "交付验收"}},
	}}
	_, err = repo.PublishConfig(ctx, admin, project.ID, projectConfig)
	must(t, err)
	bindings, err := repo.ReplaceProjectRoleDefaultBindings(ctx, admin, project.ID, store.ReplaceProjectRoleDefaultBindingsInput{
		Bindings: []store.ProjectRoleDefaultBinding{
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
	form, err := repo.CreateRecordForm(ctx, editor, project.ID, "task")
	must(t, err)
	if form.CanAssignRoles || !maps.Equal(form.RoleDefaultBusinessLineModes, map[string]string{dev: "union"}) ||
		form.BusinessLine == nil || form.BusinessLine.DefaultBusinessLineID != "" || len(form.BusinessLine.Options) != 0 ||
		form.BusinessLine.EffectiveDefaultRoutingKey != "leaf" ||
		!slices.Equal(form.BusinessLine.EffectiveDefaultAncestorRoutingKeys, []string{"middle", "top"}) {
		t.Fatalf("the hidden default form did not project the active route hierarchy for the remapped role: %+v", form)
	}
	create := func(actor store.Principal, command store.CreateRecordInput, key string) (store.Record, error) {
		command.TypeID, command.Title = "issue", "按父子业务线分配人员"
		return repo.CreateRecord(ctx, actor, project.ID, command, key)
	}
	assertRoles := func(item store.Record, qa string, team ...string) {
		t.Helper()
		if !slices.Equal(item.RoleAssignments["qa"], []string{qa}) ||
			!slices.Equal(item.RoleAssignments[dev], team) ||
			!slices.Equal(item.RoleAssignments["unbound-role"], []string{admin.MemberID}) {
			t.Fatalf("unexpected nearest, union or legacy role assignments for %s: %+v", item.Title, item.RoleAssignments)
		}
	}
	command := store.CreateRecordInput{
		BusinessLineID: "delivery", ExpectedBusinessLineDirectoryRevision: &directory.Revision,
		ExpectedRoleDefaultsRevision: &bindings.Revision,
	}
	first, err := create(editor, command, "nested-role-defaults")
	must(t, err)
	assertRoles(first, "zhou", editor.MemberID, "zhou")
	stored, err := repo.Record(ctx, admin, project.ID, first.ID)
	must(t, err)
	assertRoles(stored, "zhou", editor.MemberID, "zhou")

	narrowed, err := create(editor, store.CreateRecordInput{
		BusinessLineID: "delivery", Values: map[string]json.RawMessage{"switch": json.RawMessage("false")},
	}, "")
	must(t, err)
	assertRoles(narrowed, editor.MemberID, editor.MemberID, "zhou")
	generic, err := create(editor, store.CreateRecordInput{BusinessLineID: "different"}, "")
	must(t, err)
	assertRoles(generic, admin.MemberID, admin.MemberID)
	unassigned, err := create(editor, store.CreateRecordInput{}, "")
	must(t, err)
	assertRoles(unassigned, admin.MemberID, admin.MemberID)
	explicit, err := create(admin, store.CreateRecordInput{
		BusinessLineID: "delivery", RoleAssignments: map[string][]string{"qa": {admin.MemberID}, dev: {}},
	}, "")
	must(t, err)
	assertRoles(explicit, admin.MemberID)

	applied, err := repo.ApplyTaskTemplate(ctx, admin, project.ID, first.ID, "delivery-pack", store.ApplyTaskTemplateInput{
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

func businessLineRoleDefaultModesTestConfiguration() store.SpaceConfiguration {
	config := recordFlowTestConfiguration()
	issue, task := &config.Types[0], &config.Types[1]
	issue.BusinessLineForm = &store.SpaceBusinessLineForm{CreateMode: "optional"}
	issue.RoleIDs = append(issue.RoleIDs, "unbound-role")
	issue.RoleDefaultBusinessLineModes = map[string]string{"qa": "nearest", "developer": "union"}
	issue.RoleDefaultRules = []store.RoleDefaultRule{
		{ID: "generic-owner", RoleID: "qa", BindingKey: "global-owner"},
		{ID: "root-owner", RoleID: "qa", BusinessLineKey: "top", BindingKey: "global-owner"},
		{ID: "parent-other-workflow", RoleID: "qa", BusinessLineKey: "middle", WorkflowID: "hotfix", BindingKey: "global-owner"},
		{ID: "parent-first-owner", RoleID: "qa", BusinessLineKey: "middle", BindingKey: "parent-owner"},
		{ID: "parent-second-owner", RoleID: "qa", BusinessLineKey: "middle", BindingKey: "global-owner"},
		{ID: "child-owner", RoleID: "qa", BusinessLineKey: "leaf", BindingKey: "child-owner",
			Conditions: []store.SpaceFormCondition{{FieldID: "switch", Equals: json.RawMessage("true")}}},
		{ID: "legacy-generic", RoleID: "unbound-role", BindingKey: "global-owner"},
		{ID: "legacy-direct", RoleID: "unbound-role", BusinessLineKey: "leaf", BindingKey: "child-owner"},
	}
	teamRules := []store.RoleDefaultRule{
		{ID: "generic-team", RoleID: "developer", BindingKey: "global-team"},
		{ID: "root-team", RoleID: "developer", BusinessLineKey: "top", BindingKey: "ancestor-team"},
		{ID: "parent-team", RoleID: "developer", BusinessLineKey: "middle", BindingKey: "parent-team"},
		{ID: "child-team", RoleID: "developer", BusinessLineKey: "leaf", BindingKey: "child-team"},
	}
	issue.RoleDefaultRules = append(issue.RoleDefaultRules, teamRules...)
	task.BusinessLineForm = &store.SpaceBusinessLineForm{CreateMode: "hidden", DefaultRoutingKey: "leaf"}
	task.RoleDefaultBusinessLineModes = map[string]string{"developer": "union"}
	task.RoleDefaultRules = slices.Clone(teamRules)
	return config
}
