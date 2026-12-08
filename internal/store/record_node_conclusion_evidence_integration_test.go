package store_test

import (
	"testing"

	"ones.local/backend/internal/store"
)

func TestElementConclusionEvidenceArchiveAndMigrationOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := store.New(db)
	admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	project, err := createProjectInOwnSpace(repo, ctx, admin, store.CreateProjectInput{Name: "Review evidence visits"})
	must(t, err)
	definition := reviewElementConfiguration()
	flow := definition.Workflows[0].NodeFlow
	node := &flow.Nodes[0]
	node.Completion = "all"
	node.Conclusion = &store.ProjectNodeConclusion{
		Comment: store.NodeConclusionCommentNone, Overall: store.NodeConclusionOverallRule, RequirePass: true,
		Options: []store.ProjectNodeConclusionOption{
			{ID: "approve", Name: "Approve", Outcome: store.NodeConclusionPassed},
			{ID: "reject", Name: "Reject", Outcome: store.NodeConclusionFailed},
		},
		Rules: []store.ProjectNodeConclusionRule{{Source: store.NodeConclusionRuleSourceElements, Comparison: store.NodeConclusionVeto,
			WhenOptionIDs: []string{store.NodeConclusionFailed}, OptionID: "reject"}},
		FallbackOptionID: "approve",
	}
	node.PlanDeliverables.Generate = []store.ProjectPlanDeliverableGeneration{{
		ID: "optional-evidence", TargetTypeID: "element", WorkflowID: "element-flow", ConclusionNodeID: "decide", Title: "Evidence",
	}}
	flow.Nodes = append(flow.Nodes, store.ProjectWorkflowNode{ID: "handoff", Name: "Handoff", Completion: "any", RoleIDs: []string{"pm"}})
	flow.Edges = []store.ProjectNodeEdge{{From: "review", To: "handoff"}}
	_, err = publishProjectDefinition(ctx, repo, admin, project.ID, definition)
	must(t, err)

	create := func(t *testing.T, title string) store.Record {
		t.Helper()
		item, err := createRecordForTest(repo, ctx, admin, project.ID, store.CreateRecordInput{
			TypeID: "requirement", Title: title, RoleAssignments: map[string][]string{"pm": {admin.MemberID}},
		}, "")
		must(t, err)
		return item
	}
	readFlow := func(t *testing.T, recordID string) store.RecordNodeFlow {
		t.Helper()
		current, err := repo.RecordNodeFlow(ctx, admin, project.ID, recordID)
		must(t, err)
		return current
	}
	elementFor := func(t *testing.T, recordID string) string {
		t.Helper()
		plan, err := store.PlanningForTest(repo).RecordPlan(ctx, admin, project.ID, recordID)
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
	confirm := func(t *testing.T, recordID, nodeID, conclusion string) store.RecordNodeFlow {
		t.Helper()
		before := readFlow(t, recordID)
		active := requireNodeState(t, before, nodeID, "active")
		after, err := repo.ActOnRecordNode(ctx, admin, project.ID, recordID, nodeID, store.RecordNodeActionInput{
			Revision: nodeActionFixtureRevision(t, repo, admin, project.ID, recordID, nodeID), Attempt: active.Attempt, Action: "confirm", ConclusionID: conclusion,
		})
		must(t, err)
		return after
	}

	t.Run("archived optional failure still vetoes", func(t *testing.T) {
		record := create(t, "Review with archived evidence")
		elementID := elementFor(t, record.ID)
		element, err := readWorkItemRecord(repo, ctx, admin, project.ID, elementID)
		must(t, err)
		_, err = updateRecordForTest(repo, ctx, admin, project.ID, element.ID, store.UpdateRecordInput{
			Revision: element.Revision, RoleAssignments: map[string][]string{"owner": {admin.MemberID}},
		})
		must(t, err)
		confirm(t, element.ID, "decide", "nogo")
		_, err = setWorkItemArchived(repo, ctx, admin, project.ID, element.ID, lifecycleFixtureRevision(t, repo, admin, project.ID, element.ID), true)
		must(t, err)
		before := requireNodeState(t, readFlow(t, record.ID), "review", "active")
		if !before.CanSubmit || !before.SubmissionRevision.Valid() {
			t.Fatalf("archive changed the reviewer's admission: %+v", before)
		}
		after := requireNodeState(t, confirm(t, record.ID, "review", "approve"), "review", "active")
		if after.Conclusion == nil || after.Conclusion.Outcome != store.NodeConclusionFailed || !after.Conclusion.Blocked {
			t.Fatalf("archive bypassed the optional element veto: %+v", after)
		}
	})

	t.Run("migration restarts completed node and generates fresh optional evidence", func(t *testing.T) {
		record := create(t, "Review before migration")
		olderEvidence := elementFor(t, record.ID)
		completed := confirm(t, record.ID, "review", "approve")
		requireNodeState(t, completed, "review", "completed")
		requireNodeState(t, completed, "handoff", "active")

		config, err := editProjectDefinition(ctx, repo, admin, project.ID, func(definition *store.ProjectDefinition) {
			definition.Workflows[0].NodeFlow.Nodes[0].Name = "Updated review"
		})
		must(t, err)
		input := store.RecordWorkflowMigrationInput{ExpectedConfigRevision: config.Revision,
			Records: []store.RecordWorkflowMigrationRecordInput{{RecordID: record.ID, ExpectedRevision: currentWorkItemRevision(t, repo, admin, project.ID, record.ID),
				TargetWorkflowID: "requirement-review"}}}
		preview, err := previewWorkItemWorkflowMigration(repo, ctx, admin, project.ID, input)
		must(t, err)
		migrated, err := applyWorkItemWorkflowMigration(repo, ctx, admin, project.ID, input, preview.PreviewHash)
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
		if _, err = readWorkItemRecord(repo, ctx, admin, project.ID, olderEvidence); err != nil {
			t.Fatalf("old evidence was lost: %v", err)
		}
	})
}
