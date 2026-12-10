package store_test

import (
	"net/http"
	"testing"

	"ones.local/backend/internal/store"
)

func TestDirectPlanTopologyRequiresCompleteAuthorityOnPostgres(t *testing.T) {
	ctx := t.Context()
	repo := newDefinitionTestStore(openProjectModelTestDB(t, ctx))
	admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	editor := store.Principal{TenantID: admin.TenantID, MemberID: "chen"}
	space, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(admin), "排期依赖授权")
	must(t, err)
	config := nodeFlowConfiguration()
	config.Types = append(config.Types, store.ProjectWorkItemType{ID: "task", Key: "task", Name: "排期任务", IsTask: true})
	release := publishDefinitionFixture(t, repo, admin, space.ID, config)
	createProject := func(name string) store.Project {
		t.Helper()
		project, err := createProjectFromDefinition(ctx, repo, admin, store.CreateProjectInput{Name: name, SpaceID: space.ID}, release.Revision)
		must(t, err)
		return project
	}
	local, peer, private := createProject("本地计划"), createProject("可见关联计划"), createProject("受限关联计划")
	for _, project := range []store.Project{local, peer} {
		_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), project.ID, editor.MemberID, "editor")
		must(t, err)
	}
	scopes := []string{store.ApplicationScopeWorkItemsRead, store.ApplicationScopeWorkItemsWrite}
	credential := installLinkTestApplication(t, repo, admin, local, "排期依赖应用", "editor", scopes)
	_, err = openPlatformTestService(repo).SetApplicationProjectGrant(ctx, openPlatformSubject(admin), admin.RequestID, credential.Installation.ID, peer.ID, "editor")
	must(t, err)
	app := issueEventTestPrincipal(t, repo, credential, scopes)

	create := func(project store.Project, typeID, ownerID, title string) store.Record {
		t.Helper()
		item, err := createRecordForTest(repo, ctx, admin, project.ID, store.CreateRecordInput{TypeID: typeID, OwnerID: ownerID, Title: title}, "")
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
	visibleEndpoint := store.CrossProjectPlanEndpoint{ProjectID: peer.ID, RootRecordID: visiblePeer.ID, ActivityID: "record:" + visiblePeer.ID}
	anotherEndpoint := store.CrossProjectPlanEndpoint{ProjectID: peer.ID, RootRecordID: anotherPeer.ID, ActivityID: "record:" + anotherPeer.ID}
	privateEndpoint := store.CrossProjectPlanEndpoint{ProjectID: private.ID, RootRecordID: privateTask.ID, ActivityID: "record:" + privateTask.ID}
	plans := []store.CrossProjectPlanReference{{ProjectID: local.ID, RecordID: root.ID}, {ProjectID: peer.ID, RecordID: visiblePeer.ID}}
	proof := func(actor store.Principal) store.PlanActivityRevision {
		t.Helper()
		item, err := store.PlanningForTest(repo).RecordPlanActivityRevision(ctx, actor, local.ID, root.ID, targetID)
		must(t, err)
		if !item.Revision.Valid() {
			t.Fatalf("expected an admitted activity proof: %+v", item)
		}
		return item.Revision
	}
	taskEdit := func(actor store.Principal, rev store.PlanActivityRevision, predecessor string, remove bool) (store.RecordPlanTaskDependencyResult, error) {
		input := store.UpdateRecordPlanTaskDependenciesInput{Revision: rev}
		if remove {
			input.Remove = []string{predecessor}
		} else {
			input.Set = []store.TaskDependency{{PredecessorID: predecessor, Kind: kind}}
		}
		return store.PlanningForTest(repo).UpdateRecordPlanTaskDependencies(ctx, actor, local.ID, root.ID, target.ID, input)
	}
	nodeEdit := func(actor store.Principal, rev store.PlanActivityRevision, nodeID string) (store.RecordPlanActivityDependencyResult, error) {
		return store.PlanningForTest(repo).UpdateRecordPlanActivityDependencies(ctx, actor, local.ID, root.ID, store.UpdateRecordPlanActivityDependenciesInput{
			Revision: rev, TargetID: targetID,
			Set: []store.PlanActivityDependency{{PredecessorID: "node:" + root.ID + ":" + nodeID, Kind: kind}},
		})
	}
	crossEdit := func(actor store.Principal, rev store.PlanActivityRevision, predecessor store.CrossProjectPlanEndpoint, scheduled *bool) (store.RecordPlanActivityDependencyResult, error) {
		return store.PlanningForTest(repo).UpdateCrossProjectPlanDependency(ctx, actor, local.ID, root.ID, store.UpdateCrossProjectPlanDependencyInput{
			Revision: rev, TargetID: targetID, Predecessor: predecessor, Kind: kind, ScheduleLinked: scheduled,
		})
	}
	dateEdit := func(actor store.Principal, rev store.PlanActivityRevision, sourceDate string, offset int) (store.RecordPlanActivityDependencyResult, error) {
		return store.PlanningForTest(repo).UpdateCrossProjectPlanDateRule(ctx, actor, local.ID, root.ID, store.UpdateCrossProjectPlanDateRuleInput{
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
	subjects := []store.Principal{editor, app}
	revisions := []store.PlanActivityRevision{proof(editor), proof(app)}
	assertScoped := func(actor store.Principal, revision store.PlanActivityRevision) {
		t.Helper()
		if current := proof(actor); current != revision {
			t.Fatalf("private incidence changed the admitted activity proof for installation=%t", actor.IsApplication())
		}
		_, err := taskEdit(actor, revision, anotherTask.ID, false)
		requireDomainError(t, err, http.StatusForbidden, "record_plan_topology_admin_required")
		_, err = nodeEdit(actor, revision, "intake")
		requireDomainError(t, err, http.StatusForbidden, "record_plan_topology_admin_required")
		_, err = crossEdit(actor, revision, anotherEndpoint, nil)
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
	visibleRules, err := store.PlanningForTest(repo).ListCrossProjectPlanDateRules(ctx, editor, local.ID, root.ID, store.CrossProjectPlanDateRuleQuery{})
	must(t, err)
	if !offsetUpdate.ActivityRevision.Valid() || len(visibleRules.Items) != 1 || visibleRules.Items[0].OffsetWorkdays != 3 {
		t.Fatalf("exact scoped offset edit failed: %+v / %+v", offsetUpdate, visibleRules)
	}
	removed, err := taskEdit(editor, proof(editor), visibleTask.ID, true)
	must(t, err)
	again, err := taskEdit(editor, removed.ActivityRevision, visibleTask.ID, true)
	must(t, err)
	if removed.ActivityRevision != again.ActivityRevision || removed.Revision != again.Revision {
		t.Fatalf("exact removal was not independently replayable: %+v / %+v", removed, again)
	}
	_, err = store.PlanningForTest(repo).UpdateCrossProjectPlanDateRule(ctx, app, local.ID, root.ID, store.UpdateCrossProjectPlanDateRuleInput{
		Revision: proof(app), TargetID: targetID, Source: visibleEndpoint, SourceDate: "start", TargetDate: "start", Remove: true,
	})
	must(t, err)
	remaining, err := store.PlanningForTest(repo).ListCrossProjectPlanDependencies(ctx, admin, local.ID, root.ID, store.CrossProjectPlanDependencyQuery{})
	must(t, err)
	if len(remaining.Items) != 2 {
		t.Fatalf("scoped edits removed a hidden graph edge: %+v", remaining)
	}
}
