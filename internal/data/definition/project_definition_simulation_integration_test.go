package definition_test

import (
	"encoding/json"
	"net/http"
	"reflect"
	"slices"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configengine"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/workitemfixture"
)

func TestSimulateProjectDefinitionDraftOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	repo := projectfixture.New(db)
	owner := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	developer := testworld.Actor{TenantID: owner.TenantID, MemberID: "zhou"}
	reviewer := testworld.Actor{TenantID: owner.TenantID, MemberID: "chen"}
	project, err := createDefinitionProject(ctx, repo, owner, configmodel.CreateProjectInput{Name: "项目草稿流程模拟"})
	must(t, err)
	for _, actor := range []testworld.Actor{developer, reviewer} {
		_, err = repo.Definition.SetProjectMember(ctx, definitionActorForTest(owner), project.ID, actor.MemberID, "editor")
		must(t, err)
	}
	save := func(configuration configmodel.ProjectDefinition) configmodel.ProjectDefinitionDraft {
		t.Helper()
		draft, err := repo.Definition.ProjectDefinitionDraft(ctx, definitionActorForTest(owner), project.ID)
		must(t, err)
		result, err := repo.Definition.SaveProjectDefinitionDraft(ctx, definitionActorForTest(owner), project.ID, configmodel.SaveProjectDefinitionDraftInput{
			Revision: draft.Revision, BaseProjectRevision: draft.BaseProjectRevision, Configuration: configuration,
		})
		must(t, err)
		return result
	}
	roleRules := []configmodel.RoleDefaultRule{
		{ID: "lead-default", RoleID: "lead", BindingKey: "coordination"},
		{ID: "development-default", RoleID: "developer", BindingKey: "development"},
		{ID: "review-default", RoleID: "qa", BindingKey: "review"},
	}
	configureDefaults := func(configuration *configmodel.ProjectDefinition) {
		configuration.Types[0].RoleDefaultRules = slices.Clone(roleRules)
		build := &configuration.Workflows[0].NodeFlow.Nodes[1]
		build.AssigneeMode, build.RoleIDs = workitemmodel.NodeAssigneeModeDirect, nil
		build.AssigneeDefaults = &configmodel.NodeAssigneeDefaults{Mode: configengine.NodeAssigneeDefaultsFirstMatch,
			Fallback: &configmodel.NodeAssigneeDefaultSource{BindingKey: "development"}}
	}
	baseline := projectfixture.NodeFlowDefinition()
	configureDefaults(&baseline)
	firstDraft := save(baseline)
	current, err := repo.Definition.PublishProjectDefinitionDraft(ctx, definitionActorForTest(owner), project.ID, configmodel.PublishProjectDefinitionDraftInput{
		Revision: firstDraft.Revision, BaseProjectRevision: firstDraft.BaseProjectRevision,
	})
	must(t, err)
	bindings, err := repo.WorkItems.ReplaceProjectRoleDefaultBindings(ctx, workItemActor(owner), project.ID, workitemfixture.ReplaceProjectRoleDefaultBindingsInput{
		Bindings: []workitemfixture.ProjectRoleDefaultBinding{
			{Key: "coordination", MemberIDs: []string{owner.MemberID}},
			{Key: "development", MemberIDs: []string{developer.MemberID}},
			{Key: "review", MemberIDs: []string{reviewer.MemberID}},
		},
	})
	must(t, err)
	actual, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(owner), project.ID, workitemmodel.CreateWorkItemInput{TypeID: "delivery", Title: "保留已发布配置的正在处理的工作项"}, "")
	must(t, err)
	actual, err = repo.WorkItems.Record(ctx, workItemActor(owner), project.ID, actual.ID)
	must(t, err)
	actualFlow, err := repo.Nodes.RecordNodeFlow(ctx, workItemActor(owner), project.ID, actual.ID)
	must(t, err)
	requireNodeState(t, actualFlow, "intake", "active")
	if len(actualFlow.NodeFlow.Nodes) == 0 || actualFlow.NodeFlow.Nodes[0].FormID != "routing-form" {
		t.Fatal("live record did not start on the original release")
	}

	configuration := projectLocalDefinitionFixture("草稿中的交付定义")
	configureDefaults(&configuration)
	configuration.Types[0].RoleDefaultRules = append(configuration.Types[0].RoleDefaultRules,
		configmodel.RoleDefaultRule{ID: "release-default", RoleID: "release-manager", BindingKey: "coordination"})
	configuration.Workflows[1].Transitions[0].RoleIDs = []string{"lead"}
	configuration.Workflows[1].Transitions[0].FormID = "expedited-evidence"
	configuration.Forms = append(configuration.Forms, configmodel.ProjectForm{ID: "expedited-evidence", Key: "expedited-evidence", Name: "快速交付证明",
		TypeID: "delivery", Context: "transition", Fields: []configmodel.ProjectFormField{{FieldID: "approval-note", Required: true}}})
	draft := save(configuration)
	sibling, err := repo.Definition.CreateProject(ctx, definitionActorForTest(owner), configmodel.CreateProjectInput{Name: "无目标项目权限的同空间项目", SpaceID: project.SpaceID})
	must(t, err)
	siblingAdmin := testworld.Actor{TenantID: owner.TenantID, MemberID: "lin"}
	_, err = repo.Definition.SetProjectMember(ctx, definitionActorForTest(owner), sibling.ID, siblingAdmin.MemberID, "admin")
	must(t, err)
	before := snapshotProjectDefinitionSimulationEffects(t, repo, owner, project.ID)
	beforeRows := snapshotTemplateSimulationEffects(t, db, owner.TenantID)
	var beforeRuntimeRows [6]int64
	readRuntimeRows := func(destination *[6]int64) {
		t.Helper()
		must(t, db.QueryRowContext(ctx, `SELECT
			(SELECT count(*) FROM project_config_revisions WHERE (tenant_id,project_id)=($1,$2)),
			(SELECT count(*) FROM record_node_attempts WHERE (tenant_id,project_id)=($1,$2)),
			(SELECT count(*) FROM record_plan_generated_deliverables WHERE tenant_id=$1),
			(SELECT count(*) FROM cross_project_node_start_jobs WHERE tenant_id=$1),
			(SELECT count(*) FROM cross_space_sync_jobs WHERE tenant_id=$1),
			(SELECT count(*) FROM automation_runs WHERE tenant_id=$1)`, owner.TenantID, project.ID).
			Scan(&destination[0], &destination[1], &destination[2], &destination[3], &destination[4], &destination[5]))
	}
	readRuntimeRows(&beforeRuntimeRows)
	input := configmodel.ProjectDefinitionSimulationInput{BaseProjectRevision: draft.BaseProjectRevision,
		TemplateSimulationInput: configmodel.TemplateSimulationInput{DraftRevision: draft.Revision, TypeID: "delivery"}}
	_, err = repo.Definition.SimulateProjectDefinitionDraft(ctx, definitionActorForTest(developer), project.ID, input)
	requireDomainError(t, err, http.StatusForbidden, "project_admin_required")
	_, err = repo.Definition.SimulateProjectDefinitionDraft(ctx, definitionActorForTest(testworld.Actor{TenantID: "foreign-tenant", MemberID: owner.MemberID}), project.ID, input)
	requireDomainError(t, err, http.StatusNotFound, "project_not_found")
	_, err = repo.Definition.SimulateProjectDefinitionDraft(ctx, definitionActorForTest(siblingAdmin), project.ID, input)
	requireDomainError(t, err, http.StatusNotFound, "project_not_found")
	stale := input
	stale.DraftRevision = firstDraft.Revision
	_, err = repo.Definition.SimulateProjectDefinitionDraft(ctx, definitionActorForTest(owner), project.ID, stale)
	requireDomainError(t, err, http.StatusConflict, "stale_project_definition_draft")
	stale = input
	stale.BaseProjectRevision = firstDraft.BaseProjectRevision
	_, err = repo.Definition.SimulateProjectDefinitionDraft(ctx, definitionActorForTest(owner), project.ID, stale)
	requireDomainError(t, err, http.StatusConflict, "stale_config_revision")
	invalid := input
	invalid.RoleDefaultBindings = map[string][]string{"invalid key!": {"sample-lead"}}
	_, err = repo.Definition.SimulateProjectDefinitionDraft(ctx, definitionActorForTest(owner), project.ID, invalid)
	requireDomainError(t, err, http.StatusBadRequest, "invalid_project_simulation_role_bindings")

	run := func(sample configmodel.ProjectDefinitionSimulationInput, steps ...configmodel.TemplateSimulationStep) configmodel.ProjectDefinitionSimulationResult {
		t.Helper()
		sample.Steps = steps
		result, err := repo.Definition.SimulateProjectDefinitionDraft(ctx, definitionActorForTest(owner), project.ID, sample)
		must(t, err)
		if result.ProjectID != project.ID || result.DraftRevision != draft.Revision || result.BaseProjectRevision != current.Revision ||
			result.RoleDefaultsRevision != bindings.Revision || result.RestoredFromRevision != 0 || result.CreationIssue != nil {
			t.Fatalf("simulation lost the selected project draft or default version: %+v", result)
		}
		return result
	}
	intake := configmodel.TemplateSimulationStep{Action: "confirm", NodeID: "intake", ActorID: owner.MemberID,
		Values: map[string]json.RawMessage{"extended": json.RawMessage("true"), "approval-note": json.RawMessage(`"同意完整验证"`)}}
	wrongRole := intake
	wrongRole.ActorID = developer.MemberID
	denied := run(input, wrongRole, intake)
	requireSimulationRejection(t, denied.TemplateSimulationResult, 0, "draft", "node_role_required")
	mustFill := intake
	mustFill.Values = map[string]json.RawMessage{"extended": json.RawMessage("true")}
	incomplete := run(input, mustFill, intake)
	requireSimulationRejection(t, incomplete.TemplateSimulationResult, 0, "draft", "transition_required_field")
	if _, exists := incomplete.Values["extended"]; exists {
		t.Fatalf("rejected form modified the sample: %+v", incomplete)
	}
	build := configmodel.TemplateSimulationStep{Action: "confirm", NodeID: "build", ActorID: developer.MemberID}
	verify := configmodel.TemplateSimulationStep{Action: "confirm", NodeID: "verify", ActorID: reviewer.MemberID,
		Values: map[string]json.RawMessage{"evidence": json.RawMessage(`"通过"`)}}
	ship := configmodel.TemplateSimulationStep{Action: "confirm", NodeID: "ship", ActorID: owner.MemberID}
	node := run(input, intake, build, verify, ship)
	if node.Mode != "node" || node.WorkflowID != "delivery-flow" || node.Status != "released" || node.NodeFlow == nil || node.NodeFlow.State != "completed" ||
		len(node.Steps) != 4 || slices.ContainsFunc(node.Steps, func(step configmodel.TemplateSimulationStepResult) bool { return !step.Accepted }) ||
		!slices.Equal(node.RoleAssignments["release-manager"], []string{owner.MemberID}) || !slices.Equal(node.RoleAssignments["qa"], []string{reviewer.MemberID}) {
		t.Fatalf("draft branch did not use the project role defaults: %+v", node)
	}
	requireNodeState(t, *node.NodeFlow, "intake", "completed")
	if len(node.NodeFlow.NodeFlow.Nodes) == 0 || node.NodeFlow.NodeFlow.Nodes[0].FormID != "project-routing" ||
		!slices.Equal(requireNodeState(t, *node.NodeFlow, "build", "completed").AssigneeIDs, []string{developer.MemberID}) {
		t.Fatalf("node run lost the draft form or effective assignee: %+v", node.NodeFlow)
	}
	requireNodeState(t, *node.NodeFlow, "quick", "skipped")
	requireNodeState(t, *node.NodeFlow, "verify", "completed")

	override := input
	override.RoleDefaultBindings = map[string][]string{"coordination": {"sample-lead"}}
	override.NodeAssigneeBindings = map[string][]string{"development": {"sample-builder"}}
	sampleIntake := intake
	sampleIntake.ActorID = "sample-lead"
	sampleBuild := build
	sampleBuild.ActorID = "sample-builder"
	isolated := run(override, sampleIntake, sampleBuild, verify)
	if len(isolated.Steps) != 3 || !isolated.Steps[2].Accepted || isolated.NodeFlow == nil ||
		!slices.Equal(isolated.RoleAssignments["lead"], []string{"sample-lead"}) ||
		!slices.Equal(isolated.RoleAssignments["developer"], []string{developer.MemberID}) ||
		!slices.Equal(requireNodeState(t, *isolated.NodeFlow, "build", "completed").AssigneeIDs, []string{"sample-builder"}) {
		t.Fatalf("sample overrides did not preserve separate, unspecified project defaults: %+v", isolated)
	}
	cleared := input
	cleared.RoleDefaultBindings = map[string][]string{"coordination": {}}
	clearResult := run(cleared, intake)
	requireSimulationRejection(t, clearResult.TemplateSimulationResult, 0, "draft", "node_role_required")
	if len(clearResult.RoleAssignments["release-manager"]) != 0 || !slices.Equal(clearResult.RoleAssignments["qa"], []string{reviewer.MemberID}) {
		t.Fatalf("explicit empty sample binding cleared other defaults or restored its own default: %+v", clearResult)
	}

	statusInput := input
	statusInput.WorkflowID = "expedited"
	transition := configmodel.TemplateSimulationStep{Action: "transition", TargetStatusID: "complete", ActorID: owner.MemberID}
	wrongStatusRole := transition
	wrongStatusRole.ActorID = developer.MemberID
	statusDenied := run(statusInput, wrongStatusRole, transition)
	requireSimulationRejection(t, statusDenied.TemplateSimulationResult, 0, "queued", "transition_role_required")
	statusIncomplete := run(statusInput, transition)
	requireSimulationRejection(t, statusIncomplete.TemplateSimulationResult, 0, "queued", "transition_required_field")
	transition.Values = map[string]json.RawMessage{"approval-note": json.RawMessage(`"批准快速交付"`)}
	status := run(statusInput, transition)
	if status.Mode != "status" || status.Status != "complete" || status.NodeFlow != nil || len(status.Steps) != 1 || !status.Steps[0].Accepted ||
		string(status.Values["approval-note"]) != `"批准快速交付"` {
		t.Fatalf("unpublished state workflow did not apply the sample form: %+v", status)
	}

	after := snapshotProjectDefinitionSimulationEffects(t, repo, owner, project.ID)
	afterRows := snapshotTemplateSimulationEffects(t, db, owner.TenantID)
	var afterRuntimeRows [6]int64
	readRuntimeRows(&afterRuntimeRows)
	if !reflect.DeepEqual(before, after) || beforeRows != afterRows || beforeRuntimeRows != afterRuntimeRows {
		t.Fatalf("simulation changed configuration, draft, releases, role mappings, or durable runtime effects: rows=%v -> %v, runtime=%v -> %v",
			beforeRows, afterRows, beforeRuntimeRows, afterRuntimeRows)
	}
	stillActual, err := repo.WorkItems.Record(ctx, workItemActor(owner), project.ID, actual.ID)
	must(t, err)
	stillFlow, err := repo.Nodes.RecordNodeFlow(ctx, workItemActor(owner), project.ID, actual.ID)
	must(t, err)
	if !reflect.DeepEqual(actual, stillActual) || !reflect.DeepEqual(actualFlow, stillFlow) {
		t.Fatalf("simulation affected real pinned work item %s: record changed=%v flow changed=%v", actual.ID,
			!reflect.DeepEqual(actual, stillActual), !reflect.DeepEqual(actualFlow, stillFlow))
	}

	firstRevision := current.Revision
	restored, err := repo.Definition.RestoreProjectDefinitionDraft(ctx, definitionActorForTest(owner), project.ID, firstRevision, configmodel.RestoreProjectDefinitionDraftInput{
		Revision: draft.Revision, BaseProjectRevision: current.Revision,
	})
	must(t, err)
	input.DraftRevision = restored.Revision
	ancestor, err := repo.Definition.SimulateProjectDefinitionDraft(ctx, definitionActorForTest(owner), project.ID, input)
	must(t, err)
	if ancestor.RestoredFromRevision != firstRevision || ancestor.DraftRevision != restored.Revision || ancestor.NodeFlow == nil ||
		len(ancestor.NodeFlow.NodeFlow.Nodes) == 0 || ancestor.NodeFlow.NodeFlow.Nodes[0].FormID != "routing-form" {
		t.Fatalf("restored draft simulation omitted its lineage or restored flow: %+v", ancestor)
	}
}

