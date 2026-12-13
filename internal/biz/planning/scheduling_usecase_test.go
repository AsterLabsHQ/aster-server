package planning

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
)

type schedulingStub struct {
	RepositoryOperations
	draft    *draftStub
	schedule *scheduleStub
}

func (s schedulingStub) WithDraftPublication(ctx context.Context, _ Actor, _, _ string, _ RecordPlanDraftRevision, run func(context.Context, DraftPublication) error) error {
	return run(ctx, s.draft)
}
func (s schedulingStub) WithCrossProjectSchedule(ctx context.Context, _ Actor, _ ApplyCrossProjectPlanScheduleInput, run func(context.Context, ScheduleApplication) error) error {
	return run(ctx, s.schedule)
}

type draftStub struct {
	calls      []string
	previewErr error
	baseline   *RecordPlanBaselineSummary
	event      RecordPlanDraftPublishResult
}

func (d *draftStub) VerifyPreview(_ context.Context, direction, hash string) error {
	d.calls = append(d.calls, "preview:"+direction+":"+hash)
	return d.previewErr
}
func (d *draftStub) Apply(context.Context) error { d.calls = append(d.calls, "apply"); return nil }
func (d *draftStub) PublishDetails(context.Context) (RecordPlanDraftPublishResult, error) {
	d.calls = append(d.calls, "publish")
	return RecordPlanDraftPublishResult{Revision: "published"}, nil
}
func (d *draftStub) CreateBaseline(context.Context, CreateRecordPlanBaselineInput) (*RecordPlanBaselineSummary, error) {
	d.calls = append(d.calls, "baseline")
	return d.baseline, nil
}
func (d *draftStub) AppendEvent(_ context.Context, result RecordPlanDraftPublishResult) error {
	d.calls = append(d.calls, "event")
	d.event = result
	return nil
}

func TestDraftPublicationVerifiesPreviewBeforeWriting(t *testing.T) {
	subject, err := authz.NewMemberSubject("tenant", "member")
	if err != nil {
		t.Fatal(err)
	}
	actor := Actor{Subject: subject}
	input := PublishRecordPlanDraftInput{
		PreviewRecordPlanDraftInput: PreviewRecordPlanDraftInput{Revision: RecordPlanDraftRevision(strings.Repeat("a", 64)), Direction: "forward"},
		PreviewHash:                 strings.Repeat("b", 64), CreateBaseline: &CreateRecordPlanBaselineInput{},
	}
	stale := errors.New("stale preview")
	draft := &draftStub{previewErr: stale, baseline: &RecordPlanBaselineSummary{}}
	uc := NewUsecase(schedulingStub{draft: draft})
	preview := "preview:forward:" + input.PreviewHash
	if _, err := uc.PublishRecordPlanDraft(t.Context(), actor, "p", "r", input); !errors.Is(err, stale) || !slices.Equal(draft.calls, []string{preview}) {
		t.Fatalf("stale draft: steps %v, error %v", draft.calls, err)
	}
	draft.previewErr = nil
	draft.calls = nil
	result, err := uc.PublishRecordPlanDraft(t.Context(), actor, "p", "r", input)
	if err != nil || !slices.Equal(draft.calls, []string{preview, "apply", "publish", "baseline", "event"}) || result.Baseline != draft.baseline || draft.event.Baseline != result.Baseline || draft.event.Revision != "published" {
		t.Fatalf("published draft: steps %v, result %+v, event %+v, error %v", draft.calls, result, draft.event, err)
	}
}

type scheduleStub struct {
	changed  int
	receipts int
}

func (*scheduleStub) VerifyPreview(context.Context, string) error { return nil }
func (s *scheduleStub) Apply(context.Context) (CrossProjectPlanScheduleApplyResult, error) {
	return CrossProjectPlanScheduleApplyResult{ChangedCount: s.changed}, nil
}
func (s *scheduleStub) SaveReceipt(context.Context) (string, error) {
	s.receipts++
	return "receipt", nil
}

func TestScheduleReceiptRequiresAChange(t *testing.T) {
	for _, tc := range []struct {
		changed, receipts int
		id                string
	}{{0, 0, ""}, {3, 1, "receipt"}} {
		schedule := &scheduleStub{changed: tc.changed}
		uc := NewUsecase(schedulingStub{schedule: schedule})
		got, err := uc.ApplyCrossProjectPlanSchedule(t.Context(), Actor{}, ApplyCrossProjectPlanScheduleInput{})
		if err != nil || schedule.receipts != tc.receipts || got.ApplicationID != tc.id {
			t.Fatalf("changes %d: receipts %d, application %q, error %v", tc.changed, schedule.receipts, got.ApplicationID, err)
		}
	}
}
