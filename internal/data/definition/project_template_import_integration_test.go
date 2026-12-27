package definition_test

import (
	"encoding/json"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"

	automationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/automation/model"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestProjectTemplateImportOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	repo := projectfixture.New(db)
	owner := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	editor := testworld.Actor{TenantID: owner.TenantID, MemberID: "zhou", RequestID: "import-templates"}
	sourceSpace, err := repo.Definition.CreateSpace(ctx, definitionActorForTest(owner), "业务来源空间")
	must(t, err)
	targetSpace, err := repo.Definition.CreateSpace(ctx, definitionActorForTest(owner), "组合模板空间")
	must(t, err)
	for _, id := range []string{sourceSpace.ID, targetSpace.ID} {
		_, err := repo.Definition.SetSpaceMember(ctx, definitionActorForTest(owner), id, editor.MemberID, "admin")
		must(t, err)
	}
	createDraft := func(spaceID, name string) configmodel.Template {
		t.Helper()
		result, err := repo.Definition.CreateTemplate(ctx, definitionActorForTest(owner), configmodel.CreateTemplateInput{
			SpaceID: spaceID, Name: name, DraftOnly: true,
		})
		must(t, err)
		return result
	}
	definition := projectfixture.SampleDefinition()
	definition.Types[0].WorkflowSelectionRules = []configmodel.WorkflowSelectionRule{{
		ID: "urgent-hotfix", WorkflowID: "hotfix", Conditions: []configmodel.ProjectFormCondition{
			{FieldID: "priority", Equals: json.RawMessage(`"urgent"`)},
		},
	}}
	definition.Types = append(definition.Types, configmodel.ProjectWorkItemType{ID: "repair-task", Key: "repair-task", Name: "修复工序", IsTask: true})
	modules := []configmodel.Module{{ID: "bugs", TypeID: "bug", Name: "缺陷导航", DefaultViewID: "bug-view"}}
	views := []configmodel.ProjectTemplateSharedView{{SourceID: "bug-view", ViewInput: configmodel.ViewInput{
		Name: "打开的缺陷", TypeID: "bug", Mode: "list", Visibility: "shared", StatusID: "open",
	}}}
	tasks := []configmodel.TaskTemplate{{ID: "repair-pack", Name: "修复工序模板", ParentTypeID: "bug",
		CreateCondition: &configmodel.TaskTemplateCreateCondition{FieldID: "priority", OptionID: "urgent", Priority: 10},
		Items:           []configmodel.TaskTemplateItem{{ID: "fix", TypeID: "repair-task", Title: "修复", AssigneeRoleID: "developer"}},
	}}
	automations := []configmodel.AutomationTemplate{{ID: "fill-evidence", Name: "记录待验证",
		Trigger: automationmodel.AutomationTrigger{EventType: "work_item.created", TypeID: "bug"},
		Actions: []automationmodel.AutomationAction{{Kind: "set_fields", Values: map[string]json.RawMessage{"evidence": json.RawMessage(`"待验证"`)}}},
	}}
	source := createDraft(sourceSpace.ID, "研发模板")
	sourceDraft, err := repo.Definition.SaveTemplateDraft(ctx, definitionActorForTest(owner), source.ID, configmodel.SaveProjectTemplateDraftInput{
		DraftRevision: 1, Name: source.Name, Definition: &definition, Modules: &modules,
		TaskTemplates: &tasks, SharedViews: &views, AutomationTemplates: &automations,
	})
	must(t, err)
	first, err := repo.Definition.PublishTemplateDraft(ctx, definitionActorForTest(owner), source.ID, configmodel.PublishProjectTemplateDraftInput{DraftRevision: sourceDraft.DraftRevision})
	must(t, err)
	modules[0].Name = "新版本导航"
	tasks[0].ID, tasks[0].Name = "alternate-repair-pack", "另一套修复工序"
	sourceDraft, err = repo.Definition.SaveTemplateDraft(ctx, definitionActorForTest(owner), source.ID, configmodel.SaveProjectTemplateDraftInput{
		DraftRevision: sourceDraft.DraftRevision, Name: source.Name, Modules: &modules, TaskTemplates: &tasks,
	})
	must(t, err)
	updated, err := repo.Definition.PublishTemplateDraft(ctx, definitionActorForTest(owner), source.ID, configmodel.PublishProjectTemplateDraftInput{DraftRevision: sourceDraft.DraftRevision})
	must(t, err)

	priority := definition.Fields[0]
	priority.ID = "local-priority"
	localDefinition := configmodel.ProjectDefinition{Fields: []configmodel.ProjectField{priority,
		{ID: "evidence", Key: "evidence", Name: "本地评分", Kind: "number"}}}
	target := createDraft(targetSpace.ID, "组合草稿")
	unfinished := []configmodel.Module{{ID: "future", TypeID: "future-type", Name: "待定义模块"}}
	before, err := repo.Definition.SaveTemplateDraft(ctx, definitionActorForTest(owner), target.ID, configmodel.SaveProjectTemplateDraftInput{
		DraftRevision: 1, Name: target.Name, Definition: &localDefinition, Modules: &unfinished,
	})
	must(t, err)
	spaceBefore, err := saveNamedTemplateFixture(ctx, repo, owner, configmodel.CreateTemplateInput{
		SpaceID: targetSpace.ID, Name: "同空间独立草稿",
	}, localDefinition)
	must(t, err)
	input := configmodel.ProjectTemplateImportInput{
		SourceTemplateID: source.ID, SourceTemplateRevision: first.Revision, ExpectedDraftRevision: before.DraftRevision,
		Selections: []configmodel.ProjectTemplateImportReference{{Kind: "module", ID: "bugs"}, {Kind: "taskTemplate", ID: "repair-pack"}, {Kind: "relation", ID: "issue_requirement"},
			{Kind: "automationTemplate", ID: "fill-evidence"}},
	}
	blocked, err := repo.Definition.PreviewProjectTemplateImport(ctx, definitionActorForTest(editor), target.ID, input)
	must(t, err)
	if blocked.CanImport || blocked.PreviewHash != "" || !slices.ContainsFunc(blocked.Items, func(item configmodel.ProjectTemplateImportItem) bool {
		return item.Kind == "field" && item.ID == "evidence" && item.Action == "conflict" && !item.Selected
	}) {
		t.Fatalf("expected dependency conflict: %+v", blocked)
	}
	input.Renames = []configmodel.ProjectTemplateImportRename{{ProjectTemplateImportReference: configmodel.ProjectTemplateImportReference{Kind: "field", ID: "evidence"},
		TargetKey: "validation-text", TargetName: "导入验证意见"}}
	preview, err := repo.Definition.PreviewProjectTemplateImport(ctx, definitionActorForTest(editor), target.ID, input)
	must(t, err)
	again, err := repo.Definition.PreviewProjectTemplateImport(ctx, definitionActorForTest(editor), target.ID, input)
	must(t, err)
	if !preview.CanImport || len(preview.PreviewHash) != 64 || preview.PreviewHash != again.PreviewHash ||
		preview.SourceTemplateRevision != first.Revision {
		t.Fatalf("expected stable, operable historic preview: %+v", preview)
	}
	unchanged, err := repo.Definition.TemplateDraft(ctx, definitionActorForTest(owner), target.ID)
	must(t, err)
	if !reflect.DeepEqual(unchanged, before) {
		t.Fatal("preview changed the target draft")
	}
	_, err = repo.Definition.ImportProjectTemplate(ctx, definitionActorForTest(editor), target.ID, input, strings.Repeat("0", 64))
	requireDomainError(t, err, http.StatusConflict, "stale_project_template_import_preview")
	for _, id := range []string{sourceSpace.ID, targetSpace.ID} {
		_, err := repo.Definition.SetSpaceMember(ctx, definitionActorForTest(owner), id, editor.MemberID, "member")
		must(t, err)
		_, err = repo.Definition.ImportProjectTemplate(ctx, definitionActorForTest(editor), target.ID, input, preview.PreviewHash)
		requireDomainError(t, err, http.StatusForbidden, "space_admin_required")
		_, err = repo.Definition.SetSpaceMember(ctx, definitionActorForTest(owner), id, editor.MemberID, "admin")
		must(t, err)
	}
	foreign := foreignDefinitionAdmin(t, repo)
	_, err = repo.Definition.PreviewProjectTemplateImport(ctx, definitionActorForTest(foreign), target.ID, input)
	requireDomainError(t, err, http.StatusNotFound, "template_not_found")
	foreignSpace, err := repo.Definition.CreateSpace(ctx, definitionActorForTest(foreign), "其他租户空间")
	must(t, err)
	foreignTemplate, err := repo.Definition.CreateTemplate(ctx, definitionActorForTest(foreign), configmodel.CreateTemplateInput{
		SpaceID: foreignSpace.ID, Name: "其他租户模板", DraftOnly: true,
	})
	must(t, err)
	_, err = repo.Definition.PublishTemplateDraft(ctx, definitionActorForTest(foreign), foreignTemplate.ID, configmodel.PublishProjectTemplateDraftInput{DraftRevision: 1})
	must(t, err)
	foreignInput := input
	foreignInput.SourceTemplateID = foreignTemplate.ID
	_, err = repo.Definition.PreviewProjectTemplateImport(ctx, definitionActorForTest(editor), target.ID, foreignInput)
	requireDomainError(t, err, http.StatusNotFound, "template_not_found")
	_, err = db.ExecContext(ctx, `ALTER TABLE space_event_outbox ADD CONSTRAINT reject_component_import
		CHECK (event_type <> 'space.project_template_components_imported') NOT VALID`)
	must(t, err)
	if _, err := repo.Definition.ImportProjectTemplate(ctx, definitionActorForTest(editor), target.ID, input, preview.PreviewHash); err == nil {
		t.Fatal("expected outbox failure to roll back the import")
	}
	unchanged, err = repo.Definition.TemplateDraft(ctx, definitionActorForTest(owner), target.ID)
	must(t, err)
	if !reflect.DeepEqual(unchanged, before) {
		t.Fatal("outbox failure left a changed draft")
	}
	_, err = db.ExecContext(ctx, `ALTER TABLE space_event_outbox DROP CONSTRAINT reject_component_import`)
	must(t, err)

	type attempt struct {
		draft configmodel.ProjectTemplateDraft
		err   error
	}
	start := make(chan struct{})
	attempts := make(chan attempt, 2)
	for range 2 {
		go func() {
			<-start
			draft, err := repo.Definition.ImportProjectTemplate(ctx, definitionActorForTest(editor), target.ID, input, preview.PreviewHash)
			attempts <- attempt{draft, err}
		}()
	}
	close(start)
	saved, stale := <-attempts, <-attempts
	if saved.err != nil {
		saved, stale = stale, saved
	}
	must(t, saved.err)
	requireDomainError(t, stale.err, http.StatusConflict, "stale_template_draft")
	result := saved.draft
	if result.DraftRevision != before.DraftRevision+1 || result.Definition.Revision != 0 ||
		len(result.Configuration.Modules) != 2 || !reflect.DeepEqual(result.Configuration.Modules[0], unfinished[0]) ||
		result.Configuration.Modules[1].Name != "缺陷导航" || len(result.SharedViews) != 1 ||
		result.Configuration.Modules[1].DefaultViewID != result.SharedViews[0].SourceID ||
		len(result.Configuration.TaskTemplates) != 1 || len(result.Configuration.AutomationTemplates) != 1 {
		t.Fatalf("saved wrong version, dependencies, or existing config: %+v", result)
	}
	if len(result.Definition.Fields) != 3 {
		t.Fatalf("expected one imported field alongside the two target fields: %+v", result.Definition.Fields)
	}
	importedField := result.Definition.Fields[2]
	importedCondition := result.Configuration.TaskTemplates[0].CreateCondition
	workflowRules := result.Definition.Types[0].WorkflowSelectionRules
	if importedField.Key != "validation-text" || importedField.ID == "evidence" ||
		result.Definition.Types[0].FieldBindings[0].FieldID != priority.ID ||
		len(workflowRules) != 1 || workflowRules[0].ID != "urgent-hotfix" || workflowRules[0].WorkflowID != "hotfix" ||
		len(workflowRules[0].Conditions) != 1 || workflowRules[0].Conditions[0].FieldID != priority.ID ||
		string(workflowRules[0].Conditions[0].Equals) != `"urgent"` ||
		importedCondition == nil || *importedCondition != (configmodel.TaskTemplateCreateCondition{FieldID: priority.ID, OptionID: "urgent", Priority: 10}) ||
		len(result.Configuration.AutomationTemplates[0].Actions) != 1 || string(result.Configuration.AutomationTemplates[0].Actions[0].Values[importedField.ID]) != `"待验证"` {
		t.Fatalf("wrong rewritten field links: %+v", result.Definition)
	}
	input.ExpectedDraftRevision = result.DraftRevision
	reuse, err := repo.Definition.PreviewProjectTemplateImport(ctx, definitionActorForTest(editor), target.ID, input)
	must(t, err)
	noOp, err := repo.Definition.ImportProjectTemplate(ctx, definitionActorForTest(editor), target.ID, input, reuse.PreviewHash)
	must(t, err)
	if !reflect.DeepEqual(noOp, result) {
		t.Fatal("equivalent import advanced draft or changed configuration")
	}
	newBlocker := input
	newBlocker.SourceTemplateRevision = updated.Revision
	newBlocker.Selections = []configmodel.ProjectTemplateImportReference{{Kind: "taskTemplate", ID: "alternate-repair-pack"}}
	blocked, err = repo.Definition.PreviewProjectTemplateImport(ctx, definitionActorForTest(editor), target.ID, newBlocker)
	must(t, err)
	if blocked.CanImport || blocked.PreviewHash != "" || blocked.ValidationIssue == nil || blocked.ValidationIssue.Code != "duplicate_task_template_create_condition" {
		t.Fatalf("existing incomplete draft hid a new publication blocker: %+v", blocked)
	}
	var events int
	must(t, db.QueryRowContext(ctx, `SELECT count(*) FROM space_audit_events a JOIN space_event_outbox o ON o.event_id = a.id
		WHERE a.tenant_id = $1 AND a.space_id = $2 AND a.event_type = 'space.project_template_components_imported'
		AND o.event_type = a.event_type AND a.details = o.payload->'data' AND a.request_id = $3
		AND a.details->>'sourceTemplateId' = $4 AND a.details->>'templateId' = $5`, owner.TenantID, targetSpace.ID,
		editor.RequestID, source.ID, target.ID).Scan(&events))
	if events != 1 {
		t.Fatalf("expected one matching audit and outbox event, got %d", events)
	}

	second := createDraft(targetSpace.ID, "同空间迭代模板")
	secondDefinition := configmodel.ProjectDefinition{
		Types:  []configmodel.ProjectWorkItemType{{ID: "cycle", Key: "cycle", Name: "迭代", FieldBindings: []configmodel.ProjectFieldBinding{{FieldID: "priority"}}}},
		Fields: []configmodel.ProjectField{definition.Fields[0]},
	}
	secondDraft, err := repo.Definition.SaveTemplateDraft(ctx, definitionActorForTest(owner), second.ID, configmodel.SaveProjectTemplateDraftInput{
		DraftRevision: 1, Name: second.Name, Definition: &secondDefinition,
	})
	must(t, err)
	secondRelease, err := repo.Definition.PublishTemplateDraft(ctx, definitionActorForTest(owner), second.ID, configmodel.PublishProjectTemplateDraftInput{DraftRevision: secondDraft.DraftRevision})
	must(t, err)
	input = configmodel.ProjectTemplateImportInput{
		SourceTemplateID: second.ID, SourceTemplateRevision: secondRelease.Revision, ExpectedDraftRevision: result.DraftRevision,
		Selections: []configmodel.ProjectTemplateImportReference{{Kind: "type", ID: "cycle"}},
	}
	preview, err = repo.Definition.PreviewProjectTemplateImport(ctx, definitionActorForTest(editor), target.ID, input)
	must(t, err)
	combined, err := repo.Definition.ImportProjectTemplate(ctx, definitionActorForTest(editor), target.ID, input, preview.PreviewHash)
	must(t, err)
	if len(combined.Definition.Types) != 4 || combined.Definition.Types[3].FieldBindings[0].FieldID != priority.ID {
		t.Fatalf("second source failed to reuse the common field: %+v", combined.Definition)
	}
	spaceAfter, err := repo.Definition.TemplateDraft(ctx, definitionActorForTest(owner), spaceBefore.ID)
	must(t, err)
	if !reflect.DeepEqual(spaceAfter, spaceBefore) {
		t.Fatal("template import modified a different draft in the target space")
	}
	firstAfter, err := repo.Definition.TemplateRelease(ctx, definitionActorForTest(owner), source.ID, first.Revision)
	must(t, err)
	if !reflect.DeepEqual(first, firstAfter) {
		t.Fatal("template import modified the historical release")
	}
	reference, err := saveNamedTemplateFixture(ctx, repo, owner, configmodel.CreateTemplateInput{
		SpaceID: sourceSpace.ID, Name: "从定义创建的模板",
	}, configmodel.ProjectDefinition{Fields: []configmodel.ProjectField{definition.Fields[0]}})
	must(t, err)
	referenceRelease, err := repo.Definition.PublishTemplateDraft(ctx, definitionActorForTest(owner), reference.ID, configmodel.PublishProjectTemplateDraftInput{DraftRevision: reference.DraftRevision})
	must(t, err)
	input = configmodel.ProjectTemplateImportInput{
		SourceTemplateID: reference.ID, SourceTemplateRevision: referenceRelease.Revision, ExpectedDraftRevision: combined.DraftRevision,
		Selections: []configmodel.ProjectTemplateImportReference{{Kind: "field", ID: "priority"}},
	}
	preview, err = repo.Definition.PreviewProjectTemplateImport(ctx, definitionActorForTest(editor), target.ID, input)
	must(t, err)
	if !preview.CanImport ||
		len(preview.Items) != 1 || preview.Items[0].Action != "reuse" || preview.Items[0].TargetID != priority.ID {
		t.Fatalf("published reference template could not supply its fixed project definition: %+v", preview)
	}
	_, err = repo.Definition.TemplateRelease(ctx, definitionActorForTest(owner), target.ID, 1)
	requireDomainError(t, err, http.StatusNotFound, "template_not_found")
	combinedModules := combined.Configuration.Modules[1:]
	ready, err := repo.Definition.SaveTemplateDraft(ctx, definitionActorForTest(owner), target.ID, configmodel.SaveProjectTemplateDraftInput{
		DraftRevision: combined.DraftRevision, Name: target.Name, Modules: &combinedModules,
	})
	must(t, err)
	published, err := repo.Definition.PublishTemplateDraft(ctx, definitionActorForTest(owner), target.ID, configmodel.PublishProjectTemplateDraftInput{DraftRevision: ready.DraftRevision})
	must(t, err)
	project, err := repo.Definition.CreateProject(ctx, definitionActorForTest(owner), configmodel.CreateProjectInput{
		Name: "按组合模板建项", SpaceID: targetSpace.ID, TemplateID: target.ID, TemplateRevision: published.Revision,
	})
	must(t, err)
	config, err := repo.Definition.Config(ctx, definitionActorForTest(owner), project.ID)
	must(t, err)
	if len(config.Types) != 4 || len(config.Modules) != 1 {
		t.Fatalf("project did not adopt combined template: %+v", config)
	}
	if len(config.TaskTemplates) != 1 || config.TaskTemplates[0].CreateCondition == nil || *config.TaskTemplates[0].CreateCondition != *importedCondition {
		t.Fatalf("project did not persist the imported condition: %+v", config.TaskTemplates)
	}
	created, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(owner), project.ID, workitemmodel.CreateWorkItemInput{
		TypeID: "bug", Title: "导入条件选流程", TaskTemplate: &workitemmodel.CreateRecordTaskTemplateInput{Skip: true},
	}, "imported-workflow-selection")
	must(t, err)
	if created.WorkflowID != "hotfix" {
		t.Fatalf("imported workflow selection did not apply the remapped selector default: %+v", created)
	}
}
