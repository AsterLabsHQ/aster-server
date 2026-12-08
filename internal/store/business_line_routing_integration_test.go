package store_test

import (
	"encoding/json"
	"net/http"
	"reflect"
	"slices"
	"testing"

	"ones.local/backend/internal/store"
	"ones.local/backend/internal/testworld/definitionfixture"
	"ones.local/backend/internal/testworld/workitemfixture"
)

func TestBusinessLineRoutingThroughImportedTemplateOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := newDefinitionTestStore(db)
	admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	editor := store.Principal{TenantID: admin.TenantID, MemberID: "chen"}
	source, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(admin), "流程规则来源")
	must(t, err)
	target, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(admin), "使用本地业务线")
	must(t, err)
	writeDirectory := func(spaceID string, revision int64, lines []store.BusinessLineDefinition) store.BusinessLineDirectory {
		t.Helper()
		directory, err := definitionServiceForTest(repo).ReplaceSpaceBusinessLines(ctx, definitionActorForTest(admin), spaceID, definitionfixture.ReplaceBusinessLineDirectoryInput{
			Revision: revision, Items: lines,
		})
		must(t, err)
		return directory
	}
	writeDirectory(source.ID, 0, []store.BusinessLineDefinition{
		{ID: "source-incident", Name: "原空间响应", Active: true, RoutingKey: "incident"},
	})
	lines := []store.BusinessLineDefinition{
		{ID: "team", Name: "目标空间客户团队", Active: true},
		{ID: "unmapped-child", Name: "跟进", Active: true, ParentID: "team"},
		{ID: "alternate", Name: "应急协作", Active: true},
		{ID: "archived", Name: "旧业务"},
		{ID: "historical", Name: "历史应急", Active: true, ParentID: "archived", RoutingKey: "incident"},
	}
	initialDirectory := writeDirectory(target.ID, 0, lines)

	config := recordFlowTestConfiguration()
	config.Types[0].WorkflowSelectionRules = []store.WorkflowSelectionRule{
		{ID: "incident-no-regression", WorkflowID: "ordinary", BusinessLineKey: "incident",
			Conditions: []store.ProjectFormCondition{{FieldID: "switch", Equals: json.RawMessage(`false`)}}},
		{ID: "incident", WorkflowID: "hotfix", BusinessLineKey: "incident"},
	}
	config.Types[0].RoleDefaultRules = []store.RoleDefaultRule{
		{ID: "incident-qa", RoleID: "qa", WorkflowID: "hotfix", BusinessLineKey: "incident", BindingKey: "incident-team"},
		{ID: "standard-qa", RoleID: "qa", BindingKey: "standard-team"},
	}
	template, err := definitionServiceForTest(repo).CreateTemplate(ctx, definitionActorForTest(admin), store.CreateTemplateInput{
		SpaceID: source.ID, Name: "按业务线复用的模板", DraftOnly: true,
	})
	must(t, err)
	draft, err := definitionServiceForTest(repo).SaveTemplateDraft(ctx, definitionActorForTest(admin), template.ID, store.SaveProjectTemplateDraftInput{
		DraftRevision: 1, Name: template.Name, Definition: &config,
	})
	must(t, err)
	simulation := store.TemplateSimulationInput{DraftRevision: draft.DraftRevision, TypeID: "issue", BusinessLineID: "source-incident"}
	simulated, err := definitionServiceForTest(repo).SimulateTemplateDraft(ctx, definitionActorForTest(admin), template.ID, simulation)
	must(t, err)
	if simulated.WorkflowID != "hotfix" || simulated.CreationIssue != nil || simulated.BusinessLineID != simulation.BusinessLineID {
		t.Fatalf("draft simulation did not use the source directory: %+v", simulated)
	}
	simulation.BusinessLineID = "team"
	_, err = definitionServiceForTest(repo).SimulateTemplateDraft(ctx, definitionActorForTest(admin), template.ID, simulation)
	requireDomainError(t, err, http.StatusBadRequest, "invalid_business_line")
	_, err = definitionServiceForTest(repo).PublishTemplateDraft(ctx, definitionActorForTest(admin), template.ID, store.PublishProjectTemplateDraftInput{DraftRevision: draft.DraftRevision})
	must(t, err)
	release := publishDefinitionFixture(t, repo, admin, target.ID, config)
	must(t, err)
	build := definitionProjectInput(t, repo, admin, "采用跨空间规则", target.ID, release.Revision)
	before, err := previewProjectInOwnSpace(repo, ctx, admin, build)
	must(t, err)
	if routing := before.Dependencies.BusinessLineRouting; !before.CanCreate || routing == nil ||
		!reflect.DeepEqual(routing.Bindings, []store.ProjectCreationRoutingBinding{{Key: "incident", BusinessLineIDs: []string{}}}) ||
		!slices.ContainsFunc(before.Issues, func(issue store.ConfigurationIssue) bool {
			return issue.Code == "project_creation_business_line_routing_unmapped"
		}) {
		t.Fatalf("preflight did not report the unbound destination alias: %+v", before)
	}
	lines[0].RoutingKey, lines[2].RoutingKey = "incident", "incident"
	mapped := writeDirectory(target.ID, initialDirectory.Revision, lines)
	build.PreviewHash = before.PreviewHash
	_, err = createProjectFromDefinition(ctx, repo, admin, build, release.Revision)
	requireDomainError(t, err, http.StatusConflict, "stale_project_creation_preview")
	build.PreviewHash = ""
	after, err := previewProjectInOwnSpace(repo, ctx, admin, build)
	must(t, err)
	if routing := after.Dependencies.BusinessLineRouting; !after.CanCreate || routing == nil || routing.DirectoryRevision != mapped.Revision ||
		!reflect.DeepEqual(routing.Bindings, []store.ProjectCreationRoutingBinding{{Key: "incident", BusinessLineIDs: []string{"alternate", "team"}}}) {
		t.Fatalf("preflight did not use only effectively active target lines: %+v", after)
	}
	build.PreviewHash = after.PreviewHash
	project, err := createProjectFromDefinition(ctx, repo, admin, build, release.Revision)
	must(t, err)
	_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), project.ID, editor.MemberID, "editor")
	must(t, err)
	_, err = workItemServiceForTest(repo).ReplaceProjectRoleDefaultBindings(ctx, workItemActorForTest(admin), project.ID, workitemfixture.ReplaceProjectRoleDefaultBindingsInput{
		Bindings: []workitemfixture.ProjectRoleDefaultBinding{
			{Key: "incident-team", MemberIDs: []string{editor.MemberID}},
			{Key: "standard-team", MemberIDs: []string{admin.MemberID}},
		},
	})
	must(t, err)

	hotfix := "hotfix"
	input := store.CreateRecordInput{
		TypeID: "issue", Title: "目标业务线的事项", BusinessLineID: "alternate",
		ExpectedBusinessLineDirectoryRevision: &mapped.Revision, ExpectedWorkflowID: &hotfix,
	}
	first, err := createRecordForTest(repo, ctx, editor, project.ID, input, "business-line-routing")
	must(t, err)
	assertRoute := func(item store.Record, workflowID, qa string) {
		t.Helper()
		if item.WorkflowID != workflowID || !slices.Equal(item.RoleAssignments["qa"], []string{qa}) {
			t.Fatalf("unexpected route or default role on %+v", item)
		}
	}
	assertRoute(first, "hotfix", editor.MemberID)
	for _, command := range []store.CreateRecordInput{
		{BusinessLineID: "alternate", Values: map[string]json.RawMessage{"switch": json.RawMessage(`false`)}},
		{BusinessLineID: "unmapped-child"},
		{BusinessLineID: "alternate", WorkflowID: "ordinary"},
		{},
	} {
		command.TypeID, command.Title = "issue", "常规事项"
		item, err := createRecordForTest(repo, ctx, editor, project.ID, command, "")
		must(t, err)
		assertRoute(item, "ordinary", admin.MemberID)
	}
	_, err = createRecordForTest(repo, ctx, editor, project.ID, store.CreateRecordInput{TypeID: "issue", Title: "外部 ID", BusinessLineID: "source-incident"}, "")
	requireDomainError(t, err, http.StatusBadRequest, "invalid_business_line")

	lines[0].RoutingKey = ""
	lines[2].Active = false
	latest := writeDirectory(target.ID, mapped.Revision, lines)
	withoutRouting, err := createRecordForTest(repo, ctx, editor, project.ID, store.CreateRecordInput{
		TypeID: "issue", Title: "已清除路由的有效业务线", BusinessLineID: "team",
		ExpectedBusinessLineDirectoryRevision: &latest.Revision,
	}, "")
	must(t, err)
	assertRoute(withoutRouting, "ordinary", admin.MemberID)
	_, err = createRecordForTest(repo, ctx, editor, project.ID, input, "stale-new-record")
	requireDomainError(t, err, http.StatusConflict, "stale_business_line_directory_revision")
	input.ExpectedBusinessLineDirectoryRevision = &latest.Revision
	_, err = createRecordForTest(repo, ctx, editor, project.ID, input, "stale-new-record")
	requireDomainError(t, err, http.StatusBadRequest, "invalid_business_line")
	replayed, err := createRecordForTest(repo, ctx, editor, project.ID, input, "business-line-routing")
	must(t, err)
	if replayed.ID != first.ID || replayed.WorkflowID != first.WorkflowID {
		t.Fatalf("successful idempotent receipt changed after directory revision: %+v", replayed)
	}
	newLine := "unmapped-child"
	moved, err := updateRecordForTest(repo, ctx, editor, project.ID, first.ID, store.UpdateRecordInput{Revision: first.Revision, BusinessLineID: &newLine})
	must(t, err)
	if moved.BusinessLineID != newLine {
		t.Fatalf("record retained old classification after edit: %+v", moved)
	}
	assertRoute(moved, "hotfix", editor.MemberID)
}
