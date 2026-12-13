package server_test

import (
	"net/http"
	"slices"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configengine"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	reviewmodel "github.com/AsterLabsHQ/aster-server/internal/biz/review/model"
	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
	workitemdata "github.com/AsterLabsHQ/aster-server/internal/data/workitem"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestReviewIssuesBlockPreviousRoundsAndWakeAutomaticNodesOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	repo := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	project, err := createAPITestProjectInOwnSpace(t, repo, admin, configmodel.CreateProjectInput{Name: "Review issue gates"})
	must(t, err)

	statuses := []configmodel.WorkflowStatus{
		{ID: "ready", Name: "Ready", Category: "todo"}, {ID: "working", Name: "Working", Category: "in_progress"},
		{ID: "resolved", Name: "Resolved", Category: "done"},
	}
	nodeFlow := func(id, name string, nodes []configmodel.ProjectWorkflowNode, edges []configmodel.ProjectNodeEdge) configmodel.ProjectWorkflow {
		return configmodel.ProjectWorkflow{ID: id, Key: id, Name: name, InitialStatusID: "ready", Statuses: statuses,
			NodeFlow: &configmodel.ProjectNodeFlow{StartNodeID: "review", InProgressStatusID: "working", CompletedStatusID: "resolved", Nodes: nodes, Edges: edges}}
	}
	configuration := configmodel.ProjectDefinition{
		Types: []configmodel.ProjectWorkItemType{
			{ID: "manual", Key: "manual", Name: "Manual review", WorkflowIDs: []string{"manual-flow"}, DefaultWorkflowID: "manual-flow", RoleIDs: []string{"owner"}},
			{ID: "automatic", Key: "automatic", Name: "Automatic review", WorkflowIDs: []string{"automatic-flow"}, DefaultWorkflowID: "automatic-flow"},
			{ID: "issue", Key: "issue", Name: "Review issue", WorkflowIDs: []string{"issue-flow"}, DefaultWorkflowID: "issue-flow"},
			{ID: "proof", Key: "proof", Name: "Evidence", WorkflowIDs: []string{"issue-flow"}, DefaultWorkflowID: "issue-flow"},
		},
		Roles: []configmodel.ProjectRoleDefinition{{ID: "owner", Key: "owner", Name: "Reviewer"}},
		Relations: []configmodel.Relation{
			{ID: "manual-issues", Name: "Manual issues", ReverseName: "Manual review", SourceTypeID: "manual", TargetTypeID: "issue"},
			{ID: "automatic-issues", Name: "Automatic issues", ReverseName: "Automatic review", SourceTypeID: "automatic", TargetTypeID: "issue"},
		},
		Workflows: []configmodel.ProjectWorkflow{
			nodeFlow("manual-flow", "Manual workflow", []configmodel.ProjectWorkflowNode{
				{ID: "review", Name: "Review", Completion: "any", RoleIDs: []string{"owner"},
					Issues: &configmodel.ProjectNodeReviewIssues{TypeID: "issue", RelationID: "manual-issues", BlockCompletion: configengine.ReviewIssuesBlockOpen}},
				{ID: "handoff", Name: "Handoff", Completion: "any", RoleIDs: []string{"owner"}, ReturnToNodeIDs: []string{"review"}},
			}, []configmodel.ProjectNodeEdge{{From: "review", To: "handoff"}}),
			nodeFlow("automatic-flow", "Automatic workflow", []configmodel.ProjectWorkflowNode{{
				ID: "review", Name: "Review", Completion: "automatic", AutoCompleteOnDeliverables: true,
				Issues: &configmodel.ProjectNodeReviewIssues{TypeID: "issue", RelationID: "automatic-issues", BlockCompletion: configengine.ReviewIssuesBlockOpen},
				PlanDeliverables: &configmodel.ProjectPlanDeliverables{Generate: []configmodel.ProjectPlanDeliverableGeneration{{
					ID: "proof", Title: "Provide proof", TargetTypeID: "proof", RequireCompletion: true,
				}}},
			}}, nil),
			{ID: "issue-flow", Key: "issue-flow", Name: "Issue workflow", InitialStatusID: "ready", Statuses: []configmodel.WorkflowStatus{statuses[0], statuses[2]},
				Transitions: []configmodel.ProjectWorkflowTransition{{From: "ready", To: "resolved"}, {From: "resolved", To: "ready"}}},
		},
	}
	_, err = publishAPITestDefinition(ctx, repo.Definition, definitionActorForAPITest(t, admin), project.ID, configuration)
	must(t, err)
	create := func(t *testing.T, kind string) workitemmodel.Record {
		t.Helper()
		input := workitemmodel.CreateWorkItemInput{Title: kind, TypeID: kind}
		if kind == "manual" {
			input.RoleAssignments = map[string][]string{"owner": {admin.MemberID}}
		}
		record, err := createAPITestRecord(t, repo.WorkItems, ctx, admin, project.ID, input, "")
		must(t, err)
		return record
	}
	flow := func(t *testing.T, id string) configmodel.RecordNodeFlow {
		t.Helper()
		result, err := repo.Nodes.RecordNodeFlow(ctx, workItemActorForAPITest(t, admin), project.ID, id)
		must(t, err)
		return result
	}
	raise := func(t *testing.T, id string) reviewmodel.RecordReviewIssue {
		t.Helper()
		current := flow(t, id)
		active := requireNodeState(t, current, "review", "active")
		raised, err := repo.Reviews.RaiseRecordReviewIssue(ctx, reviewTestActor(t, admin), project.ID, id, "review", reviewmodel.RaiseRecordReviewIssueInput{
			Title: "Resolve before completion", Revision: active.RaiseReviewIssueRevision, Attempt: active.Attempt,
		})
		must(t, err)
		return raised.Issue
	}
	transition := func(t *testing.T, id, status string) {
		t.Helper()
		item, err := repo.WorkItems.Record(ctx, workItemActorForAPITest(t, admin), project.ID, id)
		must(t, err)
		_, err = updateAPITestRecord(t, repo.WorkItems, ctx, admin, project.ID, id, workitemtx.UpdateRecordTxInput{Revision: item.Revision, Status: &status})
		must(t, err)
	}
	confirm := func(t *testing.T, id string, wantBlock bool) {
		t.Helper()
		current := flow(t, id)
		node := requireNodeState(t, current, "review", "active")
		if !node.CanSubmit || !node.SubmissionRevision.Valid() || node.BlockingReason != "" {
			t.Fatalf("node admission exposed the private issue gate: %+v", node)
		}
		_, err := repo.Nodes.ActOnRecordNode(ctx, workItemActorForAPITest(t, admin), project.ID, id, "review", workitemmodel.RecordNodeActionInput{
			Revision: node.ActionRevision, Attempt: node.Attempt, Action: "confirm",
		})
		if wantBlock {
			requireDomainError(t, err, http.StatusConflict, "review_issues_open")
			return
		}
		must(t, err)
	}
	t.Run("reopened issue from prior round blocks", func(t *testing.T) {
		record := create(t, "manual")
		issue := raise(t, record.ID)
		confirm(t, record.ID, true)
		transition(t, issue.RecordID, "resolved")
		confirm(t, record.ID, false)
		transition(t, issue.RecordID, "ready")
		current := flow(t, record.ID)
		handoff := requireNodeState(t, current, "handoff", "active")
		_, err := repo.Nodes.ActOnRecordNode(ctx, workItemActorForAPITest(t, admin), project.ID, record.ID, "handoff", workitemmodel.RecordNodeActionInput{
			Revision: handoff.ActionRevision, Attempt: handoff.Attempt, Action: "return", TargetNodeID: "review", Reason: "Recheck the issue",
		})
		must(t, err)
		if review := requireNodeState(t, flow(t, record.ID), "review", "active"); review.Attempt != 2 {
			t.Fatalf("return did not open round two: %+v", review)
		}
		confirm(t, record.ID, true)
		transition(t, issue.RecordID, "resolved")
		confirm(t, record.ID, false)
	})
	for _, closeBy := range []string{"status", "archive", "recycle"} {
		t.Run("automatic wake by "+closeBy, func(t *testing.T) {
			record := create(t, "automatic")
			issue := raise(t, record.ID)
			plan, err := repo.Planning.RecordPlan(ctx, planningActorForAPITest(t, admin), project.ID, record.ID)
			must(t, err)
			for _, row := range plan.Rows {
				if row.NodeID == "review" && len(row.GeneratedDeliverables) == 1 {
					transition(t, row.GeneratedDeliverables[0].RecordID, "resolved")
				}
			}
			requireNodeState(t, flow(t, record.ID), "review", "active")
			switch closeBy {
			case "status":
				transition(t, issue.RecordID, "resolved")
			case "archive":
				_, err = repo.WorkItems.SetRecordArchived(ctx, workItemActorForAPITest(t, admin), project.ID, issue.RecordID, lifecycleFixtureRevision(t, repo, admin, project.ID, issue.RecordID), true)
				must(t, err)
			case "recycle":
				must(t, repo.WorkItems.DeleteRecord(ctx, workItemActorForAPITest(t, admin), project.ID, issue.RecordID, lifecycleFixtureRevision(t, repo, admin, project.ID, issue.RecordID)))
			}
			requireNodeState(t, flow(t, record.ID), "review", "completed")
		})
	}
	t.Run("workflow migration moves only logical gate attachments", func(t *testing.T) {
		cases := []struct {
			name, workflowID, nodeID string
			mappings                 []workitemdata.RecordWorkflowMigrationNodeMapping
			wantBlock                bool
		}{
			{name: "restart same workflow", workflowID: "manual-flow", nodeID: "review", wantBlock: true},
			{name: "map renamed node explicitly", workflowID: "renamed-flow", nodeID: "assessment",
				mappings: []workitemdata.RecordWorkflowMigrationNodeMapping{{SourceNodeID: "review", TargetNodeID: "assessment"}}, wantBlock: true},
			{name: "unrelated workflow reuses a node ID", workflowID: "unrelated-flow", nodeID: "review"},
		}
		records := make([]workitemmodel.Record, len(cases))
		issues := make([]reviewmodel.RecordReviewIssue, len(cases))
		for i := range cases {
			records[i] = create(t, "manual")
			issues[i] = raise(t, records[i].ID)
		}
		wasCompleted := create(t, "manual")
		reopened := raise(t, wasCompleted.ID)
		transition(t, reopened.RecordID, "resolved")
		confirm(t, wasCompleted.ID, false)
		transition(t, reopened.RecordID, "ready")

		upgrade, err := editAPITestProjectDefinition(t, repo, admin, project.ID, func(definition *configmodel.ProjectDefinition) {
			base := &definition.Workflows[0]
			base.NodeFlow.Nodes[0].Name = "Updated review"
			renamed := *base
			renamed.ID, renamed.Key, renamed.Name = "renamed-flow", "renamed-flow", "Explicitly mapped workflow"
			renamedNodes := *base.NodeFlow
			renamedNodes.StartNodeID = "assessment"
			renamedNodes.Nodes = slices.Clone(base.NodeFlow.Nodes)
			renamedNodes.Nodes[0].ID = "assessment"
			renamedNodes.Nodes[1].ReturnToNodeIDs = []string{"assessment"}
			renamedNodes.Edges = []configmodel.ProjectNodeEdge{{From: "assessment", To: "handoff"}}
			renamed.NodeFlow = &renamedNodes
			unrelated := *base
			unrelated.ID, unrelated.Key, unrelated.Name = "unrelated-flow", "unrelated-flow", "Different workflow"
			definition.Workflows = append(definition.Workflows, renamed, unrelated)
			definition.Types[0].WorkflowIDs = append(definition.Types[0].WorkflowIDs, renamed.ID, unrelated.ID)
		})
		must(t, err)
		carry := workitembiz.RecordWorkflowMigrationInput{ExpectedConfigRevision: upgrade.Revision,
			Records: []workitemdata.RecordWorkflowMigrationRecordInput{{RecordID: wasCompleted.ID,
				ExpectedRevision: currentWorkItemRevision(t, repo, admin, project.ID, wasCompleted.ID), TargetWorkflowID: "manual-flow"}}}
		carryPreview, err := repo.WorkItems.PreviewRecordWorkflowMigration(ctx, workItemActorForAPITest(t, admin), project.ID, carry)
		must(t, err)
		if len(carryPreview.Items) != 1 || !slices.ContainsFunc(carryPreview.Items[0].Issues, func(issue configmodel.ConfigurationIssue) bool {
			return issue.Code == "review_issues_open"
		}) {
			t.Fatalf("reopened issue did not block carrying completion: %+v", carryPreview)
		}
		for i, scenario := range cases {
			t.Run(scenario.name, func(t *testing.T) {
				record := records[i]
				input := workitembiz.RecordWorkflowMigrationInput{ExpectedConfigRevision: upgrade.Revision,
					Records: []workitemdata.RecordWorkflowMigrationRecordInput{{RecordID: record.ID, ExpectedRevision: currentWorkItemRevision(t, repo, admin, project.ID, record.ID),
						TargetWorkflowID: scenario.workflowID, NodeMappings: scenario.mappings}}}
				preview, err := repo.WorkItems.PreviewRecordWorkflowMigration(ctx, workItemActorForAPITest(t, admin), project.ID, input)
				must(t, err)
				migrated, err := repo.WorkItems.ApplyRecordWorkflowMigration(ctx, workItemActorForAPITest(t, admin), project.ID, input, preview.PreviewHash)
				must(t, err)
				if len(migrated.Items) != 1 {
					t.Fatalf("workflow did not migrate: %+v", migrated)
				}

				var originNode, gateNode string
				var originEpoch, gateEpoch int64
				var originAttempt, gateAttempt int
				must(t, db.QueryRowContext(ctx, `SELECT source_node_id,source_workflow_epoch,source_node_attempt,
					gate_node_id,gate_workflow_epoch,gate_from_attempt FROM record_review_issues
					WHERE (tenant_id,project_id,issue_record_id)=($1,$2,$3)`, admin.TenantID, project.ID, issues[i].RecordID).
					Scan(&originNode, &originEpoch, &originAttempt, &gateNode, &gateEpoch, &gateAttempt))
				if originNode != "review" || originEpoch != 0 || originAttempt != 1 {
					t.Fatalf("migration altered issue origin: node=%s epoch=%d attempt=%d", originNode, originEpoch, originAttempt)
				}

				current := flow(t, record.ID)
				active := requireNodeState(t, current, scenario.nodeID, "active")
				action := workitemmodel.RecordNodeActionInput{Revision: active.ActionRevision, Attempt: active.Attempt, Action: "confirm"}
				_, err = repo.Nodes.ActOnRecordNode(ctx, workItemActorForAPITest(t, admin), project.ID, record.ID, scenario.nodeID, action)
				if scenario.wantBlock {
					requireDomainError(t, err, http.StatusConflict, "review_issues_open")
					if gateNode != scenario.nodeID || gateEpoch != migrated.Items[0].Revision || gateAttempt != active.Attempt {
						t.Fatalf("gate was not moved to the active target: node=%s epoch=%d attempt=%d", gateNode, gateEpoch, gateAttempt)
					}
					transition(t, issues[i].RecordID, "resolved")
					action.Revision = requireNodeState(t, flow(t, record.ID), scenario.nodeID, "active").ActionRevision
					_, err = repo.Nodes.ActOnRecordNode(ctx, workItemActorForAPITest(t, admin), project.ID, record.ID, scenario.nodeID, action)
				} else if gateNode != originNode || gateEpoch != originEpoch || gateAttempt != originAttempt {
					t.Fatalf("unrelated flow inherited previous gate: node=%s epoch=%d attempt=%d", gateNode, gateEpoch, gateAttempt)
				}
				must(t, err)
			})
		}
	})
}
