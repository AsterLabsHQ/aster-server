package store_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"testing"

	"ones.local/backend/internal/store"
	"ones.local/backend/internal/testworld/definitionfixture"
	"ones.local/backend/internal/testworld/workitemfixture"
)

func TestBusinessLineRoleAppearanceOnPostgres(t *testing.T) {
	ctx := t.Context()
	repo := newDefinitionTestStore(openProjectModelTestDB(t, ctx))
	admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	editor := store.Principal{TenantID: admin.TenantID, MemberID: "chen"}
	source, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(admin), "角色条件模板来源")
	must(t, err)
	target, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(admin), "目标业务空间")
	must(t, err)
	installLine := func(spaceID, lineID string) {
		t.Helper()
		_, err := definitionServiceForTest(repo).ReplaceSpaceBusinessLines(ctx, definitionActorForTest(admin), spaceID, definitionfixture.ReplaceBusinessLineDirectoryInput{
			Items: []store.BusinessLineDefinition{{ID: lineID, Name: "审查业务", Active: true, RoutingKey: "review"}},
		})
		must(t, err)
	}
	installLine(source.ID, "source-line")
	installLine(target.ID, "target-line")

	config := recordFlowTestConfiguration()
	issue, task := &config.Types[0], &config.Types[1]
	issue.BusinessLineForm = &store.ProjectBusinessLineForm{CreateMode: "optional"}
	issue.CreateFormID = "appearance-create"
	issue.RoleAppearancePolicies = map[string]store.RoleAppearancePolicy{
		"qa": {Mode: "conditional", Groups: []store.RoleAppearanceGroup{{
			BusinessLineKey: "review",
			Conditions:      []store.ProjectFormCondition{{FieldID: "switch", Equals: json.RawMessage("true")}},
		}}},
		"developer": {Mode: "manual"},
	}
	roleRules := []store.RoleDefaultRule{
		{ID: "qa-default", RoleID: "qa", BindingKey: "qa-team"},
		{ID: "developer-default", RoleID: "developer", BindingKey: "dev-team"},
	}
	issue.RoleDefaultRules = roleRules
	task.BusinessLineForm = &store.ProjectBusinessLineForm{CreateMode: "hidden", DefaultRoutingKey: "review"}
	task.RoleIDs = append(task.RoleIDs, "qa")
	task.RoleAppearancePolicies = map[string]store.RoleAppearancePolicy{
		"qa":        {Mode: "conditional", Groups: []store.RoleAppearanceGroup{{BusinessLineKey: "review"}}},
		"developer": {Mode: "manual"},
	}
	task.RoleDefaultRules = slices.Clone(roleRules)
	config.Forms = append(config.Forms, store.ProjectForm{ID: "appearance-create", Key: "appearance-create",
		Name: "按条件启用角色", TypeID: "issue", Context: "create", RequiredRoleIDs: []string{"qa"}})

	template, err := definitionServiceForTest(repo).CreateTemplate(ctx, definitionActorForTest(admin), store.CreateTemplateInput{
		Name: "业务线角色条件", SpaceID: source.ID, DraftOnly: true,
	})
	must(t, err)
	draft, err := definitionServiceForTest(repo).SaveTemplateDraft(ctx, definitionActorForTest(admin), template.ID, store.SaveProjectTemplateDraftInput{
		DraftRevision: 1, Name: template.Name, Definition: &config,
	})
	must(t, err)
	simulation, err := definitionServiceForTest(repo).SimulateTemplateDraft(ctx, definitionActorForTest(admin), template.ID, store.TemplateSimulationInput{
		DraftRevision: draft.DraftRevision, TypeID: "issue", BusinessLineID: "source-line",
		RoleAppearanceOverrides: map[string]bool{"developer": true},
		RoleAssignments:         map[string][]string{"qa": {"simulated-qa"}},
	})
	must(t, err)
	if simulation.CreationIssue != nil || len(simulation.RoleDefinitions) != 2 {
		t.Fatalf("simulation did not evaluate active roles against sample inputs: %+v", simulation)
	}
	_, err = definitionServiceForTest(repo).PublishTemplateDraft(ctx, definitionActorForTest(admin), template.ID, store.PublishProjectTemplateDraftInput{DraftRevision: draft.DraftRevision})
	must(t, err)
	release := publishDefinitionFixture(t, repo, admin, target.ID, config)
	roleID, fieldID := "qa", "switch"
	must(t, err)
	input := definitionProjectInput(t, repo, admin, "按条件参与项目", target.ID, release.Revision)
	preview, err := previewProjectInOwnSpace(repo, ctx, admin, input)
	must(t, err)
	if routing := preview.Dependencies.BusinessLineRouting; !preview.CanCreate || routing == nil ||
		!slices.ContainsFunc(routing.Bindings, func(binding store.ProjectCreationRoutingBinding) bool {
			return binding.Key == "review" && slices.Equal(binding.BusinessLineIDs, []string{"target-line"})
		}) {
		t.Fatalf("the destination alias did not appear in project preview: %+v", preview)
	}
	input.PreviewHash = preview.PreviewHash
	project, err := createProjectFromDefinition(ctx, repo, admin, input, release.Revision)
	must(t, err)
	for _, member := range []string{editor.MemberID, "zhou"} {
		_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), project.ID, member, "editor")
		must(t, err)
	}
	cfg, err := definitionServiceForTest(repo).Config(ctx, definitionActorForTest(admin), project.ID)
	must(t, err)
	cfg.TaskTemplates = []store.TaskTemplate{{
		ID: "review-pack", Name: "质量复核工序", ParentTypeID: "issue",
		Items: []store.TaskTemplateItem{{ID: "review-task", TypeID: "task", Title: "执行复核"}},
	}}
	cfg, err = definitionServiceForTest(repo).PublishConfig(ctx, definitionActorForTest(admin), project.ID, projectContent(cfg))
	must(t, err)

	create := func(actor store.Principal, input store.CreateRecordInput, key string) (store.Record, error) {
		input.TypeID, input.Title = "issue", "角色条件验收"
		return createRecordForTest(repo, ctx, actor, project.ID, input, key)
	}
	_, err = create(editor, store.CreateRecordInput{BusinessLineID: "target-line"}, "")
	requireDomainError(t, err, http.StatusBadRequest, "create_form_required_role")
	_, err = workItemServiceForTest(repo).ReplaceProjectRoleDefaultBindings(ctx, workItemActorForTest(admin), project.ID, workitemfixture.ReplaceProjectRoleDefaultBindingsInput{
		Bindings: []workitemfixture.ProjectRoleDefaultBinding{
			{Key: "qa-team", MemberIDs: []string{"zhou"}}, {Key: "dev-team", MemberIDs: []string{editor.MemberID}},
		},
	})
	must(t, err)
	form, err := readWorkItemCreateRecordForm(repo, ctx, editor, project.ID, "issue")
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
	ordinary, err = readWorkItemRecord(repo, ctx, admin, project.ID, ordinary.ID)
	must(t, err)
	assertRoles(ordinary)
	_, err = updateRecordForTest(repo, ctx, admin, project.ID, ordinary.ID, store.UpdateRecordInput{
		Revision: ordinary.Revision, RoleAssignments: map[string][]string{roleID: {"zhou"}},
	})
	requireStatus(t, err, http.StatusBadRequest)

	manual, err := create(editor, store.CreateRecordInput{RoleAppearanceOverrides: map[string]bool{"developer": true}}, "")
	must(t, err)
	upgrade := store.RecordWorkflowMigrationInput{
		ExpectedConfigRevision: cfg.Revision,
		Records: []store.RecordWorkflowMigrationRecordInput{{
			RecordID: manual.ID, ExpectedRevision: currentWorkItemRevision(t, repo, admin, project.ID, manual.ID), TargetWorkflowID: "hotfix", TargetStatusID: "triage",
			RoleMappings: []store.RecordWorkflowMigrationRoleMapping{{SourceRoleID: "developer", TargetRoleID: roleID}},
		}},
	}
	migration, err := previewWorkItemWorkflowMigration(repo, ctx, admin, project.ID, upgrade)
	must(t, err)
	if migration.CanApply || !slices.ContainsFunc(migration.Items[0].Issues, func(issue store.ConfigurationIssue) bool {
		return issue.Code == "invalid_workflow_migration_role_mapping"
	}) {
		t.Fatalf("workflow upgrade accepted a mapping into an inactive role: %+v", migration)
	}
	upgrade.Records[0].RoleMappings = nil
	migration, err = previewWorkItemWorkflowMigration(repo, ctx, admin, project.ID, upgrade)
	must(t, err)
	if !migration.CanApply {
		t.Fatalf("workflow upgrade blocked the existing active roles: %+v", migration)
	}
	_, err = applyWorkItemWorkflowMigration(repo, ctx, admin, project.ID, upgrade, migration.PreviewHash)
	must(t, err)
	migrated, err := readWorkItemRecord(repo, ctx, admin, project.ID, manual.ID)
	must(t, err)
	assertRoles(migrated, "developer")
	if migrated.WorkflowID != "hotfix" || !slices.Equal(migrated.RoleAssignments["developer"], []string{editor.MemberID}) {
		t.Fatalf("upgrade lost active role or selected workflow: %+v", migrated)
	}

	applied, err := store.PlanningForTest(repo).ApplyTaskTemplate(ctx, admin, project.ID, routed.ID, "review-pack", store.ApplyTaskTemplateInput{})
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
	appRecord, err := readWorkItemRecord(repo, ctx, admin, project.ID, appItem.ID)
	must(t, err)
	assertRoles(appRecord, roleID)
}
