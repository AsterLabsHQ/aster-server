package definition_test

import (
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configengine"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestElementConclusionEvidenceArchiveAndMigrationOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	repo := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	project, err := createDefinitionProject(ctx, repo, admin, configmodel.CreateProjectInput{Name: "Review evidence visits"})
	must(t, err)
	definition := projectfixture.ReviewElementDefinition()
	flow := definition.Workflows[0].NodeFlow
	node := &flow.Nodes[0]
	node.Completion = "all"
	node.Conclusion = &configmodel.ProjectNodeConclusion{
		Comment: configengine.NodeConclusionCommentNone, Overall: configengine.NodeConclusionOverallRule, RequirePass: true,
		Options: []configmodel.ProjectNodeConclusionOption{
			{ID: "approve", Name: "Approve", Outcome: configmodel.NodeConclusionPassed},
			{ID: "reject", Name: "Reject", Outcome: configmodel.NodeConclusionFailed},
		},
		Rules: []configmodel.ProjectNodeConclusionRule{{Source: configengine.NodeConclusionRuleSourceElements, Comparison: configengine.NodeConclusionVeto,
			WhenOptionIDs: []string{configmodel.NodeConclusionFailed}, OptionID: "reject"}},
		FallbackOptionID: "approve",
	}
	node.PlanDeliverables.Generate = []configmodel.ProjectPlanDeliverableGeneration{{
		ID: "optional-evidence", TargetTypeID: "element", WorkflowID: "element-flow", ConclusionNodeID: "decide", Title: "Evidence",
	}}
	flow.Nodes = append(flow.Nodes, configmodel.ProjectWorkflowNode{ID: "handoff", Name: "Handoff", Completion: "any", RoleIDs: []string{"pm"}})
	flow.Edges = []configmodel.ProjectNodeEdge{{From: "review", To: "handoff"}}
	_, err = publishProjectDefinition(ctx, repo, admin, project.ID, definition)
	must(t, err)

	create := func(t *testing.T, title string) workitemmodel.Record {
		t.Helper()
		item, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(admin), project.ID, workitemmodel.CreateWorkItemInput{
			TypeID: "requirement", Title: title, RoleAssignments: map[string][]string{"pm": {admin.MemberID}},
		}, "")
		must(t, err)
		return item
	}
	readFlow := func(t *testing.T, recordID string) configmodel.RecordNodeFlow {
		t.Helper()
		current, err := repo.Nodes.RecordNodeFlow(ctx, workItemActor(admin), project.ID, recordID)
		must(t, err)
		return current
	}
	elementFor := func(t *testing.T, recordID string) string {
		t.Helper()
		plan, err := repo.Planning.RecordPlan(ctx, planningActor(admin), project.ID, recordID)
		must(t, err)
		for _, row := range plan.Rows {
			if row.NodeID == "review" && len(row.GeneratedDeliverables) == 1 &&
				row.GeneratedDeliverables[0].BindingID == "optional-evidence" {
				return row.GeneratedDeliverables[0].RecordID
			}
		}
		t.Fatalf("expected exactly one optional element in the current visit: %+v", plan.Rows)
		return ""
	}
	confirm := func(t *testing.T, recordID, nodeID, conclusion string) configmodel.RecordNodeFlow {
		t.Helper()
		before := readFlow(t, recordID)
		active := requireNodeState(t, before, nodeID, "active")
		after, err := repo.Nodes.ActOnRecordNode(ctx, workItemActor(admin), project.ID, recordID, nodeID, workitemmodel.RecordNodeActionInput{
			Revision: nodeActionFixtureRevision(t, repo.Nodes, admin, project.ID, recordID, nodeID), Attempt: active.Attempt, Action: "confirm", ConclusionID: conclusion,
		})
		must(t, err)
		return after
	}

	t.Run("archived optional failure still vetoes", func(t *testing.T) {
		record := create(t, "Review with archived evidence")
		elementID := elementFor(t, record.ID)
		element, err := repo.WorkItems.Record(ctx, workItemActor(admin), project.ID, elementID)
		must(t, err)
		_, err = repo.WorkItems.UpdateRecord(ctx, workItemActor(admin), project.ID, element.ID, workitemtx.UpdateRecordTxInput{
			Revision: element.Revision, RoleAssignments: map[string][]string{"owner": {admin.MemberID}},
		})
		must(t, err)
		confirm(t, element.ID, "decide", "nogo")
		_, err = repo.WorkItems.SetRecordArchived(ctx, workItemActor(admin), project.ID, element.ID, lifecycleFixtureRevision(t, repo, admin, project.ID, element.ID), true)
		must(t, err)
		before := requireNodeState(t, readFlow(t, record.ID), "review", "active")
		if !before.CanSubmit || !before.SubmissionRevision.Valid() {
			t.Fatalf("archive changed the reviewer's admission: %+v", before)
		}
		after := requireNodeState(t, confirm(t, record.ID, "review", "approve"), "review", "active")
		if after.Conclusion == nil || after.Conclusion.Outcome != configmodel.NodeConclusionFailed || !after.Conclusion.Blocked {
			t.Fatalf("archive bypassed the optional element veto: %+v", after)
		}
	})

	t.Run("migration restarts completed node and generates fresh optional evidence", func(t *testing.T) {
		record := create(t, "Review before migration")
		olderEvidence := elementFor(t, record.ID)
		completed := confirm(t, record.ID, "review", "approve")
		requireNodeState(t, completed, "review", "completed")
		requireNodeState(t, completed, "handoff", "active")

		config, err := editProjectDefinition(ctx, repo, admin, project.ID, func(definition *configmodel.ProjectDefinition) {
			definition.Workflows[0].NodeFlow.Nodes[0].Name = "Updated review"
		})
		must(t, err)
		input := workitemmodel.RecordWorkflowMigrationInput{ExpectedConfigRevision: config.Revision,
			Records: []workitemmodel.RecordWorkflowMigrationRecordInput{{RecordID: record.ID, ExpectedRevision: currentWorkItemRevision(t, repo, admin, project.ID, record.ID),
				TargetWorkflowID: "requirement-review"}}}
		preview, err := repo.WorkItems.PreviewRecordWorkflowMigration(ctx, workItemActor(admin), project.ID, input)
		must(t, err)
		migrated, err := repo.WorkItems.ApplyRecordWorkflowMigration(ctx, workItemActor(admin), project.ID, input, preview.PreviewHash)
		must(t, err)
		if len(migrated.Items) != 1 {
			t.Fatalf("workflow did not migrate: %+v", migrated)
		}
		next := requireNodeState(t, readFlow(t, record.ID), "review", "active")
		if next.Attempt != 2 || next.Conclusion != nil {
			t.Fatalf("new visit reused a previous approval: %+v", next)
		}
		newEvidence := elementFor(t, record.ID)
		if newEvidence == olderEvidence {
			t.Fatalf("new visit reused evidence %s from the previous workflow epoch", olderEvidence)
		}
		if _, err = repo.WorkItems.Record(ctx, workItemActor(admin), project.ID, olderEvidence); err != nil {
			t.Fatalf("old evidence was lost: %v", err)
		}
	})
}
