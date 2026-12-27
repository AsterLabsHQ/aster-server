package planning_test

import (
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	planningbiz "github.com/AsterLabsHQ/aster-server/internal/biz/planning"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/planning"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/planningfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestRecordPlanSharedDraftPublicationOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	repo := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	editor := testworld.Actor{TenantID: admin.TenantID, MemberID: "chen"}
	publisher := testworld.Actor{TenantID: admin.TenantID, MemberID: "lin"}
	reviewAdmin := testworld.Actor{TenantID: admin.TenantID, MemberID: "zhou"}
	space, err := repo.Definition.CreateSpace(ctx, definitionActorForTest(admin), "共享计划草稿")
	must(t, err)
	config := projectfixture.NodeFlowDefinition()
	flow := config.Workflows[0].NodeFlow
	flow.Nodes, flow.Edges = flow.Nodes[:2], flow.Edges[:1]
	flow.PlanDraftPermissions = &configmodel.ProjectPlanDraftPermissions{EditRoleIDs: []string{"developer"}, PublishRoleIDs: []string{"lead"}}
	config.Types = append(config.Types, configmodel.ProjectWorkItemType{ID: "plan-task", Key: "plan_task", Name: "计划任务", IsTask: true})
	release := publishPlanTemplate(t, repo, admin, space.ID, config)
	project, err := repo.Definition.CreateProject(ctx, definitionActorForTest(admin), configmodel.CreateProjectInput{Name: "共享计划项目", SpaceID: space.ID, TemplateID: release.ID, TemplateRevision: release.Revision})
	must(t, err)
	for _, actor := range []testworld.Actor{editor, publisher} {
		_, err = repo.Definition.SetProjectMember(ctx, definitionActorForTest(admin), project.ID, actor.MemberID, "editor")
		must(t, err)
	}
	_, err = repo.Definition.SetProjectMember(ctx, definitionActorForTest(admin), project.ID, reviewAdmin.MemberID, "admin")
	must(t, err)
	root, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(admin), project.ID, workitemmodel.CreateWorkItemInput{TypeID: "delivery", Title: "交付计划",
		RoleAssignments: map[string][]string{"lead": {publisher.MemberID}, "developer": {editor.MemberID}}}, "")
	must(t, err)
	dates := func(day string) planningbiz.Schedule { return planningbiz.Schedule{StartDate: day, DueDate: day} }
	createTask := func(title, day string) workitemmodel.Record {
		t.Helper()
		schedule := dates(day)
		record, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(admin), project.ID, workitemmodel.CreateWorkItemInput{TypeID: "plan-task", Title: title, OwnerID: root.ID, Schedule: (*workitemmodel.Schedule)(&schedule)}, "")
		must(t, err)
		return record
	}
	pack, untouched := createTask("打包", "2027-01-13"), createTask("独立任务", "2027-01-12")
	node := func(id string) string { return "node:" + root.ID + ":" + id }
	task := func(id string) string { return "record:" + id }
	read := func(actor testworld.Actor) planningbiz.RecordPlan {
		t.Helper()
		plan, err := repo.Planning.RecordPlan(ctx, planningActor(actor), project.ID, root.ID)
		must(t, err)
		return plan
	}
	readDraft := func(actor testworld.Actor) planningbiz.RecordPlanDraft {
		t.Helper()
		result, err := repo.Planning.RecordPlanDraft(ctx, planningActor(actor), project.ID, root.ID)
		must(t, err)
		return result
	}
	row := func(plan planningbiz.RecordPlan, id string) planningbiz.RecordPlanRow {
		t.Helper()
		for _, row := range plan.Rows {
			if row.ID == id {
				return row
			}
		}
		t.Fatalf("missing expected row %s", id)
		return planningbiz.RecordPlanRow{}
	}
	settings := planningbiz.RecordPlanSettings{NodeSchedules: []planning.RecordPlanNodeSchedule{{NodeID: "intake", Schedule: dates("2027-01-11")},
		{NodeID: "build", Schedule: dates("2027-01-12")}}}
	_, err = repo.Planning.UpdateRecordPlan(ctx, planningActor(admin), project.ID, root.ID, planningbiz.UpdateRecordPlanInput{RecordRevision: planRootRevisionFixture(t, repo, admin, project.ID, root.ID), SettingsRevision: planSettingsRevisionFixture(t, repo, admin, project.ID, root.ID), RecordPlanSettings: settings})
	must(t, err)
	plan := read(admin)
	_, err = repo.Planning.UpdateRecordPlanDateRules(ctx, planningActor(admin), project.ID, root.ID, planningbiz.UpdateRecordPlanDateRulesInput{
		RecordRevision: plan.WorkItemRevision, Revision: planSettingsRevisionValueFixture(plan), Rules: &[]planningbiz.RecordPlanDateRule{{
			SourceRowID: node("build"), SourceDate: "finish", TargetRowID: task(pack.ID), TargetDate: "start",
		}}})
	must(t, err)
	_, err = repo.Planning.UpdateTenantWorkCalendar(ctx, testSubject(admin), admin.RequestID, planningfixture.TenantWorkCalendar{StandardDailyMinutes: 480, WorkingWeekdays: []int{1, 2, 3, 4, 5},
		Rules: []planningfixture.WorkCalendarRule{{Date: "2027-01-14", Working: false}}})
	must(t, err)

	draft := readDraft(editor)
	publisherEmpty := readDraft(publisher)
	if !draft.CanEdit || draft.CanPublish || draft.CanReset || len(draft.Revision) != 64 || len(draft.Changes) != 0 {
		t.Fatalf("unexpected new draft capabilities: %+v", draft)
	}
	before := read(admin)
	_, err = repo.Planning.SaveRecordPlanDraft(ctx, planningActor(editor), project.ID, root.ID, planningbiz.SaveRecordPlanDraftInput{
		Revision: draft.Revision, Changes: []planningbiz.RecordPlanDraftEdit{
			{RowID: node("intake"), Dates: &planningbiz.RecordPlanDraftDates{StartDate: "2027-01-13", DueDate: "2027-01-13"}},
			{RowID: task(pack.ID), Dates: &planningbiz.RecordPlanDraftDates{StartDate: "2027-01-18", DueDate: "2027-01-18"}},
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
	addEstimate := planningbiz.SaveRecordPlanDraftInput{Revision: publisherEmpty.Revision, Changes: []planningbiz.RecordPlanDraftEdit{{
		RowID: task(pack.ID), Estimate: &planningbiz.RecordPlanDraftEstimate{Minutes: &zero},
	}}}
	_, err = repo.Planning.SaveRecordPlanDraft(ctx, planningActor(publisher), project.ID, root.ID, addEstimate)
	requireDomainError(t, err, http.StatusConflict, "stale_record_plan_draft_revision")
	addEstimate.Revision = readDraft(publisher).Revision
	updated, err := repo.Planning.SaveRecordPlanDraft(ctx, planningActor(publisher), project.ID, root.ID, addEstimate)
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
	_, err = repo.Planning.UpdateRecordPlan(ctx, planningActor(admin), project.ID, root.ID, planningbiz.UpdateRecordPlanInput{RecordRevision: before.WorkItemRevision, SettingsRevision: planSettingsRevisionValueFixture(before), RecordPlanSettings: before.Settings.RecordPlanSettings})
	must(t, err)
	editorRequest := planningbiz.PreviewRecordPlanDraftInput{Revision: readDraft(editor).Revision, Direction: "forward"}
	_, err = repo.Planning.PreviewRecordPlanDraft(ctx, planningActor(editor), project.ID, root.ID, editorRequest)
	requireDomainError(t, err, http.StatusForbidden, "record_plan_draft_edit_forbidden")
	request := planningbiz.PreviewRecordPlanDraftInput{Revision: readDraft(admin).Revision, Direction: "forward"}
	otherRequest := planningbiz.PreviewRecordPlanDraftInput{Revision: readDraft(reviewAdmin).Revision, Direction: request.Direction}
	_, err = repo.Planning.PreviewRecordPlanDraft(ctx, planningActor(reviewAdmin), project.ID, root.ID, otherRequest)
	requireDomainError(t, err, http.StatusForbidden, "record_plan_draft_edit_forbidden")
	must(t, repo.BootstrapTenantAdmin(ctx, admin.TenantID, reviewAdmin.MemberID))
	otherRequest.Revision = readDraft(reviewAdmin).Revision
	otherPreview, err := repo.Planning.PreviewRecordPlanDraft(ctx, planningActor(reviewAdmin), project.ID, root.ID, otherRequest)
	must(t, err)
	_, err = repo.PlanSchedule.PublishRecordPlanDraft(ctx, planningActor(publisher), project.ID, root.ID, planningbiz.PublishRecordPlanDraftInput{
		PreviewRecordPlanDraftInput: planningbiz.PreviewRecordPlanDraftInput{Revision: updated.Revision, Direction: request.Direction},
		PreviewHash:                 otherPreview.PreviewHash,
	})
	requireDomainError(t, err, http.StatusForbidden, "record_plan_draft_publish_forbidden")
	_, err = repo.PlanSchedule.PublishRecordPlanDraft(ctx, planningActor(admin), project.ID, root.ID, planningbiz.PublishRecordPlanDraftInput{PreviewRecordPlanDraftInput: request, PreviewHash: otherPreview.PreviewHash})
	requireDomainError(t, err, http.StatusConflict, "stale_record_plan_draft_preview")
	preview, err := repo.Planning.PreviewRecordPlanDraft(ctx, planningActor(admin), project.ID, root.ID, request)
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
	publishInput := planningbiz.PublishRecordPlanDraftInput{PreviewRecordPlanDraftInput: request, PreviewHash: preview.PreviewHash}
	onlineBeforePublish := read(admin)
	_, err = db.ExecContext(ctx, `ALTER TABLE audit_events ADD CONSTRAINT reject_draft_publication_fixture
		CHECK (event_type <> 'work_item.plan_published') NOT VALID`)
	must(t, err)
	_, err = repo.PlanSchedule.PublishRecordPlanDraft(ctx, planningActor(admin), project.ID, root.ID, publishInput)
	if err == nil || !strings.Contains(err.Error(), "reject_draft_publication_fixture") {
		t.Fatalf("publication should fail at the aggregate event write: %v", err)
	}
	_, err = db.ExecContext(ctx, `ALTER TABLE audit_events DROP CONSTRAINT reject_draft_publication_fixture`)
	must(t, err)
	stillStaged, err := repo.Planning.RecordPlanDraft(ctx, planningActor(publisher), project.ID, root.ID)
	must(t, err)
	if !reflect.DeepEqual(stillStaged, updated) || !reflect.DeepEqual(read(admin), onlineBeforePublish) {
		t.Fatalf("publication failure did not roll back changes and keep the draft: %+v", stillStaged)
	}
	applied, err := repo.PlanSchedule.PublishRecordPlanDraft(ctx, planningActor(admin), project.ID, root.ID, publishInput)
	must(t, err)
	after := read(admin)
	assertUnchangedActivityWithFreshProof(t, row(before, task(untouched.ID)), row(after, task(untouched.ID)))
	if applied.ChangedCount != 3 || applied.Revision == request.Revision {
		t.Fatalf("publication touched an unrelated activity or failed to advance revision: %+v", applied)
	}
	for id, item := range proposal {
		want := planningbiz.Schedule(item.Schedule)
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

	staged, err := repo.Planning.SaveRecordPlanDraft(ctx, planningActor(editor), project.ID, root.ID, planningbiz.SaveRecordPlanDraftInput{
		Revision: cleared.Revision, Changes: []planningbiz.RecordPlanDraftEdit{{RowID: task(pack.ID), Estimate: &planningbiz.RecordPlanDraftEstimate{}}},
	})
	must(t, err)
	newEstimate := dates("2027-01-18")
	newEstimate.EstimateMinutes = &work
	_, err = repo.WorkItems.UpdateRecord(ctx, workItemActor(publisher), project.ID, pack.ID, workitemtx.UpdateRecordTxInput{Revision: row(after, task(pack.ID)).RecordRevision, Schedule: (*workitemmodel.Schedule)(&newEstimate)})
	must(t, err)
	adminStaged := readDraft(admin)
	_, err = repo.Planning.PreviewRecordPlanDraft(ctx, planningActor(admin), project.ID, root.ID, planningbiz.PreviewRecordPlanDraftInput{Revision: adminStaged.Revision})
	requireDomainError(t, err, http.StatusConflict, "stale_record_plan_draft_cell")
	_, err = repo.Planning.ResetRecordPlanDraft(ctx, planningActor(editor), project.ID, root.ID, planningbiz.ResetRecordPlanDraftInput{Revision: staged.Revision})
	requireDomainError(t, err, http.StatusForbidden, "record_plan_draft_edit_forbidden")
	reset, err := repo.Planning.ResetRecordPlanDraft(ctx, planningActor(admin), project.ID, root.ID, planningbiz.ResetRecordPlanDraftInput{Revision: adminStaged.Revision})
	must(t, err)
	if len(reset.Changes) != 0 || reset.Revision == adminStaged.Revision || !reflect.DeepEqual(row(read(admin), task(pack.ID)).Schedule, &newEstimate) {
		t.Fatalf("reset did not clear only the draft: %+v", reset)
	}

	editorEmpty := readDraft(editor)
	orphaned, err := repo.Planning.SaveRecordPlanDraft(ctx, planningActor(editor), project.ID, root.ID, planningbiz.SaveRecordPlanDraftInput{
		Revision: editorEmpty.Revision, Changes: []planningbiz.RecordPlanDraftEdit{{RowID: task(untouched.ID), Estimate: &planningbiz.RecordPlanDraftEstimate{Minutes: &work}}},
	})
	must(t, err)
	_, err = repo.WorkItems.SetRecordArchived(ctx, workItemActor(admin), project.ID, untouched.ID, lifecycleFixtureRevision(t, repo, admin, project.ID, untouched.ID), true)
	must(t, err)
	hidden, err := repo.Planning.RecordPlanDraft(ctx, planningActor(editor), project.ID, root.ID)
	must(t, err)
	if hidden.CanReset || len(hidden.Changes) != 0 || hidden.Revision != editorEmpty.Revision || hidden.Revision == orphaned.Revision {
		t.Fatalf("unavailable draft returned staged values or unprivileged reset rights: %+v", hidden)
	}
	_, err = repo.Planning.ResetRecordPlanDraft(ctx, planningActor(editor), project.ID, root.ID, planningbiz.ResetRecordPlanDraftInput{Revision: hidden.Revision})
	requireStatus(t, err, http.StatusForbidden)
	recovered, err := repo.Planning.ResetRecordPlanDraft(ctx, planningActor(admin), project.ID, root.ID, planningbiz.ResetRecordPlanDraftInput{Revision: readDraft(admin).Revision})
	must(t, err)
	var remainingCells int
	must(t, db.QueryRowContext(ctx, `SELECT count(*) FROM record_plan_draft_cells
		WHERE (tenant_id,project_id,record_id)=($1,$2,$3)`, admin.TenantID, project.ID, root.ID).Scan(&remainingCells))
	if len(recovered.Changes) != 0 || remainingCells != 0 {
		t.Fatalf("administrator could not recover the archived draft: %+v", recovered)
	}
}
