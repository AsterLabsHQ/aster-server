package server_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	planningmodel "github.com/AsterLabsHQ/aster-server/internal/biz/planning/model"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestConditionalWorkflowSelectionOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	world := projectfixture.New(db)
	owner := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	editor := testworld.Actor{TenantID: owner.TenantID, MemberID: "chen"}
	space, err := world.Definition.CreateSpace(ctx, definitionActorForAPITest(t, owner), "按条件选择工作流")
	must(t, err)
	configuration := projectfixture.RecordFlowDefinition()
	configuration.Types[0].CreateFormID = "route-create"
	configuration.Types[0].WorkflowSelectionRules = []configmodel.WorkflowSelectionRule{
		{ID: "no-regression", WorkflowID: "ordinary", Conditions: []configmodel.ProjectFormCondition{
			{FieldID: "severity", Equals: json.RawMessage(`"high"`)}, {FieldID: "switch", Equals: json.RawMessage(`false`)},
		}},
		{ID: "urgent", WorkflowID: "hotfix", Conditions: []configmodel.ProjectFormCondition{{FieldID: "severity", Equals: json.RawMessage(`"high"`)}}},
	}
	configuration.Forms = append(configuration.Forms, configmodel.ProjectForm{ID: "route-create", Key: "route-create", Name: "按业务分类创建",
		TypeID: "issue", Context: "create", Fields: []configmodel.ProjectFormField{{FieldID: "severity"}}})
	draft := configuration
	v1 := publishAPITestTemplate(t, world, owner, space.ID, configuration)
	project, err := createAPITestProjectFromTemplate(t, ctx, world, owner, configmodel.CreateProjectInput{Name: "按条件创建的项目", SpaceID: space.ID}, v1)
	must(t, err)
	_, err = world.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, owner), project.ID, editor.MemberID, "editor")
	must(t, err)
	form, err := world.WorkItems.CreateRecordForm(ctx, workItemActorForAPITest(t, editor), project.ID, "issue")
	must(t, err)
	schema, err := world.WorkItems.ProjectRecordSchema(ctx, workItemActorForAPITest(t, editor), project.ID)
	must(t, err)
	typeIndex := slices.IndexFunc(schema.Types, func(kind workitemmodel.RecordSchemaType) bool { return kind.ID == "issue" })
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
	input := workitemmodel.CreateWorkItemInput{TypeID: "issue", Title: "按默认分类走紧急流程", ExpectedWorkflowID: &ordinary}
	_, err = createAPITestRecord(t, world.WorkItems, ctx, editor, project.ID, input, "conditional-create")
	requireDomainError(t, err, http.StatusConflict, "stale_workflow_selection")
	input.WorkflowID = "hotfix"
	_, err = createAPITestRecord(t, world.WorkItems, ctx, editor, project.ID, input, "conditional-create")
	requireDomainError(t, err, http.StatusBadRequest, "invalid_expected_workflow")
	if after := counts(); after != before {
		t.Fatalf("invalid workflow preconditions wrote records, audits or events: %v -> %v", before, after)
	}
	input.WorkflowID, input.ExpectedWorkflowID = "", &hotfix
	first, err := createAPITestRecord(t, world.WorkItems, ctx, editor, project.ID, input, "conditional-create")
	must(t, err)
	if first.WorkflowID != "hotfix" || first.Status != "triage" {
		t.Fatalf("automatic selection did not pin the matching workflow: %+v", first)
	}
	filteredDetail, err := world.WorkItems.RecordDetailForm(ctx, workItemActorForAPITest(t, editor), project.ID, first.ID)
	must(t, err)
	if len(filteredDetail.WorkflowSelectionRules) != 0 {
		t.Fatalf("detail form included creation rules: %+v", filteredDetail)
	}
	manual, err := createAPITestRecord(t, world.WorkItems, ctx, editor, project.ID, workitemmodel.CreateWorkItemInput{TypeID: "issue", Title: "手选常规", WorkflowID: "ordinary"}, "")
	must(t, err)
	if manual.WorkflowID != "ordinary" {
		t.Fatalf("explicit choice did not override matching rule: %+v", manual)
	}
	override := map[string]json.RawMessage{"switch": json.RawMessage(`false`)}
	overridden, err := createAPITestRecord(t, world.WorkItems, ctx, editor, project.ID, workitemmodel.CreateWorkItemInput{TypeID: "issue", Title: "命中首条规则", Values: override}, "")
	must(t, err)
	if overridden.WorkflowID != "ordinary" || overridden.Status != "open" {
		t.Fatalf("first matching compound rule did not win: %+v", overridden)
	}
	edited, err := updateAPITestRecord(t, world.WorkItems, ctx, editor, project.ID, first.ID, workitemtx.UpdateRecordTxInput{Revision: first.Revision, Values: override})
	must(t, err)
	if edited.WorkflowID != first.WorkflowID || edited.Status != first.Status {
		t.Fatalf("editing a selector rerouted an existing record: %+v", edited)
	}

	template, err := world.Definition.CreateTemplate(ctx, definitionActorForAPITest(t, owner), configmodel.CreateTemplateInput{Name: "自动工作流模板", SpaceID: space.ID, DraftOnly: true})
	must(t, err)
	templateDraft, err := world.Definition.SaveTemplateDraft(ctx, definitionActorForAPITest(t, owner), template.ID, configmodel.SaveProjectTemplateDraftInput{
		DraftRevision: 1, Name: "自动工作流模板", Definition: &configuration,
	})
	must(t, err)
	simulationInput := configmodel.TemplateSimulationInput{DraftRevision: templateDraft.DraftRevision, TypeID: "issue"}
	simulated, err := world.Definition.SimulateTemplateDraft(ctx, definitionActorForAPITest(t, owner), template.ID, simulationInput)
	must(t, err)
	if simulated.CreationIssue != nil || simulated.WorkflowID != first.WorkflowID || simulated.Status != first.Status {
		t.Fatalf("simulation did not select the runtime's workflow: %+v", simulated)
	}
	simulationInput.Values = override
	simulated, err = world.Definition.SimulateTemplateDraft(ctx, definitionActorForAPITest(t, owner), template.ID, simulationInput)
	must(t, err)
	if simulated.CreationIssue != nil || simulated.WorkflowID != overridden.WorkflowID || simulated.Status != overridden.Status {
		t.Fatalf("simulation did not match the runtime's value override: %+v", simulated)
	}

	draft.Types[0].WorkflowSelectionRules = nil
	v2 := publishAPITestTemplate(t, world, owner, space.ID, draft)
	_, err = publishViewFixtureTemplateToProject(t, ctx, world, owner, project.ID, v2)
	must(t, err)
	replay, err := createAPITestRecord(t, world.WorkItems, ctx, editor, project.ID, input, "conditional-create")
	must(t, err)
	if replay.ID != first.ID || replay.WorkflowID != first.WorkflowID || replay.Revision != first.Revision {
		t.Fatalf("workflow definition changes altered an idempotent creation receipt: %+v", replay)
	}
	input.Title, input.ExpectedWorkflowID = "采用新版默认工作流", &ordinary
	next, err := createAPITestRecord(t, world.WorkItems, ctx, editor, project.ID, input, "next-conditional-create")
	must(t, err)
	if next.WorkflowID != "ordinary" {
		t.Fatalf("new work item did not use the current fallback: %+v", next)
	}
}