func TestProjectDefinitionSimulationUsesProjectTaskTemplatesOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	repo := projectfixture.New(db)
	owner := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	project, err := createDefinitionProject(ctx, repo, owner, configmodel.CreateProjectInput{Name: "模拟项目自动任务模板"})
	must(t, err)
	configuration := projectfixture.SampleDefinition()
	configuration.Types = append(configuration.Types, configmodel.ProjectWorkItemType{ID: "step", Key: "step", Name: "处理工序", IsTask: true})
	draft, err := repo.Definition.SaveProjectDefinitionDraft(ctx, definitionActorForTest(owner), project.ID, configmodel.SaveProjectDefinitionDraftInput{
		BaseProjectRevision: 1, Configuration: configuration,
	})
	must(t, err)
	active, err := repo.Definition.PublishProjectDefinitionDraft(ctx, definitionActorForTest(owner), project.ID, configmodel.PublishProjectDefinitionDraftInput{
		Revision: draft.Revision, BaseProjectRevision: draft.BaseProjectRevision,
	})
	must(t, err)
	active.TaskTemplates = []configmodel.TaskTemplate{{ID: "urgent-steps", Name: "紧急问题的自动工序", ParentTypeID: "bug",
		CreateCondition: &configmodel.TaskTemplateCreateCondition{FieldID: "priority", OptionID: "urgent", Priority: 10},
		Items:           []configmodel.TaskTemplateItem{{ID: "process", TypeID: "step", Title: "处理此工作项"}},
	}}
	overlay, err := repo.Definition.PublishConfig(ctx, definitionActorForTest(owner), project.ID, projectContent(active))
	must(t, err)
	fixture, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(owner), project.ID, workitemmodel.CreateWorkItemInput{TypeID: "bug", Title: "当前定义仍可创建工序"}, "")
	must(t, err)
	if fixture.WorkflowID != "regular" {
		t.Fatalf("published configuration setup is invalid: %+v", fixture)
	}
	configuration.Types[2].Disabled = true
	draft, err = repo.Definition.SaveProjectDefinitionDraft(ctx, definitionActorForTest(owner), project.ID, configmodel.SaveProjectDefinitionDraftInput{
		Revision: draft.Revision, BaseProjectRevision: overlay.Revision, Configuration: configuration,
	})
	must(t, err)
	before := snapshotTemplateSimulationEffects(t, db, owner.TenantID)
	input := configmodel.ProjectDefinitionSimulationInput{BaseProjectRevision: draft.BaseProjectRevision,
		TemplateSimulationInput: configmodel.TemplateSimulationInput{DraftRevision: draft.Revision, TypeID: "bug"}}
	blocked, err := repo.Definition.SimulateProjectDefinitionDraft(ctx, definitionActorForTest(owner), project.ID, input)
	must(t, err)
	if blocked.TaskTemplateID != "urgent-steps" || blocked.CreationIssue == nil || blocked.CreationIssue.Code != "work_item_type_disabled" || blocked.Status != "" {
		t.Fatalf("simulation missed an automatic task template whose draft child type was disabled: %+v", blocked)
	}
	input.Values = map[string]json.RawMessage{"priority": json.RawMessage(`"normal"`)}
	unmatched, err := repo.Definition.SimulateProjectDefinitionDraft(ctx, definitionActorForTest(owner), project.ID, input)
	must(t, err)
	if unmatched.CreationIssue != nil || unmatched.TaskTemplateID != "" || unmatched.Status != "open" {
		t.Fatalf("unmatched auto task template blocked an ordinary sample: %+v", unmatched)
	}
	if after := snapshotTemplateSimulationEffects(t, db, owner.TenantID); before != after {
		t.Fatalf("task template simulation enqueued effects or created records: %v -> %v", before, after)
	}
}

type projectDefinitionSimulationEffects struct {
	config   configmodel.ProjectConfig
	draft    configmodel.ProjectDefinitionDraft
	releases configmodel.ProjectDefinitionReleasePage
	bindings workitemfixture.ProjectRoleDefaultBindings
}

func snapshotProjectDefinitionSimulationEffects(t *testing.T, repo *projectfixture.World, actor testworld.Actor, projectID string) projectDefinitionSimulationEffects {
	t.Helper()
	ctx := t.Context()
	config, err := repo.Definition.Config(ctx, definitionActorForTest(actor), projectID)
	must(t, err)
	draft, err := repo.Definition.ProjectDefinitionDraft(ctx, definitionActorForTest(actor), projectID)
	must(t, err)
	releases, err := repo.Definition.ProjectDefinitionReleases(ctx, definitionActorForTest(actor), projectID, 0, 10)
	must(t, err)
	bindings, err := repo.WorkItems.ProjectRoleDefaultBindings(ctx, workItemActor(actor), projectID)
	must(t, err)
	return projectDefinitionSimulationEffects{config: config, draft: draft, releases: releases, bindings: bindings}
}
