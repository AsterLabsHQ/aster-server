package planning_test

import (
	"net/http"
	"reflect"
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

func TestCrossProjectPlanScheduleScopeOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	repo := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	reader := admin
	reader.RequestID = "discover-plan-scope"
	space, err := repo.Definition.CreateSpace(ctx, definitionActorForTest(admin), "查询相连计划范围")
	must(t, err)
	config := projectfixture.NodeFlowDefinition()
	config.Types = append(config.Types, configmodel.ProjectWorkItemType{ID: "scope-task", Key: "scope-task", Name: "排期任务", IsTask: true})
	release := publishPlanTemplate(t, repo, admin, space.ID, config)
	create := func(title, kind string) (definitionmodel.Project, workitemmodel.Record) {
		t.Helper()
		project, err := repo.Definition.CreateProject(ctx, definitionActorForTest(admin), configmodel.CreateProjectInput{
			Name: title, SpaceID: space.ID, TemplateID: release.ID, TemplateRevision: release.Revision})
		must(t, err)
		item, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(admin), project.ID, workitemmodel.CreateWorkItemInput{TypeID: kind, Title: title}, "")
		must(t, err)
		return project, item
	}
	source, upstream := create("起始计划", "scope-task")
	target, middle := create("相连计划", "scope-task")
	peer, branch := create("规则关联计划", "delivery")
	task := func(project definitionmodel.Project, item workitemmodel.Record) planning.CrossProjectPlanEndpoint {
		return planning.CrossProjectPlanEndpoint{ProjectID: project.ID, RootRecordID: item.ID, ActivityID: "record:" + item.ID}
	}
	a, b := task(source, upstream), task(target, middle)
	c := planning.CrossProjectPlanEndpoint{ProjectID: peer.ID, RootRecordID: branch.ID, ActivityID: "node:" + branch.ID + ":build"}
	ref := func(endpoint planning.CrossProjectPlanEndpoint) planning.CrossProjectPlanReference {
		return planning.CrossProjectPlanReference{ProjectID: endpoint.ProjectID, RecordID: endpoint.RootRecordID}
	}
	discover := func(actor testworld.Actor, endpoint planning.CrossProjectPlanEndpoint) (planningbiz.RecordPlanScheduleScope, error) {
		return repo.Planning.DiscoverRecordPlanScheduleScope(ctx, planningActor(actor), endpoint.ProjectID, endpoint.RootRecordID)
	}
	mustDiscover := func(actor testworld.Actor, endpoint planning.CrossProjectPlanEndpoint) planningbiz.RecordPlanScheduleScope {
		t.Helper()
		result, err := discover(actor, endpoint)
		must(t, err)
		return result
	}
	assertJoint := func(result planningbiz.RecordPlanScheduleScope, count int) {
		t.Helper()
		if result.Mode != "joint" || !result.ScopeRevision.Valid() || len(result.Plans) != count {
			t.Fatalf("expected %d joined plans: %+v", count, result)
		}
		for index, plan := range result.Plans {
			if plan.ActivityCount < 1 || plan.RecordRevision < 1 || (index > 0 && result.Plans[index-1].ProjectID >= plan.ProjectID) {
				t.Fatalf("discovery returned invalid plan metadata or order: %+v", result.Plans)
			}
		}
	}
	toInput := func(scope planningbiz.RecordPlanScheduleScope) planningbiz.CrossProjectPlanScheduleInput {
		input := planningbiz.CrossProjectPlanScheduleInput{AnchorDate: "2026-12-07", Direction: "forward"}
		for _, plan := range scope.Plans {
			input.Plans = append(input.Plans, plan.CrossProjectPlanReference)
		}
		return input
	}
	link := func(target, source planning.CrossProjectPlanEndpoint, linked *bool) planningbiz.RecordPlanActivityDependencyResult {
		t.Helper()
		result, err := repo.Planning.UpdateCrossProjectPlanDependency(ctx, planningActor(admin), target.ProjectID, target.RootRecordID, planningbiz.UpdateCrossProjectPlanDependencyInput{
			TargetID: target.ActivityID, Revision: planActivityRevisionFixture(t, repo, admin, target.ProjectID, target.RootRecordID, target.ActivityID), Predecessor: source, Kind: "finish_to_start", ScheduleLinked: linked,
		})
		must(t, err)
		return result
	}
	savedEdge := link(b, a, nil)
	local := mustDiscover(reader, b)
	if local.Mode != "local" || local.ScopeRevision != "" || len(local.Plans) != 1 || local.Plans[0].CrossProjectPlanReference != ref(b) ||
		local.Plans[0].ActivityCount != 1 || local.Plans[0].RecordRevision != savedEdge.Revision {
		t.Fatalf("flow-only dependency should not expand the scheduling scope: %+v", local)
	}
	legacy, err := repo.Planning.PreviewRecordPlanSchedule(ctx, planningActor(reader), target.ID, middle.ID, planningbiz.RecordPlanScheduleInput{AnchorDate: "2026-12-07", Direction: "forward"})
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
	_, err = repo.Planning.PreviewCrossProjectPlanSchedule(ctx, planningActor(reader), before)
	must(t, err)

	credential := installLinkTestApplication(t, repo, admin, source, "范围发现应用", "editor",
		[]string{"work_items:read", "work_items:write"})
	app := issueEventTestPrincipal(t, repo, credential, nil)
	_, err = discover(app, a)
	requireDomainError(t, err, http.StatusForbidden, "application_operation_forbidden")
	_, err = repo.OpenPlatform.PutApplicationProjectGrant(ctx, testSubject(admin), admin.RequestID, credential.Installation.ID, target.ID, openplatformbiz.SetApplicationProjectGrantInput{Role: "editor", AutomationAssign: false})
	must(t, err)
	_, err = discover(app, a)
	requireDomainError(t, err, http.StatusForbidden, "application_operation_forbidden")

	limited := testworld.Actor{TenantID: admin.TenantID, MemberID: "chen"}
	must(t, repo.BootstrapTenantAdmin(ctx, admin.TenantID, limited.MemberID))
	for _, project := range []definitionmodel.Project{source, target} {
		_, err = repo.Definition.SetProjectMember(ctx, definitionActorForTest(admin), project.ID, limited.MemberID, "admin")
		must(t, err)
	}
	want := mustDiscover(reader, a)
	if !reflect.DeepEqual(want, both) {
		t.Fatalf("adding another administrator changed the reader's scope: %+v", want)
	}
	for _, plan := range want.Plans {
		for i, activity := range plan.Activities {
			proof := planScheduleProofFixture(t, repo, limited, plan.ProjectID, plan.RecordID, activity.RowID)
			if !activity.ScheduleRevision.Valid() || activity.ScheduleRevision == proof {
				t.Fatalf("scope proof for %s was not bound to its caller", activity.RowID)
			}
			plan.Activities[i].ScheduleRevision = proof
		}
	}
	allowed := mustDiscover(limited, a)
	if !allowed.ScopeRevision.Valid() || allowed.ScopeRevision == both.ScopeRevision || !reflect.DeepEqual(allowed, mustDiscover(limited, b)) {
		t.Fatal("joint scope proof must be stable for one caller and distinct across callers")
	}
	want.ScopeRevision = allowed.ScopeRevision
	if !reflect.DeepEqual(allowed, want) {
		t.Fatalf("authorized scope must match before a foreign peer is linked: %+v", allowed)
	}

	offset := 0
	_, err = repo.Planning.UpdateCrossProjectPlanDateRule(ctx, planningActor(admin), peer.ID, branch.ID, planningbiz.UpdateCrossProjectPlanDateRuleInput{
		TargetID: c.ActivityID, Source: b, Revision: planActivityRevisionFixture(t, repo, admin, peer.ID, branch.ID, c.ActivityID), SourceDate: "finish", TargetDate: "start", OffsetWorkdays: &offset,
		Plans: []planning.CrossProjectPlanReference{ref(a), ref(b), ref(c)},
	})
	must(t, err)
	_, err = repo.Planning.PreviewCrossProjectPlanSchedule(ctx, planningActor(reader), before)
	requireDomainError(t, err, http.StatusConflict, "record_plan_schedule_incomplete_scope")
	three := mustDiscover(reader, c)
	assertJoint(three, 3)
	readBack := mustDiscover(reader, a)
	if !reflect.DeepEqual(three, readBack) {
		t.Fatalf("transitive date rule was not discovered from both ends: %+v / %+v", three, readBack)
	}
	result, err := repo.Planning.PreviewCrossProjectPlanSchedule(ctx, planningActor(reader), toInput(three))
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
	_, err = repo.Planning.PreviewCrossProjectPlanSchedule(ctx, planningActor(limited), before)
	requireDomainError(t, err, http.StatusConflict, "record_plan_schedule_incomplete_scope")
	_, err = repo.Definition.SetProjectMember(ctx, definitionActorForTest(admin), peer.ID, limited.MemberID, "editor")
	must(t, err)
	_, err = discover(limited, a)
	requireDomainError(t, err, http.StatusConflict, "record_plan_schedule_incomplete_scope")
	_, err = repo.Planning.PreviewCrossProjectPlanSchedule(ctx, planningActor(limited), toInput(three))
	requireDomainError(t, err, http.StatusForbidden, "record_plan_schedule_authority_required")
	_, err = repo.Definition.SetProjectMember(ctx, definitionActorForTest(admin), peer.ID, limited.MemberID, "admin")
	must(t, err)
	assertJoint(mustDiscover(limited, b), 3)

	// A later runtime dependency can make an otherwise discoverable rules graph cyclic.
	link(a, c, &linked)
	_, err = discover(reader, a)
	requireDomainError(t, err, http.StatusConflict, "record_plan_schedule_cycle")
	_, err = repo.Planning.UpdateCrossProjectPlanDependency(ctx, planningActor(admin), source.ID, upstream.ID, planningbiz.UpdateCrossProjectPlanDependencyInput{
		TargetID: a.ActivityID, Revision: planActivityRevisionFixture(t, repo, admin, source.ID, upstream.ID, a.ActivityID), Predecessor: c, Remove: true,
	})
	must(t, err)

	// Starting at a nested task cannot silently substitute its owner plan when the link is pinned there.
	ownerProject, parent := create("拥有重叠子计划的项目", "scope-task")
	child, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(admin), ownerProject.ID, workitemmodel.CreateWorkItemInput{
		TypeID: "scope-task", Title: "重叠子计划", OwnerID: parent.ID,
	}, "")
	must(t, err)
	pinned := planning.CrossProjectPlanEndpoint{ProjectID: ownerProject.ID, RootRecordID: parent.ID, ActivityID: "record:" + child.ID}
	link(b, pinned, &linked)
	if partial, err := discover(reader, task(ownerProject, child)); len(partial.Plans) != 0 || err == nil {
		t.Fatalf("overlapping seed returned a partial scope: %+v %v", partial, err)
	} else {
		requireDomainError(t, err, http.StatusConflict, "record_plan_schedule_incomplete_scope")
	}
	_, err = repo.Planning.UpdateCrossProjectPlanDependency(ctx, planningActor(admin), target.ID, middle.ID, planningbiz.UpdateCrossProjectPlanDependencyInput{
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
