package store_test

import (
	"net/http"
	"reflect"
	"testing"

	"ones.local/backend/internal/store"
)

func TestRecordPlanSettingsOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := newDefinitionTestStore(db)
	admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID, RequestID: "plan-save"}
	editor := store.Principal{TenantID: admin.TenantID, MemberID: "chen"}
	viewer := store.Principal{TenantID: admin.TenantID, MemberID: "zhou"}
	space, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(admin), "计划表空间")
	must(t, err)
	config := batchWorkflowMigrationConfiguration()
	config.Types[0].ActionPolicy = &store.WorkItemActionPolicy{Update: &store.WorkItemActionRule{Creator: true}}
	v1 := publishDefinitionFixture(t, repo, admin, space.ID, config)
	project, err := createProjectFromDefinition(ctx, repo, admin, store.CreateProjectInput{
		Name: "节点排期计划表", SpaceID: space.ID}, v1.Revision)
	must(t, err)
	_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), project.ID, editor.MemberID, "editor")
	must(t, err)
	_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), project.ID, viewer.MemberID, "viewer")
	must(t, err)
	record, err := createRecordForTest(repo, ctx, admin, project.ID, store.CreateRecordInput{Title: "排期中的交付", TypeID: "delivery"}, "")
	must(t, err)

	input := store.UpdateRecordPlanInput{RecordRevision: planRootRevisionFixture(t, repo, admin, project.ID, record.ID), SettingsRevision: planSettingsRevisionFixture(t, repo, admin, project.ID, record.ID)}
	empty, err := store.PlanningForTest(repo).UpdateRecordPlan(ctx, admin, project.ID, record.ID, input)
	must(t, err)
	if empty.Revision != 0 || empty.NodeSchedules == nil || empty.Milestones == nil {
		t.Fatalf("empty plan was not preserved at revision zero: %+v", empty)
	}
	input.NodeSchedules = []store.RecordPlanNodeSchedule{
		{NodeID: "review", Schedule: store.Schedule{StartDate: "2026-12-08"}},
		{NodeID: "intake", Schedule: store.Schedule{StartDate: "2026-12-04", DueDate: "2026-12-07"}},
	}
	input.Milestones = []store.RecordPlanMilestone{{ID: "launch", Title: " 发布 ", Date: "2026-12-10"}}
	_, err = store.PlanningForTest(repo).UpdateRecordPlan(ctx, editor, project.ID, record.ID, input)
	requireDomainError(t, err, http.StatusForbidden, "record_plan_settings_admin_required")
	_, err = store.PlanningForTest(repo).UpdateRecordPlan(ctx, viewer, project.ID, record.ID, input)
	requireDomainError(t, err, http.StatusForbidden, "record_plan_settings_admin_required")
	saved, err := store.PlanningForTest(repo).UpdateRecordPlan(ctx, admin, project.ID, record.ID, input)
	must(t, err)
	if saved.Revision != 1 || saved.NodeSchedules[0].NodeID != "intake" || saved.Milestones[0].Title != "发布" {
		t.Fatalf("plan failed to normalize and advance: %+v", saved)
	}
	_, err = store.PlanningForTest(repo).UpdateRecordPlan(ctx, admin, project.ID, record.ID, input)
	requireDomainError(t, err, http.StatusConflict, "stale_record_plan_revision")
	input.SettingsRevision = saved.RevisionToken
	repeat, err := store.PlanningForTest(repo).UpdateRecordPlan(ctx, admin, project.ID, record.ID, input)
	must(t, err)
	if !reflect.DeepEqual(repeat, saved) {
		t.Fatalf("equivalent plan change advanced revision: %+v", repeat)
	}
	invalid := input
	invalid.NodeSchedules = []store.RecordPlanNodeSchedule{{NodeID: "unknown", Schedule: store.Schedule{StartDate: "2026-12-04"}}}
	_, err = store.PlanningForTest(repo).UpdateRecordPlan(ctx, admin, project.ID, record.ID, invalid)
	requireDomainError(t, err, http.StatusBadRequest, "invalid_record_plan_node")

	nextDraft, err := definitionFixtureDraft(ctx, repo, admin, space.ID)
	must(t, err)
	nextDraft.Workflows[0].NodeFlow.Nodes[1].Name = "新版本会签"
	v2 := publishDefinitionFixture(t, repo, admin, space.ID, nextDraft)
	before, err := definitionServiceForTest(repo).Config(ctx, definitionActorForTest(admin), project.ID)
	must(t, err)
	adopted, err := publishDefinitionFixtureToProject(ctx, repo, admin, project.ID, before.Revision, v2.Revision)
	must(t, err)
	unchanged, err := store.PlanningForTest(repo).UpdateRecordPlan(ctx, admin, project.ID, record.ID, input)
	must(t, err)
	if !reflect.DeepEqual(unchanged, saved) {
		t.Fatalf("adopting a new config changed the record's pinned node schedules: %+v", unchanged)
	}
	migration := store.RecordWorkflowMigrationInput{
		ExpectedConfigRevision: adopted.Revision,
		Records:                []store.RecordWorkflowMigrationRecordInput{{RecordID: record.ID, ExpectedRevision: currentWorkItemRevision(t, repo, admin, project.ID, record.ID)}},
	}
	preview, err := previewWorkItemWorkflowMigration(repo, ctx, admin, project.ID, migration)
	must(t, err)
	if !preview.CanApply {
		t.Fatalf("expected to migrate the node workflow: %+v", preview.Items)
	}
	_, err = applyWorkItemWorkflowMigration(repo, ctx, admin, project.ID, migration, preview.PreviewHash)
	must(t, err)
	_, err = store.PlanningForTest(repo).UpdateRecordPlan(ctx, admin, project.ID, record.ID, input)
	requireDomainError(t, err, http.StatusConflict, "stale_record_plan_revision")
	migrated, err := store.PlanningForTest(repo).RecordPlan(ctx, admin, project.ID, record.ID)
	must(t, err)
	input.RecordRevision, input.SettingsRevision, input.NodeSchedules = migrated.WorkItemRevision, planSettingsRevisionValueFixture(migrated), nil
	current, err := store.PlanningForTest(repo).UpdateRecordPlan(ctx, admin, project.ID, record.ID, input)
	must(t, err)
	if current.Revision != saved.Revision || len(current.NodeSchedules) != 0 || !reflect.DeepEqual(current.Milestones, saved.Milestones) {
		t.Fatalf("changed flow exposed an obsolete node schedule or lost its milestones: %+v", current)
	}

	var preserved, audited, emitted int
	must(t, db.QueryRowContext(ctx, `SELECT
		(SELECT jsonb_array_length(node_schedules) FROM record_plan_revisions
		 WHERE (tenant_id, project_id, record_id, revision)=($1,$2,$3,1)),
		(SELECT count(*) FROM audit_events WHERE (tenant_id, project_id, resource_id)=($1,$2,$3::uuid::text)
		 AND event_type='work_item.plan_updated' AND resource_revision=1 AND request_id='plan-save'),
		(SELECT count(*) FROM event_outbox WHERE (tenant_id, project_id)=($1,$2)
		 AND event_type='work_item.plan_updated' AND customer_visible=false)`, admin.TenantID, project.ID, record.ID).
		Scan(&preserved, &audited, &emitted))
	if preserved != 2 || audited != 1 || emitted != 1 {
		t.Fatalf("plan history, internal audit or outbox inconsistent: %d, %d, %d", preserved, audited, emitted)
	}
	_, err = setWorkItemArchived(repo, ctx, admin, project.ID, record.ID, lifecycleFixtureRevision(t, repo, admin, project.ID, record.ID), true)
	must(t, err)
	_, err = store.PlanningForTest(repo).UpdateRecordPlan(ctx, admin, project.ID, record.ID, input)
	requireDomainError(t, err, http.StatusNotFound, "record_not_found")
}