func TestTaskPredecessorGuardsConditionallySelectedWorkflowOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	world := projectfixture.New(db)
	owner := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	space, err := world.Definition.CreateSpace(ctx, definitionActorForAPITest(t, owner), "工序流程条件空间")
	must(t, err)
	definitions := projectfixture.RecordFlowDefinition()
	childType := &definitions.Types[2]
	childType.WorkflowIDs = append(childType.WorkflowIDs, "active-flow")
	childType.FieldBindings = append(childType.FieldBindings, configmodel.ProjectFieldBinding{FieldID: "switch"})
	childType.WorkflowSelectionRules = []configmodel.WorkflowSelectionRule{{ID: "start-now", WorkflowID: "active-flow", Conditions: []configmodel.ProjectFormCondition{
		{FieldID: "switch", Equals: json.RawMessage(`true`)},
	}}}
	definitions.Workflows = append(definitions.Workflows, configmodel.ProjectWorkflow{ID: "active-flow", Key: "active-flow", Name: "立即进行", InitialStatusID: "running",
		Statuses: []configmodel.WorkflowStatus{{ID: "running", Name: "进行中", Category: "in_progress"}}})
	release := publishAPITestTemplate(t, world, owner, space.ID, definitions)
	project, err := createAPITestProjectFromTemplate(t, ctx, world, owner, configmodel.CreateProjectInput{Name: "工序条件项目", SpaceID: space.ID}, release)
	must(t, err)
	parent, err := createAPITestRecord(t, world.WorkItems, ctx, owner, project.ID, workitemmodel.CreateWorkItemInput{TypeID: "issue", Title: "等待工序"}, "")
	must(t, err)
	config, err := world.Definition.Config(ctx, definitionActorForAPITest(t, owner), project.ID)
	must(t, err)
	selectActive := map[string]json.RawMessage{"switch": json.RawMessage(`true`)}
	config.TaskTemplates = []configmodel.TaskTemplate{{ID: "order-pack", Name: "依赖工序", ParentTypeID: "issue", Items: []configmodel.TaskTemplateItem{
		{ID: "first", TypeID: "guarded-task", Title: "第一个工序"},
		{ID: "second", TypeID: "guarded-task", Title: "后继工序", DependsOn: []string{"first"}, Values: selectActive},
	}}}
	_, err = world.Definition.PublishConfig(ctx, definitionActorForAPITest(t, owner), project.ID, projectContent(config))
	requireDomainError(t, err, http.StatusBadRequest, "invalid_task_template_dependency")
	config.TaskTemplates[0].Items[1].Values = nil
	config.TaskTemplates[0].Items[1].InputFieldIDs = []string{"switch"}
	_, err = world.Definition.PublishConfig(ctx, definitionActorForAPITest(t, owner), project.ID, projectContent(config))
	must(t, err)
	_, err = world.Planning.ApplyTaskTemplate(ctx, planningActorForAPITest(t, owner), project.ID, parent.ID, "order-pack", planningmodel.CreateTaskTemplateApplyInput{
		ItemValues: map[string]map[string]json.RawMessage{"second": selectActive},
	})
	requireDomainError(t, err, http.StatusBadRequest, "invalid_task_template_dependency")
	var count int
	must(t, db.QueryRowContext(ctx, `SELECT count(*) FROM records WHERE (tenant_id,project_id)=($1,$2)`, owner.TenantID, project.ID).Scan(&count))
	if count != 1 {
		t.Fatalf("workflow selected by a predecessor task left a partial batch: %d", count)
	}
	applied, err := world.Planning.ApplyTaskTemplate(ctx, planningActorForAPITest(t, owner), project.ID, parent.ID, "order-pack", planningmodel.CreateTaskTemplateApplyInput{})
	must(t, err)
	if len(applied.Items) != 2 || applied.Items[1].WorkflowID != "guarded-flow" ||
		!slices.Equal(applied.Items[1].PredecessorIDs, []string{applied.Items[0].ID}) {
		t.Fatalf("compatible workflow did not preserve the task predecessor: %+v", applied)
	}
}
