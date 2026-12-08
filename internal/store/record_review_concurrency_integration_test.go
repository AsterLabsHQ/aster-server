package store_test

import (
	"errors"
	"net/http"
	"sync"
	"testing"

	"ones.local/backend/internal/store"
	"ones.local/backend/internal/testworld/reviewfixture"
)

// TestRaiseReviewIssueVersusNodeCompletionConcurrencyOnPostgres exercises Golden Chain 2:
// concurrent RaiseRecordReviewIssue and workflow node completion share the same project
// exclusive lock, so either the raised open issue blocks node completion or the committed
// completion causes the late raise to fail with node_not_active — never both succeeding.
func TestRaiseReviewIssueVersusNodeCompletionConcurrencyOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := store.New(db, store.WithReviewWriter(reviewfixture.DomainWriter()))
	reviews := store.ReviewForTest(repo)
	admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	project, err := createProjectInOwnSpace(repo, ctx, admin, store.CreateProjectInput{Name: "Review issue completion race"})
	must(t, err)

	statuses := []store.WorkflowStatus{
		{ID: "ready", Name: "Ready", Category: "todo"},
		{ID: "working", Name: "Working", Category: "in_progress"},
		{ID: "resolved", Name: "Resolved", Category: "done"},
	}
	definition := store.ProjectDefinition{
		Types: []store.ProjectWorkItemType{
			{ID: "manual", Key: "manual", Name: "Manual review", WorkflowIDs: []string{"manual-flow"}, DefaultWorkflowID: "manual-flow", RoleIDs: []string{"owner"}},
			{ID: "issue", Key: "issue", Name: "Review issue", WorkflowIDs: []string{"issue-flow"}, DefaultWorkflowID: "issue-flow"},
		},
		Roles:     []store.ProjectRoleDefinition{{ID: "owner", Key: "owner", Name: "Reviewer"}},
		Relations: []store.Relation{{ID: "manual-issues", Name: "Manual issues", ReverseName: "Manual review", SourceTypeID: "manual", TargetTypeID: "issue"}},
		Workflows: []store.ProjectWorkflow{
			{
				ID: "manual-flow", Key: "manual-flow", Name: "Manual workflow", InitialStatusID: "ready", Statuses: statuses,
				NodeFlow: &store.ProjectNodeFlow{
					StartNodeID: "review", InProgressStatusID: "working", CompletedStatusID: "resolved",
					Nodes: []store.ProjectWorkflowNode{{
						ID: "review", Name: "Review", Completion: "any", RoleIDs: []string{"owner"},
						Issues: &store.ProjectNodeReviewIssues{TypeID: "issue", RelationID: "manual-issues", BlockCompletion: store.ReviewIssuesBlockOpen},
					}},
				},
			},
			{
				ID: "issue-flow", Key: "issue-flow", Name: "Issue workflow", InitialStatusID: "ready",
				Statuses:    []store.WorkflowStatus{statuses[0], statuses[2]},
				Transitions: []store.ProjectWorkflowTransition{{From: "ready", To: "resolved"}},
			},
		},
	}
	_, err = publishProjectDefinition(ctx, repo, admin, project.ID, definition)
	must(t, err)

	for round := 0; round < 6; round++ {
		record, err := createRecordForTest(repo, ctx, admin, project.ID, store.CreateRecordInput{
			TypeID: "manual", Title: "Concurrent review target", RoleAssignments: map[string][]string{"owner": {admin.MemberID}},
		}, "")
		must(t, err)
		flow, err := repo.RecordNodeFlow(ctx, admin, project.ID, record.ID)
		must(t, err)
		node := requireNodeState(t, flow, "review", "active")

		start := make(chan struct{})
		var wg sync.WaitGroup
		var raiseErr, completeErr error
		wg.Add(2)
		go func() {
			defer wg.Done()
			<-start
			_, raiseErr = reviews.RaiseRecordReviewIssue(ctx, admin, project.ID, record.ID, "review", reviewfixture.RaiseRecordReviewIssueInput{
				Revision: node.RaiseReviewIssueRevision, Attempt: node.Attempt, Title: "Blocking finding",
			})
		}()
		go func() {
			defer wg.Done()
			<-start
			_, completeErr = repo.ActOnRecordNode(ctx, admin, project.ID, record.ID, "review", store.RecordNodeActionInput{
				Revision: node.ActionRevision, Attempt: node.Attempt, Action: "confirm",
			})
		}()
		close(start)
		wg.Wait()

		switch {
		case raiseErr == nil && completeErr == nil:
			t.Fatalf("round %d: both raise review issue and blocking node completion succeeded", round)
		case raiseErr == nil:
			requireDomainError(t, completeErr, http.StatusConflict, "review_issues_open")
			after, err := repo.RecordNodeFlow(ctx, admin, project.ID, record.ID)
			must(t, err)
			requireNodeState(t, after, "review", "active")
		case completeErr == nil:
			var problem *store.Error
			if !errors.As(raiseErr, &problem) || problem.Status != http.StatusConflict || problem.Code != "node_not_active" {
				t.Fatalf("round %d: late raise after node completion returned %v, want 409 node_not_active", round, raiseErr)
			}
			var openIssues int
			must(t, db.QueryRowContext(ctx, `SELECT count(*) FROM record_review_issues
				WHERE (tenant_id,project_id,source_record_id)=($1,$2,$3)`, admin.TenantID, project.ID, record.ID).Scan(&openIssues))
			if openIssues != 0 {
				t.Fatalf("round %d: rejected raise committed %d review issue rows", round, openIssues)
			}
		default:
			t.Fatalf("round %d: both concurrent operations failed: raise=%v complete=%v", round, raiseErr, completeErr)
		}
	}
}
