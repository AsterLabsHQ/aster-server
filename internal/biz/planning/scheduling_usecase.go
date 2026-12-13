package planning

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
)

func ValidatePlanDraftPublication(actor Actor, input PublishRecordPlanDraftInput) error {
	if !input.Valid() || !ValidSchedulePreviewHash(input.PreviewHash) {
		return InvalidRecordPlanDraft()
	}
	return ValidateRecordPlanDraftWriter(actor, input.Revision)
}

func ValidSchedulePreviewHash(hash string) bool {
	decoded, err := hex.DecodeString(hash)
	return err == nil && len(decoded) == sha256.Size && hex.EncodeToString(decoded) == hash
}

// DraftPublication exposes the steps available while a draft is locked.
type DraftPublication interface {
	VerifyPreview(ctx context.Context, direction, hash string) error
	Apply(context.Context) error
	PublishDetails(context.Context) (RecordPlanDraftPublishResult, error)
	CreateBaseline(context.Context, CreateRecordPlanBaselineInput) (*RecordPlanBaselineSummary, error)
	AppendEvent(context.Context, RecordPlanDraftPublishResult) error
}

// ScheduleApplication holds the locked projects and the proposed plan.
type ScheduleApplication interface {
	VerifyPreview(context.Context, string) error
	Apply(context.Context) (CrossProjectPlanScheduleApplyResult, error)
	SaveReceipt(context.Context) (string, error)
}

// SchedulingRepo commits only if the callback succeeds. The callback must
// use the supplied context, which carries the authority for the locked scope.
type SchedulingRepo interface {
	WithDraftPublication(context.Context, Actor, string, string, RecordPlanDraftRevision, func(context.Context, DraftPublication) error) error
	WithCrossProjectSchedule(context.Context, Actor, ApplyCrossProjectPlanScheduleInput, func(context.Context, ScheduleApplication) error) error
}

// Usecase coordinates scheduling and the other planning operations.
type Usecase struct {
	RepositoryOperations
	scheduling SchedulingRepo
}

func NewUsecase(repo Repo) *Usecase {
	return &Usecase{RepositoryOperations: repo, scheduling: repo}
}

var _ Operations = (*Usecase)(nil)

// PublishRecordPlanDraft applies only a verified preview. Details, the optional
// baseline and the publication event must commit with the plan.
func (uc *Usecase) PublishRecordPlanDraft(ctx context.Context, actor Actor, projectID, recordID string, input PublishRecordPlanDraftInput) (RecordPlanDraftPublishResult, error) {
	if err := ValidatePlanDraftPublication(actor, input); err != nil {
		return RecordPlanDraftPublishResult{}, err
	}
	var result RecordPlanDraftPublishResult
	err := uc.scheduling.WithDraftPublication(ctx, actor, projectID, recordID, input.Revision, func(ctx context.Context, draft DraftPublication) error {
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
		return draft.AppendEvent(ctx, published)
	})
	return result, err
}

// ApplyCrossProjectPlanSchedule records an undo receipt only when the schedule changed.
func (uc *Usecase) ApplyCrossProjectPlanSchedule(ctx context.Context, actor Actor, input ApplyCrossProjectPlanScheduleInput) (CrossProjectPlanScheduleApplyResult, error) {
	var result CrossProjectPlanScheduleApplyResult
	err := uc.scheduling.WithCrossProjectSchedule(ctx, actor, input, func(ctx context.Context, schedule ScheduleApplication) error {
		if err := schedule.VerifyPreview(ctx, input.PreviewHash); err != nil {
			return err
		}
		var err error
		result, err = schedule.Apply(ctx)
		if err == nil && result.ChangedCount > 0 {
			result.ApplicationID, err = schedule.SaveReceipt(ctx)
		}
		return err
	})
	return result, err
}
