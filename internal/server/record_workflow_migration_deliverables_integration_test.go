package server_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	planningmodel "github.com/AsterLabsHQ/aster-server/internal/biz/planning/model"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestWorkflowMigrationGeneratesRequiredDeliverablesOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	world := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	space, err := world.Definition.CreateSpace(ctx, definitionActorForAPITest(t, admin), "流程升级交付物")
	must(t, err)
	configuration := projectfixture.NodeFlowDefinition()
	configuration.Types = append(configuration.Types, configmodel.ProjectWorkItemType{ID: "artifact", Key: "artifact", Name: "验收交付物"})
	intake := &configuration.Workflows[0].NodeFlow.Nodes[0]
	intake.PlanDeliverables = &configmodel.ProjectPlanDeliverables{Generate: []configmodel.ProjectPlanDeliverableGeneration{{
		ID: "evidence", TargetTypeID: "artifact", Title: "原验收交付物",
	}}}
	v1 := publishAPITestTemplate(t, world, admin, space.ID, configuration)
	project, err := createAPITestProjectFromTemplate(t, ctx, world, admin, configmodel.CreateProjectInput{Name: "流程升级交付物", SpaceID: space.ID}, v1)
	must(t, err)
	root, err := createAPITestRecord(t, world.WorkItems, ctx, admin, project.ID, workitemmodel.CreateWorkItemInput{Title: "可升级工作项", TypeID: "delivery",
		RoleAssignments: map[string][]string{"lead": {admin.MemberID}}, Values: map[string]json.RawMessage{"extended": json.RawMessage(`false`)}}, "")
	must(t, err)
	_, err = world.Nodes.ActOnRecordNode(ctx, workItemActorForAPITest(t, admin), project.ID, root.ID, "intake", workitemmodel.RecordNodeActionInput{
		Revision: batchNodeActionFixtureRevision(t, world, admin, project.ID, root.ID, "intake"), Attempt: 1, Action: "confirm",
	})
	must(t, err)
	readIntakeDeliverable := func() planningmodel.RecordPlanGeneratedDeliverable {
		t.Helper()
		plan, err := world.Planning.RecordPlan(ctx, planningActorForAPITest(t, admin), project.ID, root.ID)
		must(t, err)
		for _, row := range plan.Rows {
			if row.NodeID == "intake" && len(row.GeneratedDeliverables) == 1 {
				return row.GeneratedDeliverables[0]
			}
		}
		t.Fatal("expected one generated deliverable on the intake node")
		return planningmodel.RecordPlanGeneratedDeliverable{}
	}
	originalDeliverable := readIntakeDeliverable()
	draft := configuration
	binding := &draft.Workflows[0].NodeFlow.Nodes[0].PlanDeliverables.Generate[0]
	binding.Title, binding.RequireCompletion = "新版必需验收交付物", true
	v2 := publishAPITestTemplate(t, world, admin, space.ID, draft)
	adopted, err := publishViewFixtureTemplateToProject(t, ctx, world, admin, project.ID, v2)
	must(t, err)

	input := workitemmodel.RecordWorkflowMigrationInput{ExpectedConfigRevision: adopted.Revision,
		Records: []workitemmodel.RecordWorkflowMigrationRecordInput{{RecordID: root.ID, ExpectedRevision: currentWorkItemRevision(t, world, admin, project.ID, root.ID), CompleteNodeIDs: []string{"intake"}}}}
	preview, err := world.WorkItems.PreviewRecordWorkflowMigration(ctx, workItemActorForAPITest(t, admin), project.ID, input)
	must(t, err)
	if preview.CanApply || !slices.ContainsFunc(preview.Items[0].Issues, func(issue configmodel.ConfigurationIssue) bool {
		return issue.Code == "workflow_migration_deliverables_required"
	}) {
		t.Fatalf("migration told to complete the gated node was not blocked: %+v", preview)
	}
	input.Records[0].CompleteNodeIDs = nil
	preview, err = world.WorkItems.PreviewRecordWorkflowMigration(ctx, workItemActorForAPITest(t, admin), project.ID, input)
	must(t, err)
	if !preview.CanApply || !slices.ContainsFunc(preview.Items[0].NodeChanges, func(change workitemmodel.RecordWorkflowMigrationNodeChange) bool {
		return change.TargetNodeID == "intake" && change.State == "active" && change.Disposition == "restarted"
	}) {
		t.Fatalf("migration should restart the previously completed node: %+v", preview)
	}
	if current := readIntakeDeliverable(); current != originalDeliverable {
		t.Fatalf("preview changed original generation: %+v", current)
	}

	_, err = db.ExecContext(ctx, `ALTER TABLE event_outbox ADD CONSTRAINT block_migration_artifact_event
		CHECK (event_type <> 'work_item.created' OR payload #>> '{data,typeId}' <> 'artifact') NOT VALID`)
	must(t, err)
	_, applyErr := world.WorkItems.ApplyRecordWorkflowMigration(ctx, workItemActorForAPITest(t, admin), project.ID, input, preview.PreviewHash)
	_, err = db.ExecContext(ctx, `ALTER TABLE event_outbox DROP CONSTRAINT block_migration_artifact_event`)
	must(t, err)
	if applyErr == nil {
		t.Fatal("failed generated event did not abort the migration")
	}
	if current := readIntakeDeliverable(); current != originalDeliverable {
		t.Fatalf("failed migration changed original provenance: %+v", current)
	}
	result, err := world.WorkItems.ApplyRecordWorkflowMigration(ctx, workItemActorForAPITest(t, admin), project.ID, input, preview.PreviewHash)
	must(t, err)
	current := readIntakeDeliverable()
	if current.RecordID == originalDeliverable.RecordID || current.SourceConfigRevision != adopted.Revision || current.Title != binding.Title {
		t.Fatalf("migration did not generate and expose new evidence: %+v", current)
	}
	var count, earliest, latest int64
	must(t, db.QueryRowContext(ctx, `SELECT count(*), min(source_workflow_epoch), max(source_workflow_epoch)
		FROM record_plan_generated_deliverables WHERE (tenant_id,project_id,source_id) = ($1,$2,$3::uuid)`,
		admin.TenantID, project.ID, root.ID).Scan(&count, &earliest, &latest))
	if count != 2 || earliest != 0 || latest != result.Items[0].Revision {
		t.Fatalf("migration history did not preserve both provenance epochs: count=%d first=%d last=%d", count, earliest, latest)
	}

	confirm := workitemmodel.RecordNodeActionInput{Revision: batchNodeActionFixtureRevision(t, world, admin, project.ID, root.ID, "intake"), Attempt: 2, Action: "confirm"}
	_, err = world.Nodes.ActOnRecordNode(ctx, workItemActorForAPITest(t, admin), project.ID, root.ID, "intake", confirm)
	requireDomainError(t, err, http.StatusConflict, "plan_deliverable_incomplete")
	artifact, err := world.WorkItems.Record(ctx, workItemActorForAPITest(t, admin), project.ID, current.RecordID)
	must(t, err)
	for _, status := range []string{"in_progress", "done"} {
		artifact, err = updateAPITestRecord(t, world.WorkItems, ctx, admin, project.ID, artifact.ID, workitemtx.UpdateRecordTxInput{Revision: artifact.Revision, Status: &status})
		must(t, err)
	}
	_, err = world.Nodes.ActOnRecordNode(ctx, workItemActorForAPITest(t, admin), project.ID, root.ID, "intake", confirm)
	must(t, err)
}
