package store_test

import (
	"net/http"
	"reflect"
	"strings"
	"testing"

	"ones.local/backend/internal/store"
	"ones.local/backend/internal/testworld/planningfixture"
)

func TestRecordPlanSharedDraftPublicationOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := newDefinitionTestStore(db)
	admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	editor := store.Principal{TenantID: admin.TenantID, MemberID: "chen"}
	publisher := store.Principal{TenantID: admin.TenantID, MemberID: "lin"}
	reviewAdmin := store.Principal{TenantID: admin.TenantID, MemberID: "zhou"}
	space, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(admin), "共享计划草稿")
	must(t, err)
	config := nodeFlowConfiguration()
	flow := config.Workflows[0].NodeFlow
	flow.Nodes, flow.Edges = flow.Nodes[:2], flow.Edges[:1]
	flow.PlanDraftPermissions = &store.ProjectPlanDraftPermissions{EditRoleIDs: []string{"developer"}, PublishRoleIDs: []string{"lead"}}
	config.Types = append(config.Types, store.ProjectWorkItemType{ID: "plan-task", Key: "plan_task", Name: "计划任务", IsTask: true})
	release := publishDefinitionFixture(t, repo, admin, space.ID, config)
	project, err := createProjectFromDefinition(ctx, repo, admin, store.CreateProjectInput{Name: "共享计划项目", SpaceID: space.ID}, release.Revision)
	must(t, err)
	for _, actor := range []store.Principal{editor, publisher} {
		_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), project.ID, actor.MemberID, "editor")
		must(t, err)
	}
	_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), project.ID, reviewAdmin.MemberID, "admin")
	must(t, err)
	root, err := createRecordForTest(repo, ctx, admin, project.ID, store.CreateRecordInput{TypeID: "delivery", Title: "交付计划",
		RoleAssignments: map[string][]string{"lead": {publisher.MemberID}, "developer": {editor.MemberID}}}, "")
	must(t, err)
	dates := func(day string) store.Schedule { return store.Schedule{StartDate: day, DueDate: day} }
	createTask := func(title, day string) store.Record {
		t.Helper()
		schedule := dates(day)
		record, err := createRecordForTest(repo, ctx, admin, project.ID, store.CreateRecordInput{TypeID: "plan-task", Title: title, OwnerID: root.ID, Schedule: &schedule}, "")
		must(t, err)
		return record
	}
	pack, untouched := createTask("打包", "2027-01-13"), createTask("独立任务", "2027-01-12")
	node := func(id string) string { return "node:" + root.ID + ":" + id }
	task := func(id string) string { return "record:" + id }
	read := func(actor store.Principal) store.RecordPlan {
		t.Helper()
		plan, err := store.PlanningForTest(repo).RecordPlan(ctx, actor, project.ID, root.ID)
		must(t, err)
		return plan
	}
	readDraft := func(actor store.Principal) store.RecordPlanDraft {
		t.Helper()
		result, err := store.PlanningForTest(repo).RecordPlanDraft(ctx, actor, project.ID, root.ID)
		must(t, err)
		return result
	}
	row := func(plan store.RecordPlan, id string) store.RecordPlanRow {
		t.Helper()
		for _, row := range plan.Rows {
			if row.ID == id {
				return row
			}
		}
		t.Fatalf("missing expected row %s", id)
		return store.RecordPlanRow{}
	}
	settings := store.RecordPlanSettings{NodeSchedules: []store.RecordPlanNodeSchedule{{NodeID: "intake", Schedule: dates("2027-01-11")},
		{NodeID: "build", Schedule: dates("2027-01-12")}}}
	_, err = store.PlanningForTest(repo).UpdateRecordPlan(ctx, admin, project.ID, root.ID, store.UpdateRecordPlanInput{RecordRevision: planRootRevisionFixture(t, repo, admin, project.ID, root.ID), SettingsRevision: planSettingsRevisionFixture(t, repo, admin, project.ID, root.ID), RecordPlanSettings: settings})
	must(t, err)
	plan := read(admin)
	_, err = store.PlanningForTest(repo).UpdateRecordPlanDateRules(ctx, admin, project.ID, root.ID, store.UpdateRecordPlanDateRulesInput{
		RecordRevision: plan.WorkItemRevision, Revision: planSettingsRevisionValueFixture(plan), Rules: &[]store.RecordPlanDateRule{{
			SourceRowID: node("build"), SourceDate: "finish", TargetRowID: task(pack.ID), TargetDate: "start",
		}}})
	must(t, err)
	_, err = store.PlanningForTest(repo).UpdateTenantWorkCalendar(ctx, admin, planningfixture.TenantWorkCalendar{WorkingWeekdays: []int{1, 2, 3, 4, 5},
		Rules: []planningfixture.WorkCalendarRule{{Date: "2027-01-14", Working: false}}})
	must(t, err)

	draft := readDraft(editor)
	publisherEmpty := readDraft(publisher)
	if !draft.CanEdit || draft.CanPublish || draft.CanReset || len(draft.Revision) != 64 || len(draft.Changes) != 0 {
		t.Fatalf("unexpected new draft capabilities: %+v", draft)
	}
	before := read(admin)
	_, err = store.PlanningForTest(repo).SaveRecordPlanDraft(ctx, editor, project.ID, root.ID, store.SaveRecordPlanDraftInput{
		Revision: draft.Revision, Changes: []store.RecordPlanDraftEdit{
			{RowID: node("intake"), Dates: &store.RecordPlanDraftDates{StartDate: "2027-01-13", DueDate: "2027-01-13"}},
			{RowID: task(pack.ID), Dates: &store.RecordPlanDraftDates{StartDate: "2027-01-18", DueDate: "2027-01-18"}},
		},
	})
	must(t, err)
	var nativeID, draftReference string
	must(t, db.QueryRowContext(ctx, `SELECT r.id::text, d.record_id::text FROM records r
		JOIN record_plan_drafts d ON (d.tenant_id,d.project_id,d.record_id)=(r.tenant_id,r.project_id,r.id)
		WHERE (r.tenant_id,r.project_id,r.id)=($1,$2,$3)`, admin.TenantID, project.ID, root.ID).Scan(&nativeID, &draftReference))
	if nativeID != root.ID || draftReference != root.ID {
		t.Fatalf("draft did not keep the work item UUID: work item %s, draft %s", nativeID, draftReference)
	}
	zero := 0
	addEstimate := store.SaveRecordPlanDraftInput{Revision: publisherEmpty.Revision, Changes: []store.RecordPlanDraftEdit{{
		RowID: task(pack.ID), Estimate: &store.RecordPlanDraftEstimate{Minutes: &zero},
	}}}
	_, err = store.PlanningForTest(repo).SaveRecordPlanDraft(ctx, publisher, project.ID, root.ID, addEstimate)
	requireDomainError(t, err, http.StatusConflict, "stale_record_plan_draft_revision")
	addEstimate.Revision = readDraft(publisher).Revision
	updated, err := store.PlanningForTest(repo).SaveRecordPlanDraft(ctx, publisher, project.ID, root.ID, addEstimate)
	must(t, err)
	if len(updated.Changes) != 2 || updated.CanPublish || updated.CanReset || !reflect.DeepEqual(before, read(admin)) {
		t.Fatalf("shared draft merge touched the published plan: %+v", updated)
	}

	// Publication may merge a live change to a different cell made after staging.
	work := 42
	for index, node := range before.Settings.NodeSchedules {
		if node.NodeID == "intake" {
			before.Settings.NodeSchedules[index].Schedule.EstimateMinutes = &work
		}
	}
	_, err = store.PlanningForTest(repo).UpdateRecordPlan(ctx, admin, project.ID, root.ID, store.UpdateRecordPlanInput{RecordRevision: before.WorkItemRevision, SettingsRevision: planSettingsRevisionValueFixture(before), RecordPlanSettings: before.Settings.RecordPlanSettings})
	must(t, err)
	editorRequest := store.PreviewRecordPlanDraftInput{Revision: readDraft(editor).Revision, Direction: "forward"}
	_, err = store.PlanningForTest(repo).PreviewRecordPlanDraft(ctx, editor, project.ID, root.ID, editorRequest)
	requireDomainError(t, err, http.StatusForbidden, "record_plan_draft_edit_forbidden")
	request := store.PreviewRecordPlanDraftInput{Revision: readDraft(admin).Revision, Direction: "forward"}
	otherRequest := store.PreviewRecordPlanDraftInput{Revision: readDraft(reviewAdmin).Revision, Direction: request.Direction}
	_, err = store.PlanningForTest(repo).PreviewRecordPlanDraft(ctx, reviewAdmin, project.ID, root.ID, otherRequest)
	requireDomainError(t, err, http.StatusForbidden, "record_plan_draft_edit_forbidden")
	must(t, identityServiceForTest(repo).GrantTenantAdmin(ctx, admin.TenantID, reviewAdmin.MemberID))
	otherRequest.Revision = readDraft(reviewAdmin).Revision
	otherPreview, err := store.PlanningForTest(repo).PreviewRecordPlanDraft(ctx, reviewAdmin, project.ID, root.ID, otherRequest)
	must(t, err)
	_, err = store.PlanningForTest(repo).PublishRecordPlanDraft(ctx, publisher, project.ID, root.ID, store.PublishRecordPlanDraftInput{
		PreviewRecordPlanDraftInput: store.PreviewRecordPlanDraftInput{Revision: updated.Revision, Direction: request.Direction},
		PreviewHash:                 otherPreview.PreviewHash,
	})
	requireDomainError(t, err, http.StatusForbidden, "record_plan_draft_publish_forbidden")
	_, err = store.PlanningForTest(repo).PublishRecordPlanDraft(ctx, admin, project.ID, root.ID, store.PublishRecordPlanDraftInput{PreviewRecordPlanDraftInput: request, PreviewHash: otherPreview.PreviewHash})
	requireDomainError(t, err, http.StatusConflict, "stale_record_plan_draft_preview")
	preview, err := store.PlanningForTest(repo).PreviewRecordPlanDraft(ctx, admin, project.ID, root.ID, request)
	must(t, err)
	proposal := map[string]planningfixture.RecordPlanScheduleItem{}
	for _, item := range preview.Items {
		if item.Changed {
			proposal[item.RowID] = item
		}
	}
	if len(proposal) != 3 || proposal[node("build")].Schedule.StartDate != "2027-01-15" ||
		proposal[task(pack.ID)].Schedule.StartDate != "2027-01-18" || !reflect.DeepEqual(proposal[node("intake")].Schedule.EstimateMinutes, &work) ||
		!reflect.DeepEqual(proposal[task(pack.ID)].Schedule.EstimateMinutes, &zero) {
		t.Fatalf("wrong multi-anchor proposal, holiday or independent estimate: %+v", preview)
	}
	publishInput := store.PublishRecordPlanDraftInput{PreviewRecordPlanDraftInput: request, PreviewHash: preview.PreviewHash}
	onlineBeforePublish := read(admin)
	_, err = db.ExecContext(ctx, `ALTER TABLE audit_events ADD CONSTRAINT reject_draft_publication_fixture
		CHECK (event_type <> 'work_item.plan_published') NOT VALID`)
	must(t, err)
	_, err = store.PlanningForTest(repo).PublishRecordPlanDraft(ctx, admin, project.ID, root.ID, publishInput)
	if err == nil || !strings.Contains(err.Error(), "reject_draft_publication_fixture") {
		t.Fatalf("publication should fail at the aggregate event write: %v", err)
	}
	_, err = db.ExecContext(ctx, `ALTER TABLE audit_events DROP CONSTRAINT reject_draft_publication_fixture`)
	must(t, err)
	stillStaged, err := store.PlanningForTest(repo).RecordPlanDraft(ctx, publisher, project.ID, root.ID)
	must(t, err)
	if !reflect.DeepEqual(stillStaged, updated) || !reflect.DeepEqual(read(admin), onlineBeforePublish) {
		t.Fatalf("publication failure did not roll back changes and keep the draft: %+v", stillStaged)
	}
	applied, err := store.PlanningForTest(repo).PublishRecordPlanDraft(ctx, admin, project.ID, root.ID, publishInput)
	must(t, err)
	after := read(admin)
	if applied.ChangedCount != 3 || applied.Revision == request.Revision || !reflect.DeepEqual(row(after, task(untouched.ID)), row(before, task(untouched.ID))) {
		t.Fatalf("publication touched an unrelated activity or failed to advance revision: %+v", applied)
	}
	for id, item := range proposal {
		want := store.Schedule(item.Schedule)
		if !reflect.DeepEqual(row(after, id).Schedule, &want) {
			t.Fatalf("activity %s was not published as previewed: got %+v want %+v", id, row(after, id).Schedule, &want)
		}
	}
	var events int
	must(t, db.QueryRowContext(ctx, `SELECT count(*) FROM audit_events WHERE (tenant_id,project_id,resource_id,event_type)=($1,$2,$3,'work_item.plan_published')`,
		admin.TenantID, project.ID, root.ID).Scan(&events))
	if events != 1 {
		t.Fatalf("publication generated %d aggregate events, expected one", events)
	}
	cleared := readDraft(editor)
	if len(cleared.Changes) != 0 || cleared.Revision != draft.Revision || readDraft(admin).Revision != applied.Revision {
		t.Fatalf("published draft was not cleared atomically: %+v", cleared)
	}

	staged, err := store.PlanningForTest(repo).SaveRecordPlanDraft(ctx, editor, project.ID, root.ID, store.SaveRecordPlanDraftInput{
		Revision: cleared.Revision, Changes: []store.RecordPlanDraftEdit{{RowID: task(pack.ID), Estimate: &store.RecordPlanDraftEstimate{}}},
	})
	must(t, err)
	newEstimate := dates("2027-01-18")
	newEstimate.EstimateMinutes = &work
	_, err = updateRecordForTest(repo, ctx, publisher, project.ID, pack.ID, store.UpdateRecordInput{Revision: row(after, task(pack.ID)).RecordRevision, Schedule: &newEstimate})
	must(t, err)
	adminStaged := readDraft(admin)
	_, err = store.PlanningForTest(repo).PreviewRecordPlanDraft(ctx, admin, project.ID, root.ID, store.PreviewRecordPlanDraftInput{Revision: adminStaged.Revision})
	requireDomainError(t, err, http.StatusConflict, "stale_record_plan_draft_cell")
	_, err = store.PlanningForTest(repo).ResetRecordPlanDraft(ctx, editor, project.ID, root.ID, store.ResetRecordPlanDraftInput{Revision: staged.Revision})
	requireDomainError(t, err, http.StatusForbidden, "record_plan_draft_edit_forbidden")
	reset, err := store.PlanningForTest(repo).ResetRecordPlanDraft(ctx, admin, project.ID, root.ID, store.ResetRecordPlanDraftInput{Revision: adminStaged.Revision})
	must(t, err)
	if len(reset.Changes) != 0 || reset.Revision == adminStaged.Revision || !reflect.DeepEqual(row(read(admin), task(pack.ID)).Schedule, &newEstimate) {
		t.Fatalf("reset did not clear only the draft: %+v", reset)
	}

	editorEmpty := readDraft(editor)
	orphaned, err := store.PlanningForTest(repo).SaveRecordPlanDraft(ctx, editor, project.ID, root.ID, store.SaveRecordPlanDraftInput{
		Revision: editorEmpty.Revision, Changes: []store.RecordPlanDraftEdit{{RowID: task(untouched.ID), Estimate: &store.RecordPlanDraftEstimate{Minutes: &work}}},
	})
	must(t, err)
	_, err = setWorkItemArchived(repo, ctx, admin, project.ID, untouched.ID, lifecycleFixtureRevision(t, repo, admin, project.ID, untouched.ID), true)
	must(t, err)
	hidden, err := store.PlanningForTest(repo).RecordPlanDraft(ctx, editor, project.ID, root.ID)
	must(t, err)
	if hidden.CanReset || len(hidden.Changes) != 0 || hidden.Revision != editorEmpty.Revision || hidden.Revision == orphaned.Revision {
		t.Fatalf("unavailable draft returned staged values or unprivileged reset rights: %+v", hidden)
	}
	_, err = store.PlanningForTest(repo).ResetRecordPlanDraft(ctx, editor, project.ID, root.ID, store.ResetRecordPlanDraftInput{Revision: hidden.Revision})
	requireStatus(t, err, http.StatusForbidden)
	recovered, err := store.PlanningForTest(repo).ResetRecordPlanDraft(ctx, admin, project.ID, root.ID, store.ResetRecordPlanDraftInput{Revision: readDraft(admin).Revision})
	must(t, err)
	var remainingCells int
	must(t, db.QueryRowContext(ctx, `SELECT count(*) FROM record_plan_draft_cells
		WHERE (tenant_id,project_id,record_id)=($1,$2,$3)`, admin.TenantID, project.ID, root.ID).Scan(&remainingCells))
	if len(recovered.Changes) != 0 || remainingCells != 0 {
		t.Fatalf("administrator could not recover the archived draft: %+v", recovered)
	}
}
