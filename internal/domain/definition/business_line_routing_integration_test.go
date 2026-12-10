package definition_test

import (
	"encoding/json"
	"net/http"
	"reflect"
	"slices"
	"testing"

	"ones.local/backend/internal/definitionkit"
	"ones.local/backend/internal/definitionkit/configmodel"
	"ones.local/backend/internal/platform/schema"
	"ones.local/backend/internal/testworld"
	"ones.local/backend/internal/testworld/definitionfixture"
	"ones.local/backend/internal/testworld/pgfixture"
	"ones.local/backend/internal/testworld/projectfixture"
	"ones.local/backend/internal/testworld/workitemfixture"
	"ones.local/backend/internal/workitemkit"
)

func TestBusinessLineRoutingThroughImportedTemplateOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	repo := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	editor := testworld.Actor{TenantID: admin.TenantID, MemberID: "chen"}
	source, err := repo.Definition.CreateSpace(ctx, definitionActorForTest(admin), "流程规则来源")
	must(t, err)
	target, err := repo.Definition.CreateSpace(ctx, definitionActorForTest(admin), "使用本地业务线")
	must(t, err)
	writeDirectory := func(spaceID string, revision int64, lines []definitionkit.BusinessLineDefinition) definitionkit.BusinessLineDirectory {
		t.Helper()
		directory, err := repo.Definition.ReplaceSpaceBusinessLines(ctx, definitionActorForTest(admin), spaceID, definitionfixture.ReplaceBusinessLineDirectoryInput{
			Revision: revision, Items: lines,
		})
		must(t, err)
		return directory
	}
	writeDirectory(source.ID, 0, []definitionkit.BusinessLineDefinition{
		{ID: "source-incident", Name: "原空间响应", Active: true, RoutingKey: "incident"},
	})
	lines := []definitionkit.BusinessLineDefinition{
		{ID: "team", Name: "目标空间客户团队", Active: true},
		{ID: "unmapped-child", Name: "跟进", Active: true, ParentID: "team"},
		{ID: "alternate", Name: "应急协作", Active: true},
		{ID: "archived", Name: "旧业务"},
		{ID: "historical", Name: "历史应急", Active: true, ParentID: "archived", RoutingKey: "incident"},
	}
	initialDirectory := writeDirectory(target.ID, 0, lines)

	config := projectfixture.RecordFlowDefinition()
	config.Types[0].WorkflowSelectionRules = []configmodel.WorkflowSelectionRule{
		{ID: "incident-no-regression", WorkflowID: "ordinary", BusinessLineKey: "incident",
			Conditions: []configmodel.ProjectFormCondition{{FieldID: "switch", Equals: json.RawMessage(`false`)}}},
		{ID: "incident", WorkflowID: "hotfix", BusinessLineKey: "incident"},
	}
	config.Types[0].RoleDefaultRules = []configmodel.RoleDefaultRule{
		{ID: "incident-qa", RoleID: "qa", WorkflowID: "hotfix", BusinessLineKey: "incident", BindingKey: "incident-team"},
		{ID: "standard-qa", RoleID: "qa", BindingKey: "standard-team"},
	}
	template, err := repo.Definition.CreateTemplate(ctx, definitionActorForTest(admin), configmodel.CreateTemplateInput{
		SpaceID: source.ID, Name: "按业务线复用的模板", DraftOnly: true,
	})
	must(t, err)
	draft, err := repo.Definition.SaveTemplateDraft(ctx, definitionActorForTest(admin), template.ID, configmodel.SaveProjectTemplateDraftInput{
		DraftRevision: 1, Name: template.Name, Definition: &config,
	})
	must(t, err)
	simulation := configmodel.TemplateSimulationInput{DraftRevision: draft.DraftRevision, TypeID: "issue", BusinessLineID: "source-incident"}
	simulated, err := repo.Definition.SimulateTemplateDraft(ctx, definitionActorForTest(admin), template.ID, simulation)
	must(t, err)
	if simulated.WorkflowID != "hotfix" || simulated.CreationIssue != nil || simulated.BusinessLineID != simulation.BusinessLineID {
		t.Fatalf("draft simulation did not use the source directory: %+v", simulated)
	}
	simulation.BusinessLineID = "team"
	_, err = repo.Definition.SimulateTemplateDraft(ctx, definitionActorForTest(admin), template.ID, simulation)
	requireDomainError(t, err, http.StatusBadRequest, "invalid_business_line")
	_, err = repo.Definition.PublishTemplateDraft(ctx, definitionActorForTest(admin), template.ID, configmodel.PublishProjectTemplateDraftInput{DraftRevision: draft.DraftRevision})
	must(t, err)
	release := publishDefinitionTemplate(t, repo, admin, target.ID, config)
	must(t, err)
	build := configmodel.CreateProjectInput{Name: "采用跨空间规则", SpaceID: target.ID, TemplateID: release.ID, TemplateRevision: release.Revision}
	before, err := previewProjectInOwnSpace(repo, ctx, admin, build)
	must(t, err)
	if routing := before.Dependencies.BusinessLineRouting; !before.CanCreate || routing == nil ||
		!reflect.DeepEqual(routing.Bindings, []configmodel.ProjectCreationRoutingBinding{{Key: "incident", BusinessLineIDs: []string{}}}) ||
		!slices.ContainsFunc(before.Issues, func(issue configmodel.ConfigurationIssue) bool {
			return issue.Code == "project_creation_business_line_routing_unmapped"
		}) {
		t.Fatalf("preflight did not report the unbound destination alias: %+v", before)
	}
	lines[0].RoutingKey, lines[2].RoutingKey = "incident", "incident"
	mapped := writeDirectory(target.ID, initialDirectory.Revision, lines)
	build.PreviewHash = before.PreviewHash
	_, err = repo.Definition.CreateProject(ctx, definitionActorForTest(admin), build)
	requireDomainError(t, err, http.StatusConflict, "stale_project_creation_preview")
	build.PreviewHash = ""
	after, err := previewProjectInOwnSpace(repo, ctx, admin, build)
	must(t, err)
	if routing := after.Dependencies.BusinessLineRouting; !after.CanCreate || routing == nil || routing.DirectoryRevision != mapped.Revision ||
		!reflect.DeepEqual(routing.Bindings, []configmodel.ProjectCreationRoutingBinding{{Key: "incident", BusinessLineIDs: []string{"alternate", "team"}}}) {
		t.Fatalf("preflight did not use only effectively active target lines: %+v", after)
	}
	build.PreviewHash = after.PreviewHash
	project, err := repo.Definition.CreateProject(ctx, definitionActorForTest(admin), build)
	must(t, err)
	_, err = repo.Definition.SetProjectMember(ctx, definitionActorForTest(admin), project.ID, editor.MemberID, "editor")
	must(t, err)
	_, err = repo.WorkItems.ReplaceProjectRoleDefaultBindings(ctx, workItemActor(admin), project.ID, workitemfixture.ReplaceProjectRoleDefaultBindingsInput{
		Bindings: []workitemfixture.ProjectRoleDefaultBinding{
			{Key: "incident-team", MemberIDs: []string{editor.MemberID}},
			{Key: "standard-team", MemberIDs: []string{admin.MemberID}},
		},
	})
	must(t, err)

	hotfix := "hotfix"
	input := workitemkit.CreateWorkItemInput{
		TypeID: "issue", Title: "目标业务线的事项", BusinessLineID: "alternate",
		ExpectedBusinessLineDirectoryRevision: &mapped.Revision, ExpectedWorkflowID: &hotfix,
	}
	first, err := repo.WorkItems.CreateRecord(ctx, workItemActor(editor), project.ID, input, "business-line-routing")
	must(t, err)
	assertRoute := func(item workitemkit.Record, workflowID, qa string) {
		t.Helper()
		if item.WorkflowID != workflowID || !slices.Equal(item.RoleAssignments["qa"], []string{qa}) {
			t.Fatalf("unexpected route or default role on %+v", item)
		}
	}
	assertRoute(first, "hotfix", editor.MemberID)
	for _, command := range []workitemkit.CreateWorkItemInput{
		{BusinessLineID: "alternate", Values: map[string]json.RawMessage{"switch": json.RawMessage(`false`)}},
		{BusinessLineID: "unmapped-child"},
		{BusinessLineID: "alternate", WorkflowID: "ordinary"},
		{},
	} {
		command.TypeID, command.Title = "issue", "常规事项"
		item, err := repo.WorkItems.CreateRecord(ctx, workItemActor(editor), project.ID, command, "")
		must(t, err)
		assertRoute(item, "ordinary", admin.MemberID)
	}
	_, err = repo.WorkItems.CreateRecord(ctx, workItemActor(editor), project.ID, workitemkit.CreateWorkItemInput{TypeID: "issue", Title: "外部 ID", BusinessLineID: "source-incident"}, "")
	requireDomainError(t, err, http.StatusBadRequest, "invalid_business_line")

	lines[0].RoutingKey = ""
	lines[2].Active = false
	latest := writeDirectory(target.ID, mapped.Revision, lines)
	withoutRouting, err := repo.WorkItems.CreateRecord(ctx, workItemActor(editor), project.ID, workitemkit.CreateWorkItemInput{
		TypeID: "issue", Title: "已清除路由的有效业务线", BusinessLineID: "team",
		ExpectedBusinessLineDirectoryRevision: &latest.Revision,
	}, "")
	must(t, err)
	assertRoute(withoutRouting, "ordinary", admin.MemberID)
	_, err = repo.WorkItems.CreateRecord(ctx, workItemActor(editor), project.ID, input, "stale-new-record")
	requireDomainError(t, err, http.StatusConflict, "stale_business_line_directory_revision")
	input.ExpectedBusinessLineDirectoryRevision = &latest.Revision
	_, err = repo.WorkItems.CreateRecord(ctx, workItemActor(editor), project.ID, input, "stale-new-record")
	requireDomainError(t, err, http.StatusBadRequest, "invalid_business_line")
	replayed, err := repo.WorkItems.CreateRecord(ctx, workItemActor(editor), project.ID, input, "business-line-routing")
	must(t, err)
	if replayed.ID != first.ID || replayed.WorkflowID != first.WorkflowID {
		t.Fatalf("successful idempotent receipt changed after directory revision: %+v", replayed)
	}
	newLine := "unmapped-child"
	moved, err := repo.WorkItems.UpdateRecord(ctx, workItemActor(editor), project.ID, first.ID, workitemkit.UpdateRecordTxInput{Revision: first.Revision, BusinessLineID: &newLine})
	must(t, err)
	if moved.BusinessLineID != newLine {
		t.Fatalf("record retained old classification after edit: %+v", moved)
	}
	assertRoute(moved, "hotfix", editor.MemberID)
}
