package store_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"testing"

	"ones.local/backend/internal/store"
)

func TestConditionalWorkflowSelectionOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := store.New(db)
	owner := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	editor := store.Principal{TenantID: owner.TenantID, MemberID: "chen"}
	space, err := repo.CreateSpace(ctx, owner, "按条件选择工作流")
	must(t, err)
	configuration := recordFlowTestConfiguration()
	configuration.Types[0].CreateFormID = "route-create"
	configuration.Types[0].WorkflowSelectionRules = []store.WorkflowSelectionRule{
		{ID: "no-regression", WorkflowID: "ordinary", Conditions: []store.SpaceFormCondition{
			{FieldID: "severity", Equals: json.RawMessage(`"high"`)}, {FieldID: "switch", Equals: json.RawMessage(`false`)},
		}},
		{ID: "urgent", WorkflowID: "hotfix", Conditions: []store.SpaceFormCondition{{FieldID: "severity", Equals: json.RawMessage(`"high"`)}}},
	}
	configuration.Forms = append(configuration.Forms, store.SpaceForm{ID: "route-create", Key: "route-create", Name: "按业务分类创建",
		TypeID: "issue", Context: "create", Fields: []store.SpaceFormField{{FieldID: "severity"}}})
	draft, err := repo.SaveSpaceDraft(ctx, owner, space.ID, configuration)
	must(t, err)
	v1, err := repo.PublishSpaceDraft(ctx, owner, space.ID, draft.Revision)
	must(t, err)
	project, err := repo.CreateProject(ctx, owner, store.CreateProjectInput{Name: "按条件创建的项目", SpaceID: space.ID, SpaceReleaseRevision: v1.Revision})
	must(t, err)
	_, err = repo.SetProjectMember(ctx, owner, project.ID, editor.MemberID, "editor")
	must(t, err)
	form, err := repo.CreateRecordForm(ctx, editor, project.ID, "issue")
	must(t, err)
	schema, err := repo.ProjectRecordSchema(ctx, editor, project.ID)
	must(t, err)
	typeIndex := slices.IndexFunc(schema.Types, func(kind store.RecordSchemaType) bool { return kind.ID == "issue" })
	if typeIndex < 0 || len(schema.Types[typeIndex].WorkflowSelectionRules) != 2 || len(form.WorkflowSelectionRules) != 2 ||
		len(form.Fields) != 1 || form.Fields[0].ID != "severity" || string(form.ConditionValues["switch"]) != "true" || form.DefaultWorkflowID != "ordinary" {
		t.Fatalf("conditional workflow is missing from schema or the creation form's effective defaults: %+v, %+v", schema, form)
	}

	counts := func() [3]int {
		t.Helper()
		var cells [3]int
		must(t, db.QueryRowContext(ctx, `SELECT
			(SELECT count(*) FROM records WHERE (tenant_id, project_id)=($1,$2)),
			(SELECT count(*) FROM audit_events WHERE (tenant_id, project_id)=($1,$2)),
			(SELECT count(*) FROM event_outbox WHERE (tenant_id, project_id)=($1,$2))`, owner.TenantID, project.ID).
			Scan(&cells[0], &cells[1], &cells[2]))
		return cells
	}
	before := counts()
	ordinary, hotfix := "ordinary", "hotfix"
	input := store.CreateRecordInput{TypeID: "issue", Title: "按默认分类走紧急流程", ExpectedWorkflowID: &ordinary}
	_, err = repo.CreateRecord(ctx, editor, project.ID, input, "conditional-create")
	requireDomainError(t, err, http.StatusConflict, "stale_workflow_selection")
	input.WorkflowID = "hotfix"
	_, err = repo.CreateRecord(ctx, editor, project.ID, input, "conditional-create")
	requireDomainError(t, err, http.StatusBadRequest, "invalid_expected_workflow")
	if after := counts(); after != before {
		t.Fatalf("invalid workflow preconditions wrote records, audits or events: %v -> %v", before, after)
	}
	input.WorkflowID, input.ExpectedWorkflowID = "", &hotfix
	first, err := repo.CreateRecord(ctx, editor, project.ID, input, "conditional-create")
	must(t, err)
	if first.WorkflowID != "hotfix" || first.Status != "triage" || first.SpaceReleaseRevision != v1.Revision {
		t.Fatalf("automatic selection did not pin the matching workflow: %+v", first)
	}
	filteredDetail, err := repo.RecordDetailForm(ctx, editor, project.ID, first.ID)
	must(t, err)
	if len(filteredDetail.WorkflowSelectionRules) != 0 {
		t.Fatalf("detail form included creation rules: %+v", filteredDetail)
	}
	manual, err := repo.CreateRecord(ctx, editor, project.ID, store.CreateRecordInput{TypeID: "issue", Title: "手选常规", WorkflowID: "ordinary"}, "")
	must(t, err)
	if manual.WorkflowID != "ordinary" {
		t.Fatalf("explicit choice did not override matching rule: %+v", manual)
	}
	override := map[string]json.RawMessage{"switch": json.RawMessage(`false`)}
	overridden, err := repo.CreateRecord(ctx, editor, project.ID, store.CreateRecordInput{TypeID: "issue", Title: "命中首条规则", Values: override}, "")
	must(t, err)
	if overridden.WorkflowID != "ordinary" || overridden.Status != "open" {
		t.Fatalf("first matching compound rule did not win: %+v", overridden)
	}
	edited, err := repo.UpdateRecord(ctx, editor, project.ID, first.ID, store.UpdateRecordInput{Revision: first.Revision, Values: override})
	must(t, err)
	if edited.WorkflowID != first.WorkflowID || edited.Status != first.Status {
		t.Fatalf("editing a selector rerouted an existing record: %+v", edited)
	}

	template, err := repo.CreateTemplate(ctx, owner, store.CreateTemplateInput{Name: "自动工作流模板", SpaceID: space.ID, IndependentDefinitions: true, DraftOnly: true})
	must(t, err)
	templateDraft, err := repo.SaveTemplateDraft(ctx, owner, template.ID, store.SaveProjectTemplateDraftInput{
		DraftRevision: 1, Name: "自动工作流模板", SpaceConfiguration: &configuration,
	})
	must(t, err)
	simulationInput := store.TemplateSimulationInput{DraftRevision: templateDraft.DraftRevision, TypeID: "issue"}
	simulated, err := repo.SimulateTemplateDraft(ctx, owner, template.ID, simulationInput)
	must(t, err)
	if simulated.CreationIssue != nil || simulated.WorkflowID != first.WorkflowID || simulated.Status != first.Status {
		t.Fatalf("simulation did not select the runtime's workflow: %+v", simulated)
	}
	simulationInput.Values = override
	simulated, err = repo.SimulateTemplateDraft(ctx, owner, template.ID, simulationInput)
	must(t, err)
	if simulated.CreationIssue != nil || simulated.WorkflowID != overridden.WorkflowID || simulated.Status != overridden.Status {
		t.Fatalf("simulation did not match the runtime's value override: %+v", simulated)
	}

	draft.Types[0].WorkflowSelectionRules = nil
	draft, err = repo.SaveSpaceDraft(ctx, owner, space.ID, draft)
	must(t, err)
	v2, err := repo.PublishSpaceDraft(ctx, owner, space.ID, draft.Revision)
	must(t, err)
	_, err = repo.AdoptProjectSpaceRelease(ctx, owner, project.ID, form.ConfigRevision, v2.Revision)
	must(t, err)
	replay, err := repo.CreateRecord(ctx, editor, project.ID, input, "conditional-create")
	must(t, err)
	if replay.ID != first.ID || replay.WorkflowID != first.WorkflowID || replay.SpaceReleaseRevision != v1.Revision || replay.Revision != first.Revision {
		t.Fatalf("workflow definition changes altered an idempotent creation receipt: %+v", replay)
	}
	input.Title, input.ExpectedWorkflowID = "采用新版默认工作流", &ordinary
	next, err := repo.CreateRecord(ctx, editor, project.ID, input, "next-conditional-create")
	must(t, err)
	if next.WorkflowID != "ordinary" || next.SpaceReleaseRevision != v2.Revision {
		t.Fatalf("new work item did not use the current fallback: %+v", next)
	}
}

