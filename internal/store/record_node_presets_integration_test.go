package store_test

import (
	"net/http"
	"reflect"
	"slices"
	"testing"

	"ones.local/backend/internal/store"
)

func TestRecordNodePresetsOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := newDefinitionTestStore(db)
	owner := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID, RequestID: "node-presets-runtime"}
	space, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(owner), "预设流程依赖")
	must(t, err)
	config := batchWorkflowMigrationConfiguration()
	graph := config.Workflows[0].NodeFlow
	graph.Nodes = append(graph.Nodes,
		store.ProjectWorkflowNode{ID: "finance", Name: "成本核对", Completion: "any", RoleIDs: []string{"lead"}},
		store.ProjectWorkflowNode{ID: "release", Name: "发布", Completion: "any", RoleIDs: []string{"lead"}},
	)
	graph.Edges = append(graph.Edges, store.ProjectNodeEdge{From: "intake", To: "finance"}, store.ProjectNodeEdge{From: "intake", To: "release"})
	firstDateRule := store.ProjectNodeScheduleRule{
		SourceNodeID: "finance", TargetNodeID: "release", SourceDate: "finish", TargetDate: "start", OffsetWorkdays: 2,
	}
	graph.ScheduleRules = []store.ProjectNodeScheduleRule{firstDateRule}
	first := publishDefinitionFixture(t, repo, owner, space.ID, config)
	project, err := createProjectFromDefinition(ctx, repo, owner, store.CreateProjectInput{Name: "预设流程依赖项目", SpaceID: space.ID}, first.Revision)
	must(t, err)
	create := func(title string) store.Record {
		t.Helper()
		row, err := createRecordForTest(repo, ctx, owner, project.ID, store.CreateRecordInput{TypeID: "delivery", Title: title,
			RoleAssignments: map[string][]string{"lead": {owner.MemberID}, "qa": {owner.MemberID}}}, "")
		must(t, err)
		return row
	}
	confirm := func(recordID, nodeID string, revision store.RecordNodeRevision, attempt int) (store.RecordNodeFlow, error) {
		return repo.ActOnRecordNode(ctx, owner, project.ID, recordID, nodeID,
			store.RecordNodeActionInput{Revision: revision, Attempt: attempt, Action: "confirm"})
	}
	oldIdle, oldActive := create("待迁移旧实例"), create("已经过启动边界的旧实例")
	started, err := confirm(oldActive.ID, "intake", nodeActionFixtureRevision(t, repo, owner, project.ID, oldActive.ID, "intake"), 1)
	must(t, err)
	if got := requireNodeState(t, started, "review", "active"); got.Attempt != 1 {
		t.Fatalf("without a preset the review did not open: %+v", got)
	}
	requireNodeState(t, started, "finance", "active")
	requireNodeState(t, started, "release", "active")
	config = first.Configuration
	graph = config.Workflows[0].NodeFlow
	graph.Nodes = append(graph.Nodes, store.ProjectWorkflowNode{ID: "handoff", Name: "交接", Completion: "any", RoleIDs: []string{"lead"}})
	graph.Edges = append(graph.Edges, store.ProjectNodeEdge{From: "intake", To: "handoff"})
	unlinked := false
	graph.ActivityDependencies = []store.ProjectNodeActivityDependency{
		{TargetNodeID: "review", PredecessorNodeID: "finance", Kind: "finish_to_start", ScheduleLinked: &unlinked},
		{TargetNodeID: "release", PredecessorNodeID: "review", Kind: "finish_to_finish"},
		{TargetNodeID: "handoff", PredecessorNodeID: "release", Kind: "finish_to_start"},
	}
	secondDateRule := firstDateRule
	secondDateRule.OffsetWorkdays = 4
	graph.ScheduleRules = []store.ProjectNodeScheduleRule{secondDateRule}
	second := publishDefinitionFixture(t, repo, owner, space.ID, config)
	projectConfig, err := definitionServiceForTest(repo).Config(ctx, definitionActorForTest(owner), project.ID)
	must(t, err)
	adopted, err := publishDefinitionFixtureToProject(ctx, repo, owner, project.ID, projectConfig.Revision, second.Revision)
	must(t, err)
	assertPlanEdge := func(recordID, targetID, predecessorID, kind string, scheduleLinked bool) {
		t.Helper()
		plan, err := store.PlanningForTest(repo).RecordPlan(ctx, owner, project.ID, recordID)
		must(t, err)
		for _, row := range plan.Rows {
			if row.NodeID != targetID {
				continue
			}
			var expected []store.PlanActivityDependency
			if predecessorID != "" {
				expected = []store.PlanActivityDependency{{PredecessorID: "node:" + recordID + ":" + predecessorID, Kind: kind, ScheduleLinked: &scheduleLinked}}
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
		rule     store.ProjectNodeScheduleRule
	}{{oldActive.ID, firstDateRule}, {current.ID, secondDateRule}} {
		flow, err := repo.RecordNodeFlow(ctx, owner, project.ID, expected.recordID)
		must(t, err)
		if !slices.Equal(flow.NodeFlow.ScheduleRules, []store.ProjectNodeScheduleRule{expected.rule}) {
			t.Fatalf("work item did not preserve its pinned date rule: %+v", flow.NodeFlow.ScheduleRules)
		}
	}
	assertPlanEdge(current.ID, "review", "finance", "finish_to_start", false)
	assertPlanEdge(current.ID, "release", "review", "finish_to_finish", true)
	currentFlow, err := confirm(current.ID, "intake", nodeActionFixtureRevision(t, repo, owner, project.ID, current.ID, "intake"), 1)
	must(t, err)
	if got := requireNodeState(t, currentFlow, "review", "waiting"); got.Attempt != 0 {
		t.Fatalf("blocked review has an attempt: %+v", got)
	}
	archived, err := setWorkItemArchived(repo, ctx, owner, project.ID, current.ID, lifecycleFixtureRevision(t, repo, owner, project.ID, current.ID), true)
	must(t, err)
	if archived.ArchivedAt == nil {
		t.Fatalf("preset-only record did not archive: %+v", archived)
	}
	_, err = confirm(current.ID, "finance", unrelatedNodeFixtureRevision, 1)
	requireDomainError(t, err, http.StatusNotFound, "record_not_found")
	restored, err := setWorkItemArchived(repo, ctx, owner, project.ID, current.ID, lifecycleFixtureRevision(t, repo, owner, project.ID, current.ID), false)
	must(t, err)
	assertPlanEdge(current.ID, "review", "finance", "finish_to_start", false)
	assertPlanEdge(current.ID, "release", "review", "finish_to_finish", true)
	currentFlow, err = repo.RecordNodeFlow(ctx, owner, project.ID, current.ID)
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
	overrideFlow, err := confirm(override.ID, "intake", nodeActionFixtureRevision(t, repo, owner, project.ID, override.ID, "intake"), 1)
	must(t, err)
	patched, err := store.PlanningForTest(repo).UpdateRecordPlanActivityDependencies(ctx, owner, project.ID, override.ID,
		store.UpdateRecordPlanActivityDependenciesInput{TargetID: "node:" + override.ID + ":review", Revision: planActivityRevisionFixture(t, repo, owner, project.ID, override.ID, "node:"+override.ID+":review"),
			Remove: []string{"node:" + override.ID + ":finance"}})
	must(t, err)
	assertPlanEdge(override.ID, "review", "", "", false)
	overrideFlow, err = repo.RecordNodeFlow(ctx, owner, project.ID, override.ID)
	must(t, err)
	if got := requireNodeState(t, overrideFlow, "review", "active"); got.Attempt != 1 || patched.Revision != overrideFlow.Revision {
		t.Fatalf("instance override did not release the preset gate: %+v", overrideFlow)
	}
	assertPlanEdge(current.ID, "review", "finance", "finish_to_start", false)
	migration := func(recordID string) store.RecordWorkflowMigrationInput {
		return store.RecordWorkflowMigrationInput{ExpectedConfigRevision: adopted.Revision,
			Records: []store.RecordWorkflowMigrationRecordInput{{RecordID: recordID, ExpectedRevision: currentWorkItemRevision(t, repo, owner, project.ID, recordID)}}}
	}
	blocked, err := previewWorkItemWorkflowMigration(repo, ctx, owner, project.ID, migration(oldActive.ID))
	must(t, err)
	if blocked.CanApply || !slices.ContainsFunc(blocked.Items[0].Issues, func(issue store.ConfigurationIssue) bool {
		return issue.Code == "workflow_migration_plan_dependency_incomplete"
	}) {
		t.Fatalf("migrating past an unmet preset gate was not blocked: %+v", blocked)
	}
	started, err = confirm(oldActive.ID, "finance", requireNodeState(t, started, "finance", "active").ActionRevision, 1)
	must(t, err)
	waitingInput := migration(oldActive.ID)
	waitingPreview, err := previewWorkItemWorkflowMigration(repo, ctx, owner, project.ID, waitingInput)
	must(t, err)
	if !waitingPreview.CanApply || !slices.ContainsFunc(waitingPreview.Items[0].NodeChanges, func(change store.RecordWorkflowMigrationNodeChange) bool {
		return change.TargetNodeID == "handoff" && change.State == "waiting"
	}) {
		t.Fatalf("an unopened new node should wait in migration: %+v", waitingPreview)
	}
	_, err = applyWorkItemWorkflowMigration(repo, ctx, owner, project.ID, waitingInput, waitingPreview.PreviewHash)
	must(t, err)
	migratedWaiting, err := repo.RecordNodeFlow(ctx, owner, project.ID, oldActive.ID)
	must(t, err)
	if got := requireNodeState(t, migratedWaiting, "handoff", "waiting"); got.Attempt != 0 {
		t.Fatalf("waiting migration opened a processing attempt: %+v", got)
	}
	assertPlanEdge(oldActive.ID, "handoff", "release", "finish_to_start", true)

	input := migration(oldIdle.ID)
	preview, err := previewWorkItemWorkflowMigration(repo, ctx, owner, project.ID, input)
	must(t, err)
	if !preview.CanApply {
		t.Fatalf("safe preset migration was rejected: %+v", preview)
	}
	result, err := applyWorkItemWorkflowMigration(repo, ctx, owner, project.ID, input, preview.PreviewHash)
	must(t, err)
	if len(result.Items) != 1 || result.Items[0].ID != oldIdle.ID {
		t.Fatalf("migration returned the wrong work item: %+v", result.Items)
	}
	assertPlanEdge(oldIdle.ID, "review", "finance", "finish_to_start", false)
	migratedFlow, err := confirm(oldIdle.ID, "intake", nodeActionFixtureRevision(t, repo, owner, project.ID, oldIdle.ID, "intake"), 2)
	must(t, err)
	requireNodeState(t, migratedFlow, "review", "waiting")
}
