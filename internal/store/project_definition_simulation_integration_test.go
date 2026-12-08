package store_test

import (
	"encoding/json"
	"net/http"
	"reflect"
	"slices"
	"testing"

	"ones.local/backend/internal/store"
	"ones.local/backend/internal/testworld/workitemfixture"
)

func TestSimulateProjectDefinitionDraftOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := store.New(db)
	owner := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	developer := store.Principal{TenantID: owner.TenantID, MemberID: "zhou"}
	reviewer := store.Principal{TenantID: owner.TenantID, MemberID: "chen"}
	project, err := createProjectInOwnSpace(repo, ctx, owner, store.CreateProjectInput{Name: "项目草稿流程模拟"})
	must(t, err)
	for _, actor := range []store.Principal{developer, reviewer} {
		_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(owner), project.ID, actor.MemberID, "editor")
		must(t, err)
	}
	save := func(configuration store.ProjectDefinition) store.ProjectDefinitionDraft {
		t.Helper()
		draft, err := definitionServiceForTest(repo).ProjectDefinitionDraft(ctx, definitionActorForTest(owner), project.ID)
		must(t, err)
		result, err := definitionServiceForTest(repo).SaveProjectDefinitionDraft(ctx, definitionActorForTest(owner), project.ID, store.SaveProjectDefinitionDraftInput{
			Revision: draft.Revision, BaseProjectRevision: draft.BaseProjectRevision, Configuration: configuration,
		})
		must(t, err)
		return result
	}
	roleRules := []store.RoleDefaultRule{
		{ID: "lead-default", RoleID: "lead", BindingKey: "coordination"},
		{ID: "development-default", RoleID: "developer", BindingKey: "development"},
		{ID: "review-default", RoleID: "qa", BindingKey: "review"},
	}
	configureDefaults := func(configuration *store.ProjectDefinition) {
		configuration.Types[0].RoleDefaultRules = slices.Clone(roleRules)
		build := &configuration.Workflows[0].NodeFlow.Nodes[1]
		build.AssigneeMode, build.RoleIDs = store.NodeAssigneeModeDirect, nil
		build.AssigneeDefaults = &store.NodeAssigneeDefaults{Mode: store.NodeAssigneeDefaultsFirstMatch,
			Fallback: &store.NodeAssigneeDefaultSource{BindingKey: "development"}}
	}
	baseline := nodeFlowConfiguration()
	configureDefaults(&baseline)
	firstDraft := save(baseline)
	current, err := definitionServiceForTest(repo).PublishProjectDefinitionDraft(ctx, definitionActorForTest(owner), project.ID, store.PublishProjectDefinitionDraftInput{
		Revision: firstDraft.Revision, BaseProjectRevision: firstDraft.BaseProjectRevision,
	})
	must(t, err)
	bindings, err := workItemServiceForTest(repo).ReplaceProjectRoleDefaultBindings(ctx, workItemActorForTest(owner), project.ID, workitemfixture.ReplaceProjectRoleDefaultBindingsInput{
		Bindings: []workitemfixture.ProjectRoleDefaultBinding{
			{Key: "coordination", MemberIDs: []string{owner.MemberID}},
			{Key: "development", MemberIDs: []string{developer.MemberID}},
			{Key: "review", MemberIDs: []string{reviewer.MemberID}},
		},
	})
	must(t, err)
	actual, err := createRecordForTest(repo, ctx, owner, project.ID, store.CreateRecordInput{TypeID: "delivery", Title: "保留已发布配置的正在处理的工作项"}, "")
	must(t, err)
	actual, err = readWorkItemRecord(repo, ctx, owner, project.ID, actual.ID)
	must(t, err)
	actualFlow, err := repo.RecordNodeFlow(ctx, owner, project.ID, actual.ID)
	must(t, err)
	requireNodeState(t, actualFlow, "intake", "active")
	if len(actualFlow.NodeFlow.Nodes) == 0 || actualFlow.NodeFlow.Nodes[0].FormID != "routing-form" {
		t.Fatal("live record did not start on the original release")
	}

	configuration := projectLocalDefinitionFixture("草稿中的交付定义")
	configureDefaults(&configuration)
	configuration.Types[0].RoleDefaultRules = append(configuration.Types[0].RoleDefaultRules,
		store.RoleDefaultRule{ID: "release-default", RoleID: "release-manager", BindingKey: "coordination"})
	configuration.Workflows[1].Transitions[0].RoleIDs = []string{"lead"}
	configuration.Workflows[1].Transitions[0].FormID = "expedited-evidence"
	configuration.Forms = append(configuration.Forms, store.ProjectForm{ID: "expedited-evidence", Key: "expedited-evidence", Name: "快速交付证明",
		TypeID: "delivery", Context: "transition", Fields: []store.ProjectFormField{{FieldID: "approval-note", Required: true}}})
	draft := save(configuration)
	sibling, err := definitionServiceForTest(repo).CreateProject(ctx, definitionActorForTest(owner), store.CreateProjectInput{Name: "无目标项目权限的同空间项目", SpaceID: project.SpaceID})
	must(t, err)
	siblingAdmin := store.Principal{TenantID: owner.TenantID, MemberID: "lin"}
	_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(owner), sibling.ID, siblingAdmin.MemberID, "admin")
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
	input := store.ProjectDefinitionSimulationInput{BaseProjectRevision: draft.BaseProjectRevision,
		TemplateSimulationInput: store.TemplateSimulationInput{DraftRevision: draft.Revision, TypeID: "delivery"}}
	_, err = definitionServiceForTest(repo).SimulateProjectDefinitionDraft(ctx, definitionActorForTest(developer), project.ID, input)
	requireDomainError(t, err, http.StatusForbidden, "project_admin_required")
	_, err = definitionServiceForTest(repo).SimulateProjectDefinitionDraft(ctx, definitionActorForTest(store.Principal{TenantID: "foreign-tenant", MemberID: owner.MemberID}), project.ID, input)
	requireDomainError(t, err, http.StatusNotFound, "project_not_found")
	_, err = definitionServiceForTest(repo).SimulateProjectDefinitionDraft(ctx, definitionActorForTest(siblingAdmin), project.ID, input)
	requireDomainError(t, err, http.StatusNotFound, "project_not_found")
	stale := input
	stale.DraftRevision = firstDraft.Revision
	_, err = definitionServiceForTest(repo).SimulateProjectDefinitionDraft(ctx, definitionActorForTest(owner), project.ID, stale)
	requireDomainError(t, err, http.StatusConflict, "stale_project_definition_draft")
	stale = input
	stale.BaseProjectRevision = firstDraft.BaseProjectRevision
	_, err = definitionServiceForTest(repo).SimulateProjectDefinitionDraft(ctx, definitionActorForTest(owner), project.ID, stale)
	requireDomainError(t, err, http.StatusConflict, "stale_config_revision")
	invalid := input
	invalid.RoleDefaultBindings = map[string][]string{"invalid key!": {"sample-lead"}}
	_, err = definitionServiceForTest(repo).SimulateProjectDefinitionDraft(ctx, definitionActorForTest(owner), project.ID, invalid)
	requireDomainError(t, err, http.StatusBadRequest, "invalid_project_simulation_role_bindings")

	run := func(sample store.ProjectDefinitionSimulationInput, steps ...store.TemplateSimulationStep) store.ProjectDefinitionSimulationResult {
		t.Helper()
		sample.Steps = steps
		result, err := definitionServiceForTest(repo).SimulateProjectDefinitionDraft(ctx, definitionActorForTest(owner), project.ID, sample)
		must(t, err)
		if result.ProjectID != project.ID || result.DraftRevision != draft.Revision || result.BaseProjectRevision != current.Revision ||
			result.RoleDefaultsRevision != bindings.Revision || result.RestoredFromRevision != 0 || result.CreationIssue != nil {
			t.Fatalf("simulation lost the selected project draft or default version: %+v", result)
		}
		return result
	}
	intake := store.TemplateSimulationStep{Action: "confirm", NodeID: "intake", ActorID: owner.MemberID,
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
	build := store.TemplateSimulationStep{Action: "confirm", NodeID: "build", ActorID: developer.MemberID}
	verify := store.TemplateSimulationStep{Action: "confirm", NodeID: "verify", ActorID: reviewer.MemberID,
		Values: map[string]json.RawMessage{"evidence": json.RawMessage(`"通过"`)}}
	ship := store.TemplateSimulationStep{Action: "confirm", NodeID: "ship", ActorID: owner.MemberID}
	node := run(input, intake, build, verify, ship)
	if node.Mode != "node" || node.WorkflowID != "delivery-flow" || node.Status != "released" || node.NodeFlow == nil || node.NodeFlow.State != "completed" ||
		len(node.Steps) != 4 || slices.ContainsFunc(node.Steps, func(step store.TemplateSimulationStepResult) bool { return !step.Accepted }) ||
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
	transition := store.TemplateSimulationStep{Action: "transition", TargetStatusID: "complete", ActorID: owner.MemberID}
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
	stillActual, err := readWorkItemRecord(repo, ctx, owner, project.ID, actual.ID)
	must(t, err)
	stillFlow, err := repo.RecordNodeFlow(ctx, owner, project.ID, actual.ID)
	must(t, err)
	if !reflect.DeepEqual(actual, stillActual) || !reflect.DeepEqual(actualFlow, stillFlow) {
		t.Fatalf("simulation affected real pinned work item %s: record changed=%v flow changed=%v", actual.ID,
			!reflect.DeepEqual(actual, stillActual), !reflect.DeepEqual(actualFlow, stillFlow))
	}

	firstRevision := current.Revision
	restored, err := definitionServiceForTest(repo).RestoreProjectDefinitionDraft(ctx, definitionActorForTest(owner), project.ID, firstRevision, store.RestoreProjectDefinitionDraftInput{
		Revision: draft.Revision, BaseProjectRevision: current.Revision,
	})
	must(t, err)
	input.DraftRevision = restored.Revision
	ancestor, err := definitionServiceForTest(repo).SimulateProjectDefinitionDraft(ctx, definitionActorForTest(owner), project.ID, input)
	must(t, err)
	if ancestor.RestoredFromRevision != firstRevision || ancestor.DraftRevision != restored.Revision || ancestor.NodeFlow == nil ||
		len(ancestor.NodeFlow.NodeFlow.Nodes) == 0 || ancestor.NodeFlow.NodeFlow.Nodes[0].FormID != "routing-form" {
		t.Fatalf("restored draft simulation omitted its lineage or restored flow: %+v", ancestor)
	}
}

