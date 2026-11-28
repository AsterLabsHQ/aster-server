package store_test

import (
	"encoding/json"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"

	"ones.local/backend/internal/store"
)

func TestProjectTemplateImportOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := store.New(db)
	owner := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	editor := store.Principal{TenantID: owner.TenantID, MemberID: "zhou", RequestID: "import-templates"}
	sourceSpace, err := repo.CreateSpace(ctx, owner, "业务来源空间")
	must(t, err)
	targetSpace, err := repo.CreateSpace(ctx, owner, "组合模板空间")
	must(t, err)
	for _, id := range []string{sourceSpace.ID, targetSpace.ID} {
		_, err := repo.SetSpaceMember(ctx, owner, id, editor.MemberID, "admin")
		must(t, err)
	}
	createDraft := func(spaceID, name string) store.Template {
		t.Helper()
		result, err := repo.CreateTemplate(ctx, owner, store.CreateTemplateInput{
			SpaceID: spaceID, Name: name, DraftOnly: true, IndependentDefinitions: true,
		})
		must(t, err)
		return result
	}
	definition := sampleSpaceConfiguration()
	definition.Types[0].WorkflowSelectionRules = []store.WorkflowSelectionRule{{
		ID: "urgent-hotfix", WorkflowID: "hotfix", Conditions: []store.SpaceFormCondition{
			{FieldID: "priority", Equals: json.RawMessage(`"urgent"`)},
		},
	}}
	definition.Types = append(definition.Types, store.SpaceType{ID: "repair-task", Key: "repair-task", Name: "修复工序", IsTask: true})
	modules := []store.Module{{ID: "bugs", TypeID: "bug", Name: "缺陷导航", DefaultViewID: "bug-view"}}
	views := []store.ProjectTemplateSharedView{{SourceID: "bug-view", ViewInput: store.ViewInput{
		Name: "打开的缺陷", TypeID: "bug", Mode: "list", Visibility: "shared", StatusID: "open",
	}}}
	tasks := []store.TaskTemplate{{ID: "repair-pack", Name: "修复工序模板", ParentTypeID: "bug",
		CreateCondition: &store.TaskTemplateCreateCondition{FieldID: "priority", OptionID: "urgent", Priority: 10},
		Items:           []store.TaskTemplateItem{{ID: "fix", TypeID: "repair-task", Title: "修复", AssigneeRoleID: "developer"}},
	}}
	automations := []store.AutomationTemplate{{ID: "fill-evidence", Name: "记录待验证",
		Trigger: store.AutomationTrigger{EventType: "work_item.created", TypeID: "bug"},
		Action:  store.AutomationAction{Kind: "set_fields", Values: map[string]json.RawMessage{"evidence": json.RawMessage(`"待验证"`)}},
	}}
	source := createDraft(sourceSpace.ID, "研发模板")
	sourceDraft, err := repo.SaveTemplateDraft(ctx, owner, source.ID, store.SaveProjectTemplateDraftInput{
		DraftRevision: 1, Name: source.Name, SpaceConfiguration: &definition, Modules: &modules,
		TaskTemplates: &tasks, SharedViews: &views, AutomationTemplates: &automations,
	})
	must(t, err)
	first, err := repo.PublishTemplateDraft(ctx, owner, source.ID, sourceDraft.DraftRevision)
	must(t, err)
	modules[0].Name = "新版本导航"
	tasks[0].ID, tasks[0].Name = "alternate-repair-pack", "另一套修复工序"
	sourceDraft, err = repo.SaveTemplateDraft(ctx, owner, source.ID, store.SaveProjectTemplateDraftInput{
		DraftRevision: sourceDraft.DraftRevision, Name: source.Name, Modules: &modules, TaskTemplates: &tasks,
	})
	must(t, err)
	updated, err := repo.PublishTemplateDraft(ctx, owner, source.ID, sourceDraft.DraftRevision)
	must(t, err)

	priority := definition.Fields[0]
	priority.ID = "local-priority"
	localDefinition := store.SpaceConfiguration{Fields: []store.SpaceField{priority,
		{ID: "evidence", Key: "evidence", Name: "本地评分", Kind: "number"}}}
	target := createDraft(targetSpace.ID, "组合草稿")
	unfinished := []store.Module{{ID: "future", TypeID: "future-type", Name: "待定义模块"}}
	before, err := repo.SaveTemplateDraft(ctx, owner, target.ID, store.SaveProjectTemplateDraftInput{
		DraftRevision: 1, Name: target.Name, SpaceConfiguration: &localDefinition, Modules: &unfinished,
	})
	must(t, err)
	spaceBefore, err := repo.SpaceDraft(ctx, owner, targetSpace.ID)
	must(t, err)
	input := store.ProjectTemplateImportInput{
		SourceTemplateID: source.ID, SourceTemplateRevision: first.Revision, ExpectedDraftRevision: before.DraftRevision,
		Selections: []store.SpaceDefinitionRef{{Kind: "module", ID: "bugs"}, {Kind: "taskTemplate", ID: "repair-pack"}, {Kind: "relation", ID: "issue_requirement"},
			{Kind: "automationTemplate", ID: "fill-evidence"}},
	}
	blocked, err := repo.PreviewProjectTemplateImport(ctx, editor, target.ID, input)
	must(t, err)
	if blocked.CanImport || blocked.PreviewHash != "" || !slices.ContainsFunc(blocked.Items, func(item store.SpaceTemplateImportItem) bool {
		return item.Kind == "field" && item.ID == "evidence" && item.Action == "conflict" && !item.Selected
	}) {
		t.Fatalf("expected dependency conflict: %+v", blocked)
	}
	input.Renames = []store.SpaceTemplateImportRename{{SpaceDefinitionRef: store.SpaceDefinitionRef{Kind: "field", ID: "evidence"},
		TargetKey: "validation-text", TargetName: "导入验证意见"}}
	preview, err := repo.PreviewProjectTemplateImport(ctx, editor, target.ID, input)
	must(t, err)
	again, err := repo.PreviewProjectTemplateImport(ctx, editor, target.ID, input)
	must(t, err)
	if !preview.CanImport || len(preview.PreviewHash) != 64 || preview.PreviewHash != again.PreviewHash ||
		!preview.SourceIndependentDefinitions || preview.SourceTemplateRevision != first.Revision {
		t.Fatalf("expected stable, operable historic preview: %+v", preview)
	}
	unchanged, err := repo.TemplateDraft(ctx, owner, target.ID)
	must(t, err)
	if !reflect.DeepEqual(unchanged, before) {
		t.Fatal("preview changed the target draft")
	}
	_, err = repo.ImportProjectTemplate(ctx, editor, target.ID, input, strings.Repeat("0", 64))
	requireDomainError(t, err, http.StatusConflict, "stale_project_template_import_preview")
	for _, id := range []string{sourceSpace.ID, targetSpace.ID} {
		_, err := repo.SetSpaceMember(ctx, owner, id, editor.MemberID, "member")
		must(t, err)
		_, err = repo.ImportProjectTemplate(ctx, editor, target.ID, input, preview.PreviewHash)
		requireDomainError(t, err, http.StatusForbidden, "space_admin_required")
		_, err = repo.SetSpaceMember(ctx, owner, id, editor.MemberID, "admin")
		must(t, err)
	}
	foreign := bootstrapLocalTestPrincipal(t, db)
	_, err = repo.PreviewProjectTemplateImport(ctx, foreign, target.ID, input)
	requireDomainError(t, err, http.StatusNotFound, "template_not_found")
	foreignSpace, err := repo.CreateSpace(ctx, foreign, "其他租户空间")
	must(t, err)
	foreignTemplate, err := repo.CreateTemplate(ctx, foreign, store.CreateTemplateInput{
		SpaceID: foreignSpace.ID, Name: "其他租户模板", DraftOnly: true, IndependentDefinitions: true,
	})
	must(t, err)
	_, err = repo.PublishTemplateDraft(ctx, foreign, foreignTemplate.ID, 1)
	must(t, err)
	foreignInput := input
	foreignInput.SourceTemplateID = foreignTemplate.ID
	_, err = repo.PreviewProjectTemplateImport(ctx, editor, target.ID, foreignInput)
	requireDomainError(t, err, http.StatusNotFound, "template_not_found")
	_, err = db.ExecContext(ctx, `ALTER TABLE space_config_outbox ADD CONSTRAINT reject_component_import
		CHECK (event_type <> 'space.project_template_components_imported') NOT VALID`)
	must(t, err)
	if _, err := repo.ImportProjectTemplate(ctx, editor, target.ID, input, preview.PreviewHash); err == nil {
		t.Fatal("expected outbox failure to roll back the import")
	}
	unchanged, err = repo.TemplateDraft(ctx, owner, target.ID)
	must(t, err)
	if !reflect.DeepEqual(unchanged, before) {
		t.Fatal("outbox failure left a changed draft")
	}
	_, err = db.ExecContext(ctx, `ALTER TABLE space_config_outbox DROP CONSTRAINT reject_component_import`)
	must(t, err)

	type attempt struct {
		draft store.ProjectTemplateDraft
		err   error
	}
	start := make(chan struct{})
	attempts := make(chan attempt, 2)
	for range 2 {
		go func() {
			<-start
			draft, err := repo.ImportProjectTemplate(ctx, editor, target.ID, input, preview.PreviewHash)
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
	if result.DraftRevision != before.DraftRevision+1 || result.SpaceConfiguration.Revision != result.DraftRevision ||
		len(result.Configuration.Modules) != 2 || !reflect.DeepEqual(result.Configuration.Modules[0], unfinished[0]) ||
		result.Configuration.Modules[1].Name != "缺陷导航" || len(result.SharedViews) != 1 ||
		result.Configuration.Modules[1].DefaultViewID != result.SharedViews[0].SourceID ||
		len(result.Configuration.TaskTemplates) != 1 || len(result.Configuration.AutomationTemplates) != 1 {
		t.Fatalf("saved wrong version, dependencies, or existing config: %+v", result)
	}
	if len(result.SpaceConfiguration.Fields) != 3 {
		t.Fatalf("expected one imported field alongside the two target fields: %+v", result.SpaceConfiguration.Fields)
	}
	importedField := result.SpaceConfiguration.Fields[2]
	importedCondition := result.Configuration.TaskTemplates[0].CreateCondition
	workflowRules := result.SpaceConfiguration.Types[0].WorkflowSelectionRules
	if importedField.Key != "validation-text" || importedField.ID == "evidence" ||
		result.SpaceConfiguration.Types[0].FieldBindings[0].FieldID != priority.ID ||
		len(workflowRules) != 1 || workflowRules[0].ID != "urgent-hotfix" || workflowRules[0].WorkflowID != "hotfix" ||
		len(workflowRules[0].Conditions) != 1 || workflowRules[0].Conditions[0].FieldID != priority.ID ||
		string(workflowRules[0].Conditions[0].Equals) != `"urgent"` ||
		importedCondition == nil || *importedCondition != (store.TaskTemplateCreateCondition{FieldID: priority.ID, OptionID: "urgent", Priority: 10}) ||
		string(result.Configuration.AutomationTemplates[0].Action.Values[importedField.ID]) != `"待验证"` {
		t.Fatalf("wrong rewritten field links: %+v", result.SpaceConfiguration)
	}
	input.ExpectedDraftRevision = result.DraftRevision
	reuse, err := repo.PreviewProjectTemplateImport(ctx, editor, target.ID, input)
	must(t, err)
	noOp, err := repo.ImportProjectTemplate(ctx, editor, target.ID, input, reuse.PreviewHash)
	must(t, err)
	if !reflect.DeepEqual(noOp, result) {
		t.Fatal("equivalent import advanced draft or changed configuration")
	}
	newBlocker := input
	newBlocker.SourceTemplateRevision = updated.Revision
	newBlocker.Selections = []store.SpaceDefinitionRef{{Kind: "taskTemplate", ID: "alternate-repair-pack"}}
	blocked, err = repo.PreviewProjectTemplateImport(ctx, editor, target.ID, newBlocker)
	must(t, err)
	if blocked.CanImport || blocked.PreviewHash != "" || blocked.ValidationIssue == nil || blocked.ValidationIssue.Code != "duplicate_task_template_create_condition" {
		t.Fatalf("existing incomplete draft hid a new publication blocker: %+v", blocked)
	}
	var events int
	must(t, db.QueryRowContext(ctx, `SELECT count(*) FROM space_config_audit_events a JOIN space_config_outbox o ON o.event_id = a.id
		WHERE a.tenant_id = $1 AND a.space_id = $2 AND a.event_type = 'space.project_template_components_imported'
		AND o.event_type = a.event_type AND a.details = o.payload->'data' AND a.request_id = $3
		AND a.details->>'sourceTemplateId' = $4 AND a.details->>'templateId' = $5`, owner.TenantID, targetSpace.ID,
		editor.RequestID, source.ID, target.ID).Scan(&events))
	if events != 1 {
		t.Fatalf("expected one matching audit and outbox event, got %d", events)
	}

	second := createDraft(targetSpace.ID, "同空间迭代模板")
	secondDefinition := store.SpaceConfiguration{
		Types:  []store.SpaceType{{ID: "cycle", Key: "cycle", Name: "迭代", FieldBindings: []store.SpaceFieldBinding{{FieldID: "priority"}}}},
		Fields: []store.SpaceField{definition.Fields[0]},
	}
	secondDraft, err := repo.SaveTemplateDraft(ctx, owner, second.ID, store.SaveProjectTemplateDraftInput{
		DraftRevision: 1, Name: second.Name, SpaceConfiguration: &secondDefinition,
	})
	must(t, err)
	secondRelease, err := repo.PublishTemplateDraft(ctx, owner, second.ID, secondDraft.DraftRevision)
	must(t, err)
	input = store.ProjectTemplateImportInput{
		SourceTemplateID: second.ID, SourceTemplateRevision: secondRelease.Revision, ExpectedDraftRevision: result.DraftRevision,
		Selections: []store.SpaceDefinitionRef{{Kind: "type", ID: "cycle"}},
	}
	preview, err = repo.PreviewProjectTemplateImport(ctx, editor, target.ID, input)
	must(t, err)
	combined, err := repo.ImportProjectTemplate(ctx, editor, target.ID, input, preview.PreviewHash)
	must(t, err)
	if len(combined.SpaceConfiguration.Types) != 4 || combined.SpaceConfiguration.Types[3].FieldBindings[0].FieldID != priority.ID {
		t.Fatalf("second source failed to reuse the common field: %+v", combined.SpaceConfiguration)
	}
	spaceAfter, err := repo.SpaceDraft(ctx, owner, targetSpace.ID)
	must(t, err)
	if !reflect.DeepEqual(spaceAfter, spaceBefore) {
		t.Fatal("template import modified the space definition draft")
	}
	firstAfter, err := repo.TemplateRelease(ctx, owner, source.ID, first.Revision)
	must(t, err)
	if !reflect.DeepEqual(first, firstAfter) {
		t.Fatal("template import modified the historical release")
	}
	spaceRelease := publishAccessPolicyRelease(t, repo, owner, sourceSpace.ID, store.SpaceConfiguration{
		Revision: 1, Fields: []store.SpaceField{definition.Fields[0]},
	})
	reference, err := repo.CreateTemplate(ctx, owner, store.CreateTemplateInput{
		SpaceID: sourceSpace.ID, Name: "引用空间版本的模板", DraftOnly: true, SpaceReleaseRevision: spaceRelease.Revision,
	})
	must(t, err)
	referenceRelease, err := repo.PublishTemplateDraft(ctx, owner, reference.ID, 1)
	must(t, err)
	input = store.ProjectTemplateImportInput{
		SourceTemplateID: reference.ID, SourceTemplateRevision: referenceRelease.Revision, ExpectedDraftRevision: combined.DraftRevision,
		Selections: []store.SpaceDefinitionRef{{Kind: "field", ID: "priority"}},
	}
	preview, err = repo.PreviewProjectTemplateImport(ctx, editor, target.ID, input)
	must(t, err)
	if !preview.CanImport || preview.SourceIndependentDefinitions || preview.SourceSpaceReleaseRevision != spaceRelease.Revision ||
		len(preview.Items) != 1 || preview.Items[0].Action != "reuse" || preview.Items[0].TargetID != priority.ID {
		t.Fatalf("published reference template could not supply its fixed space definition: %+v", preview)
	}
	input.SourceTemplateID, input.SourceTemplateRevision, input.ExpectedDraftRevision = source.ID, first.Revision, 1
	_, err = repo.PreviewProjectTemplateImport(ctx, editor, reference.ID, input)
	requireDomainError(t, err, http.StatusBadRequest, "template_source_scope_mismatch")
	_, err = repo.TemplateRelease(ctx, owner, target.ID, 1)
	requireDomainError(t, err, http.StatusNotFound, "template_not_found")
	combinedModules := combined.Configuration.Modules[1:]
	ready, err := repo.SaveTemplateDraft(ctx, owner, target.ID, store.SaveProjectTemplateDraftInput{
		DraftRevision: combined.DraftRevision, Name: target.Name, Modules: &combinedModules,
	})
	must(t, err)
	published, err := repo.PublishTemplateDraft(ctx, owner, target.ID, ready.DraftRevision)
	must(t, err)
	project, err := repo.CreateProject(ctx, owner, store.CreateProjectInput{
		Name: "按组合模板建项", SpaceID: targetSpace.ID, TemplateID: target.ID, TemplateRevision: published.Revision,
	})
	must(t, err)
	config, err := repo.Config(ctx, owner, project.ID)
	must(t, err)
	if config.DefinitionSource == nil || config.DefinitionSource.TemplateID != target.ID || len(config.Types) != 4 || len(config.Modules) != 1 {
		t.Fatalf("project did not adopt combined template: %+v", config)
	}
	if len(config.TaskTemplates) != 1 || config.TaskTemplates[0].CreateCondition == nil || *config.TaskTemplates[0].CreateCondition != *importedCondition {
		t.Fatalf("project did not persist the imported condition: %+v", config.TaskTemplates)
	}
	created, err := repo.CreateRecord(ctx, owner, project.ID, store.CreateRecordInput{
		TypeID: "bug", Title: "导入条件选流程", TaskTemplate: &store.CreateRecordTaskTemplateInput{Skip: true},
	}, "imported-workflow-selection")
	must(t, err)
	if created.WorkflowID != "hotfix" {
		t.Fatalf("imported workflow selection did not apply the remapped selector default: %+v", created)
	}
}
