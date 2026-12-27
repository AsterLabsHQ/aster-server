package planning_test

import (
	"net/http"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	definitionmodel "github.com/AsterLabsHQ/aster-server/internal/biz/definition/model"
	openplatformbiz "github.com/AsterLabsHQ/aster-server/internal/biz/openplatform"
	planningbiz "github.com/AsterLabsHQ/aster-server/internal/biz/planning"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/planning"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestDirectPlanTopologyRequiresCompleteAuthorityOnPostgres(t *testing.T) {
	ctx := t.Context()
	repo := projectfixture.New(pgfixture.Open(t, ctx))
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	editor := testworld.Actor{TenantID: admin.TenantID, MemberID: "chen"}
	space, err := repo.Definition.CreateSpace(ctx, definitionActorForTest(admin), "排期依赖授权")
	must(t, err)
	config := projectfixture.NodeFlowDefinition()
	config.Types = append(config.Types, configmodel.ProjectWorkItemType{ID: "task", Key: "task", Name: "排期任务", IsTask: true})
	release := publishPlanTemplate(t, repo, admin, space.ID, config)
	createProject := func(name string) definitionmodel.Project {
		t.Helper()
		project, err := repo.Definition.CreateProject(ctx, definitionActorForTest(admin), configmodel.CreateProjectInput{Name: name, SpaceID: space.ID, TemplateID: release.ID, TemplateRevision: release.Revision})
		must(t, err)
		return project
	}
	local, peer, private := createProject("本地计划"), createProject("可见关联计划"), createProject("受限关联计划")
	for _, project := range []definitionmodel.Project{local, peer} {
		_, err = repo.Definition.SetProjectMember(ctx, definitionActorForTest(admin), project.ID, editor.MemberID, "editor")
		must(t, err)
	}
	scopes := []string{"work_items:read", "work_items:write"}
	credential := installLinkTestApplication(t, repo, admin, local, "排期依赖应用", "editor", scopes)
	_, err = repo.OpenPlatform.PutApplicationProjectGrant(ctx, testSubject(admin), admin.RequestID, credential.Installation.ID, peer.ID, openplatformbiz.SetApplicationProjectGrantInput{Role: "editor", AutomationAssign: false})
	must(t, err)
	app := issueEventTestPrincipal(t, repo, credential, scopes)

	create := func(project definitionmodel.Project, typeID, ownerID, title string) workitemmodel.Record {
		t.Helper()
		item, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(admin), project.ID, workitemmodel.CreateWorkItemInput{TypeID: typeID, OwnerID: ownerID, Title: title}, "")
		must(t, err)
		return item
	}
	root := create(local, "delivery", "", "流程计划")
	target := create(local, "task", root.ID, "后置任务")
	visibleTask := create(local, "task", root.ID, "可见前置任务")
	anotherTask := create(local, "task", root.ID, "另一个可见前置任务")
	visiblePeer := create(peer, "task", "", "可见计划前置")
	anotherPeer := create(peer, "task", "", "另一个可见计划前置")
	privateTask := create(private, "task", "", "受限计划前置")
	const kind = "finish_to_finish"
	targetID := "record:" + target.ID
	visibleEndpoint := planning.CrossProjectPlanEndpoint{ProjectID: peer.ID, RootRecordID: visiblePeer.ID, ActivityID: "record:" + visiblePeer.ID}
	anotherEndpoint := planning.CrossProjectPlanEndpoint{ProjectID: peer.ID, RootRecordID: anotherPeer.ID, ActivityID: "record:" + anotherPeer.ID}
	privateEndpoint := planning.CrossProjectPlanEndpoint{ProjectID: private.ID, RootRecordID: privateTask.ID, ActivityID: "record:" + privateTask.ID}
	plans := []planning.CrossProjectPlanReference{{ProjectID: local.ID, RecordID: root.ID}, {ProjectID: peer.ID, RecordID: visiblePeer.ID}}
	proof := func(actor testworld.Actor) planningbiz.PlanActivityRevision {
		t.Helper()
		item, err := repo.Planning.RecordPlanActivityRevision(ctx, planningActor(actor), local.ID, root.ID, targetID)
		must(t, err)
		if !item.Revision.Valid() {
			t.Fatalf("expected an admitted activity proof: %+v", item)
		}
		return item.Revision
	}
	taskEdit := func(actor testworld.Actor, rev planningbiz.PlanActivityRevision, predecessor string, remove bool) (planningbiz.RecordPlanTaskDependencyResult, error) {
		input := planningbiz.UpdateRecordPlanTaskDependenciesInput{Revision: rev}
		if remove {
			input.Remove = []string{predecessor}
		} else {
			input.Set = []planningbiz.TaskDependency{{PredecessorID: predecessor, Kind: kind}}
		}
		return repo.Planning.UpdateRecordPlanTaskDependencies(ctx, planningActor(actor), local.ID, root.ID, target.ID, input)
	}
	nodeEdit := func(actor testworld.Actor, rev planningbiz.PlanActivityRevision, nodeID string) (planningbiz.RecordPlanActivityDependencyResult, error) {
		return repo.Planning.UpdateRecordPlanActivityDependencies(ctx, planningActor(actor), local.ID, root.ID, planningbiz.UpdateRecordPlanActivityDependenciesInput{
			Revision: rev, TargetID: targetID,
			Set: []planningbiz.PlanActivityDependency{{PredecessorID: "node:" + root.ID + ":" + nodeID, Kind: kind}},
		})
	}
	crossEdit := func(actor testworld.Actor, rev planningbiz.PlanActivityRevision, predecessor planning.CrossProjectPlanEndpoint, scheduled *bool) (planningbiz.RecordPlanActivityDependencyResult, error) {
		return repo.Planning.UpdateCrossProjectPlanDependency(ctx, planningActor(actor), local.ID, root.ID, planningbiz.UpdateCrossProjectPlanDependencyInput{
			Revision: rev, TargetID: targetID, Predecessor: predecessor, Kind: kind, ScheduleLinked: scheduled,
		})
	}
	dateEdit := func(actor testworld.Actor, rev planningbiz.PlanActivityRevision, sourceDate string, offset int) (planningbiz.RecordPlanActivityDependencyResult, error) {
		return repo.Planning.UpdateCrossProjectPlanDateRule(ctx, planningActor(actor), local.ID, root.ID, planningbiz.UpdateCrossProjectPlanDateRuleInput{
			Revision: rev, TargetID: targetID, Source: visibleEndpoint, SourceDate: sourceDate, TargetDate: "start",
			OffsetWorkdays: &offset, Plans: plans,
		})
	}

	_, err = taskEdit(admin, proof(admin), visibleTask.ID, false)
	must(t, err)
	_, err = nodeEdit(admin, proof(admin), "build")
	must(t, err)
	_, err = crossEdit(admin, proof(admin), visibleEndpoint, nil)
	must(t, err)
	_, err = dateEdit(admin, proof(admin), "start", 2)
	must(t, err)
	// Both worlds contain the same admitted projects, target and exact edges.
	// Only the second world has a hidden incident scheduling edge.
	subjects := []testworld.Actor{editor, app}
	revisions := []planningbiz.PlanActivityRevision{proof(editor), proof(app)}
	assertScoped := func(actor testworld.Actor, revision planningbiz.PlanActivityRevision) {
		t.Helper()
		if current := proof(actor); current != revision {
			t.Fatalf("private incidence changed the admitted activity proof for installation=%t", actor.IsApplication())
		}
		if actor.IsApplication() {
			_, err := taskEdit(actor, revision, anotherTask.ID, false)
			requireDomainError(t, err, http.StatusForbidden, "record_plan_topology_admin_required")
			_, err = nodeEdit(actor, revision, "intake")
			requireDomainError(t, err, http.StatusForbidden, "record_plan_topology_admin_required")
		}
		_, err := crossEdit(actor, revision, anotherEndpoint, nil)
		requireDomainError(t, err, http.StatusForbidden, "record_plan_topology_admin_required")
		_, err = dateEdit(actor, revision, "finish", 2)
		requireDomainError(t, err, http.StatusForbidden, "record_plan_topology_admin_required")
		linked := true
		_, err = crossEdit(actor, revision, visibleEndpoint, &linked)
		requireDomainError(t, err, http.StatusForbidden, "record_plan_topology_admin_required")
		cross, err := crossEdit(actor, revision, visibleEndpoint, nil)
		must(t, err)
		date, err := dateEdit(actor, revision, "start", 2)
		must(t, err)
		if cross.ActivityRevision != revision || date.ActivityRevision != revision || proof(actor) != revision {
			t.Fatalf("denied growth or an exact repeat changed the scoped activity: %+v / %+v", cross, date)
		}
	}
	for index, actor := range subjects {
		assertScoped(actor, revisions[index])
	}
	fullBefore := proof(admin)
	linked := true
	full, err := crossEdit(admin, fullBefore, privateEndpoint, &linked)
	must(t, err)
	if full.ActivityRevision == fullBefore {
		t.Fatal("complete actor could not observe the additional graph edge")
	}
	for index, actor := range subjects {
		assertScoped(actor, revisions[index])
	}

	// The exact authorized coordinate remains editable while the hidden edge
	// lies outside the named scheduling component.
	offsetUpdate, err := dateEdit(app, proof(app), "start", 3)
	must(t, err)
	visibleRules, err := repo.Planning.ListCrossProjectPlanDateRules(ctx, planningActor(editor), local.ID, root.ID, planningbiz.CrossProjectPlanDateRuleQuery{})
	must(t, err)
	if !offsetUpdate.ActivityRevision.Valid() || len(visibleRules.Items) != 1 || visibleRules.Items[0].OffsetWorkdays != 3 {
		t.Fatalf("exact scoped offset edit failed: %+v / %+v", offsetUpdate, visibleRules)
	}
	// Inside one project, a member who may update the target can also add edges.
	added, err := taskEdit(editor, proof(editor), anotherTask.ID, false)
	must(t, err)
	extended, err := nodeEdit(editor, added.ActivityRevision, "intake")
	must(t, err)
	removed, err := taskEdit(editor, extended.ActivityRevision, visibleTask.ID, true)
	must(t, err)
	again, err := taskEdit(editor, removed.ActivityRevision, visibleTask.ID, true)
	must(t, err)
	if removed.ActivityRevision != again.ActivityRevision || removed.Revision != again.Revision {
		t.Fatalf("exact removal was not independently replayable: %+v / %+v", removed, again)
	}
	_, err = repo.Planning.UpdateCrossProjectPlanDateRule(ctx, planningActor(app), local.ID, root.ID, planningbiz.UpdateCrossProjectPlanDateRuleInput{
		Revision: proof(app), TargetID: targetID, Source: visibleEndpoint, SourceDate: "start", TargetDate: "start", Remove: true,
	})
	must(t, err)
	remaining, err := repo.Planning.ListCrossProjectPlanDependencies(ctx, planningActor(admin), local.ID, root.ID, planningbiz.CrossProjectPlanDependencyQuery{})
	must(t, err)
	if len(remaining.Items) != 2 {
		t.Fatalf("scoped edits removed a hidden graph edge: %+v", remaining)
	}
}
