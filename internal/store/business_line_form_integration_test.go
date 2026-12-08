package store_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"testing"

	"ones.local/backend/internal/automationkit"
	"ones.local/backend/internal/store"
	"ones.local/backend/internal/testworld/definitionfixture"
)

func TestBusinessLineCreateFormAcrossCreationPathsOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := store.NewTestAutomationStore(db)
	admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	space, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(admin), "业务线创建表单")
	must(t, err)
	lines := []store.BusinessLineDefinition{
		{ID: "on-call", Name: "值班需求", Active: true, RoutingKey: "incident"},
		{ID: "back-office", Name: "后台需求", Active: true, RoutingKey: "general"},
		{ID: "retired", Name: "旧业务"},
		{ID: "legacy-on-call", Name: "旧值班需求", ParentID: "retired", Active: true, RoutingKey: "incident"},
	}
	saveDirectory := func(revision int64) store.BusinessLineDirectory {
		t.Helper()
		result, err := definitionServiceForTest(repo).ReplaceSpaceBusinessLines(ctx, definitionActorForTest(admin), space.ID, definitionfixture.ReplaceBusinessLineDirectoryInput{
			Revision: revision, Items: lines,
		})
		must(t, err)
		return result
	}
	firstDirectory := saveDirectory(0)
	config := recordFlowTestConfiguration()
	config.Types[0].BusinessLineForm = &store.ProjectBusinessLineForm{
		CreateMode: "optional", DefaultRoutingKey: "incident",
		RequiredWhen: &store.ProjectFormCondition{FieldID: "switch", Equals: json.RawMessage(`true`)},
	}
	config.Types[0].CreateFormID = "line-form"
	config.Forms = append(config.Forms, store.ProjectForm{ID: "line-form", Key: "line-form", Name: "填写事项",
		TypeID: "issue", Context: "create", Fields: []store.ProjectFormField{{FieldID: "severity"}}})
	config.Types[0].WorkflowSelectionRules = []store.WorkflowSelectionRule{
		{ID: "incident-flow", WorkflowID: "hotfix", BusinessLineKey: "incident"},
	}
	config.Types[1].BusinessLineForm = &store.ProjectBusinessLineForm{CreateMode: "hidden", DefaultRoutingKey: "incident"}
	config.Types[2].BusinessLineForm = &store.ProjectBusinessLineForm{CreateMode: "required"}
	config.Types = append(config.Types, store.ProjectWorkItemType{ID: "legacy", Key: "legacy", Name: "普通旧类型"})
	template, err := definitionServiceForTest(repo).CreateTemplate(ctx, definitionActorForTest(admin), store.CreateTemplateInput{
		Name: "可复用业务线表单", SpaceID: space.ID, DraftOnly: true,
	})
	must(t, err)
	taskTemplates := []store.TaskTemplate{{ID: "work-pack", Name: "生成工作", ParentTypeID: "issue",
		Items: []store.TaskTemplateItem{{ID: "build", Title: "执行", TypeID: "task"}},
	}, {ID: "auto-pack", Name: "默认生成工作", ParentTypeID: "legacy", DefaultOnCreate: true,
		Items: []store.TaskTemplateItem{{ID: "build", Title: "自动执行", TypeID: "task"}},
	}}
	draft, err := definitionServiceForTest(repo).SaveTemplateDraft(ctx, definitionActorForTest(admin), template.ID, store.SaveProjectTemplateDraftInput{
		Name: template.Name, DraftRevision: 1, Definition: &config, TaskTemplates: &taskTemplates,
	})
	must(t, err)
	preview, err := definitionServiceForTest(repo).SimulateTemplateDraft(ctx, definitionActorForTest(admin), template.ID, store.TemplateSimulationInput{
		DraftRevision: draft.DraftRevision, TypeID: "issue",
	})
	must(t, err)
	if preview.CreationIssue != nil || preview.BusinessLineID != "on-call" || preview.WorkflowID != "hotfix" {
		t.Fatalf("simulation did not apply the configured business line: %+v", preview)
	}
	preview, err = definitionServiceForTest(repo).SimulateTemplateDraft(ctx, definitionActorForTest(admin), template.ID, store.TemplateSimulationInput{
		DraftRevision: draft.DraftRevision, TypeID: "issue", SkipBusinessLineDefault: true,
	})
	must(t, err)
	if preview.CreationIssue == nil || preview.CreationIssue.Code != "business_line_required" {
		t.Fatalf("simulation did not surface the conditional requirement: %+v", preview)
	}
	published, err := definitionServiceForTest(repo).PublishTemplateDraft(ctx, definitionActorForTest(admin), template.ID, store.PublishProjectTemplateDraftInput{DraftRevision: draft.DraftRevision})
	must(t, err)
	project, err := definitionServiceForTest(repo).CreateProject(ctx, definitionActorForTest(admin), store.CreateProjectInput{
		Name: "启用业务线表单", SpaceID: space.ID, TemplateID: template.ID, TemplateRevision: published.Revision,
	})
	must(t, err)
	form, err := readWorkItemCreateRecordForm(repo, ctx, admin, project.ID, "issue")
	must(t, err)
	if form.BusinessLine == nil || form.BusinessLine.RequiredWhen == nil || form.BusinessLine.RequiredWhen.FieldID != "switch" ||
		form.BusinessLine.DefaultBusinessLineID != "on-call" || form.BusinessLine.DirectoryRevision != firstDirectory.Revision ||
		len(form.BusinessLine.Options) != 2 || string(form.ConditionValues["switch"]) != "true" {
		t.Fatalf("published creation form did not return coherent line options and effective field conditions: %+v", form)
	}
	hidden, err := readWorkItemCreateRecordForm(repo, ctx, admin, project.ID, "task")
	must(t, err)
	if hidden.BusinessLine == nil || hidden.BusinessLine.CreateMode != "hidden" || hidden.BusinessLine.DefaultBusinessLineID != "" ||
		hidden.BusinessLine.EffectiveDefaultRoutingKey != "incident" || len(hidden.BusinessLine.Options) != 0 {
		t.Fatalf("hidden form projected unneeded business line controls: %+v", hidden)
	}
	create := func(input store.CreateRecordInput, key string) (store.Record, error) {
		input.Title = "创建业务事项"
		if input.TypeID == "" {
			input.TypeID = "issue"
		}
		return createRecordForTest(repo, ctx, admin, project.ID, input, key)
	}
	baseInput := store.CreateRecordInput{ExpectedBusinessLineDirectoryRevision: &firstDirectory.Revision}
	first, err := create(baseInput, "implicit-business-line")
	must(t, err)
	if first.BusinessLineID != "on-call" || first.WorkflowID != "hotfix" {
		t.Fatalf("omitting the field did not apply default before selecting workflow: %+v", first)
	}
	_, err = create(store.CreateRecordInput{SkipBusinessLineDefault: true}, "")
	requireDomainError(t, err, http.StatusBadRequest, "business_line_required")
	optional, err := create(store.CreateRecordInput{
		SkipBusinessLineDefault: true, Values: map[string]json.RawMessage{"switch": json.RawMessage(`false`)},
	}, "")
	must(t, err)
	if optional.BusinessLineID != "" || optional.WorkflowID != "ordinary" {
		t.Fatalf("explicit skip failed outside the required condition: %+v", optional)
	}
	_, err = create(store.CreateRecordInput{TypeID: "guarded-task"}, "")
	requireDomainError(t, err, http.StatusBadRequest, "business_line_required")
	_, err = create(store.CreateRecordInput{TypeID: "task", BusinessLineID: "back-office"}, "")
	requireDomainError(t, err, http.StatusForbidden, "business_line_create_field_hidden")
	_, err = create(store.CreateRecordInput{TypeID: "task", SkipBusinessLineDefault: true}, "")
	requireDomainError(t, err, http.StatusForbidden, "business_line_create_field_hidden")

	taskInput := store.ApplyTaskTemplateInput{ExpectedBusinessLineDirectoryRevision: &firstDirectory.Revision}
	applied, err := store.PlanningForTest(repo).ApplyTaskTemplate(ctx, admin, project.ID, first.ID, "work-pack", taskInput)
	must(t, err)
	if len(applied.Items) != 1 || applied.Items[0].BusinessLineID != "on-call" {
		t.Fatalf("generated task ignored its system field default: %+v", applied)
	}
	nested, err := create(store.CreateRecordInput{TaskTemplate: &store.CreateRecordTaskTemplateInput{
		ID: "work-pack", ExpectedBusinessLineDirectoryRevision: &firstDirectory.Revision,
	}}, "nested-business-line")
	must(t, err)
	if nested.TaskTemplateApplication == nil || len(nested.TaskTemplateApplication.TaskIDs) != 1 {
		t.Fatalf("valid nested template did not create child: %+v", nested)
	}
	nestedChild, err := readWorkItemRecord(repo, ctx, admin, project.ID, nested.TaskTemplateApplication.TaskIDs[0])
	must(t, err)
	if nestedChild.BusinessLineID != "on-call" {
		t.Fatalf("nested task ignored its configured default: %+v", nestedChild)
	}
	automaticParent, err := create(store.CreateRecordInput{TypeID: "legacy"}, "auto-nested-business-line")
	must(t, err)
	if automaticParent.TaskTemplateApplication == nil || len(automaticParent.TaskTemplateApplication.TaskIDs) != 1 {
		t.Fatalf("normal automatic task selection did not create a child: %+v", automaticParent)
	}

	automation := installLinkTestApplication(t, repo, admin, project, "默认业务线自动化", "editor", []string{
		store.ApplicationScopeEventsRead, store.ApplicationScopeWorkItemsRead, store.ApplicationScopeWorkItemsWrite,
	})
	rule := store.AutomationRuleInput{Name: "生成值班事项", Enabled: true, InstallationID: automation.Installation.ID,
		Trigger: store.AutomationTrigger{EventType: "work_item.created", TypeID: "issue"},
		Action:  store.AutomationAction{Kind: "create_record", TypeID: "guarded-task", Title: "自动工作项"},
	}
	_, err = store.AutomationServiceForTest(repo).PutAutomationRule(ctx, store.AutomationActorForTest(admin), project.ID, "spawn", rule)
	requireStatus(t, err, http.StatusBadRequest)
	rule.Action.TypeID = "task"
	_, err = store.AutomationServiceForTest(repo).PutAutomationRule(ctx, store.AutomationActorForTest(admin), project.ID, "spawn", rule)
	must(t, err)
	created, err := create(store.CreateRecordInput{}, "automation-trigger")
	must(t, err)
	drainAutomation(t, ctx, repo)
	runs, err := store.AutomationServiceForTest(repo).ListAutomationRuns(ctx, store.AutomationActorForTest(admin), project.ID, "spawn", automationkit.RecordPageQuery{})
	must(t, err)
	runIndex := slices.IndexFunc(runs.Items, func(run automationkit.AutomationRun) bool { return run.SourceRecordID == created.ID })
	if runIndex < 0 || runs.Items[runIndex].Status != "succeeded" {
		t.Fatalf("automation did not use the configured hidden default: %+v", runs.Items)
	}
	spawned, err := readWorkItemRecord(repo, ctx, admin, project.ID, runs.Items[runIndex].ResultRecordID)
	must(t, err)
	if spawned.BusinessLineID != "on-call" {
		t.Fatalf("automation-created work item lost its configured default: %+v", spawned)
	}

	lines[1].RoutingKey = "incident"
	ambiguous := saveDirectory(firstDirectory.Revision)
	countProjectRecords := func() int {
		t.Helper()
		var count int
		must(t, db.QueryRowContext(ctx, `SELECT count(*) FROM records WHERE (tenant_id, project_id) = ($1, $2)`,
			admin.TenantID, project.ID).Scan(&count))
		return count
	}
	recordCount := countProjectRecords()
	_, err = create(baseInput, "stale-business-line")
	requireDomainError(t, err, http.StatusConflict, "stale_business_line_directory_revision")
	_, err = create(store.CreateRecordInput{}, "stale-business-line")
	requireDomainError(t, err, http.StatusConflict, "business_line_default_ambiguous")
	_, err = store.PlanningForTest(repo).ApplyTaskTemplate(ctx, admin, project.ID, optional.ID, "work-pack", taskInput)
	requireDomainError(t, err, http.StatusConflict, "stale_business_line_directory_revision")
	_, err = create(store.CreateRecordInput{BusinessLineID: "back-office", TaskTemplate: &store.CreateRecordTaskTemplateInput{
		ID: "work-pack", ExpectedBusinessLineDirectoryRevision: &firstDirectory.Revision,
	}}, "stale-nested-business-line")
	requireDomainError(t, err, http.StatusConflict, "stale_business_line_directory_revision")
	if after := countProjectRecords(); after != recordCount {
		t.Fatalf("rejected commands left record or task rows behind: %d -> %d", recordCount, after)
	}
	form, err = readWorkItemCreateRecordForm(repo, ctx, admin, project.ID, "issue")
	must(t, err)
	if form.BusinessLine == nil || form.BusinessLine.DefaultIssue != "business_line_default_ambiguous" ||
		form.BusinessLine.DefaultBusinessLineID != "" {
		t.Fatalf("ambiguous default was hidden from form callers: %+v", form)
	}
	explicit, err := create(store.CreateRecordInput{
		BusinessLineID: "back-office", ExpectedBusinessLineDirectoryRevision: &ambiguous.Revision,
	}, "")
	must(t, err)
	if explicit.BusinessLineID != "back-office" {
		t.Fatalf("explicit valid selection did not override the ambiguous default: %+v", explicit)
	}
	taskInput.ExpectedBusinessLineDirectoryRevision = &ambiguous.Revision
	replayedTasks, err := store.PlanningForTest(repo).ApplyTaskTemplate(ctx, admin, project.ID, first.ID, "work-pack", taskInput)
	must(t, err)
	if len(replayedTasks.Items) != 1 || replayedTasks.Items[0].ID != applied.Items[0].ID {
		t.Fatalf("task template replay used the current directory instead of its original receipt: %+v", replayedTasks)
	}
	baseInput.ExpectedBusinessLineDirectoryRevision = &ambiguous.Revision
	replayed, err := create(baseInput, "implicit-business-line")
	must(t, err)
	if replayed.ID != first.ID || replayed.BusinessLineID != first.BusinessLineID {
		t.Fatalf("guard-only change invalidated the original create receipt: %+v", replayed)
	}
	nestedReplay, err := create(store.CreateRecordInput{TaskTemplate: &store.CreateRecordTaskTemplateInput{
		ID: "work-pack", ExpectedBusinessLineDirectoryRevision: &ambiguous.Revision,
	}}, "nested-business-line")
	must(t, err)
	if nestedReplay.ID != nested.ID || nestedReplay.TaskTemplateApplication == nil ||
		!slices.Equal(nestedReplay.TaskTemplateApplication.TaskIDs, nested.TaskTemplateApplication.TaskIDs) {
		t.Fatalf("nested guard-only change invalidated the original parent and task receipt: %+v", nestedReplay)
	}
	automaticReplay, err := create(store.CreateRecordInput{TypeID: "legacy", TaskTemplate: &store.CreateRecordTaskTemplateInput{
		ExpectedBusinessLineDirectoryRevision: &ambiguous.Revision,
	}}, "auto-nested-business-line")
	must(t, err)
	if automaticReplay.ID != automaticParent.ID {
		t.Fatalf("adding a nested guard changed automatic task selection replay: %+v", automaticReplay)
	}
	lines[0].RoutingKey, lines[1].RoutingKey = "", ""
	saveDirectory(ambiguous.Revision)
	_, err = create(store.CreateRecordInput{}, "")
	requireDomainError(t, err, http.StatusConflict, "business_line_default_unavailable")
}
