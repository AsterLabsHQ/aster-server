package store_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"testing"

	"ones.local/backend/internal/store"
)

func TestWorkflowMigrationGeneratesRequiredDeliverablesOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := newDefinitionTestStore(db)
	admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	space, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(admin), "流程升级交付物")
	must(t, err)
	configuration := nodeFlowConfiguration()
	configuration.Types = append(configuration.Types, store.ProjectWorkItemType{ID: "artifact", Key: "artifact", Name: "验收交付物"})
	intake := &configuration.Workflows[0].NodeFlow.Nodes[0]
	intake.PlanDeliverables = &store.ProjectPlanDeliverables{Generate: []store.ProjectPlanDeliverableGeneration{{
		ID: "evidence", TargetTypeID: "artifact", Title: "原验收交付物",
	}}}
	v1 := publishDefinitionFixture(t, repo, admin, space.ID, configuration)
	project, err := createProjectFromDefinition(ctx, repo, admin, store.CreateProjectInput{Name: "流程升级交付物", SpaceID: space.ID}, v1.Revision)
	must(t, err)
	root, err := createRecordForTest(repo, ctx, admin, project.ID, store.CreateRecordInput{Title: "可升级工作项", TypeID: "delivery",
		RoleAssignments: map[string][]string{"lead": {admin.MemberID}}, Values: map[string]json.RawMessage{"extended": json.RawMessage(`false`)}}, "")
	must(t, err)
	_, err = repo.ActOnRecordNode(ctx, admin, project.ID, root.ID, "intake", store.RecordNodeActionInput{
		Revision: nodeActionFixtureRevision(t, repo, admin, project.ID, root.ID, "intake"), Attempt: 1, Action: "confirm",
	})
	must(t, err)
	readIntakeDeliverable := func() store.RecordPlanGeneratedDeliverable {
		t.Helper()
		plan, err := store.PlanningForTest(repo).RecordPlan(ctx, admin, project.ID, root.ID)
		must(t, err)
		for _, row := range plan.Rows {
			if row.NodeID == "intake" && len(row.GeneratedDeliverables) == 1 {
				return row.GeneratedDeliverables[0]
			}
		}
		t.Fatal("expected one generated deliverable on the intake node")
		return store.RecordPlanGeneratedDeliverable{}
	}
	originalDeliverable := readIntakeDeliverable()
	before, err := definitionServiceForTest(repo).Config(ctx, definitionActorForTest(admin), project.ID)
	must(t, err)
	draft, err := definitionFixtureDraft(ctx, repo, admin, space.ID)
	must(t, err)
	binding := &draft.Workflows[0].NodeFlow.Nodes[0].PlanDeliverables.Generate[0]
	binding.Title, binding.RequireCompletion = "新版必需验收交付物", true
	v2 := publishDefinitionFixture(t, repo, admin, space.ID, draft)
	adopted, err := publishDefinitionFixtureToProject(ctx, repo, admin, project.ID, before.Revision, v2.Revision)
	must(t, err)

	input := store.RecordWorkflowMigrationInput{ExpectedConfigRevision: adopted.Revision,
		Records: []store.RecordWorkflowMigrationRecordInput{{RecordID: root.ID, ExpectedRevision: currentWorkItemRevision(t, repo, admin, project.ID, root.ID), CompleteNodeIDs: []string{"intake"}}}}
	preview, err := previewWorkItemWorkflowMigration(repo, ctx, admin, project.ID, input)
	must(t, err)
	if preview.CanApply || !slices.ContainsFunc(preview.Items[0].Issues, func(issue store.ConfigurationIssue) bool {
		return issue.Code == "workflow_migration_deliverables_required"
	}) {
		t.Fatalf("migration told to complete the gated node was not blocked: %+v", preview)
	}
	input.Records[0].CompleteNodeIDs = nil
	preview, err = previewWorkItemWorkflowMigration(repo, ctx, admin, project.ID, input)
	must(t, err)
	if !preview.CanApply || !slices.ContainsFunc(preview.Items[0].NodeChanges, func(change store.RecordWorkflowMigrationNodeChange) bool {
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
	_, applyErr := applyWorkItemWorkflowMigration(repo, ctx, admin, project.ID, input, preview.PreviewHash)
	_, err = db.ExecContext(ctx, `ALTER TABLE event_outbox DROP CONSTRAINT block_migration_artifact_event`)
	must(t, err)
	if applyErr == nil {
		t.Fatal("failed generated event did not abort the migration")
	}
	if current := readIntakeDeliverable(); current != originalDeliverable {
		t.Fatalf("failed migration changed original provenance: %+v", current)
	}
	result, err := applyWorkItemWorkflowMigration(repo, ctx, admin, project.ID, input, preview.PreviewHash)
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

	confirm := store.RecordNodeActionInput{Revision: nodeActionFixtureRevision(t, repo, admin, project.ID, root.ID, "intake"), Attempt: 2, Action: "confirm"}
	_, err = repo.ActOnRecordNode(ctx, admin, project.ID, root.ID, "intake", confirm)
	requireDomainError(t, err, http.StatusConflict, "plan_deliverable_incomplete")
	artifact, err := readWorkItemRecord(repo, ctx, admin, project.ID, current.RecordID)
	must(t, err)
	for _, status := range []string{"in_progress", "done"} {
		artifact, err = updateRecordForTest(repo, ctx, admin, project.ID, artifact.ID, store.UpdateRecordInput{Revision: artifact.Revision, Status: &status})
		must(t, err)
	}
	_, err = repo.ActOnRecordNode(ctx, admin, project.ID, root.ID, "intake", confirm)
	must(t, err)
}
