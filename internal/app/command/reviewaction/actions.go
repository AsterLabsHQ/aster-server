// Package reviewaction coordinates review actions that change more than one domain.
package reviewaction

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"

	"ones.local/backend/internal/contracts/reviewcontract"
	"ones.local/backend/internal/domain/review"
	platformdb "ones.local/backend/internal/platform/db"
)

type Service struct {
	*review.Service
	tx *platformdb.TxManager
}

func NewService(tx *platformdb.TxManager, domain *review.Service) *Service {
	return &Service{Service: domain, tx: tx}
}

// RaiseRecordReviewIssue creates the work item, binds its review gate, and
// publishes the events while holding the same locks as node completion.
func (s *Service) RaiseRecordReviewIssue(ctx context.Context, actor review.Actor, projectID, recordID, nodeID string,
	input review.RaiseRecordReviewIssueInput,
) (review.RaisedRecordReviewIssue, error) {
	command, err := s.PrepareRaiseReviewIssue(actor, projectID, recordID, nodeID, input)
	if err != nil {
		return review.RaisedRecordReviewIssue{}, err
	}
	ctx = s.EventContext(ctx)
	var result review.RaisedRecordReviewIssue
	raise := func(shared bool) error {
		return s.tx.ReadWrite(ctx, func(tx *sql.Tx) error {
			write, err := command.Begin(ctx, tx, shared)
			if err != nil {
				return err
			}
			issueID, err := write.Record.StageRecordAndLinks(ctx)
			if err != nil {
				return err
			}
			if err := write.BindGate(ctx, issueID); err != nil {
				return err
			}
			if err := write.Record.FinishAndEmitEvent(ctx); err != nil {
				return err
			}
			result, err = write.Result(ctx, issueID)
			return err
		})
	}
	err = raise(input.ElementRecordID == "")
	if errors.Is(err, reviewcontract.ErrReviewIssueNeedsExclusiveProject) {
		err = raise(false)
	}
	if err != nil {
		return review.RaisedRecordReviewIssue{}, err
	}
	return result, nil
}

// TrimRecordReviewElement detaches the planning binding and soft-deletes its
// work item before publishing the new source node state.
func (s *Service) TrimRecordReviewElement(ctx context.Context, actor review.Actor, projectID, recordID, nodeID string,
	input review.TrimRecordReviewElementInput,
) (json.RawMessage, error) {
	command, err := s.PrepareTrimReviewElement(actor, projectID, recordID, nodeID, input)
	if err != nil {
		return nil, err
	}
	ctx = s.EventContext(ctx)
	var result json.RawMessage
	err = s.tx.ReadWrite(ctx, func(tx *sql.Tx) error {
		write, err := command.Begin(ctx, tx)
		if err != nil {
			return err
		}
		if err := write.Deliverable.TrimBinding(ctx); err != nil {
			return err
		}
		if err := write.Deliverable.DeleteDeliverable(ctx); err != nil {
			return err
		}
		result, err = write.Finalize(ctx)
		return err
	})
	if err != nil {
		return nil, err
	}
	return result, nil
}
