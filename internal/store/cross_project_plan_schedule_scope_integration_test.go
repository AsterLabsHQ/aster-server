package store_test

import (
	"net/http"
	"reflect"
	"testing"

	"ones.local/backend/internal/store"
)

func TestCrossProjectPlanScheduleScopeOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := newDefinitionTestStore(db)
	admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	reader := admin
	reader.RequestID = "discover-plan-scope"
	space, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(admin), "查询相连计划范围")
	must(t, err)
	config := nodeFlowConfiguration()
	config.Types = append(config.Types, store.ProjectWorkItemType{ID: "scope-task", Key: "scope-task", Name: "排期任务", IsTask: true})
	release := publishDefinitionFixture(t, repo, admin, space.ID, config)
	create := func(title, kind string) (store.Project, store.Record) {
		t.Helper()
		project, err := createProjectFromDefinition(ctx, repo, admin, store.CreateProjectInput{
			Name: title, SpaceID: space.ID}, release.Revision)
		must(t, err)
		item, err := createRecordForTest(repo, ctx, admin, project.ID, store.CreateRecordInput{TypeID: kind, Title: title}, "")
		must(t, err)
		return project, item
	}
	source, upstream := create("起始计划", "scope-task")
	target, middle := create("相连计划", "scope-task")
	peer, branch := create("规则关联计划", "delivery")
	task := func(project store.Project, item store.Record) store.CrossProjectPlanEndpoint {
		return store.CrossProjectPlanEndpoint{ProjectID: project.ID, RootRecordID: item.ID, ActivityID: "record:" + item.ID}
	}
	a, b := task(source, upstream), task(target, middle)
	c := store.CrossProjectPlanEndpoint{ProjectID: peer.ID, RootRecordID: branch.ID, ActivityID: "node:" + branch.ID + ":build"}
	ref := func(endpoint store.CrossProjectPlanEndpoint) store.CrossProjectPlanReference {
		return store.CrossProjectPlanReference{ProjectID: endpoint.ProjectID, RecordID: endpoint.RootRecordID}
	}
	discover := func(actor store.Principal, endpoint store.CrossProjectPlanEndpoint) (store.RecordPlanScheduleScope, error) {
		return store.PlanningForTest(repo).DiscoverRecordPlanScheduleScope(ctx, actor, endpoint.ProjectID, endpoint.RootRecordID)
	}
	mustDiscover := func(actor store.Principal, endpoint store.CrossProjectPlanEndpoint) store.RecordPlanScheduleScope {
		t.Helper()
		result, err := discover(actor, endpoint)
		must(t, err)
		return result
	}
	assertJoint := func(result store.RecordPlanScheduleScope, count int) {
		t.Helper()
		if result.Mode != "joint" || len(result.Plans) != count {
			t.Fatalf("expected %d joined plans: %+v", count, result)
		}
		for index, plan := range result.Plans {
			if plan.ActivityCount < 1 || plan.RecordRevision < 1 || (index > 0 && result.Plans[index-1].ProjectID >= plan.ProjectID) {
				t.Fatalf("discovery returned invalid plan metadata or order: %+v", result.Plans)
			}
		}
	}
	toInput := func(scope store.RecordPlanScheduleScope) store.CrossProjectPlanScheduleInput {
		input := store.CrossProjectPlanScheduleInput{AnchorDate: "2026-12-07", Direction: "forward"}
		for _, plan := range scope.Plans {
			input.Plans = append(input.Plans, plan.CrossProjectPlanReference)
		}
		return input
	}
	link := func(target, source store.CrossProjectPlanEndpoint, linked *bool) store.RecordPlanActivityDependencyResult {
		t.Helper()
		result, err := store.PlanningForTest(repo).UpdateCrossProjectPlanDependency(ctx, admin, target.ProjectID, target.RootRecordID, store.UpdateCrossProjectPlanDependencyInput{
			TargetID: target.ActivityID, Revision: planActivityRevisionFixture(t, repo, admin, target.ProjectID, target.RootRecordID, target.ActivityID), Predecessor: source, Kind: "finish_to_start", ScheduleLinked: linked,
		})
		must(t, err)
		return result
	}
	savedEdge := link(b, a, nil)
	local := mustDiscover(reader, b)
	if local.Mode != "local" || len(local.Plans) != 1 || local.Plans[0].CrossProjectPlanReference != ref(b) ||
		local.Plans[0].ActivityCount != 1 || local.Plans[0].RecordRevision != savedEdge.Revision {
		t.Fatalf("flow-only dependency should not expand the scheduling scope: %+v", local)
	}
	legacy, err := store.PlanningForTest(repo).PreviewRecordPlanSchedule(ctx, reader, target.ID, middle.ID, store.RecordPlanScheduleInput{AnchorDate: "2026-12-07", Direction: "forward"})
	must(t, err)
	if legacy.CalendarRevision != local.CalendarRevision {
		t.Fatal("local scope and local preview use different calendar revisions")
	}
	linked := true
	link(b, a, &linked)
	both := mustDiscover(reader, a)
	assertJoint(both, 2)
	if reverse := mustDiscover(reader, b); !reflect.DeepEqual(reverse, both) {
		t.Fatalf("discovering from either direction should give the same scope: %+v / %+v", both, reverse)
	}
	before := toInput(both)
	_, err = store.PlanningForTest(repo).PreviewCrossProjectPlanSchedule(ctx, reader, before)
	must(t, err)

	credential := installLinkTestApplication(t, repo, admin, source, "范围发现应用", "editor",
		[]string{store.ApplicationScopeWorkItemsRead, store.ApplicationScopeWorkItemsWrite})
	app := issueEventTestPrincipal(t, repo, credential, nil)
	_, err = discover(app, a)
	requireDomainError(t, err, http.StatusForbidden, "application_operation_forbidden")
	_, err = openPlatformTestService(repo).SetApplicationProjectGrant(ctx, openPlatformSubject(admin), admin.RequestID, credential.Installation.ID, target.ID, "editor")
	must(t, err)
	_, err = discover(app, a)
	requireDomainError(t, err, http.StatusForbidden, "application_operation_forbidden")

	limited := store.Principal{TenantID: admin.TenantID, MemberID: "chen"}
	must(t, identityServiceForTest(repo).GrantTenantAdmin(ctx, admin.TenantID, limited.MemberID))
	for _, project := range []store.Project{source, target} {
		_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), project.ID, limited.MemberID, "admin")
		must(t, err)
	}
	if allowed := mustDiscover(limited, a); !reflect.DeepEqual(allowed, both) {
		t.Fatalf("authorized scope must match before a foreign peer is linked: %+v", allowed)
	}

	offset := 0
	_, err = store.PlanningForTest(repo).UpdateCrossProjectPlanDateRule(ctx, admin, peer.ID, branch.ID, store.UpdateCrossProjectPlanDateRuleInput{
		TargetID: c.ActivityID, Source: b, Revision: planActivityRevisionFixture(t, repo, admin, peer.ID, branch.ID, c.ActivityID), SourceDate: "finish", TargetDate: "start", OffsetWorkdays: &offset,
		Plans: []store.CrossProjectPlanReference{ref(a), ref(b), ref(c)},
	})
	must(t, err)
	_, err = store.PlanningForTest(repo).PreviewCrossProjectPlanSchedule(ctx, reader, before)
	requireDomainError(t, err, http.StatusConflict, "record_plan_schedule_incomplete_scope")
	three := mustDiscover(reader, c)
	assertJoint(three, 3)
	readBack := mustDiscover(reader, a)
	if !reflect.DeepEqual(three, readBack) {
		t.Fatalf("transitive date rule was not discovered from both ends: %+v / %+v", three, readBack)
	}
	result, err := store.PlanningForTest(repo).PreviewCrossProjectPlanSchedule(ctx, reader, toInput(three))
	must(t, err)
	for i, plan := range result.Plans {
		seen := three.Plans[i]
		if seen.ProjectID != plan.ProjectID || seen.RecordID != plan.RecordID || seen.RecordRevision != plan.RecordRevision ||
			seen.PlanRevision != plan.PlanRevision || seen.ActivityCount != len(plan.Items) {
			t.Fatalf("discovered scope was not usable for preview: %+v / %+v", seen, plan)
		}
	}
	if denied, err := discover(limited, a); len(denied.Plans) != 0 || denied.Mode != "" || err == nil {
		t.Fatalf("foreign peer exposed partial metadata: %+v %v", denied, err)
	} else {
		requireDomainError(t, err, http.StatusConflict, "record_plan_schedule_incomplete_scope")
	}
	_, err = store.PlanningForTest(repo).PreviewCrossProjectPlanSchedule(ctx, limited, before)
	requireDomainError(t, err, http.StatusConflict, "record_plan_schedule_incomplete_scope")
	_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), peer.ID, limited.MemberID, "editor")
	must(t, err)
	_, err = discover(limited, a)
	requireDomainError(t, err, http.StatusConflict, "record_plan_schedule_incomplete_scope")
	_, err = store.PlanningForTest(repo).PreviewCrossProjectPlanSchedule(ctx, limited, toInput(three))
	requireDomainError(t, err, http.StatusForbidden, "record_plan_schedule_authority_required")
	_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), peer.ID, limited.MemberID, "admin")
	must(t, err)
	assertJoint(mustDiscover(limited, b), 3)

	// A later runtime dependency can make an otherwise discoverable rules graph cyclic.
	link(a, c, &linked)
	_, err = discover(reader, a)
	requireDomainError(t, err, http.StatusConflict, "record_plan_schedule_cycle")
	_, err = store.PlanningForTest(repo).UpdateCrossProjectPlanDependency(ctx, admin, source.ID, upstream.ID, store.UpdateCrossProjectPlanDependencyInput{
		TargetID: a.ActivityID, Revision: planActivityRevisionFixture(t, repo, admin, source.ID, upstream.ID, a.ActivityID), Predecessor: c, Remove: true,
	})
	must(t, err)

	// Starting at a nested task cannot silently substitute its owner plan when the link is pinned there.
	ownerProject, parent := create("拥有重叠子计划的项目", "scope-task")
	child, err := createRecordForTest(repo, ctx, admin, ownerProject.ID, store.CreateRecordInput{
		TypeID: "scope-task", Title: "重叠子计划", OwnerID: parent.ID,
	}, "")
	must(t, err)
	pinned := store.CrossProjectPlanEndpoint{ProjectID: ownerProject.ID, RootRecordID: parent.ID, ActivityID: "record:" + child.ID}
	link(b, pinned, &linked)
	if partial, err := discover(reader, task(ownerProject, child)); len(partial.Plans) != 0 || err == nil {
		t.Fatalf("overlapping seed returned a partial scope: %+v %v", partial, err)
	} else {
		requireDomainError(t, err, http.StatusConflict, "record_plan_schedule_incomplete_scope")
	}
	_, err = store.PlanningForTest(repo).UpdateCrossProjectPlanDependency(ctx, admin, target.ID, middle.ID, store.UpdateCrossProjectPlanDependencyInput{
		TargetID: b.ActivityID, Revision: planActivityRevisionFixture(t, repo, admin, target.ID, middle.ID, b.ActivityID), Predecessor: pinned, Remove: true,
	})
	must(t, err)

	// The same complete traversal accepts eight roots and rejects a ninth without leaking partial coordinates.
	previous := c
	for _, name := range []string{"第四计划", "第五计划", "第六计划", "第七计划", "第八计划"} {
		project, root := create(name, "scope-task")
		next := task(project, root)
		link(next, previous, &linked)
		previous = next
	}
	assertJoint(mustDiscover(reader, a), 8)
	extraProject, extraRoot := create("第九计划", "scope-task")
	link(task(extraProject, extraRoot), previous, &linked)
	if tooLarge, err := discover(reader, a); len(tooLarge.Plans) != 0 || err == nil {
		t.Fatalf("oversized graph returned a partial scope: %+v %v", tooLarge, err)
	} else {
		requireStatus(t, err, http.StatusConflict)
	}
	var events int
	must(t, db.QueryRowContext(ctx, `SELECT count(*) FROM audit_events WHERE tenant_id=$1 AND request_id=$2`, admin.TenantID, reader.RequestID).Scan(&events))
	if events != 0 {
		t.Fatalf("scope discovery or preview wrote events: %d", events)
	}
}
