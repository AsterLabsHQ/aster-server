package server_test

import (
	"errors"
	"net/http"
	"sync"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configengine"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	reviewmodel "github.com/AsterLabsHQ/aster-server/internal/biz/review/model"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

// TestRaiseReviewIssueVersusNodeCompletionConcurrencyOnPostgres exercises Golden Chain 2:
// racing issue creation and synchronous completion cannot both succeed.
func TestRaiseReviewIssueVersusNodeCompletionConcurrencyOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	repo := projectfixture.New(db)
	reviews := repo.Reviews
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	project, err := createAPITestProjectInOwnSpace(t, repo, admin, configmodel.CreateProjectInput{Name: "Review issue completion race"})
	must(t, err)

	_, err = publishAPITestDefinition(ctx, repo.Definition, definitionActorForAPITest(t, admin), project.ID, reviewIssueGateConcurrencyDefinition())
	must(t, err)

	for round := 0; round < 6; round++ {
		record, err := createAPITestRecord(t, repo.WorkItems, ctx, admin, project.ID, workitemmodel.CreateWorkItemInput{
			TypeID: "manual", Title: "Concurrent review target", RoleAssignments: map[string][]string{"owner": {admin.MemberID}},
		}, "")
		must(t, err)
		flow, err := repo.Nodes.RecordNodeFlow(ctx, workItemActorForAPITest(t, admin), project.ID, record.ID)
		must(t, err)
		node := requireNodeState(t, flow, "review", "active")

		start := make(chan struct{})
		var wg sync.WaitGroup
		var raiseErr, completeErr error
		wg.Add(2)
		go func() {
			defer wg.Done()
			<-start
			_, raiseErr = reviews.RaiseRecordReviewIssue(ctx, reviewTestActor(t, admin), project.ID, record.ID, "review", reviewmodel.RaiseRecordReviewIssueInput{
				Revision: node.RaiseReviewIssueRevision, Attempt: node.Attempt, Title: "Blocking finding",
			})
		}()
		go func() {
			defer wg.Done()
			<-start
			_, completeErr = repo.Nodes.ActOnRecordNode(ctx, workItemActorForAPITest(t, admin), project.ID, record.ID, "review", workitemmodel.RecordNodeActionInput{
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
			after, err := repo.Nodes.RecordNodeFlow(ctx, workItemActorForAPITest(t, admin), project.ID, record.ID)
			must(t, err)
			requireNodeState(t, after, "review", "active")
		case completeErr == nil:
			var problem *errs.Error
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

func reviewIssueGateConcurrencyDefinition() configmodel.ProjectDefinition {
	statuses := []configmodel.WorkflowStatus{
		{ID: "ready", Name: "Ready", Category: "todo"},
		{ID: "working", Name: "Working", Category: "in_progress"},
		{ID: "resolved", Name: "Resolved", Category: "done"},
	}
	return configmodel.ProjectDefinition{
		Types: []configmodel.ProjectWorkItemType{
			{ID: "manual", Key: "manual", Name: "Manual review", WorkflowIDs: []string{"manual-flow"}, DefaultWorkflowID: "manual-flow", RoleIDs: []string{"owner"}},
			{ID: "issue", Key: "issue", Name: "Review issue", WorkflowIDs: []string{"issue-flow"}, DefaultWorkflowID: "issue-flow"},
		},
		Roles:     []configmodel.ProjectRoleDefinition{{ID: "owner", Key: "owner", Name: "Reviewer"}},
		Relations: []configmodel.Relation{{ID: "manual-issues", Name: "Manual issues", ReverseName: "Manual review", SourceTypeID: "manual", TargetTypeID: "issue"}},
		Workflows: []configmodel.ProjectWorkflow{
			{
				ID: "manual-flow", Key: "manual-flow", Name: "Manual workflow", InitialStatusID: "ready", Statuses: statuses,
				NodeFlow: &configmodel.ProjectNodeFlow{
					StartNodeID: "review", InProgressStatusID: "working", CompletedStatusID: "resolved",
					Nodes: []configmodel.ProjectWorkflowNode{{
						ID: "review", Name: "Review", Completion: "any", RoleIDs: []string{"owner"},
						Issues: &configmodel.ProjectNodeReviewIssues{TypeID: "issue", RelationID: "manual-issues", BlockCompletion: configengine.ReviewIssuesBlockOpen},
					}},
				},
			},
			{
				ID: "issue-flow", Key: "issue-flow", Name: "Issue workflow", InitialStatusID: "ready",
				Statuses:    []configmodel.WorkflowStatus{statuses[0], statuses[2]},
				Transitions: []configmodel.ProjectWorkflowTransition{{From: "ready", To: "resolved"}},
			},
		},
	}
}
