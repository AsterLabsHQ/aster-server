package review

import (
	"context"
	"encoding/json"
	"errors"

	reviewmodel "github.com/AsterLabsHQ/aster-server/internal/biz/review/model"
)

// Usecase coordinates review actions that also change work items and planning.
type Usecase struct {
	Reviews
	repo Repo
}

func NewUsecase(repo Repo) *Usecase { return &Usecase{Reviews: repo, repo: repo} }

var _ Operations = (*Usecase)(nil)

// RaiseRecordReviewIssue creates the work item, binds its review gate, and
// publishes the events while holding the same locks as node completion.
func (uc *Usecase) RaiseRecordReviewIssue(ctx context.Context, actor Actor, projectID, recordID, nodeID string,
	input RaiseRecordReviewIssueInput,
) (RaisedRecordReviewIssue, error) {
	command, err := uc.repo.PrepareIssue(actor, projectID, recordID, nodeID, input)
	if err != nil {
		return RaisedRecordReviewIssue{}, err
	}
	var result RaisedRecordReviewIssue
	raise := func(shared bool) error {
		return command.WithIssue(ctx, shared, func(ctx context.Context, write IssueWrite) error {
			issueID, err := write.StageRecordAndLinks(ctx)
			if err != nil {
				return err
			}
			if err := write.BindGate(ctx, issueID); err != nil {
				return err
			}
			if err := write.FinishAndEmitEvent(ctx); err != nil {
				return err
			}
			result, err = write.Result(ctx, issueID)
			return err
		})
	}
	err = raise(input.ElementRecordID == "")
	if errors.Is(err, reviewmodel.ErrReviewIssueNeedsExclusiveProject) {
		err = raise(false)
	}
	if err != nil {
		return RaisedRecordReviewIssue{}, err
	}
	return result, nil
}

// TrimRecordReviewElement detaches the planning binding and soft-deletes its
// work item before publishing the new source node state.
func (uc *Usecase) TrimRecordReviewElement(ctx context.Context, actor Actor, projectID, recordID, nodeID string,
	input TrimRecordReviewElementInput,
) (json.RawMessage, error) {
	command, err := uc.repo.PrepareTrim(actor, projectID, recordID, nodeID, input)
	if err != nil {
		return nil, err
	}
	var result json.RawMessage
	err = command.WithTrim(ctx, func(ctx context.Context, write TrimWrite) error {
		if err := write.TrimBinding(ctx); err != nil {
			return err
		}
		if err := write.DeleteDeliverable(ctx); err != nil {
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
