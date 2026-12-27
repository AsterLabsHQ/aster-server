package planning_test

import (
	"net/http"
	"reflect"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	planningbiz "github.com/AsterLabsHQ/aster-server/internal/biz/planning"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/planning"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestRecordPlanSettingsOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	repo := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID, RequestID: "plan-save"}
	editor := testworld.Actor{TenantID: admin.TenantID, MemberID: "chen"}
	viewer := testworld.Actor{TenantID: admin.TenantID, MemberID: "zhou"}
	space, err := repo.Definition.CreateSpace(ctx, definitionActorForTest(admin), "计划表空间")
	must(t, err)
	config := batchWorkflowMigrationConfiguration()
	config.Types[0].ActionPolicy = &configmodel.WorkItemActionPolicy{Update: &configmodel.WorkItemActionRule{Creator: true}}
	v1 := publishPlanTemplate(t, repo, admin, space.ID, config)
	project, err := repo.Definition.CreateProject(ctx, definitionActorForTest(admin), configmodel.CreateProjectInput{
		Name: "节点排期计划表", SpaceID: space.ID, TemplateID: v1.ID, TemplateRevision: v1.Revision})
	must(t, err)
	_, err = repo.Definition.SetProjectMember(ctx, definitionActorForTest(admin), project.ID, editor.MemberID, "editor")
	must(t, err)
	_, err = repo.Definition.SetProjectMember(ctx, definitionActorForTest(admin), project.ID, viewer.MemberID, "viewer")
	must(t, err)
	record, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(admin), project.ID, workitemmodel.CreateWorkItemInput{Title: "排期中的交付", TypeID: "delivery"}, "")
	must(t, err)

	input := planningbiz.UpdateRecordPlanInput{RecordRevision: planRootRevisionFixture(t, repo, admin, project.ID, record.ID), SettingsRevision: planSettingsRevisionFixture(t, repo, admin, project.ID, record.ID)}
	empty, err := repo.Planning.UpdateRecordPlan(ctx, planningActor(admin), project.ID, record.ID, input)
	must(t, err)
	if empty.Revision != 0 || empty.NodeSchedules == nil || empty.Milestones == nil {
		t.Fatalf("empty plan was not preserved at revision zero: %+v", empty)
	}
	input.NodeSchedules = []planning.RecordPlanNodeSchedule{
		{NodeID: "review", Schedule: planningbiz.Schedule{StartDate: "2026-12-08"}},
		{NodeID: "intake", Schedule: planningbiz.Schedule{StartDate: "2026-12-04", DueDate: "2026-12-07"}},
	}
	input.Milestones = []planning.RecordPlanMilestone{{ID: "launch", Title: " 发布 ", Date: "2026-12-10"}}
	_, err = repo.Planning.UpdateRecordPlan(ctx, planningActor(editor), project.ID, record.ID, input)
	requireDomainError(t, err, http.StatusForbidden, "record_plan_settings_admin_required")
	_, err = repo.Planning.UpdateRecordPlan(ctx, planningActor(viewer), project.ID, record.ID, input)
	requireDomainError(t, err, http.StatusForbidden, "record_plan_settings_admin_required")
	saved, err := repo.Planning.UpdateRecordPlan(ctx, planningActor(admin), project.ID, record.ID, input)
	must(t, err)
	if saved.Revision != 1 || saved.NodeSchedules[0].NodeID != "intake" || saved.Milestones[0].Title != "发布" {
		t.Fatalf("plan failed to normalize and advance: %+v", saved)
	}
	_, err = repo.Planning.UpdateRecordPlan(ctx, planningActor(admin), project.ID, record.ID, input)
	requireDomainError(t, err, http.StatusConflict, "stale_record_plan_revision")
	input.SettingsRevision = saved.RevisionToken
	repeat, err := repo.Planning.UpdateRecordPlan(ctx, planningActor(admin), project.ID, record.ID, input)
	must(t, err)
	if !reflect.DeepEqual(repeat, saved) {
		t.Fatalf("equivalent plan change advanced revision: %+v", repeat)
	}
	invalid := input
	invalid.NodeSchedules = []planning.RecordPlanNodeSchedule{{NodeID: "unknown", Schedule: planningbiz.Schedule{StartDate: "2026-12-04"}}}
	_, err = repo.Planning.UpdateRecordPlan(ctx, planningActor(admin), project.ID, record.ID, invalid)
	requireDomainError(t, err, http.StatusBadRequest, "invalid_record_plan_node")

	nextDraft := readProjectDefinition(t, repo, admin, project.ID)
	nextDraft.Workflows[0].NodeFlow.Nodes[1].Name = "新版本会签"
	v2 := publishPlanTemplate(t, repo, admin, space.ID, nextDraft)
	before, err := repo.Definition.Config(ctx, definitionActorForTest(admin), project.ID)
	must(t, err)
	adopted, err := adoptPlanDefinition(ctx, repo, admin, project.ID, before.Revision, *v2.Definition)
	must(t, err)
	unchanged, err := repo.Planning.UpdateRecordPlan(ctx, planningActor(admin), project.ID, record.ID, input)
	must(t, err)
	if !reflect.DeepEqual(unchanged, saved) {
		t.Fatalf("adopting a new config changed the record's pinned node schedules: %+v", unchanged)
	}
	migration := workitemmodel.RecordWorkflowMigrationInput{
		ExpectedConfigRevision: adopted.Revision,
		Records:                []workitemmodel.RecordWorkflowMigrationRecordInput{{RecordID: record.ID, ExpectedRevision: currentWorkItemRevision(t, repo, admin, project.ID, record.ID)}},
	}
	preview, err := repo.WorkItems.PreviewRecordWorkflowMigration(ctx, workItemActor(admin), project.ID, migration)
	must(t, err)
	if !preview.CanApply {
		t.Fatalf("expected to migrate the node workflow: %+v", preview.Items)
	}
	_, err = repo.WorkItems.ApplyRecordWorkflowMigration(ctx, workItemActor(admin), project.ID, migration, preview.PreviewHash)
	must(t, err)
	_, err = repo.Planning.UpdateRecordPlan(ctx, planningActor(admin), project.ID, record.ID, input)
	requireDomainError(t, err, http.StatusConflict, "stale_record_plan_revision")
	migrated, err := repo.Planning.RecordPlan(ctx, planningActor(admin), project.ID, record.ID)
	must(t, err)
	input.RecordRevision, input.SettingsRevision, input.NodeSchedules = migrated.WorkItemRevision, planSettingsRevisionValueFixture(migrated), nil
	current, err := repo.Planning.UpdateRecordPlan(ctx, planningActor(admin), project.ID, record.ID, input)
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
	_, err = repo.WorkItems.SetRecordArchived(ctx, workItemActor(admin), project.ID, record.ID, lifecycleFixtureRevision(t, repo, admin, project.ID, record.ID), true)
	must(t, err)
	_, err = repo.Planning.UpdateRecordPlan(ctx, planningActor(admin), project.ID, record.ID, input)
	requireDomainError(t, err, http.StatusNotFound, "record_not_found")
}
