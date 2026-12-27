package definition_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	definitionmodel "github.com/AsterLabsHQ/aster-server/internal/biz/definition/model"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/definitionfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/planningfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/workitemfixture"
)

func TestBusinessLineRoleAppearanceOnPostgres(t *testing.T) {
	ctx := t.Context()
	repo := projectfixture.New(pgfixture.Open(t, ctx))
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	editor := testworld.Actor{TenantID: admin.TenantID, MemberID: "chen"}
	source, err := repo.Definition.CreateSpace(ctx, definitionActorForTest(admin), "角色条件模板来源")
	must(t, err)
	target, err := repo.Definition.CreateSpace(ctx, definitionActorForTest(admin), "目标业务空间")
	must(t, err)
	installLine := func(spaceID, lineID string) {
		t.Helper()
		_, err := repo.Definition.ReplaceSpaceBusinessLines(ctx, definitionActorForTest(admin), spaceID, definitionfixture.ReplaceBusinessLineDirectoryInput{
			Items: []definitionmodel.BusinessLineDefinition{{ID: lineID, Name: "审查业务", Active: true, RoutingKey: "review"}},
		})
		must(t, err)
	}
	installLine(source.ID, "source-line")
	installLine(target.ID, "target-line")

	config := projectfixture.RecordFlowDefinition()
	issue, task := &config.Types[0], &config.Types[1]
	issue.BusinessLineForm = &configmodel.ProjectBusinessLineForm{CreateMode: "optional"}
	issue.CreateFormID = "appearance-create"
	issue.RoleAppearancePolicies = map[string]configmodel.RoleAppearancePolicy{
		"qa": {Mode: "conditional", Groups: []configmodel.RoleAppearanceGroup{{
			BusinessLineKey: "review",
			Conditions:      []configmodel.ProjectFormCondition{{FieldID: "switch", Equals: json.RawMessage("true")}},
		}}},
		"developer": {Mode: "manual"},
	}
	roleRules := []configmodel.RoleDefaultRule{
		{ID: "qa-default", RoleID: "qa", BindingKey: "qa-team"},
		{ID: "developer-default", RoleID: "developer", BindingKey: "dev-team"},
	}
	issue.RoleDefaultRules = roleRules
	task.BusinessLineForm = &configmodel.ProjectBusinessLineForm{CreateMode: "hidden", DefaultRoutingKey: "review"}
	task.RoleIDs = append(task.RoleIDs, "qa")
	task.RoleAppearancePolicies = map[string]configmodel.RoleAppearancePolicy{
		"qa":        {Mode: "conditional", Groups: []configmodel.RoleAppearanceGroup{{BusinessLineKey: "review"}}},
		"developer": {Mode: "manual"},
	}
	task.RoleDefaultRules = slices.Clone(roleRules)
	config.Forms = append(config.Forms, configmodel.ProjectForm{ID: "appearance-create", Key: "appearance-create",
		Name: "按条件启用角色", TypeID: "issue", Context: "create", RequiredRoleIDs: []string{"qa"}})

	template, err := repo.Definition.CreateTemplate(ctx, definitionActorForTest(admin), configmodel.CreateTemplateInput{
		Name: "业务线角色条件", SpaceID: source.ID, DraftOnly: true,
	})
	must(t, err)
	draft, err := repo.Definition.SaveTemplateDraft(ctx, definitionActorForTest(admin), template.ID, configmodel.SaveProjectTemplateDraftInput{
		DraftRevision: 1, Name: template.Name, Definition: &config,
	})
	must(t, err)
	simulation, err := repo.Definition.SimulateTemplateDraft(ctx, definitionActorForTest(admin), template.ID, configmodel.TemplateSimulationInput{
		DraftRevision: draft.DraftRevision, TypeID: "issue", BusinessLineID: "source-line",
		RoleAppearanceOverrides: map[string]bool{"developer": true},
		RoleAssignments:         map[string][]string{"qa": {"simulated-qa"}},
	})
	must(t, err)
	if simulation.CreationIssue != nil || len(simulation.RoleDefinitions) != 2 {
		t.Fatalf("simulation did not evaluate active roles against sample inputs: %+v", simulation)
	}
	_, err = repo.Definition.PublishTemplateDraft(ctx, definitionActorForTest(admin), template.ID, configmodel.PublishProjectTemplateDraftInput{DraftRevision: draft.DraftRevision})
	must(t, err)
	release := publishDefinitionTemplate(t, repo, admin, target.ID, config)
	roleID, fieldID := "qa", "switch"
	must(t, err)
	input := configmodel.CreateProjectInput{Name: "按条件参与项目", SpaceID: target.ID, TemplateID: release.ID, TemplateRevision: release.Revision}
	preview, err := previewProjectInOwnSpace(repo, ctx, admin, input)
	must(t, err)
	if routing := preview.Dependencies.BusinessLineRouting; !preview.CanCreate || routing == nil ||
		!slices.ContainsFunc(routing.Bindings, func(binding configmodel.ProjectCreationRoutingBinding) bool {
			return binding.Key == "review" && slices.Equal(binding.BusinessLineIDs, []string{"target-line"})
		}) {
		t.Fatalf("the destination alias did not appear in project preview: %+v", preview)
	}
	input.PreviewHash = preview.PreviewHash
	project, err := repo.Definition.CreateProject(ctx, definitionActorForTest(admin), input)
	must(t, err)
	for _, member := range []string{editor.MemberID, "zhou"} {
		_, err = repo.Definition.SetProjectMember(ctx, definitionActorForTest(admin), project.ID, member, "editor")
		must(t, err)
	}
	cfg, err := repo.Definition.Config(ctx, definitionActorForTest(admin), project.ID)
	must(t, err)
	cfg.TaskTemplates = []configmodel.TaskTemplate{{
		ID: "review-pack", Name: "质量复核工序", ParentTypeID: "issue",
		Items: []configmodel.TaskTemplateItem{{ID: "review-task", TypeID: "task", Title: "执行复核"}},
	}}
	cfg, err = repo.Definition.PublishConfig(ctx, definitionActorForTest(admin), project.ID, projectContent(cfg))
	must(t, err)

	create := func(actor testworld.Actor, input workitemmodel.CreateWorkItemInput, key string) (workitemmodel.Record, error) {
		input.TypeID, input.Title = "issue", "角色条件验收"
		return repo.WorkItems.CreateWorkItem(ctx, workItemActor(actor), project.ID, input, key)
	}
	_, err = create(editor, workitemmodel.CreateWorkItemInput{BusinessLineID: "target-line"}, "")
	requireDomainError(t, err, http.StatusBadRequest, "create_form_required_role")
	_, err = repo.WorkItems.ReplaceProjectRoleDefaultBindings(ctx, workItemActor(admin), project.ID, workitemfixture.ReplaceProjectRoleDefaultBindingsInput{
		Bindings: []workitemfixture.ProjectRoleDefaultBinding{
			{Key: "qa-team", MemberIDs: []string{"zhou"}}, {Key: "dev-team", MemberIDs: []string{editor.MemberID}},
		},
	})
	must(t, err)
	form, err := repo.WorkItems.CreateRecordForm(ctx, workItemActor(editor), project.ID, "issue")
	must(t, err)
	if form.CanAssignRoles || len(form.RoleDefinitions) != 2 || form.RoleAppearancePolicies[roleID].Mode != "conditional" ||
		string(form.ConditionValues[fieldID]) != "true" {
		t.Fatalf("editor create form omitted its authorized preview inputs: %+v", form)
	}
	assertRoles := func(record workitemmodel.Record, expected ...string) {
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
	ordinary, err := create(editor, workitemmodel.CreateWorkItemInput{}, "appearance-ordinary")
	must(t, err)
	assertRoles(ordinary)
	if len(ordinary.RoleAssignments) != 0 {
		t.Fatalf("inactive roles received default people: %+v", ordinary.RoleAssignments)
	}
	_, err = create(admin, workitemmodel.CreateWorkItemInput{RoleAssignments: map[string][]string{roleID: {"zhou"}}}, "")
	requireDomainError(t, err, http.StatusBadRequest, "inactive_record_role")
	_, err = create(editor, workitemmodel.CreateWorkItemInput{RoleAppearanceOverrides: map[string]bool{roleID: true}}, "")
	requireDomainError(t, err, http.StatusBadRequest, "invalid_role_appearance_override")

	command := workitemmodel.CreateWorkItemInput{BusinessLineID: "target-line", RoleAppearanceOverrides: map[string]bool{"developer": true}}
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
	ordinary, err = repo.WorkItems.Record(ctx, workItemActor(admin), project.ID, ordinary.ID)
	must(t, err)
	assertRoles(ordinary)
	_, err = repo.WorkItems.UpdateRecord(ctx, workItemActor(admin), project.ID, ordinary.ID, workitemtx.UpdateRecordTxInput{
		Revision: ordinary.Revision, RoleAssignments: map[string][]string{roleID: {"zhou"}},
	})
	requireStatus(t, err, http.StatusBadRequest)

	manual, err := create(editor, workitemmodel.CreateWorkItemInput{RoleAppearanceOverrides: map[string]bool{"developer": true}}, "")
	must(t, err)
	upgrade := workitemmodel.RecordWorkflowMigrationInput{
		ExpectedConfigRevision: cfg.Revision,
		Records: []workitemmodel.RecordWorkflowMigrationRecordInput{{
			RecordID: manual.ID, ExpectedRevision: currentWorkItemRevision(t, repo, admin, project.ID, manual.ID), TargetWorkflowID: "hotfix", TargetStatusID: "triage",
			RoleMappings: []workitemmodel.RecordWorkflowMigrationRoleMapping{{SourceRoleID: "developer", TargetRoleID: roleID}},
		}},
	}
	migration, err := repo.WorkItems.PreviewRecordWorkflowMigration(ctx, workItemActor(admin), project.ID, upgrade)
	must(t, err)
	if migration.CanApply || !slices.ContainsFunc(migration.Items[0].Issues, func(issue configmodel.ConfigurationIssue) bool {
		return issue.Code == "invalid_workflow_migration_role_mapping"
	}) {
		t.Fatalf("workflow upgrade accepted a mapping into an inactive role: %+v", migration)
	}
	upgrade.Records[0].RoleMappings = nil
	migration, err = repo.WorkItems.PreviewRecordWorkflowMigration(ctx, workItemActor(admin), project.ID, upgrade)
	must(t, err)
	if !migration.CanApply {
		t.Fatalf("workflow upgrade blocked the existing active roles: %+v", migration)
	}
	_, err = repo.WorkItems.ApplyRecordWorkflowMigration(ctx, workItemActor(admin), project.ID, upgrade, migration.PreviewHash)
	must(t, err)
	migrated, err := repo.WorkItems.Record(ctx, workItemActor(admin), project.ID, manual.ID)
	must(t, err)
	assertRoles(migrated, "developer")
	if migrated.WorkflowID != "hotfix" || !slices.Equal(migrated.RoleAssignments["developer"], []string{editor.MemberID}) {
		t.Fatalf("upgrade lost active role or selected workflow: %+v", migrated)
	}

	applied, err := repo.Planning.ApplyTaskTemplate(ctx, planningActor(admin), project.ID, routed.ID, "review-pack", planningfixture.ApplyTaskTemplateInput{})
	must(t, err)
	if len(applied.Items) != 1 || applied.Items[0].BusinessLineID != "target-line" {
		t.Fatalf("generated task missed its hidden line: %+v", applied)
	}
	assertRoles(applied.Items[0], roleID)
	if !slices.Equal(applied.Items[0].RoleAssignments[roleID], []string{"zhou"}) {
		t.Fatalf("activated task role did not receive its defaults: %+v", applied.Items[0].RoleAssignments)
	}

	scopes := []string{"work_items:read", "work_items:write"}
	credential := installLinkTestApplication(t, repo, admin, project, "按条件创建事项", "editor", scopes)
	app := issueEventTestPrincipal(t, repo, credential, scopes)
	_, err = create(app, command, "")
	requireStatus(t, err, http.StatusForbidden)
	appItem, err := create(app, workitemmodel.CreateWorkItemInput{BusinessLineID: "target-line"}, "")
	must(t, err)
	appRecord, err := repo.WorkItems.Record(ctx, workItemActor(admin), project.ID, appItem.ID)
	must(t, err)
	assertRoles(appRecord, roleID)
}
