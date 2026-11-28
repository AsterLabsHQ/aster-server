package store_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"testing"

	"ones.local/backend/internal/store"
)

func TestBusinessLineRoleAppearanceOnPostgres(t *testing.T) {
	ctx := t.Context()
	repo := store.New(openProjectModelTestDB(t, ctx))
	admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	editor := store.Principal{TenantID: admin.TenantID, MemberID: "chen"}
	source, err := repo.CreateSpace(ctx, admin, "角色条件模板来源")
	must(t, err)
	target, err := repo.CreateSpace(ctx, admin, "目标业务空间")
	must(t, err)
	installLine := func(spaceID, lineID string) {
		t.Helper()
		_, err := repo.ReplaceSpaceBusinessLines(ctx, admin, spaceID, store.ReplaceBusinessLineDirectoryInput{
			Items: []store.BusinessLineDefinition{{ID: lineID, Name: "审查业务", Active: true, RoutingKey: "review"}},
		})
		must(t, err)
	}
	installLine(source.ID, "source-line")
	installLine(target.ID, "target-line")

	config := recordFlowTestConfiguration()
	issue, task := &config.Types[0], &config.Types[1]
	issue.BusinessLineForm = &store.SpaceBusinessLineForm{CreateMode: "optional"}
	issue.CreateFormID = "appearance-create"
	issue.RoleAppearancePolicies = map[string]store.RoleAppearancePolicy{
		"qa": {Mode: "conditional", Groups: []store.RoleAppearanceGroup{{
			BusinessLineKey: "review",
			Conditions:      []store.SpaceFormCondition{{FieldID: "switch", Equals: json.RawMessage("true")}},
		}}},
		"developer": {Mode: "manual"},
	}
	roleRules := []store.RoleDefaultRule{
		{ID: "qa-default", RoleID: "qa", BindingKey: "qa-team"},
		{ID: "developer-default", RoleID: "developer", BindingKey: "dev-team"},
	}
	issue.RoleDefaultRules = roleRules
	task.BusinessLineForm = &store.SpaceBusinessLineForm{CreateMode: "hidden", DefaultRoutingKey: "review"}
	task.RoleIDs = append(task.RoleIDs, "qa")
	task.RoleAppearancePolicies = map[string]store.RoleAppearancePolicy{
		"qa":        {Mode: "conditional", Groups: []store.RoleAppearanceGroup{{BusinessLineKey: "review"}}},
		"developer": {Mode: "manual"},
	}
	task.RoleDefaultRules = slices.Clone(roleRules)
	config.Forms = append(config.Forms, store.SpaceForm{ID: "appearance-create", Key: "appearance-create",
		Name: "按条件启用角色", TypeID: "issue", Context: "create", RequiredRoleIDs: []string{"qa"}})

	template, err := repo.CreateTemplate(ctx, admin, store.CreateTemplateInput{
		Name: "业务线角色条件", SpaceID: source.ID, IndependentDefinitions: true, DraftOnly: true,
	})
	must(t, err)
	draft, err := repo.SaveTemplateDraft(ctx, admin, template.ID, store.SaveProjectTemplateDraftInput{
		DraftRevision: 1, Name: template.Name, SpaceConfiguration: &config,
	})
	must(t, err)
	simulation, err := repo.SimulateTemplateDraft(ctx, admin, template.ID, store.TemplateSimulationInput{
		DraftRevision: draft.DraftRevision, TypeID: "issue", BusinessLineID: "source-line",
		RoleAppearanceOverrides: map[string]bool{"developer": true},
		RoleAssignments:         map[string][]string{"qa": {"simulated-qa"}},
	})
	must(t, err)
	if simulation.CreationIssue != nil || len(simulation.RoleDefinitions) != 2 {
		t.Fatalf("simulation did not evaluate active roles against sample inputs: %+v", simulation)
	}
	published, err := repo.PublishTemplateDraft(ctx, admin, template.ID, draft.DraftRevision)
	must(t, err)
	spaceDraft, err := repo.SpaceDraft(ctx, admin, target.ID)
	must(t, err)
	importInput := store.SpaceTemplateImportInput{
		SourceTemplateID: template.ID, SourceTemplateRevision: published.Revision, ExpectedDraftRevision: spaceDraft.Revision,
		Selections: []store.SpaceDefinitionRef{{Kind: "type", ID: "issue"}, {Kind: "type", ID: "task"}},
		Renames: []store.SpaceTemplateImportRename{
			{SpaceDefinitionRef: store.SpaceDefinitionRef{Kind: "role", ID: "qa"}, TargetKey: "quality-owner", TargetName: "质量专员"},
			{SpaceDefinitionRef: store.SpaceDefinitionRef{Kind: "field", ID: "switch"}, TargetKey: "review-needed", TargetName: "是否复核"},
		},
	}
	importPreview, err := repo.PreviewSpaceTemplateImport(ctx, admin, target.ID, importInput)
	must(t, err)
	if !importPreview.CanImport {
		t.Fatalf("role appearance policies could not import: %+v", importPreview)
	}
	var roleID, fieldID string
	for _, item := range importPreview.Items {
		switch {
		case item.Kind == "role" && item.ID == "qa":
			roleID = item.TargetID
		case item.Kind == "field" && item.ID == "switch":
			fieldID = item.TargetID
		}
	}
	if roleID == "" || fieldID == "" || roleID == "qa" || fieldID == "switch" {
		t.Fatalf("expected the target to remap both role and field: %+v", importPreview.Items)
	}
	imported, err := repo.ImportSpaceTemplate(ctx, admin, target.ID, importInput, importPreview.PreviewHash)
	must(t, err)
	for _, kind := range imported.Types {
		if kind.ID == "issue" {
			policy := kind.RoleAppearancePolicies[roleID]
			if len(policy.Groups) != 1 || policy.Groups[0].BusinessLineKey != "review" ||
				len(policy.Groups[0].Conditions) != 1 || policy.Groups[0].Conditions[0].FieldID != fieldID {
				t.Fatalf("import lost portable routing or remapped condition: %+v", kind.RoleAppearancePolicies)
			}
		}
	}

	release, err := repo.PublishSpaceDraft(ctx, admin, target.ID, imported.Revision)
	must(t, err)
	input := store.CreateProjectInput{Name: "按条件参与项目", SpaceID: target.ID, SpaceReleaseRevision: release.Revision}
	preview, err := repo.PreviewProjectCreation(ctx, admin, input)
	must(t, err)
	if routing := preview.Dependencies.BusinessLineRouting; !preview.CanCreate || routing == nil ||
		!slices.ContainsFunc(routing.Bindings, func(binding store.ProjectCreationRoutingBinding) bool {
			return binding.Key == "review" && slices.Equal(binding.BusinessLineIDs, []string{"target-line"})
		}) {
		t.Fatalf("the destination alias did not appear in project preview: %+v", preview)
	}
	input.PreviewHash = preview.PreviewHash
	project, err := repo.CreateProject(ctx, admin, input)
	must(t, err)
	for _, member := range []string{editor.MemberID, "zhou"} {
		_, err = repo.SetProjectMember(ctx, admin, project.ID, member, "editor")
		must(t, err)
	}
	cfg, err := repo.Config(ctx, admin, project.ID)
	must(t, err)
	cfg.TaskTemplates = []store.TaskTemplate{{
		ID: "review-pack", Name: "质量复核工序", ParentTypeID: "issue",
		Items: []store.TaskTemplateItem{{ID: "review-task", TypeID: "task", Title: "执行复核"}},
	}}
	cfg, err = repo.PublishConfig(ctx, admin, project.ID, cfg)
	must(t, err)

	create := func(actor store.Principal, input store.CreateRecordInput, key string) (store.Record, error) {
		input.TypeID, input.Title = "issue", "角色条件验收"
		return repo.CreateRecord(ctx, actor, project.ID, input, key)
	}
	_, err = create(editor, store.CreateRecordInput{BusinessLineID: "target-line"}, "")
	requireDomainError(t, err, http.StatusBadRequest, "create_form_required_role")
	_, err = repo.ReplaceProjectRoleDefaultBindings(ctx, admin, project.ID, store.ReplaceProjectRoleDefaultBindingsInput{
		Bindings: []store.ProjectRoleDefaultBinding{
			{Key: "qa-team", MemberIDs: []string{"zhou"}}, {Key: "dev-team", MemberIDs: []string{editor.MemberID}},
		},
	})
	must(t, err)
	form, err := repo.CreateRecordForm(ctx, editor, project.ID, "issue")
	must(t, err)
	if form.CanAssignRoles || len(form.RoleDefinitions) != 2 || form.RoleAppearancePolicies[roleID].Mode != "conditional" ||
		string(form.ConditionValues[fieldID]) != "true" {
		t.Fatalf("editor create form omitted its authorized preview inputs: %+v", form)
	}
	assertRoles := func(record store.Record, expected ...string) {
		t.Helper()
		ids := make([]string, 0, len(record.RoleDefinitions))
		for _, role := range record.RoleDefinitions {
			ids = append(ids, role.ID)
		}
		slices.Sort(ids)
		slices.Sort(expected)
		if !slices.Equal(ids, expected) {
			t.Fatalf("got active roles %v, want %v", ids, expected)
		}
	}
	ordinary, err := create(editor, store.CreateRecordInput{}, "appearance-ordinary")
	must(t, err)
	assertRoles(ordinary)
	if len(ordinary.RoleAssignments) != 0 {
		t.Fatalf("inactive roles received default people: %+v", ordinary.RoleAssignments)
	}
	_, err = create(admin, store.CreateRecordInput{RoleAssignments: map[string][]string{roleID: {"zhou"}}}, "")
	requireDomainError(t, err, http.StatusBadRequest, "inactive_record_role")
	_, err = create(editor, store.CreateRecordInput{RoleAppearanceOverrides: map[string]bool{roleID: true}}, "")
	requireDomainError(t, err, http.StatusBadRequest, "invalid_role_appearance_override")

	command := store.CreateRecordInput{BusinessLineID: "target-line", RoleAppearanceOverrides: map[string]bool{"developer": true}}
	routed, err := create(editor, command, "appearance-active")
	must(t, err)
	assertRoles(routed, roleID, "developer")
	if !slices.Equal(routed.RoleAssignments[roleID], []string{"zhou"}) ||
		!slices.Equal(routed.RoleAssignments["developer"], []string{editor.MemberID}) {
		t.Fatalf("activated roles did not pick up configured people: %+v", routed.RoleAssignments)
	}
	replayed, err := create(editor, command, "appearance-active")
	must(t, err)
	if replayed.ID != routed.ID {
		t.Fatalf("idempotent replay changed the record ID: %+v", replayed)
	}
	assertRoles(replayed, roleID, "developer")
	ordinary, err = repo.Record(ctx, admin, project.ID, ordinary.ID)
	must(t, err)
	assertRoles(ordinary)
	_, err = repo.UpdateRecord(ctx, admin, project.ID, ordinary.ID, store.UpdateRecordInput{
		Revision: ordinary.Revision, RoleAssignments: map[string][]string{roleID: {"zhou"}},
	})
	requireStatus(t, err, http.StatusBadRequest)

	manual, err := create(editor, store.CreateRecordInput{RoleAppearanceOverrides: map[string]bool{"developer": true}}, "")
	must(t, err)
	upgrade := store.RecordWorkflowMigrationInput{
		ExpectedConfigRevision: cfg.Revision,
		Records: []store.RecordWorkflowMigrationRecordInput{{
			RecordID: manual.ID, ExpectedRevision: manual.Revision, TargetWorkflowID: "hotfix", TargetStatusID: "triage",
			RoleMappings: []store.RecordWorkflowMigrationRoleMapping{{SourceRoleID: "developer", TargetRoleID: roleID}},
		}},
	}
	migration, err := repo.PreviewRecordWorkflowMigration(ctx, admin, project.ID, upgrade)
	must(t, err)
	if migration.CanApply || !slices.ContainsFunc(migration.Items[0].Issues, func(issue store.ProjectSpaceReleaseIssue) bool {
		return issue.Code == "invalid_workflow_migration_role_mapping"
	}) {
		t.Fatalf("workflow upgrade accepted a mapping into an inactive role: %+v", migration)
	}
	upgrade.Records[0].RoleMappings = nil
	migration, err = repo.PreviewRecordWorkflowMigration(ctx, admin, project.ID, upgrade)
	must(t, err)
	if !migration.CanApply {
		t.Fatalf("workflow upgrade blocked the existing active roles: %+v", migration)
	}
	_, err = repo.ApplyRecordWorkflowMigration(ctx, admin, project.ID, upgrade, migration.PreviewHash)
	must(t, err)
	migrated, err := repo.Record(ctx, admin, project.ID, manual.ID)
	must(t, err)
	assertRoles(migrated, "developer")
	if migrated.WorkflowID != "hotfix" || !slices.Equal(migrated.RoleAssignments["developer"], []string{editor.MemberID}) {
		t.Fatalf("upgrade lost active role or selected workflow: %+v", migrated)
	}

	applied, err := repo.ApplyTaskTemplate(ctx, admin, project.ID, routed.ID, "review-pack", store.ApplyTaskTemplateInput{})
	must(t, err)
	if len(applied.Items) != 1 || applied.Items[0].BusinessLineID != "target-line" {
		t.Fatalf("generated task missed its hidden line: %+v", applied)
	}
	assertRoles(applied.Items[0], roleID)
	if !slices.Equal(applied.Items[0].RoleAssignments[roleID], []string{"zhou"}) {
		t.Fatalf("activated task role did not receive its defaults: %+v", applied.Items[0].RoleAssignments)
	}

	scopes := []string{store.ApplicationScopeWorkItemsRead, store.ApplicationScopeWorkItemsWrite}
	credential := installLinkTestApplication(t, repo, admin, project, "按条件创建事项", "editor", scopes)
	app := issueEventTestPrincipal(t, repo, credential, scopes)
	_, err = create(app, command, "")
	requireStatus(t, err, http.StatusForbidden)
	appItem, err := create(app, store.CreateRecordInput{BusinessLineID: "target-line"}, "")
	must(t, err)
	appRecord, err := repo.Record(ctx, admin, project.ID, appItem.ID)
	must(t, err)
	assertRoles(appRecord, roleID)
}