func TestProjectDefinitionSimulationUsesProjectTaskTemplatesOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := store.New(db)
	owner := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	project, err := createProjectInOwnSpace(repo, ctx, owner, store.CreateProjectInput{Name: "模拟项目自动任务模板"})
	must(t, err)
	configuration := sampleProjectDefinition()
	configuration.Types = append(configuration.Types, store.ProjectWorkItemType{ID: "step", Key: "step", Name: "处理工序", IsTask: true})
	draft, err := definitionServiceForTest(repo).SaveProjectDefinitionDraft(ctx, definitionActorForTest(owner), project.ID, store.SaveProjectDefinitionDraftInput{
		BaseProjectRevision: 1, Configuration: configuration,
	})
	must(t, err)
	active, err := definitionServiceForTest(repo).PublishProjectDefinitionDraft(ctx, definitionActorForTest(owner), project.ID, store.PublishProjectDefinitionDraftInput{
		Revision: draft.Revision, BaseProjectRevision: draft.BaseProjectRevision,
	})
	must(t, err)
	active.TaskTemplates = []store.TaskTemplate{{ID: "urgent-steps", Name: "紧急问题的自动工序", ParentTypeID: "bug",
		CreateCondition: &store.TaskTemplateCreateCondition{FieldID: "priority", OptionID: "urgent", Priority: 10},
		Items:           []store.TaskTemplateItem{{ID: "process", TypeID: "step", Title: "处理此工作项"}},
	}}
	overlay, err := definitionServiceForTest(repo).PublishConfig(ctx, definitionActorForTest(owner), project.ID, projectContent(active))
	must(t, err)
	fixture, err := createRecordForTest(repo, ctx, owner, project.ID, store.CreateRecordInput{TypeID: "bug", Title: "当前定义仍可创建工序"}, "")
	must(t, err)
	if fixture.WorkflowID != "regular" {
		t.Fatalf("published configuration setup is invalid: %+v", fixture)
	}
	configuration.Types[2].Disabled = true
	draft, err = definitionServiceForTest(repo).SaveProjectDefinitionDraft(ctx, definitionActorForTest(owner), project.ID, store.SaveProjectDefinitionDraftInput{
		Revision: draft.Revision, BaseProjectRevision: overlay.Revision, Configuration: configuration,
	})
	must(t, err)
	before := snapshotTemplateSimulationEffects(t, db, owner.TenantID)
	input := store.ProjectDefinitionSimulationInput{BaseProjectRevision: draft.BaseProjectRevision,
		TemplateSimulationInput: store.TemplateSimulationInput{DraftRevision: draft.Revision, TypeID: "bug"}}
	blocked, err := definitionServiceForTest(repo).SimulateProjectDefinitionDraft(ctx, definitionActorForTest(owner), project.ID, input)
	must(t, err)
	if blocked.TaskTemplateID != "urgent-steps" || blocked.CreationIssue == nil || blocked.CreationIssue.Code != "work_item_type_disabled" || blocked.Status != "" {
		t.Fatalf("simulation missed an automatic task template whose draft child type was disabled: %+v", blocked)
	}
	input.Values = map[string]json.RawMessage{"priority": json.RawMessage(`"normal"`)}
	unmatched, err := definitionServiceForTest(repo).SimulateProjectDefinitionDraft(ctx, definitionActorForTest(owner), project.ID, input)
	must(t, err)
	if unmatched.CreationIssue != nil || unmatched.TaskTemplateID != "" || unmatched.Status != "open" {
		t.Fatalf("unmatched auto task template blocked an ordinary sample: %+v", unmatched)
	}
	if after := snapshotTemplateSimulationEffects(t, db, owner.TenantID); before != after {
		t.Fatalf("task template simulation enqueued effects or created records: %v -> %v", before, after)
	}
}

type projectDefinitionSimulationEffects struct {
	config   store.ProjectConfig
	draft    store.ProjectDefinitionDraft
	releases store.ProjectDefinitionReleasePage
	bindings workitemfixture.ProjectRoleDefaultBindings
}

func snapshotProjectDefinitionSimulationEffects(t *testing.T, repo *store.Store, actor store.Principal, projectID string) projectDefinitionSimulationEffects {
	t.Helper()
	ctx := t.Context()
	config, err := definitionServiceForTest(repo).Config(ctx, definitionActorForTest(actor), projectID)
	must(t, err)
	draft, err := definitionServiceForTest(repo).ProjectDefinitionDraft(ctx, definitionActorForTest(actor), projectID)
	must(t, err)
	releases, err := definitionServiceForTest(repo).ProjectDefinitionReleases(ctx, definitionActorForTest(actor), projectID, 0, 10)
	must(t, err)
	bindings, err := workItemServiceForTest(repo).ProjectRoleDefaultBindings(ctx, workItemActorForTest(actor), projectID)
	must(t, err)
	return projectDefinitionSimulationEffects{config: config, draft: draft, releases: releases, bindings: bindings}
}
