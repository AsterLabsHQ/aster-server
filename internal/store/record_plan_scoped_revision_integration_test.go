package store_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"testing"

	"ones.local/backend/internal/store"
)

func TestRecordPlanRestrictedSettingsAndActivityRevisionOnPostgres(t *testing.T) {
	ctx := t.Context()
	repo := newDefinitionTestStore(openProjectModelTestDB(t, ctx))
	admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	editor := store.Principal{TenantID: admin.TenantID, MemberID: "chen"}
	space, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(admin), "计划可见修订号")
	must(t, err)
	definition := nodeFlowConfiguration()
	definition.Types = append(definition.Types, store.ProjectWorkItemType{ID: "task", Key: "task", Name: "任务", IsTask: true})
	definition.Workflows[0].NodeFlow.Nodes[1].Restricted = true
	release := publishDefinitionFixture(t, repo, admin, space.ID, definition)
	project, err := createProjectFromDefinition(ctx, repo, admin, store.CreateProjectInput{Name: "计划可见修订号", SpaceID: space.ID}, release.Revision)
	must(t, err)
	_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), project.ID, editor.MemberID, "editor")
	must(t, err)
	root, err := createRecordForTest(repo, ctx, admin, project.ID, store.CreateRecordInput{TypeID: "delivery", Title: "计划"}, "")
	must(t, err)
	createTask := func(title string) store.Record {
		t.Helper()
		task, err := createRecordForTest(repo, ctx, admin, project.ID, store.CreateRecordInput{TypeID: "task", OwnerID: root.ID, Title: title}, "")
		must(t, err)
		return task
	}
	predecessor, target := createTask("前置任务"), createTask("后置任务")
	targetID, restrictedNode := "record:"+target.ID, "node:"+root.ID+":build"
	read := func(actor store.Principal) (store.RecordPlan, []byte) {
		t.Helper()
		plan, err := store.PlanningForTest(repo).RecordPlan(ctx, actor, project.ID, root.ID)
		must(t, err)
		body, err := json.Marshal(plan)
		must(t, err)
		return plan, body
	}
	proof := func(actor store.Principal) store.PlanActivityRevision {
		t.Helper()
		result, err := store.PlanningForTest(repo).RecordPlanActivityRevision(ctx, actor, project.ID, root.ID, targetID)
		must(t, err)
		if !result.Revision.Valid() {
			t.Fatalf("missing scoped activity revision: %+v", result)
		}
		return result.Revision
	}
	beforePlan, before := read(editor)
	beforeActivity := proof(editor)
	completeBefore, _ := read(admin)
	if beforePlan.Settings.FullRevision != nil || completeBefore.Settings.FullRevision == nil || !beforePlan.WorkItemRevision.Valid() {
		t.Fatalf("unexpected ordinary and administrative revision scopes: %+v / %+v", beforePlan.Settings, completeBefore.Settings)
	}
	_, err = store.PlanningForTest(repo).RecordPlanActivityRevision(ctx, editor, project.ID, root.ID, restrictedNode)
	requireDomainError(t, err, http.StatusNotFound, "plan_activity_dependency_endpoint_not_found")
	estimate := 45
	adminSettings := store.UpdateRecordPlanInput{RecordRevision: completeBefore.WorkItemRevision, SettingsRevision: planSettingsRevisionValueFixture(completeBefore), RecordPlanSettings: store.RecordPlanSettings{
		NodeSchedules: []store.RecordPlanNodeSchedule{{NodeID: "build",
			Schedule: store.Schedule{EstimateMinutes: &estimate}}},
	}}
	_, err = store.PlanningForTest(repo).UpdateRecordPlan(ctx, admin, project.ID, root.ID, adminSettings)
	must(t, err)
	_, err = store.PlanningForTest(repo).UpdateRecordPlanActivityDependencies(ctx, admin, project.ID, root.ID, store.UpdateRecordPlanActivityDependenciesInput{
		Revision: proof(admin), TargetID: targetID, Set: []store.PlanActivityDependency{{PredecessorID: restrictedNode, Kind: "finish_to_finish"}},
	})
	must(t, err)
	completeAfter, _ := read(admin)
	if completeAfter.Settings.FullRevision == nil || *completeAfter.Settings.FullRevision == *completeBefore.Settings.FullRevision ||
		len(completeAfter.Settings.NodeSchedules) != 1 {
		t.Fatalf("administrator could not observe the resulting hidden schedule: %+v", completeAfter.Settings)
	}
	_, after := read(editor)
	if !bytes.Equal(before, after) || proof(editor) != beforeActivity {
		t.Fatalf("restricted schedule or dependency changed the ordinary projection\nBefore: %s\nAfter: %s", before, after)
	}
	_, err = store.PlanningForTest(repo).UpdateRecordPlan(ctx, editor, project.ID, root.ID, store.UpdateRecordPlanInput{RecordRevision: beforePlan.WorkItemRevision, SettingsRevision: planSettingsRevisionValueFixture(beforePlan)})
	requireDomainError(t, err, http.StatusForbidden, "record_plan_settings_admin_required")
	_, err = store.PlanningForTest(repo).UpdateRecordPlanDateRules(ctx, editor, project.ID, root.ID, store.UpdateRecordPlanDateRulesInput{RecordRevision: beforePlan.WorkItemRevision, Revision: unauthorizedPlanRevisionFixture})
	requireDomainError(t, err, http.StatusForbidden, "record_plan_settings_admin_required")

	link := store.TaskDependency{PredecessorID: predecessor.ID, Kind: "finish_to_finish"}
	_, err = store.PlanningForTest(repo).UpdateRecordPlanTaskDependencies(ctx, editor, project.ID, root.ID, target.ID,
		store.UpdateRecordPlanTaskDependenciesInput{Revision: beforeActivity, Set: []store.TaskDependency{link}})
	requireDomainError(t, err, http.StatusForbidden, "record_plan_topology_admin_required")
	_, err = store.PlanningForTest(repo).UpdateRecordPlanTaskDependencies(ctx, admin, project.ID, root.ID, target.ID,
		store.UpdateRecordPlanTaskDependenciesInput{Revision: proof(admin), Set: []store.TaskDependency{link}})
	must(t, err)
	begin := proof(editor)
	if begin == beforeActivity {
		t.Fatal("visible edge failed to advance the editor's revision")
	}
	_, err = store.PlanningForTest(repo).UpdateRecordPlanTaskDependencies(ctx, editor, project.ID, root.ID, target.ID,
		store.UpdateRecordPlanTaskDependenciesInput{Revision: begin, Remove: []string{predecessor.ID}})
	must(t, err)
	_, err = store.PlanningForTest(repo).UpdateRecordPlanTaskDependencies(ctx, admin, project.ID, root.ID, target.ID,
		store.UpdateRecordPlanTaskDependenciesInput{Revision: proof(admin), Set: []store.TaskDependency{link}})
	must(t, err)
	if begin == proof(editor) {
		t.Fatal("visible remove/re-add reproduced the old activity revision")
	}
	_, err = store.PlanningForTest(repo).UpdateRecordPlanTaskDependencies(ctx, editor, project.ID, root.ID, target.ID,
		store.UpdateRecordPlanTaskDependenciesInput{Revision: begin, Remove: []string{predecessor.ID}})
	requireDomainError(t, err, http.StatusConflict, "stale_revision")
}
