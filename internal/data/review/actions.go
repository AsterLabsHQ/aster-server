package review

import (
	"context"
	"database/sql"

	reviewbiz "github.com/AsterLabsHQ/aster-server/internal/biz/review"
)

var _ reviewbiz.Repo = (*Service)(nil)

func (s *Service) PrepareIssue(actor reviewbiz.Actor, projectID, recordID, nodeID string, input reviewbiz.RaiseRecordReviewIssueInput) (reviewbiz.IssueCommand, error) {
	return s.PrepareRaiseReviewIssue(actor, projectID, recordID, nodeID, input)
}

func (c ReviewIssueCommand) WithIssue(ctx context.Context, shared bool, run func(context.Context, reviewbiz.IssueWrite) error) error {
	ctx = c.service.EventContext(ctx)
	return c.service.tx.ReadWrite(ctx, func(tx *sql.Tx) error {
		write, err := c.Begin(ctx, tx, shared)
		if err != nil {
			return err
		}
		return run(ctx, &write)
	})
}

func (w *ReviewIssueWrite) StageRecordAndLinks(ctx context.Context) (string, error) {
	return w.Record.StageRecordAndLinks(ctx)
}
func (w *ReviewIssueWrite) FinishAndEmitEvent(ctx context.Context) error {
	return w.Record.FinishAndEmitEvent(ctx, w.binding)
}

func (s *Service) PrepareTrim(actor reviewbiz.Actor, projectID, recordID, nodeID string, input reviewbiz.TrimRecordReviewElementInput) (reviewbiz.TrimCommand, error) {
	return s.PrepareTrimReviewElement(actor, projectID, recordID, nodeID, input)
}

func (c ReviewElementTrimCommand) WithTrim(ctx context.Context, run func(context.Context, reviewbiz.TrimWrite) error) error {
	ctx = c.service.EventContext(ctx)
	return c.service.tx.ReadWrite(ctx, func(tx *sql.Tx) error {
		write, err := c.Begin(ctx, tx)
		if err != nil {
			return err
		}
		return run(ctx, write)
	})
}

func (w ReviewElementTrimWrite) TrimBinding(ctx context.Context) error {
	return w.Deliverable.TrimBinding(ctx)
}
func (w ReviewElementTrimWrite) DeleteDeliverable(ctx context.Context) error {
	return w.Deliverable.DeleteDeliverable(ctx)
}