func TestTaskPredecessorGuardsConditionallySelectedWorkflowOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := store.New(db)
	owner := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	space, err := repo.CreateSpace(ctx, owner, "工序流程条件空间")
	must(t, err)
	definitions := recordFlowTestConfiguration()
	childType := &definitions.Types[2]
	childType.WorkflowIDs = append(childType.WorkflowIDs, "active-flow")
	childType.FieldBindings = append(childType.FieldBindings, store.SpaceFieldBinding{FieldID: "switch"})
	childType.WorkflowSelectionRules = []store.WorkflowSelectionRule{{ID: "start-now", WorkflowID: "active-flow", Conditions: []store.SpaceFormCondition{
		{FieldID: "switch", Equals: json.RawMessage(`true`)},
	}}}
	definitions.Workflows = append(definitions.Workflows, store.SpaceWorkflow{ID: "active-flow", Key: "active-flow", Name: "立即进行", InitialStatusID: "running",
		Statuses: []store.WorkflowStatus{{ID: "running", Name: "进行中", Category: "in_progress"}}})
	draft, err := repo.SaveSpaceDraft(ctx, owner, space.ID, definitions)
	must(t, err)
	release, err := repo.PublishSpaceDraft(ctx, owner, space.ID, draft.Revision)
	must(t, err)
	project, err := repo.CreateProject(ctx, owner, store.CreateProjectInput{Name: "工序条件项目", SpaceID: space.ID, SpaceReleaseRevision: release.Revision})
	must(t, err)
	parent, err := repo.CreateRecord(ctx, owner, project.ID, store.CreateRecordInput{TypeID: "issue", Title: "等待工序"}, "")
	must(t, err)
	config, err := repo.Config(ctx, owner, project.ID)
	must(t, err)
	selectActive := map[string]json.RawMessage{"switch": json.RawMessage(`true`)}
	config.TaskTemplates = []store.TaskTemplate{{ID: "order-pack", Name: "依赖工序", ParentTypeID: "issue", Items: []store.TaskTemplateItem{
		{ID: "first", TypeID: "guarded-task", Title: "第一个工序"},
		{ID: "second", TypeID: "guarded-task", Title: "后继工序", DependsOn: []string{"first"}, Values: selectActive},
	}}}
	_, err = repo.PublishConfig(ctx, owner, project.ID, config)
	requireDomainError(t, err, http.StatusBadRequest, "invalid_task_template_dependency")
	config.TaskTemplates[0].Items[1].Values = nil
	config.TaskTemplates[0].Items[1].InputFieldIDs = []string{"switch"}
	_, err = repo.PublishConfig(ctx, owner, project.ID, config)
	must(t, err)
	_, err = repo.ApplyTaskTemplate(ctx, owner, project.ID, parent.ID, "order-pack", store.ApplyTaskTemplateInput{
		ItemValues: map[string]map[string]json.RawMessage{"second": selectActive},
	})
	requireDomainError(t, err, http.StatusBadRequest, "invalid_task_template_dependency")
	var count int
	must(t, db.QueryRowContext(ctx, `SELECT count(*) FROM records WHERE (tenant_id,project_id)=($1,$2)`, owner.TenantID, project.ID).Scan(&count))
	if count != 1 {
		t.Fatalf("workflow selected by a predecessor task left a partial batch: %d", count)
	}
	applied, err := repo.ApplyTaskTemplate(ctx, owner, project.ID, parent.ID, "order-pack", store.ApplyTaskTemplateInput{})
	must(t, err)
	if len(applied.Items) != 2 || applied.Items[1].WorkflowID != "guarded-flow" ||
		!slices.Equal(applied.Items[1].PredecessorIDs, []string{applied.Items[0].ID}) {
		t.Fatalf("compatible workflow did not preserve the task predecessor: %+v", applied)
	}
}
