package planschedule

import (
	"context"
	"database/sql"

	"ones.local/backend/internal/domain/planning"
	platformdb "ones.local/backend/internal/platform/db"
)

// Commands publishes plan changes and their companion history atomically.
type Commands struct {
	tx       *platformdb.TxManager
	planning *planning.Service
}

func New(tx *platformdb.TxManager, planning *planning.Service) *Commands {
	return &Commands{tx: tx, planning: planning}
}

func (c *Commands) PublishRecordPlanDraft(ctx context.Context, actor planning.Actor, projectID, recordID string,
	input planning.PublishRecordPlanDraftInput,
) (planning.RecordPlanDraftPublishResult, error) {
	if err := planning.ValidatePlanDraftPublication(actor, input); err != nil {
		return planning.RecordPlanDraftPublishResult{}, err
	}
	var result planning.RecordPlanDraftPublishResult
	err := c.tx.ReadWrite(ctx, func(tx *sql.Tx) error {
		ctx, draft, err := c.planning.LockPlanDraftPublication(ctx, tx, actor, projectID, recordID, input.Revision)
		if err != nil {
			return err
		}
		if err := draft.VerifyPreview(ctx, input.Direction, input.PreviewHash); err != nil {
			return err
		}
		if err := draft.Apply(ctx); err != nil {
			return err
		}
		published, err := draft.PublishDetails(ctx)
		if err != nil {
			return err
		}
		if input.CreateBaseline != nil {
			published.Baseline, err = draft.CreateBaseline(ctx, *input.CreateBaseline)
			if err != nil {
				return err
			}
		}
		result = published
		return draft.AppendEvent(ctx, result)
	})
	return result, err
}

func (c *Commands) ApplyCrossProjectPlanSchedule(ctx context.Context, actor planning.Actor,
	input planning.ApplyCrossProjectPlanScheduleInput,
) (planning.CrossProjectPlanScheduleApplyResult, error) {
	schedule, err := c.planning.PrepareCrossProjectSchedule(input)
	if err != nil {
		return planning.CrossProjectPlanScheduleApplyResult{}, err
	}
	var result planning.CrossProjectPlanScheduleApplyResult
	err = c.tx.ReadWrite(ctx, func(tx *sql.Tx) error {
		ctx, err := schedule.Lock(ctx, tx, actor)
		if err != nil {
			return err
		}
		if err := schedule.VerifyPreview(ctx, input.PreviewHash); err != nil {
			return err
		}
		result, err = schedule.Apply(ctx)
		if err != nil {
			return err
		}
		if result.ChangedCount > 0 {
			result.ApplicationID, err = schedule.SaveReceipt(ctx)
		}
		return err
	})
	return result, err
}
