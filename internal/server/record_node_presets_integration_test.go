package server_test

import (
	"net/http"
	"reflect"
	"slices"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	planningmodel "github.com/AsterLabsHQ/aster-server/internal/biz/planning/model"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestRecordNodePresetsOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	world := projectfixture.New(db)
	owner := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID, RequestID: "node-presets-runtime"}
	space, err := world.Definition.CreateSpace(ctx, definitionActorForAPITest(t, owner), "预设流程依赖")
	must(t, err)
	config := projectfixture.BatchWorkflowMigrationDefinition()
	graph := config.Workflows[0].NodeFlow
	graph.Nodes = append(graph.Nodes,
		configmodel.ProjectWorkflowNode{ID: "finance", Name: "成本核对", Completion: "any", RoleIDs: []string{"lead"}},
		configmodel.ProjectWorkflowNode{ID: "release", Name: "发布", Completion: "any", RoleIDs: []string{"lead"}},
	)
	graph.Edges = append(graph.Edges, configmodel.ProjectNodeEdge{From: "intake", To: "finance"}, configmodel.ProjectNodeEdge{From: "intake", To: "release"})
	firstDateRule := configmodel.ProjectNodeScheduleRule{
		SourceNodeID: "finance", TargetNodeID: "release", SourceDate: "finish", TargetDate: "start", OffsetWorkdays: 2,
	}
	graph.ScheduleRules = []configmodel.ProjectNodeScheduleRule{firstDateRule}
	first := publishAPITestTemplate(t, world, owner, space.ID, config)
	project, err := createAPITestProjectFromTemplate(t, ctx, world, owner, configmodel.CreateProjectInput{Name: "预设流程依赖项目", SpaceID: space.ID}, first)
	must(t, err)
	create := func(title string) workitemmodel.Record {
		t.Helper()
		row, err := createAPITestRecord(t, world.WorkItems, ctx, owner, project.ID, workitemmodel.CreateWorkItemInput{TypeID: "delivery", Title: title,
			RoleAssignments: map[string][]string{"lead": {owner.MemberID}, "qa": {owner.MemberID}}}, "")
		must(t, err)
		return row
	}
	confirm := func(recordID, nodeID string, revision workitemmodel.RecordNodeRevision, attempt int) (configmodel.RecordNodeFlow, error) {
		return world.Nodes.ActOnRecordNode(ctx, workItemActorForAPITest(t, owner), project.ID, recordID, nodeID,
			workitemmodel.RecordNodeActionInput{Revision: revision, Attempt: attempt, Action: "confirm"})
	}
	oldIdle, oldActive := create("待迁移旧实例"), create("已经过启动边界的旧实例")
	started, err := confirm(oldActive.ID, "intake", batchNodeActionFixtureRevision(t, world, owner, project.ID, oldActive.ID, "intake"), 1)
	must(t, err)
	if got := requireNodeState(t, started, "review", "active"); got.Attempt != 1 {
		t.Fatalf("without a preset the review did not open: %+v", got)
	}
	requireNodeState(t, started, "finance", "active")
	requireNodeState(t, started, "release", "active")
	graph = config.Workflows[0].NodeFlow
	graph.Nodes = append(graph.Nodes, configmodel.ProjectWorkflowNode{ID: "handoff", Name: "交接", Completion: "any", RoleIDs: []string{"lead"}})
	graph.Edges = append(graph.Edges, configmodel.ProjectNodeEdge{From: "intake", To: "handoff"})
	unlinked := false
	graph.ActivityDependencies = []configmodel.ProjectNodeActivityDependency{
		{TargetNodeID: "review", PredecessorNodeID: "finance", Kind: "finish_to_start", ScheduleLinked: &unlinked},
		{TargetNodeID: "release", PredecessorNodeID: "review", Kind: "finish_to_finish"},
		{TargetNodeID: "handoff", PredecessorNodeID: "release", Kind: "finish_to_start"},
	}
	secondDateRule := firstDateRule
	secondDateRule.OffsetWorkdays = 4
	graph.ScheduleRules = []configmodel.ProjectNodeScheduleRule{secondDateRule}
	second := publishAPITestTemplate(t, world, owner, space.ID, config)
	adopted, err := publishViewFixtureTemplateToProject(t, ctx, world, owner, project.ID, second)
	must(t, err)
	assertPlanEdge := func(recordID, targetID, predecessorID, kind string, scheduleLinked bool) {
		t.Helper()
		plan, err := world.Planning.RecordPlan(ctx, planningActorForAPITest(t, owner), project.ID, recordID)
		must(t, err)
		for _, row := range plan.Rows {
			if row.NodeID != targetID {
				continue
			}
			var expected []planningmodel.PlanActivityDependency
			if predecessorID != "" {
				expected = []planningmodel.PlanActivityDependency{{PredecessorID: "node:" + recordID + ":" + predecessorID, Kind: kind, ScheduleLinked: &scheduleLinked}}
			}
			if reflect.DeepEqual(row.ActivityDependencies, expected) {
				return
			}
			t.Fatalf("unexpected plan dependency for %s: %+v", targetID, row.ActivityDependencies)
		}
		t.Fatalf("target %s missing in plan", targetID)
	}
	assertPlanEdge(oldActive.ID, "review", "", "", false)
	current := create("采用新版的实例")
	for _, expected := range []struct {
		recordID string
		rule     configmodel.ProjectNodeScheduleRule
	}{{oldActive.ID, firstDateRule}, {current.ID, secondDateRule}} {
		flow, err := world.Nodes.RecordNodeFlow(ctx, workItemActorForAPITest(t, owner), project.ID, expected.recordID)
		must(t, err)
		if !slices.Equal(flow.NodeFlow.ScheduleRules, []configmodel.ProjectNodeScheduleRule{expected.rule}) {
			t.Fatalf("work item did not preserve its pinned date rule: %+v", flow.NodeFlow.ScheduleRules)
		}
	}
	assertPlanEdge(current.ID, "review", "finance", "finish_to_start", false)
	assertPlanEdge(current.ID, "release", "review", "finish_to_finish", true)
	currentFlow, err := confirm(current.ID, "intake", batchNodeActionFixtureRevision(t, world, owner, project.ID, current.ID, "intake"), 1)
	must(t, err)
	if got := requireNodeState(t, currentFlow, "review", "waiting"); got.Attempt != 0 {
		t.Fatalf("blocked review has an attempt: %+v", got)
	}
	archived, err := world.WorkItems.SetRecordArchived(ctx, workItemActorForAPITest(t, owner), project.ID, current.ID, lifecycleFixtureRevision(t, world, owner, project.ID, current.ID), true)
	must(t, err)
	if archived.ArchivedAt == nil {
		t.Fatalf("preset-only record did not archive: %+v", archived)
	}
	_, err = confirm(current.ID, "finance", mismatchedApplicationNodeRevision, 1)
	requireDomainError(t, err, http.StatusNotFound, "record_not_found")
	restored, err := world.WorkItems.SetRecordArchived(ctx, workItemActorForAPITest(t, owner), project.ID, current.ID, lifecycleFixtureRevision(t, world, owner, project.ID, current.ID), false)
	must(t, err)
	assertPlanEdge(current.ID, "review", "finance", "finish_to_start", false)
	assertPlanEdge(current.ID, "release", "review", "finish_to_finish", true)
	currentFlow, err = world.Nodes.RecordNodeFlow(ctx, workItemActorForAPITest(t, owner), project.ID, current.ID)
	must(t, err)
	if currentFlow.Revision != restored.Revision || requireNodeState(t, currentFlow, "review", "waiting").Attempt != 0 {
		t.Fatalf("restore changed the waiting preset node: %+v", currentFlow)
	}
	_, err = confirm(current.ID, "release", requireNodeState(t, currentFlow, "release", "active").ActionRevision, 1)
	requireDomainError(t, err, http.StatusConflict, "plan_activity_predecessors_incomplete_for_finish")
	for _, id := range []string{"finance", "review", "release", "handoff"} {
		active := requireNodeState(t, currentFlow, id, "active")
		currentFlow, err = confirm(current.ID, id, active.ActionRevision, 1)
		must(t, err)
	}
	if currentFlow.Status != "released" {
		t.Fatalf("new record did not finish on the adopted preset version: %+v", currentFlow)
	}
	override := create("移除实例的预设")
	overrideFlow, err := confirm(override.ID, "intake", batchNodeActionFixtureRevision(t, world, owner, project.ID, override.ID, "intake"), 1)
	must(t, err)
	patched, err := world.Planning.UpdateRecordPlanActivityDependencies(ctx, planningActorForAPITest(t, owner), project.ID, override.ID,
		planningmodel.UpdateRecordPlanActivityDependenciesInput{TargetID: "node:" + override.ID + ":review", Revision: notificationPlanActivityRevision(t, world, owner, project.ID, override.ID, "node:"+override.ID+":review"),
			Remove: []string{"node:" + override.ID + ":finance"}})
	must(t, err)
	assertPlanEdge(override.ID, "review", "", "", false)
	overrideFlow, err = world.Nodes.RecordNodeFlow(ctx, workItemActorForAPITest(t, owner), project.ID, override.ID)
	must(t, err)
	if got := requireNodeState(t, overrideFlow, "review", "active"); got.Attempt != 1 || patched.Revision != overrideFlow.Revision {
		t.Fatalf("instance override did not release the preset gate: %+v", overrideFlow)
	}
	assertPlanEdge(current.ID, "review", "finance", "finish_to_start", false)
	migration := func(recordID string) workitemmodel.RecordWorkflowMigrationInput {
		return workitemmodel.RecordWorkflowMigrationInput{ExpectedConfigRevision: adopted.Revision,
			Records: []workitemmodel.RecordWorkflowMigrationRecordInput{{RecordID: recordID, ExpectedRevision: currentWorkItemRevision(t, world, owner, project.ID, recordID)}}}
	}
	blocked, err := world.WorkItems.PreviewRecordWorkflowMigration(ctx, workItemActorForAPITest(t, owner), project.ID, migration(oldActive.ID))
	must(t, err)
	if blocked.CanApply || !slices.ContainsFunc(blocked.Items[0].Issues, func(issue configmodel.ConfigurationIssue) bool {
		return issue.Code == "workflow_migration_plan_dependency_incomplete"
	}) {
		t.Fatalf("migrating past an unmet preset gate was not blocked: %+v", blocked)
	}
	started, err = confirm(oldActive.ID, "finance", requireNodeState(t, started, "finance", "active").ActionRevision, 1)
	must(t, err)
	waitingInput := migration(oldActive.ID)
	waitingPreview, err := world.WorkItems.PreviewRecordWorkflowMigration(ctx, workItemActorForAPITest(t, owner), project.ID, waitingInput)
	must(t, err)
	if !waitingPreview.CanApply || !slices.ContainsFunc(waitingPreview.Items[0].NodeChanges, func(change workitemmodel.RecordWorkflowMigrationNodeChange) bool {
		return change.TargetNodeID == "handoff" && change.State == "waiting"
	}) {
		t.Fatalf("an unopened new node should wait in migration: %+v", waitingPreview)
	}
	_, err = world.WorkItems.ApplyRecordWorkflowMigration(ctx, workItemActorForAPITest(t, owner), project.ID, waitingInput, waitingPreview.PreviewHash)
	must(t, err)
	migratedWaiting, err := world.Nodes.RecordNodeFlow(ctx, workItemActorForAPITest(t, owner), project.ID, oldActive.ID)
	must(t, err)
	if got := requireNodeState(t, migratedWaiting, "handoff", "waiting"); got.Attempt != 0 {
		t.Fatalf("waiting migration opened a processing attempt: %+v", got)
	}
	assertPlanEdge(oldActive.ID, "handoff", "release", "finish_to_start", true)

	input := migration(oldIdle.ID)
	preview, err := world.WorkItems.PreviewRecordWorkflowMigration(ctx, workItemActorForAPITest(t, owner), project.ID, input)
	must(t, err)
	if !preview.CanApply {
		t.Fatalf("safe preset migration was rejected: %+v", preview)
	}
	result, err := world.WorkItems.ApplyRecordWorkflowMigration(ctx, workItemActorForAPITest(t, owner), project.ID, input, preview.PreviewHash)
	must(t, err)
	if len(result.Items) != 1 || result.Items[0].ID != oldIdle.ID {
		t.Fatalf("migration returned the wrong work item: %+v", result.Items)
	}
	assertPlanEdge(oldIdle.ID, "review", "finance", "finish_to_start", false)
	migratedFlow, err := confirm(oldIdle.ID, "intake", batchNodeActionFixtureRevision(t, world, owner, project.ID, oldIdle.ID, "intake"), 2)
	must(t, err)
	requireNodeState(t, migratedFlow, "review", "waiting")
}
