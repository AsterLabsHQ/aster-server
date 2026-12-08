package store_test

import (
	"net/http"
	"slices"
	"testing"

	"ones.local/backend/internal/store"
)

func TestRecordPlanActivityDependenciesRestrictNodeEndpointsOnPostgres(t *testing.T) {
	ctx := t.Context()
	repo := newDefinitionTestStore(openProjectModelTestDB(t, ctx))
	admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	publisher := store.Principal{TenantID: admin.TenantID, MemberID: "chen"}
	assignee := store.Principal{TenantID: admin.TenantID, MemberID: "lin"}
	space, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(admin), "受限依赖节点")
	must(t, err)
	config := nodeFlowConfiguration()
	config.Types = append(config.Types, store.ProjectWorkItemType{ID: "task", Key: "task", Name: "任务", IsTask: true})
	flow := config.Workflows[0].NodeFlow
	flow.Nodes[1].Restricted = true
	flow.PlanDraftPermissions = &store.ProjectPlanDraftPermissions{PublishRoleIDs: []string{"lead", "developer"}}
	release := publishDefinitionFixture(t, repo, admin, space.ID, config)
	project, err := createProjectFromDefinition(ctx, repo, admin, store.CreateProjectInput{Name: "受限节点发布", SpaceID: space.ID}, release.Revision)
	must(t, err)
	for _, member := range []store.Principal{publisher, assignee} {
		_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), project.ID, member.MemberID, "editor")
		must(t, err)
	}
	root, err := createRecordForTest(repo, ctx, admin, project.ID, store.CreateRecordInput{TypeID: "delivery", Title: "交付计划",
		RoleAssignments: map[string][]string{"lead": {publisher.MemberID}, "developer": {assignee.MemberID}}}, "")
	must(t, err)
	makeTask := func(title string) store.Record {
		t.Helper()
		task, err := createRecordForTest(repo, ctx, admin, project.ID, store.CreateRecordInput{TypeID: "task", OwnerID: root.ID, Title: title}, "")
		must(t, err)
		return task
	}
	first, second := makeTask("前置任务"), makeTask("后置任务")
	build := "node:" + root.ID + ":build"
	for _, member := range []store.Principal{publisher, assignee} {
		plan, err := store.PlanningForTest(repo).RecordPlan(ctx, member, project.ID, root.ID)
		must(t, err)
		index := slices.IndexFunc(plan.Rows, func(row store.RecordPlanRow) bool { return row.ID == build })
		if index == -1 || plan.Rows[index].CanEditActivityDependencies != (member == assignee) {
			t.Fatalf("unexpected restricted dependency editing flag for %s: %+v", member.MemberID, plan.Rows)
		}
	}
	incoming := store.UpdateRecordPlanActivityDependenciesInput{Revision: planActivityRevisionFixture(t, repo, assignee, project.ID, root.ID, build), TargetID: build,
		Set: []store.PlanActivityDependency{{PredecessorID: "record:" + first.ID, Kind: "finish_to_finish"}}}
	outgoing := store.UpdateRecordPlanActivityDependenciesInput{Revision: planActivityRevisionFixture(t, repo, assignee, project.ID, root.ID, "record:"+second.ID), TargetID: "record:" + second.ID,
		Set: []store.PlanActivityDependency{{PredecessorID: build, Kind: "finish_to_finish"}}}
	for _, input := range []store.UpdateRecordPlanActivityDependenciesInput{incoming, outgoing} {
		_, err := store.PlanningForTest(repo).UpdateRecordPlanActivityDependencies(ctx, publisher, project.ID, root.ID, input)
		requireDomainError(t, err, http.StatusNotFound, "plan_activity_dependency_endpoint_not_found")
	}
	_, err = store.PlanningForTest(repo).UpdateRecordPlanActivityDependencies(ctx, assignee, project.ID, root.ID, incoming)
	requireDomainError(t, err, http.StatusForbidden, "record_plan_topology_admin_required")
	incoming.Revision = planActivityRevisionFixture(t, repo, admin, project.ID, root.ID, build)
	updated, err := store.PlanningForTest(repo).UpdateRecordPlanActivityDependencies(ctx, admin, project.ID, root.ID, incoming)
	must(t, err)
	if updated.Revision != root.Revision+1 {
		t.Fatalf("complete project actor could not set the dependency: %+v", updated)
	}
	_, err = store.PlanningForTest(repo).UpdateRecordPlanActivityDependencies(ctx, publisher, project.ID, root.ID, store.UpdateRecordPlanActivityDependenciesInput{
		Revision: updated.ActivityRevision, TargetID: build, Remove: []string{"record:" + first.ID},
	})
	requireDomainError(t, err, http.StatusNotFound, "plan_activity_dependency_endpoint_not_found")
	outgoing.Revision = planActivityRevisionFixture(t, repo, admin, project.ID, root.ID, outgoing.TargetID)
	_, err = store.PlanningForTest(repo).UpdateRecordPlanActivityDependencies(ctx, admin, project.ID, root.ID, outgoing)
	must(t, err)
	outgoing.Revision = planActivityRevisionFixture(t, repo, assignee, project.ID, root.ID, outgoing.TargetID)
	outgoing.Remove, outgoing.Set = []string{build}, nil
	_, err = store.PlanningForTest(repo).UpdateRecordPlanActivityDependencies(ctx, assignee, project.ID, root.ID, outgoing)
	must(t, err)
}
