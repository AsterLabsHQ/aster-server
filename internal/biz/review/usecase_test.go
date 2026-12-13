package review

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"testing"

	reviewmodel "github.com/AsterLabsHQ/aster-server/internal/biz/review/model"
)

type reviewStub struct {
	Reviews
	shared []bool
	calls  []string
	fail   error
}

func (s *reviewStub) PrepareIssue(Actor, string, string, string, RaiseRecordReviewIssueInput) (IssueCommand, error) {
	return s, nil
}
func (s *reviewStub) PrepareTrim(Actor, string, string, string, TrimRecordReviewElementInput) (TrimCommand, error) {
	return s, nil
}
func (s *reviewStub) WithIssue(ctx context.Context, shared bool, run func(context.Context, IssueWrite) error) error {
	s.shared = append(s.shared, shared)
	if shared {
		return reviewmodel.ErrReviewIssueNeedsExclusiveProject
	}
	return run(ctx, s)
}
func (s *reviewStub) WithTrim(ctx context.Context, run func(context.Context, TrimWrite) error) error {
	return run(ctx, s)
}
func (s *reviewStub) StageRecordAndLinks(context.Context) (string, error) {
	s.calls = append(s.calls, "stage")
	return "new", nil
}
func (s *reviewStub) BindGate(_ context.Context, id string) error {
	s.calls = append(s.calls, "gate:"+id)
	return s.fail
}
func (s *reviewStub) FinishAndEmitEvent(context.Context) error {
	s.calls = append(s.calls, "event")
	return nil
}
func (s *reviewStub) Result(_ context.Context, id string) (RaisedRecordReviewIssue, error) {
	s.calls = append(s.calls, "result:"+id)
	return RaisedRecordReviewIssue{}, nil
}
func (s *reviewStub) TrimBinding(context.Context) error {
	s.calls = append(s.calls, "trim")
	return nil
}
func (s *reviewStub) DeleteDeliverable(context.Context) error {
	s.calls = append(s.calls, "delete")
	return s.fail
}
func (s *reviewStub) Finalize(context.Context) (json.RawMessage, error) {
	s.calls = append(s.calls, "finalize")
	return nil, nil
}

func TestIssueEmissionDependsOnGate(t *testing.T) {
	repo := &reviewStub{fail: errors.New("cannot bind")}
	uc := NewUsecase(repo)
	_, err := uc.RaiseRecordReviewIssue(t.Context(), Actor{}, "p", "r", "n", RaiseRecordReviewIssueInput{})
	if !errors.Is(err, repo.fail) || !slices.Equal(repo.shared, []bool{true, false}) || !slices.Equal(repo.calls, []string{"stage", "gate:new"}) {
		t.Fatalf("failed gate: locks %v, steps %v, err %v", repo.shared, repo.calls, err)
	}
	repo.shared, repo.calls, repo.fail = nil, nil, nil
	_, err = uc.RaiseRecordReviewIssue(t.Context(), Actor{}, "p", "r", "n", RaiseRecordReviewIssueInput{ElementRecordID: "element"})
	if err != nil || !slices.Equal(repo.shared, []bool{false}) || !slices.Equal(repo.calls, []string{"stage", "gate:new", "event", "result:new"}) {
		t.Fatalf("attached issue: locks %v, steps %v, err %v", repo.shared, repo.calls, err)
	}
}

func TestTrimStopsBeforeFinalizingFailedDelete(t *testing.T) {
	repo := &reviewStub{fail: errors.New("cannot delete")}
	_, err := NewUsecase(repo).TrimRecordReviewElement(t.Context(), Actor{}, "p", "r", "n", TrimRecordReviewElementInput{})
	if !errors.Is(err, repo.fail) || !slices.Equal(repo.calls, []string{"trim", "delete"}) {
		t.Fatalf("steps %v, error %v", repo.calls, err)
	}
}
