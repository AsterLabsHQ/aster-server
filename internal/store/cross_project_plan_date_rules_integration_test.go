package store_test

import (
	"net/http"
	"reflect"
	"testing"

	"ones.local/backend/internal/store"
	"ones.local/backend/internal/testworld/planningfixture"
)

func TestCrossProjectPlanDateRulesOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := newDefinitionTestStore(db)
	admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID, RequestID: "cross-date-rule-fixture"}
	space, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(admin), "跨项目日期规则")
	must(t, err)
	config := nodeFlowConfiguration()
	config.Types = append(config.Types, store.ProjectWorkItemType{ID: "date-task", Key: "date-task", Name: "排期任务", IsTask: true})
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
	source, upstream := create("上游任务", "date-task")
	second, middle := create("中间任务", "date-task")
	third, workflow := create("下游流程", "delivery")
	task := func(project store.Project, item store.Record) store.CrossProjectPlanEndpoint {
		return store.CrossProjectPlanEndpoint{ProjectID: project.ID, RootRecordID: item.ID, ActivityID: "record:" + item.ID}
	}
	node := func(nodeID string) store.CrossProjectPlanEndpoint {
		return store.CrossProjectPlanEndpoint{ProjectID: third.ID, RootRecordID: workflow.ID, ActivityID: "node:" + workflow.ID + ":" + nodeID}
	}
	a, b, build, ship := task(source, upstream), task(second, middle), node("build"), node("ship")
	plans := []store.CrossProjectPlanReference{{ProjectID: source.ID, RecordID: upstream.ID}, {ProjectID: second.ID, RecordID: middle.ID}, {ProjectID: third.ID, RecordID: workflow.ID}}
	read := func(endpoint store.CrossProjectPlanEndpoint) store.Record {
		t.Helper()
		item, err := readWorkItemRecord(repo, ctx, admin, endpoint.ProjectID, endpoint.RootRecordID)
		must(t, err)
		return item
	}
	save := func(actor store.Principal, target store.CrossProjectPlanEndpoint, input store.UpdateCrossProjectPlanDateRuleInput) (store.RecordPlanActivityDependencyResult, error) {
		input.TargetID = target.ActivityID
		return store.PlanningForTest(repo).UpdateCrossProjectPlanDateRule(ctx, actor, target.ProjectID, target.RootRecordID, input)
	}
	list := func(actor store.Principal, root store.CrossProjectPlanEndpoint, spec store.CrossProjectPlanDateRuleQuery) store.CrossProjectPlanDateRulePage {
		t.Helper()
		page, err := store.PlanningForTest(repo).ListCrossProjectPlanDateRules(ctx, actor, root.ProjectID, root.RootRecordID, spec)
		must(t, err)
		return page
	}
	startOffset := 2
	first := store.UpdateCrossProjectPlanDateRuleInput{Source: a, Revision: planActivityRevisionFixture(t, repo, admin, b.ProjectID, b.RootRecordID, b.ActivityID), SourceDate: "start", TargetDate: "start", OffsetWorkdays: &startOffset, Plans: plans[:2]}
	_, err = db.ExecContext(ctx, `ALTER TABLE event_outbox ADD CONSTRAINT reject_cross_date_rule_event
		CHECK (event_type <> 'work_item.cross_project_plan_date_rule_updated') NOT VALID`)
	must(t, err)
	if _, err := save(admin, b, first); err == nil {
		t.Fatal("expected the rule outbox write to fail")
	}
	_, err = db.ExecContext(ctx, `ALTER TABLE event_outbox DROP CONSTRAINT reject_cross_date_rule_event`)
	must(t, err)
	if read(b).Revision != middle.Revision || len(list(admin, b, store.CrossProjectPlanDateRuleQuery{}).Items) != 0 {
		t.Fatal("failed event write left a rule or a record revision")
	}
	saved, err := save(admin, b, first)
	must(t, err)
	for _, project := range []store.Project{source, second} {
		_, err = definitionServiceForTest(repo).DeleteProject(ctx, definitionActorForTest(admin), project.ID, 1)
		requireDomainError(t, err, http.StatusConflict, "project_has_cross_project_date_rules")
	}
	if saved.Revision != middle.Revision+1 {
		t.Fatalf("expected one target record revision, got %+v", saved)
	}
	_, err = save(admin, b, first)
	requireDomainError(t, err, http.StatusConflict, "stale_revision")
	first.Revision = saved.ActivityRevision
	if retry, err := save(admin, b, first); err != nil || retry != saved {
		t.Fatalf("retry of unchanged offset bumped revision: %+v %v", retry, err)
	}
	initialRules := list(admin, b, store.CrossProjectPlanDateRuleQuery{}).Items
	if len(initialRules) != 1 || initialRules[0].Source != a || initialRules[0].Target != b || initialRules[0].OffsetWorkdays != startOffset {
		t.Fatalf("unexpected rule: %+v", initialRules)
	}
	var native [4]string
	must(t, db.QueryRowContext(ctx, `SELECT target_root_record_id::text,target_record_id::text,
		source_root_record_id::text,source_record_id::text
		FROM cross_project_plan_date_rules WHERE tenant_id=$1 AND id=$2`, admin.TenantID, initialRules[0].ID).
		Scan(&native[0], &native[1], &native[2], &native[3]))
	want := [4]string{middle.ID, middle.ID, upstream.ID, upstream.ID}
	if native != want {
		t.Fatalf("date rule root and activity UUIDs: got %v, want %v", native, want)
	}
	if fromSource := list(admin, a, store.CrossProjectPlanDateRuleQuery{}).Items; !reflect.DeepEqual(initialRules, fromSource) {
		t.Fatalf("source and target views disagree: %+v / %+v", fromSource, initialRules)
	}
	var auditCount int
	must(t, db.QueryRowContext(ctx, `SELECT count(*) FROM audit_events a
		JOIN event_outbox o ON (o.tenant_id,o.project_id,o.event_id)=(a.tenant_id,a.project_id,a.id)
		WHERE a.tenant_id=$1 AND a.project_id=$2 AND a.resource_id=$3 AND a.request_id=$4
		AND a.event_type='work_item.cross_project_plan_date_rule_updated' AND NOT o.customer_visible`,
		admin.TenantID, second.ID, middle.ID, admin.RequestID).Scan(&auditCount))
	if auditCount != 1 {
		t.Fatalf("expected one audit and internal outbox event for a changed rule, got %d", auditCount)
	}

	negative := -1
	withFinish, err := save(admin, b, store.UpdateCrossProjectPlanDateRuleInput{
		Source: a, Revision: saved.ActivityRevision, SourceDate: "finish", TargetDate: "finish", OffsetWorkdays: &negative, Plans: plans[:2],
	})
	must(t, err)
	page := list(admin, b, store.CrossProjectPlanDateRuleQuery{Limit: 1})
	if len(page.Items) != 1 || page.NextCursor == "" {
		t.Fatalf("expected two rules for the same activity pair with different date selectors: %+v", page)
	}
	lastPage := list(admin, b, store.CrossProjectPlanDateRuleQuery{Limit: 1, Cursor: page.NextCursor})
	if len(lastPage.Items) != 1 || lastPage.NextCursor != "" || lastPage.Items[0].ID == page.Items[0].ID {
		t.Fatalf("unexpected cursor continuation: %+v", lastPage)
	}

	credential := installLinkTestApplication(t, repo, admin, source, "跨项目日期规则应用", "editor",
		[]string{store.ApplicationScopeWorkItemsRead, store.ApplicationScopeWorkItemsWrite})
	app := issueEventTestPrincipal(t, repo, credential, nil)
	if hidden := list(app, a, store.CrossProjectPlanDateRuleQuery{Limit: 1}); len(hidden.Items) != 0 || hidden.NextCursor != "" {
		t.Fatalf("app without both readable projects saw rules or a cursor: %+v", hidden)
	}
	first.Revision = withFinish.ActivityRevision
	_, err = save(app, b, first)
	requireStatus(t, err, http.StatusNotFound)
	_, err = openPlatformTestService(repo).SetApplicationProjectGrant(ctx, openPlatformSubject(admin), admin.RequestID, credential.Installation.ID, second.ID, "editor")
	must(t, err)
	if visible := list(app, a, store.CrossProjectPlanDateRuleQuery{}); len(visible.Items) != 2 {
		t.Fatalf("app with both readable projects did not find its rules: %+v", visible)
	}
	first.Revision = planActivityRevisionFixture(t, repo, app, b.ProjectID, b.RootRecordID, b.ActivityID)
	if retry, err := save(app, b, first); err != nil || retry.Revision != withFinish.Revision {
		t.Fatalf("authorized idempotent App update failed: %+v %v", retry, err)
	}
	must(t, openPlatformTestService(repo).RemoveApplicationProjectGrant(ctx, openPlatformSubject(admin), admin.RequestID, credential.Installation.ID, second.ID))
	if len(list(app, a, store.CrossProjectPlanDateRuleQuery{}).Items) != 0 {
		t.Fatal("revoked project grant did not hide both ends")
	}

	// Independent date rules must allow a target task to start while its source is still pending.
	inProgress := "in_progress"
	middle, err = updateRecordForTest(repo, ctx, admin, second.ID, middle.ID, store.UpdateRecordInput{Revision: withFinish.Revision, Status: &inProgress})
	must(t, err)
	if middle.Status != inProgress || read(a).Status != "todo" {
		t.Fatal("date rule unexpectedly created a workflow gate")
	}

	nodeOffset := -2
	toBuild := store.UpdateCrossProjectPlanDateRuleInput{Source: b, Revision: planActivityRevisionFixture(t, repo, admin, build.ProjectID, build.RootRecordID, build.ActivityID), SourceDate: "finish", TargetDate: "start", OffsetWorkdays: &nodeOffset, Plans: plans[1:]}
	_, err = save(admin, build, toBuild)
	requireDomainError(t, err, http.StatusConflict, "record_plan_schedule_incomplete_scope")
	if len(list(admin, build, store.CrossProjectPlanDateRuleQuery{}).Items) != 0 || read(build).Revision != workflow.Revision {
		t.Fatal("incomplete set persisted the new rule or a record revision")
	}
	toBuild.Plans = plans
	_, err = save(admin, build, toBuild)
	must(t, err)
	zero := 0
	_, err = save(admin, a, store.UpdateCrossProjectPlanDateRuleInput{
		Source: ship, Revision: planActivityRevisionFixture(t, repo, admin, a.ProjectID, a.RootRecordID, a.ActivityID), SourceDate: "finish", TargetDate: "start", OffsetWorkdays: &zero, Plans: plans,
	})
	requireDomainError(t, err, http.StatusConflict, "record_plan_schedule_cycle")
	if read(a).Revision != upstream.Revision || len(list(admin, a, store.CrossProjectPlanDateRuleQuery{}).Items) != 2 {
		t.Fatal("cycle through the local node graph persisted cross-project state")
	}
	_, err = store.PlanningForTest(repo).PreviewRecordPlanSchedule(ctx, admin, source.ID, upstream.ID, store.RecordPlanScheduleInput{AnchorDate: "2026-12-07", Direction: "forward"})
	requireDomainError(t, err, http.StatusConflict, "record_plan_schedule_incomplete_scope")
	_, err = store.PlanningForTest(repo).UpdateTenantWorkCalendar(ctx, admin, planningfixture.TenantWorkCalendar{
		WorkingWeekdays: []int{1, 2, 3, 4, 5}, Rules: []planningfixture.WorkCalendarRule{{Date: "2026-12-08", Working: false}},
	})
	must(t, err)
	input := store.CrossProjectPlanScheduleInput{Plans: plans, AnchorDate: "2026-12-07", Direction: "forward",
		Durations: []store.CrossProjectPlanScheduleDuration{{CrossProjectPlanEndpoint: a, Workdays: 3}},
	}
	preview := func() store.CrossProjectPlanSchedulePreview {
		t.Helper()
		result, err := store.PlanningForTest(repo).PreviewCrossProjectPlanSchedule(ctx, admin, input)
		must(t, err)
		return result
	}
	assertStart := func(result store.CrossProjectPlanSchedulePreview, endpoint store.CrossProjectPlanEndpoint, expect string) {
		t.Helper()
		for _, plan := range result.Plans {
			if plan.ProjectID != endpoint.ProjectID || plan.RecordID != endpoint.RootRecordID {
				continue
			}
			for _, row := range plan.Items {
				if row.RowID == endpoint.ActivityID && row.Schedule.StartDate == expect {
					return
				}
			}
		}
		t.Fatalf("expected activity %+v to start %s, got %+v", endpoint, expect, result.Plans)
	}
	reviewed := preview()
	assertStart(reviewed, a, "2026-12-07")
	assertStart(reviewed, b, "2026-12-10")
	assertStart(reviewed, build, "2026-12-09")
	applied, err := store.PlanningForTest(repo).ApplyCrossProjectPlanSchedule(ctx, admin, store.ApplyCrossProjectPlanScheduleInput{CrossProjectPlanScheduleInput: input, PreviewHash: reviewed.PreviewHash})
	must(t, err)
	if applied.ApplicationID == "" || read(b).Schedule.StartDate != "2026-12-10" {
		t.Fatalf("joint apply omitted rule-driven dates or its receipt: %+v", applied)
	}
	oldRulePreview := preview()
	first.Revision, first.Plans = planActivityRevisionFixture(t, repo, admin, b.ProjectID, b.RootRecordID, b.ActivityID), plans
	startOffset = 3
	updated, err := save(admin, b, first)
	must(t, err)
	assertStart(preview(), b, "2026-12-11")
	_, err = store.PlanningForTest(repo).ApplyCrossProjectPlanSchedule(ctx, admin, store.ApplyCrossProjectPlanScheduleInput{CrossProjectPlanScheduleInput: input, PreviewHash: oldRulePreview.PreviewHash})
	requireDomainError(t, err, http.StatusConflict, "stale_cross_project_plan_schedule_preview")
	_, err = store.PlanningForTest(repo).UndoCrossProjectPlanSchedule(ctx, admin, applied.ApplicationID)
	requireDomainError(t, err, http.StatusConflict, "stale_cross_project_plan_schedule_application")
	if read(b).Schedule.StartDate != "2026-12-10" {
		t.Fatal("stale apply or undo unexpectedly moved the saved schedule")
	}
	remove := store.UpdateCrossProjectPlanDateRuleInput{Source: a, Revision: updated.ActivityRevision, SourceDate: first.SourceDate, TargetDate: first.TargetDate, Remove: true}
	deleted, err := save(admin, b, remove)
	must(t, err)
	remove.Revision = deleted.ActivityRevision
	if retry, err := save(admin, b, remove); err != nil || retry != deleted {
		t.Fatalf("repeat removal changed revision: %+v %v", retry, err)
	}
	assertStart(preview(), b, "2026-12-09")
	_, err = setWorkItemArchived(repo, ctx, admin, source.ID, upstream.ID, lifecycleFixtureRevision(t, repo, admin, source.ID, upstream.ID), true)
	must(t, err)
	input.Plans, input.Durations = plans[1:], nil
	assertStart(preview(), b, "2026-12-07")
	if len(list(admin, b, store.CrossProjectPlanDateRuleQuery{}).Items) != 1 {
		t.Fatal("archived peer activity leaked into the rule listing")
	}
	_, err = setWorkItemArchived(repo, ctx, admin, source.ID, upstream.ID, lifecycleFixtureRevision(t, repo, admin, source.ID, upstream.ID), false)
	must(t, err)
	_, err = store.PlanningForTest(repo).PreviewCrossProjectPlanSchedule(ctx, admin, input)
	requireDomainError(t, err, http.StatusConflict, "record_plan_schedule_incomplete_scope")
}
