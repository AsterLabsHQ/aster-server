package planning_test

import (
	"net/http"
	"slices"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	planningbiz "github.com/AsterLabsHQ/aster-server/internal/biz/planning"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestRecordPlanActivityDependenciesRestrictNodeEndpointsOnPostgres(t *testing.T) {
	ctx := t.Context()
	repo := projectfixture.New(pgfixture.Open(t, ctx))
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	publisher := testworld.Actor{TenantID: admin.TenantID, MemberID: "chen"}
	assignee := testworld.Actor{TenantID: admin.TenantID, MemberID: "lin"}
	space, err := repo.Definition.CreateSpace(ctx, definitionActorForTest(admin), "受限依赖节点")
	must(t, err)
	config := projectfixture.NodeFlowDefinition()
	config.Types = append(config.Types, configmodel.ProjectWorkItemType{ID: "task", Key: "task", Name: "任务", IsTask: true})
	flow := config.Workflows[0].NodeFlow
	flow.Nodes[1].Restricted = true
	flow.PlanDraftPermissions = &configmodel.ProjectPlanDraftPermissions{PublishRoleIDs: []string{"lead", "developer"}}
	release := publishPlanTemplate(t, repo, admin, space.ID, config)
	project, err := repo.Definition.CreateProject(ctx, definitionActorForTest(admin), configmodel.CreateProjectInput{Name: "受限节点发布", SpaceID: space.ID, TemplateID: release.ID, TemplateRevision: release.Revision})
	must(t, err)
	for _, member := range []testworld.Actor{publisher, assignee} {
		_, err = repo.Definition.SetProjectMember(ctx, definitionActorForTest(admin), project.ID, member.MemberID, "editor")
		must(t, err)
	}
	root, err := repo.WorkItems.CreateRecord(ctx, workItemActor(admin), project.ID, workitemmodel.CreateWorkItemInput{TypeID: "delivery", Title: "交付计划",
		RoleAssignments: map[string][]string{"lead": {publisher.MemberID}, "developer": {assignee.MemberID}}}, "")
	must(t, err)
	makeTask := func(title string) workitemmodel.Record {
		t.Helper()
		task, err := repo.WorkItems.CreateRecord(ctx, workItemActor(admin), project.ID, workitemmodel.CreateWorkItemInput{TypeID: "task", OwnerID: root.ID, Title: title}, "")
		must(t, err)
		return task
	}
	first, second := makeTask("前置任务"), makeTask("后置任务")
	build := "node:" + root.ID + ":build"
	for _, member := range []testworld.Actor{publisher, assignee} {
		plan, err := repo.Planning.RecordPlan(ctx, planningActor(member), project.ID, root.ID)
		must(t, err)
		index := slices.IndexFunc(plan.Rows, func(row planningbiz.RecordPlanRow) bool { return row.ID == build })
		if index == -1 || plan.Rows[index].CanEditActivityDependencies != (member == assignee) {
			t.Fatalf("unexpected restricted dependency editing flag for %s: %+v", member.MemberID, plan.Rows)
		}
	}
	incoming := planningbiz.UpdateRecordPlanActivityDependenciesInput{Revision: planActivityRevisionFixture(t, repo, assignee, project.ID, root.ID, build), TargetID: build,
		Set: []planningbiz.PlanActivityDependency{{PredecessorID: "record:" + first.ID, Kind: "finish_to_finish"}}}
	outgoing := planningbiz.UpdateRecordPlanActivityDependenciesInput{Revision: planActivityRevisionFixture(t, repo, assignee, project.ID, root.ID, "record:"+second.ID), TargetID: "record:" + second.ID,
		Set: []planningbiz.PlanActivityDependency{{PredecessorID: build, Kind: "finish_to_finish"}}}
	for _, input := range []planningbiz.UpdateRecordPlanActivityDependenciesInput{incoming, outgoing} {
		_, err := repo.Planning.UpdateRecordPlanActivityDependencies(ctx, planningActor(publisher), project.ID, root.ID, input)
		requireDomainError(t, err, http.StatusNotFound, "plan_activity_dependency_endpoint_not_found")
	}
	_, err = repo.Planning.UpdateRecordPlanActivityDependencies(ctx, planningActor(assignee), project.ID, root.ID, incoming)
	requireDomainError(t, err, http.StatusForbidden, "record_plan_topology_admin_required")
	incoming.Revision = planActivityRevisionFixture(t, repo, admin, project.ID, root.ID, build)
	updated, err := repo.Planning.UpdateRecordPlanActivityDependencies(ctx, planningActor(admin), project.ID, root.ID, incoming)
	must(t, err)
	if updated.Revision != root.Revision+1 {
		t.Fatalf("complete project actor could not set the dependency: %+v", updated)
	}
	_, err = repo.Planning.UpdateRecordPlanActivityDependencies(ctx, planningActor(publisher), project.ID, root.ID, planningbiz.UpdateRecordPlanActivityDependenciesInput{
		Revision: updated.ActivityRevision, TargetID: build, Remove: []string{"record:" + first.ID},
	})
	requireDomainError(t, err, http.StatusNotFound, "plan_activity_dependency_endpoint_not_found")
	outgoing.Revision = planActivityRevisionFixture(t, repo, admin, project.ID, root.ID, outgoing.TargetID)
	_, err = repo.Planning.UpdateRecordPlanActivityDependencies(ctx, planningActor(admin), project.ID, root.ID, outgoing)
	must(t, err)
	outgoing.Revision = planActivityRevisionFixture(t, repo, assignee, project.ID, root.ID, outgoing.TargetID)
	outgoing.Remove, outgoing.Set = []string{build}, nil
	_, err = repo.Planning.UpdateRecordPlanActivityDependencies(ctx, planningActor(assignee), project.ID, root.ID, outgoing)
	must(t, err)
}
