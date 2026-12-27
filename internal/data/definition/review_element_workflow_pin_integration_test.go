package definition_test

import (
	"net/http"
	"slices"
	"strings"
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

func TestReviewElementWorkflowPinOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	repo := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	space, err := repo.Definition.CreateSpace(ctx, definitionActorForTest(admin), "评审要素流程绑定")
	must(t, err)
	config := reviewRoutingConfiguration()
	config.Workflows[1].NodeFlow.Nodes[1].ReturnToNodeIDs = []string{"decide"}
	other := reviewRoutingConfiguration().Workflows[1]
	other.ID, other.Key, other.Name = "other-element-flow", "other-element-flow", "另一场评审"
	config.Workflows = append(config.Workflows, other)
	config.Types[1].WorkflowIDs = append(config.Types[1].WorkflowIDs, other.ID)
	release := publishDefinitionTemplate(t, repo, admin, space.ID, config)
	project, err := repo.Definition.CreateProject(ctx, definitionActorForTest(admin), configmodel.CreateProjectInput{Name: "评审要素流程绑定", SpaceID: space.ID, TemplateID: release.ID, TemplateRevision: release.Revision})
	must(t, err)
	projectConfig, err := repo.Definition.Config(ctx, definitionActorForTest(admin), project.ID)
	must(t, err)
	parent, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(admin), project.ID, workitemmodel.CreateWorkItemInput{TypeID: "requirement", Title: "接口发布",
		RoleAssignments: map[string][]string{"pm": {admin.MemberID}}}, "")
	must(t, err)
	generated := func() planningmodel.RecordPlanGeneratedDeliverable {
		t.Helper()
		plan, err := repo.Planning.RecordPlan(ctx, planningActor(admin), project.ID, parent.ID)
		must(t, err)
		for _, row := range plan.Rows {
			if row.NodeID == "review" {
				for _, item := range row.GeneratedDeliverables {
					if item.BindingID == "api" {
						return item
					}
				}
			}
		}
		t.Fatal("expected the API review element in the current parent plan")
		return planningmodel.RecordPlanGeneratedDeliverable{}
	}
	assertPin := func(id string, revision int64) {
		t.Helper()
		var nodeID, workflowID string
		var flowRevision, epoch int64
		must(t, db.QueryRowContext(ctx, `SELECT conclusion_node_id, conclusion_workflow_id, conclusion_flow_config_revision, conclusion_workflow_epoch
			FROM record_plan_generated_deliverables WHERE (tenant_id,project_id,deliverable_id)=($1,$2,$3::uuid)`,
			admin.TenantID, project.ID, id).Scan(&nodeID, &workflowID, &flowRevision, &epoch))
		if nodeID != "decide" || workflowID != "element-flow" || flowRevision != revision || epoch != 0 {
			t.Fatalf("unexpected child conclusion pin: node=%s workflow=%s revision=%d epoch=%d", nodeID, workflowID, flowRevision, epoch)
		}
	}
	child, err := repo.WorkItems.Record(ctx, workItemActor(admin), project.ID, generated().RecordID)
	must(t, err)
	assertPin(child.ID, projectConfig.Revision)
	_, err = repo.WorkItems.UpdateRecord(ctx, workItemActor(admin), project.ID, child.ID, workitemtx.UpdateRecordTxInput{Revision: child.Revision,
		RoleAssignments: map[string][]string{"owner": {admin.MemberID}}})
	must(t, err)
	act := func(id, nodeID string, input workitemmodel.RecordNodeActionInput) error {
		t.Helper()
		flow, err := repo.Nodes.RecordNodeFlow(ctx, workItemActor(admin), project.ID, id)
		must(t, err)
		node := requireNodeState(t, flow, nodeID, "active")
		input.Revision, input.Attempt = node.ActionRevision, node.Attempt
		_, err = repo.Nodes.ActOnRecordNode(ctx, workItemActor(admin), project.ID, id, nodeID, input)
		return err
	}
	confirm := func(id, nodeID, conclusionID string) error {
		return act(id, nodeID, workitemmodel.RecordNodeActionInput{Action: "confirm", ConclusionID: conclusionID})
	}
	must(t, confirm(child.ID, "decide", "go"))
	must(t, act(child.ID, "signoff", workitemmodel.RecordNodeActionInput{Action: "return", TargetNodeID: "decide", Reason: "重新核对接口契约"}))
	if item := generated(); item.Conclusion != nil {
		t.Fatalf("the rolled-back attempt still supplies a conclusion: %+v", item.Conclusion)
	}
	requireDomainError(t, confirm(parent.ID, "review", "go"), http.StatusConflict, "plan_deliverable_incomplete")
	must(t, confirm(child.ID, "decide", "go"))
	must(t, confirm(child.ID, "signoff", "ok"))

	migrationInput := func(id, workflowID string) workitemmodel.RecordWorkflowMigrationInput {
		t.Helper()
		record, err := repo.WorkItems.Record(ctx, workItemActor(admin), project.ID, id)
		must(t, err)
		return workitemmodel.RecordWorkflowMigrationInput{ExpectedConfigRevision: projectConfig.Revision,
			Records: []workitemmodel.RecordWorkflowMigrationRecordInput{{RecordID: id, ExpectedRevision: record.WorkItemRevision, TargetWorkflowID: workflowID}}}
	}
	assertBlocked := func(input workitemmodel.RecordWorkflowMigrationInput) {
		t.Helper()
		preview, err := repo.WorkItems.PreviewRecordWorkflowMigration(ctx, workItemActor(admin), project.ID, input)
		must(t, err)
		if preview.CanApply || preview.Items[0].Action != "blocked" ||
			!slices.ContainsFunc(preview.Items[0].Issues, func(issue configmodel.ConfigurationIssue) bool {
				return issue.Code == "workflow_migration_pinned_review_element"
			}) {
			t.Fatalf("expected explicit pinned review element migration rejection: %+v", preview)
		}
		_, err = repo.WorkItems.ApplyRecordWorkflowMigration(ctx, workItemActor(admin), project.ID, input, strings.Repeat("0", 128))
		requireDomainError(t, err, http.StatusConflict, "stale_workflow_migration_preview")
	}
	unchanged, err := repo.WorkItems.PreviewRecordWorkflowMigration(ctx, workItemActor(admin), project.ID, migrationInput(child.ID, "element-flow"))
	must(t, err)
	if !unchanged.CanApply || unchanged.Items[0].Action != "unchanged" {
		t.Fatalf("selecting the existing pin should be a no-op: %+v", unchanged)
	}
	assertBlocked(migrationInput(child.ID, other.ID))

	projectConfig, err = editProjectDefinition(ctx, repo, admin, project.ID, func(definition *configmodel.ProjectDefinition) {
		definition.Workflows[1].NodeFlow.Nodes[0].Name = "新版部门结论"
		// The parent's workflow changes too, so the parent has a new flow version to migrate to.
		for i := range definition.Workflows {
			if definition.Workflows[i].ID == "requirement-review" {
				nodes := slices.Clone(definition.Workflows[i].NodeFlow.Nodes)
				nodes[0].Name += "（新版）"
				definition.Workflows[i].NodeFlow.Nodes = nodes
			}
		}
	})
	must(t, err)
	assertBlocked(migrationInput(child.ID, "element-flow"))
	if item := generated(); item.RecordID != child.ID || item.Conclusion == nil || item.Conclusion.NodeName != "部门结论" || item.Conclusion.OptionID != "go" {
		t.Fatalf("a new project definition changed the child's pinned review conclusion: %+v", item)
	}
	const replaceTestPin = `UPDATE record_plan_generated_deliverables SET (conclusion_workflow_id,conclusion_flow_config_revision,conclusion_workflow_epoch)=($4,$5,$6)
		WHERE (tenant_id,project_id,deliverable_id)=($1,$2,$3::uuid)`
	originalRevision := generated().SourceConfigRevision
	for _, mismatch := range []struct {
		name, workflow  string
		revision, epoch int64
	}{
		{"workflow", other.ID, originalRevision, 0},
		{"version", "element-flow", projectConfig.Revision, 0},
		{"epoch", "element-flow", originalRevision, 1},
	} {
		_, err := db.ExecContext(ctx, replaceTestPin, admin.TenantID, project.ID, child.ID, mismatch.workflow, mismatch.revision, mismatch.epoch)
		must(t, err)
		if item := generated(); item.Conclusion != nil {
			t.Fatalf("mismatched %s exposed an unrelated conclusion: %+v", mismatch.name, item.Conclusion)
		}
		requireDomainError(t, confirm(parent.ID, "review", "go"), http.StatusConflict, "plan_deliverable_conclusion_unmet")
	}
	_, err = db.ExecContext(ctx, replaceTestPin, admin.TenantID, project.ID, child.ID, "element-flow", originalRevision, 0)
	must(t, err)
	must(t, confirm(parent.ID, "review", "go"))

	apply := func(input workitemmodel.RecordWorkflowMigrationInput) {
		t.Helper()
		preview, err := repo.WorkItems.PreviewRecordWorkflowMigration(ctx, workItemActor(admin), project.ID, input)
		must(t, err)
		if !preview.CanApply || preview.Items[0].Action != "migrate" {
			t.Fatalf("workflow migration unexpectedly blocked: %+v", preview)
		}
		_, err = repo.WorkItems.ApplyRecordWorkflowMigration(ctx, workItemActor(admin), project.ID, input, preview.PreviewHash)
		must(t, err)
	}
	apply(migrationInput(parent.ID, "requirement-review"))
	current := generated()
	if current.RecordID == child.ID || current.Conclusion != nil {
		t.Fatalf("parent migration still reads the old review element: %+v", current)
	}
	assertPin(current.RecordID, projectConfig.Revision)
	apply(migrationInput(child.ID, other.ID))
	assertBlocked(migrationInput(current.RecordID, other.ID))
	requireDomainError(t, confirm(parent.ID, "review", "go"), http.StatusConflict, "plan_deliverable_incomplete")
}
