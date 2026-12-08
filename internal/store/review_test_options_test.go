package store

import (
	"context"
	"encoding/json"

	"ones.local/backend/internal/testworld/reviewfixture"
)

// ReviewServiceForTest composes the extracted review domain alongside a Store test fixture
// and attaches the review domain writer onto repo so workflow migration and node gate
// checks run through domain/review inside the same transaction.
func ReviewServiceForTest(repo *Store) *reviewfixture.Service {
	if repo.reviewWriter.MoveReviewIssueGates == nil {
		repo.reviewWriter = reviewfixture.DomainWriter()
	}
	return reviewfixture.New(repo.db, WorkItemServiceForTest(repo).ReviewCollaborators())
}

// ReviewActorForTest converts a Store test Principal into a reviewfixture.Actor.
func ReviewActorForTest(principal Principal) reviewfixture.Actor {
	bearer, _ := principal.InstallationBearer()
	return reviewfixture.ActorFromCredentials(
		principal.TenantID, principal.MemberID, principal.AppID, principal.InstallationID, principal.RequestID, bearer,
	)
}

// ReviewTestHarness adapts Store test principals and RecordNodeFlow responses
// to the extracted reviewfixture.Service for existing store integration tests.
type ReviewTestHarness struct {
	Service *reviewfixture.Service
}

// ReviewForTest constructs a ReviewTestHarness backed by repo's database and collaborators.
func ReviewForTest(repo *Store) ReviewTestHarness {
	return ReviewTestHarness{Service: ReviewServiceForTest(repo)}
}

func (h ReviewTestHarness) TrimRecordReviewElement(ctx context.Context, actor Principal, projectID, recordID, nodeID string,
	input reviewfixture.TrimRecordReviewElementInput,
) (RecordNodeFlow, error) {
	raw, err := h.Service.TrimRecordReviewElement(ctx, ReviewActorForTest(actor), projectID, recordID, nodeID, input)
	if err != nil {
		return RecordNodeFlow{}, err
	}
	var flow RecordNodeFlow
	return flow, json.Unmarshal(raw, &flow)
}

func (h ReviewTestHarness) AddRecordReviewElement(ctx context.Context, actor Principal, projectID, recordID, nodeID string,
	input reviewfixture.AddRecordReviewElementInput,
) (RecordNodeFlow, error) {
	raw, err := h.Service.AddRecordReviewElement(ctx, ReviewActorForTest(actor), projectID, recordID, nodeID, input)
	if err != nil {
		return RecordNodeFlow{}, err
	}
	var flow RecordNodeFlow
	return flow, json.Unmarshal(raw, &flow)
}

func (h ReviewTestHarness) RaiseRecordReviewIssue(ctx context.Context, actor Principal, projectID, recordID, nodeID string,
	input reviewfixture.RaiseRecordReviewIssueInput,
) (reviewfixture.RaisedRecordReviewIssue, error) {
	return h.Service.RaiseRecordReviewIssue(ctx, ReviewActorForTest(actor), projectID, recordID, nodeID, input)
}

func (h ReviewTestHarness) RecordReviewIssues(ctx context.Context, actor Principal, projectID, recordID, nodeID string, attempt int,
	query RecordPageQuery,
) (reviewfixture.RecordReviewIssuePage, error) {
	return h.Service.RecordReviewIssues(ctx, ReviewActorForTest(actor), projectID, recordID, nodeID, attempt,
		reviewfixture.RecordReviewIssueQuery{Limit: query.Limit, Cursor: query.Cursor})
}
