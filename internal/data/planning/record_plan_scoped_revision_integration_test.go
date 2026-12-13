package planning_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	planningbiz "github.com/AsterLabsHQ/aster-server/internal/biz/planning"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/planning"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestRecordPlanRestrictedSettingsAndActivityRevisionOnPostgres(t *testing.T) {
	ctx := t.Context()
	repo := projectfixture.New(pgfixture.Open(t, ctx))
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	editor := testworld.Actor{TenantID: admin.TenantID, MemberID: "chen"}
	space, err := repo.Definition.CreateSpace(ctx, definitionActorForTest(admin), "计划可见修订号")
	must(t, err)
	definition := projectfixture.NodeFlowDefinition()
	definition.Types = append(definition.Types, configmodel.ProjectWorkItemType{ID: "task", Key: "task", Name: "任务", IsTask: true})
	definition.Workflows[0].NodeFlow.Nodes[1].Restricted = true
	release := publishPlanTemplate(t, repo, admin, space.ID, definition)
	project, err := repo.Definition.CreateProject(ctx, definitionActorForTest(admin), configmodel.CreateProjectInput{Name: "计划可见修订号", SpaceID: space.ID, TemplateID: release.ID, TemplateRevision: release.Revision})
	must(t, err)
	_, err = repo.Definition.SetProjectMember(ctx, definitionActorForTest(admin), project.ID, editor.MemberID, "editor")
	must(t, err)
	root, err := repo.WorkItems.CreateRecord(ctx, workItemActor(admin), project.ID, workitemmodel.CreateWorkItemInput{TypeID: "delivery", Title: "计划"}, "")
	must(t, err)
	createTask := func(title string) workitemmodel.Record {
		t.Helper()
		task, err := repo.WorkItems.CreateRecord(ctx, workItemActor(admin), project.ID, workitemmodel.CreateWorkItemInput{TypeID: "task", OwnerID: root.ID, Title: title}, "")
		must(t, err)
		return task
	}
	predecessor, target := createTask("前置任务"), createTask("后置任务")
	targetID, restrictedNode := "record:"+target.ID, "node:"+root.ID+":build"
	read := func(actor testworld.Actor) (planningbiz.RecordPlan, []byte) {
		t.Helper()
		plan, err := repo.Planning.RecordPlan(ctx, planningActor(actor), project.ID, root.ID)
		must(t, err)
		body, err := json.Marshal(plan)
		must(t, err)
		return plan, body
	}
	proof := func(actor testworld.Actor) planningbiz.PlanActivityRevision {
		t.Helper()
		result, err := repo.Planning.RecordPlanActivityRevision(ctx, planningActor(actor), project.ID, root.ID, targetID)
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
	_, err = repo.Planning.RecordPlanActivityRevision(ctx, planningActor(editor), project.ID, root.ID, restrictedNode)
	requireDomainError(t, err, http.StatusNotFound, "plan_activity_dependency_endpoint_not_found")
	estimate := 45
	adminSettings := planningbiz.UpdateRecordPlanInput{RecordRevision: completeBefore.WorkItemRevision, SettingsRevision: planSettingsRevisionValueFixture(completeBefore), RecordPlanSettings: planningbiz.RecordPlanSettings{
		NodeSchedules: []planning.RecordPlanNodeSchedule{{NodeID: "build",
			Schedule: planningbiz.Schedule{EstimateMinutes: &estimate}}},
	}}
	_, err = repo.Planning.UpdateRecordPlan(ctx, planningActor(admin), project.ID, root.ID, adminSettings)
	must(t, err)
	_, err = repo.Planning.UpdateRecordPlanActivityDependencies(ctx, planningActor(admin), project.ID, root.ID, planningbiz.UpdateRecordPlanActivityDependenciesInput{
		Revision: proof(admin), TargetID: targetID, Set: []planningbiz.PlanActivityDependency{{PredecessorID: restrictedNode, Kind: "finish_to_finish"}},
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
	_, err = repo.Planning.UpdateRecordPlan(ctx, planningActor(editor), project.ID, root.ID, planningbiz.UpdateRecordPlanInput{RecordRevision: beforePlan.WorkItemRevision, SettingsRevision: planSettingsRevisionValueFixture(beforePlan)})
	requireDomainError(t, err, http.StatusForbidden, "record_plan_settings_admin_required")
	_, err = repo.Planning.UpdateRecordPlanDateRules(ctx, planningActor(editor), project.ID, root.ID, planningbiz.UpdateRecordPlanDateRulesInput{RecordRevision: beforePlan.WorkItemRevision, Revision: unauthorizedPlanRevisionFixture})
	requireDomainError(t, err, http.StatusForbidden, "record_plan_settings_admin_required")

	link := planningbiz.TaskDependency{PredecessorID: predecessor.ID, Kind: "finish_to_finish"}
	_, err = repo.Planning.UpdateRecordPlanTaskDependencies(ctx, planningActor(editor), project.ID, root.ID, target.ID,
		planningbiz.UpdateRecordPlanTaskDependenciesInput{Revision: beforeActivity, Set: []planningbiz.TaskDependency{link}})
	requireDomainError(t, err, http.StatusForbidden, "record_plan_topology_admin_required")
	_, err = repo.Planning.UpdateRecordPlanTaskDependencies(ctx, planningActor(admin), project.ID, root.ID, target.ID,
		planningbiz.UpdateRecordPlanTaskDependenciesInput{Revision: proof(admin), Set: []planningbiz.TaskDependency{link}})
	must(t, err)
	begin := proof(editor)
	if begin == beforeActivity {
		t.Fatal("visible edge failed to advance the editor's revision")
	}
	_, err = repo.Planning.UpdateRecordPlanTaskDependencies(ctx, planningActor(editor), project.ID, root.ID, target.ID,
		planningbiz.UpdateRecordPlanTaskDependenciesInput{Revision: begin, Remove: []string{predecessor.ID}})
	must(t, err)
	_, err = repo.Planning.UpdateRecordPlanTaskDependencies(ctx, planningActor(admin), project.ID, root.ID, target.ID,
		planningbiz.UpdateRecordPlanTaskDependenciesInput{Revision: proof(admin), Set: []planningbiz.TaskDependency{link}})
	must(t, err)
	if begin == proof(editor) {
		t.Fatal("visible remove/re-add reproduced the old activity revision")
	}
	_, err = repo.Planning.UpdateRecordPlanTaskDependencies(ctx, planningActor(editor), project.ID, root.ID, target.ID,
		planningbiz.UpdateRecordPlanTaskDependenciesInput{Revision: begin, Remove: []string{predecessor.ID}})
	requireDomainError(t, err, http.StatusConflict, "stale_revision")
}
