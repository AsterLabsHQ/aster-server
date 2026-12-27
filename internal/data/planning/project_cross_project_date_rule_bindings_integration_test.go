package planning_test

import (
	"net/http"
	"reflect"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	definitionmodel "github.com/AsterLabsHQ/aster-server/internal/biz/definition/model"
	planningmodel "github.com/AsterLabsHQ/aster-server/internal/biz/planning/model"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/definitionfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestProjectCrossProjectDateRuleBindingsOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	repo := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	operator := testworld.Actor{TenantID: admin.TenantID, MemberID: "chen", RequestID: "auto-bind-date-rules"}
	space, err := repo.Definition.CreateSpace(ctx, definitionActorForTest(admin), "项目日期规则默认绑定")
	must(t, err)
	directory, err := repo.Definition.ReplaceSpaceBusinessLines(ctx, definitionActorForTest(admin), space.ID, definitionfixture.ReplaceBusinessLineDirectoryInput{
		Items: []definitionmodel.BusinessLineDefinition{{ID: "release-team", Name: "交付协作", Active: true, RoutingKey: "coordinated"}},
	})
	must(t, err)
	template, err := repo.Definition.CreateTemplate(ctx, definitionActorForTest(admin), configmodel.CreateTemplateInput{
		Name: "日期规则默认绑定模板", SpaceID: space.ID, DraftOnly: true,
	})
	must(t, err)
	draft, err := repo.Definition.TemplateDraft(ctx, definitionActorForTest(admin), template.ID)
	must(t, err)
	definition := projectfixture.NodeFlowDefinition()
	definition.Types = append(definition.Types, configmodel.ProjectWorkItemType{ID: "peer-task", Key: "peer-task", Name: "协作任务", IsTask: true})
	workflow := definition.Workflows[0].ID
	definition.Workflows[0].NodeFlow.CrossProjectDateRulePresets = []configmodel.ProjectCrossProjectDateRulePreset{
		{ID: "handoff", PeerKey: "downstream", NodeID: "ship", Direction: "peer_to_local", SourceDate: "finish", TargetDate: "start", OffsetWorkdays: 1},
		{ID: "input", PeerKey: "upstream", NodeID: "build", Direction: "peer_to_local", SourceDate: "finish", TargetDate: "start"},
	}
	const independentWorkflow = "independent-delivery"
	definition.Workflows = append(definition.Workflows, configmodel.ProjectWorkflow{
		ID: independentWorkflow, Key: independentWorkflow, Name: "独立交付", InitialStatusID: "open",
		Statuses: []configmodel.WorkflowStatus{{ID: "open", Name: "待处理", Category: "todo"}},
	})
	definition.Types[0].WorkflowIDs = append(definition.Types[0].WorkflowIDs, independentWorkflow)
	definition.Types[0].DefaultWorkflowID = independentWorkflow
	definition.Types[0].BusinessLineForm = &configmodel.ProjectBusinessLineForm{CreateMode: "optional", DefaultRoutingKey: "coordinated"}
	definition.Types[0].WorkflowSelectionRules = []configmodel.WorkflowSelectionRule{
		{ID: "coordinated-delivery", WorkflowID: workflow, BusinessLineKey: "coordinated"},
	}
	draft, err = repo.Definition.SaveTemplateDraft(ctx, definitionActorForTest(admin), template.ID, configmodel.SaveProjectTemplateDraftInput{
		DraftRevision: draft.DraftRevision, Name: draft.Name, Definition: &definition,
	})
	must(t, err)
	release, err := repo.Definition.PublishTemplateDraft(ctx, definitionActorForTest(admin), template.ID, configmodel.PublishProjectTemplateDraftInput{DraftRevision: draft.DraftRevision})
	must(t, err)
	projectInput := func(name string) configmodel.CreateProjectInput {
		return configmodel.CreateProjectInput{Name: name, SpaceID: space.ID, TemplateID: template.ID, TemplateRevision: release.Revision}
	}
	createPeer := func(name string) (definitionmodel.Project, workitemmodel.Record) {
		t.Helper()
		project, err := repo.Definition.CreateProject(ctx, definitionActorForTest(admin), projectInput(name))
		must(t, err)
		task, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(admin), project.ID, workitemmodel.CreateWorkItemInput{
			TypeID: "peer-task", Title: name,
			Schedule: &workitemmodel.Schedule{StartDate: "2026-12-07", DueDate: "2026-12-07"},
		}, "")
		must(t, err)
		_, err = repo.Definition.SetProjectMember(ctx, definitionActorForTest(admin), project.ID, operator.MemberID, "editor")
		must(t, err)
		return project, task
	}
	source, upstream := createPeer("输入项目")
	target, downstream := createPeer("输出项目")
	endpoint := func(project definitionmodel.Project, task workitemmodel.Record) planningmodel.CrossProjectPlanEndpoint {
		return planningmodel.CrossProjectPlanEndpoint{ProjectID: project.ID, RootRecordID: task.ID, ActivityID: "record:" + task.ID}
	}
	upBinding := planningmodel.ProjectCrossProjectDateRuleBinding{WorkflowID: workflow, Key: "upstream", CrossProjectPlanEndpoint: endpoint(source, upstream)}
	downBinding := planningmodel.ProjectCrossProjectDateRuleBinding{WorkflowID: workflow, Key: "downstream", CrossProjectPlanEndpoint: endpoint(target, downstream)}
	input := projectInput("带默认绑定的空白项目")
	input.CrossProjectDateRuleBindings = []planningmodel.ProjectCrossProjectDateRuleBinding{upBinding, downBinding}
	partial := input
	partial.CrossProjectDateRuleBindings = partial.CrossProjectDateRuleBindings[:1]
	if result, err := repo.Definition.PreviewProjectCreation(ctx, definitionActorForTest(admin), partial); err == nil && result.CanCreate {
		t.Fatalf("one workflow accepted incomplete default bindings: %+v", result)
	}
	_, err = repo.Definition.CreateProject(ctx, definitionActorForTest(admin), input)
	requireStatus(t, err, http.StatusBadRequest)
	preview, err := repo.Definition.PreviewProjectCreation(ctx, definitionActorForTest(admin), input)
	must(t, err)
	if !preview.CanCreate || preview.PreviewHash == "" || len(preview.Dependencies.CrossProjectDateRuleSlots) != 2 {
		t.Fatalf("preflight omitted valid schedule binding slots: %+v", preview)
	}
	newTitle := "输入任务更新"
	_, err = repo.WorkItems.UpdateRecord(ctx, workItemActor(admin), source.ID, upstream.ID, workitemtx.UpdateRecordTxInput{Revision: upstream.Revision, Title: &newTitle})
	must(t, err)
	input.PreviewHash = preview.PreviewHash
	_, err = repo.Definition.CreateProject(ctx, definitionActorForTest(admin), input)
	requireDomainError(t, err, http.StatusConflict, "stale_project_creation_preview")
	input.PreviewHash = ""
	preview, err = repo.Definition.PreviewProjectCreation(ctx, definitionActorForTest(admin), input)
	must(t, err)
	input.PreviewHash, input.IdempotencyKey = preview.PreviewHash, "project-default-date-bindings"
	main, err := repo.Definition.CreateProject(ctx, definitionActorForTest(admin), input)
	must(t, err)
	if replay, err := repo.Definition.CreateProject(ctx, definitionActorForTest(admin), input); err != nil || replay.ID != main.ID {
		t.Fatalf("confirmed project creation did not replay: %+v %v", replay, err)
	}
	initialRecords, err := repo.ProjectRecords(ctx, workItemActor(admin), main.ID)
	must(t, err)
	if len(initialRecords) != 0 {
		t.Fatal("saving default bindings at project creation unexpectedly created records")
	}
	for _, peer := range []definitionmodel.Project{source, target} {
		_, err = repo.Definition.DeleteProject(ctx, definitionActorForTest(admin), peer.ID, 1)
		requireDomainError(t, err, http.StatusConflict, "project_has_cross_project_date_rule_bindings")
	}
	parked, err := repo.Definition.DeleteProject(ctx, definitionActorForTest(admin), main.ID, 1)
	must(t, err)
	_, err = repo.Definition.RestoreProjectFromRecycleBin(ctx, definitionActorForTest(admin), main.ID, parked.Revision)
	must(t, err)
	_, err = repo.Definition.SetProjectMember(ctx, definitionActorForTest(admin), main.ID, operator.MemberID, "admin")
	must(t, err)
	readSettings := func(actor testworld.Actor) planningmodel.ProjectCrossProjectDateRuleBindings {
		t.Helper()
		settings, err := repo.Planning.ProjectCrossProjectDateRuleBindings(ctx, planningActor(actor), main.ID)
		must(t, err)
		return settings
	}
	settings := readSettings(operator)
	if settings.Revision != 1 || settings.ConfigRevision != 1 || !reflect.DeepEqual(settings.Bindings, []planningmodel.ProjectCrossProjectDateRuleBinding{downBinding, upBinding}) {
		t.Fatalf("project did not persist canonical bindings at creation: %+v", settings)
	}
	wrongProject := upBinding
	wrongProject.ProjectID = target.ID
	_, err = repo.Planning.ReplaceProjectCrossProjectDateRuleBindings(ctx, planningActor(operator), main.ID,
		planningmodel.ReplaceProjectCrossProjectDateRuleBindingsInput{ExpectedRevision: settings.Revision,
			ExpectedConfigRevision: &settings.ConfigRevision, Bindings: []planningmodel.ProjectCrossProjectDateRuleBinding{downBinding, wrongProject}})
	requireDomainError(t, err, http.StatusConflict, "project_cross_project_date_rule_binding_unavailable")
	if current := readSettings(operator); !reflect.DeepEqual(current, settings) {
		t.Fatalf("invalid scoped locator changed the saved bindings: %+v", current)
	}
	replace := planningmodel.ReplaceProjectCrossProjectDateRuleBindingsInput{ExpectedRevision: settings.Revision,
		ExpectedConfigRevision: &settings.ConfigRevision, Bindings: []planningmodel.ProjectCrossProjectDateRuleBinding{upBinding, downBinding},
	}
	unchanged, err := repo.Planning.ReplaceProjectCrossProjectDateRuleBindings(ctx, planningActor(operator), main.ID, replace)
	must(t, err)
	if unchanged.Revision != settings.Revision {
		t.Fatal("reapplying defaults with the same values bumped the revision")
	}
	stale := replace
	stale.ExpectedRevision = 0
	_, err = repo.Planning.ReplaceProjectCrossProjectDateRuleBindings(ctx, planningActor(operator), main.ID, stale)
	requireStatus(t, err, http.StatusConflict)

	create := workitemmodel.CreateWorkItemInput{TypeID: "delivery", Title: "依赖日期预设的交付",
		ExpectedBusinessLineDirectoryRevision: &directory.Revision}
	must(t, repo.BootstrapTenantAdmin(ctx, operator.TenantID, operator.MemberID))
	_, err = db.ExecContext(ctx, `ALTER TABLE event_outbox ADD CONSTRAINT reject_auto_date_rules
		CHECK (event_type <> 'work_item.cross_project_plan_date_rule_updated') NOT VALID`)
	must(t, err)
	if _, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(operator), main.ID, create, "auto-first"); err == nil {
		t.Fatal("outbox failure should abort record creation and default rules")
	}
	_, err = db.ExecContext(ctx, `ALTER TABLE event_outbox DROP CONSTRAINT reject_auto_date_rules`)
	must(t, err)
	recordsAfterFailure, err := repo.ProjectRecords(ctx, workItemActor(admin), main.ID)
	must(t, err)
	peerAfterFailure, err := repo.WorkItems.Record(ctx, workItemActor(admin), target.ID, downstream.ID)
	must(t, err)
	if len(recordsAfterFailure) != 0 || peerAfterFailure.Revision != downstream.Revision {
		t.Fatal("failed automatic binding left a record or peer revision")
	}
	first, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(operator), main.ID, create, "auto-first")
	must(t, err)
	if first.Revision != 2 || first.WorkflowID != workflow || first.BusinessLineID != "release-team" {
		t.Fatalf("create response did not return latest revision after incoming rule: %+v", first)
	}
	rules := func(record workitemmodel.Record) []planningmodel.CrossProjectPlanDateRule {
		t.Helper()
		listed, err := repo.Planning.ListCrossProjectPlanDateRules(ctx, planningActor(admin), main.ID, record.ID, planningmodel.CrossProjectPlanDateRuleQuery{})
		must(t, err)
		return listed.Items
	}
	if len(rules(first)) != 2 {
		t.Fatal("expected the new work item to get both rules without another command")
	}
	firstPlan, err := repo.Planning.RecordPlan(ctx, planningActor(operator), main.ID, first.ID)
	must(t, err)
	dueByNode := make(map[string]string)
	for _, row := range firstPlan.Rows {
		if row.Schedule != nil && row.NodeID != "" {
			dueByNode[row.NodeID] = row.Schedule.DueDate
		}
	}
	if dueByNode["build"] != "2026-12-08" || dueByNode["ship"] != "2026-12-09" {
		t.Fatalf("creation did not initialize the visible nodes from stored source dates: %+v", dueByNode)
	}
	create.Title = "第二个交付"
	second, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(operator), main.ID, create, "auto-second")
	must(t, err)
	if len(rules(second)) != 2 {
		t.Fatal("the second create failed to inherit the full existing peer scope")
	}
	scope, err := repo.Planning.DiscoverRecordPlanScheduleScope(ctx, planningActor(admin), main.ID, second.ID)
	must(t, err)
	if scope.Mode != "joint" || len(scope.Plans) != 4 {
		t.Fatalf("automatic defaults did not join both created plans and their peers: %+v", scope)
	}
	plans := make([]planningmodel.CrossProjectPlanReference, 0, len(scope.Plans))
	for _, plan := range scope.Plans {
		plans = append(plans, plan.CrossProjectPlanReference)
	}
	_, err = repo.Planning.PreviewCrossProjectPlanSchedule(ctx, planningActor(admin), planningmodel.CrossProjectPlanScheduleInput{Plans: plans, AnchorDate: "2026-12-07", Direction: "forward"})
	must(t, err)

	must(t, repo.Definition.RemoveProjectMember(ctx, definitionActorForTest(admin), source.ID, operator.MemberID))
	hidden := readSettings(operator)
	if len(hidden.Unavailable) != 1 || hidden.Unavailable[0].Key != "upstream" || !reflect.DeepEqual(hidden.Bindings, []planningmodel.ProjectCrossProjectDateRuleBinding{downBinding}) {
		t.Fatalf("read lost peer authorization but exposed its endpoint: %+v", hidden)
	}
	replayed, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(operator), main.ID, create, "auto-second")
	must(t, err)
	if replayed.ID != second.ID || replayed.Revision != second.Revision || len(rules(second)) != 2 {
		t.Fatalf("idempotent replay under peer revocation changed the stored result: %+v", replayed)
	}
	create.Title = "来源不可读，排期留待处理"
	deferred, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(operator), main.ID, create, "auto-deferred")
	must(t, err)
	recordsAfterDeferred, err := repo.ProjectRecords(ctx, workItemActor(admin), main.ID)
	must(t, err)
	if len(recordsAfterDeferred) != 3 || deferred.Revision != 1 || len(rules(deferred)) != 0 {
		t.Fatalf("peer authorization affected normal creation or left a partial rule batch: %+v", deferred)
	}
	unrelated, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(operator), main.ID, workitemmodel.CreateWorkItemInput{
		TypeID: "delivery", Title: "无此预设的工作项", SkipBusinessLineDefault: true,
	}, "plain")
	must(t, err)
	if unrelated.WorkflowID != independentWorkflow || len(rules(unrelated)) != 0 {
		t.Fatal("a work item without a business line was routed to the coordinated flow")
	}
	replace.Bindings = []planningmodel.ProjectCrossProjectDateRuleBinding{}
	cleared, err := repo.Planning.ReplaceProjectCrossProjectDateRuleBindings(ctx, planningActor(operator), main.ID, replace)
	must(t, err)
	if cleared.Revision != settings.Revision+1 || len(cleared.Bindings) != 0 || len(cleared.Unavailable) != 0 {
		t.Fatalf("clearing defaults did not save a fresh revision: %+v", cleared)
	}
	create.Title = "停用默认绑定后创建"
	plain, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(operator), main.ID, create, "defaults-cleared")
	must(t, err)
	if len(rules(plain)) != 0 || len(rules(first)) != 2 {
		t.Fatal("clearing defaults changed already materialized rules")
	}

	limited := testworld.Actor{TenantID: admin.TenantID, MemberID: "zhou"}
	_, err = repo.Definition.SetProjectMember(ctx, definitionActorForTest(admin), main.ID, limited.MemberID, "editor")
	must(t, err)
	create.Title = "编辑者创建普通交付事项"
	beforeBinding, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(limited), main.ID, create, "editor-before-binding")
	must(t, err)
	_, err = repo.Planning.ReplaceProjectCrossProjectDateRuleBindings(ctx, planningActor(admin), main.ID,
		planningmodel.ReplaceProjectCrossProjectDateRuleBindingsInput{ExpectedRevision: cleared.Revision,
			ExpectedConfigRevision: &cleared.ConfigRevision, Bindings: []planningmodel.ProjectCrossProjectDateRuleBinding{upBinding, downBinding}})
	must(t, err)
	afterBinding, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(limited), main.ID, create, "editor-after-binding")
	must(t, err)
	if beforeBinding.Revision != 1 || afterBinding.Revision != beforeBinding.Revision ||
		afterBinding.WorkflowID != beforeBinding.WorkflowID || afterBinding.BusinessLineID != beforeBinding.BusinessLineID ||
		afterBinding.Status != beforeBinding.Status || len(rules(beforeBinding)) != 0 || len(rules(afterBinding)) != 0 {
		t.Fatalf("hidden date bindings affected an ordinary creation: %+v vs %+v", beforeBinding, afterBinding)
	}
}
