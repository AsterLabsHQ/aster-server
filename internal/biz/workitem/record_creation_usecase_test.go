package workitem

import (
	"context"
	"errors"
	"slices"
	"testing"

	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
)

type replayRepo struct{ locks []bool }

func (r *replayRepo) WithinCreation(_ context.Context, shared bool, _ func(context.Context, Creation) (Record, string, error)) (Record, error) {
	r.locks = append(r.locks, shared)
	if shared {
		return Record{}, ErrRecordCreationNeedsExclusiveProject
	}
	return Record{ID: "replayed"}, nil
}

func TestCreationRetriesExclusiveScopeAndReusesReceipt(t *testing.T) {
	repo := &replayRepo{}
	got, err := (CreationUsecase{}).Create(t.Context(), repo)
	if err != nil || got.ID != "replayed" || !slices.Equal(repo.locks, []bool{true, false}) {
		t.Fatalf("locks %v, record %q, err %v", repo.locks, got.ID, err)
	}
}

type creationStub struct {
	held  bool
	seeds []string
}

func (*creationStub) Stage(context.Context) (Record, error) { return Record{ID: "root"}, nil }
func (*creationStub) SelectTaskTemplate(context.Context, Record) (workitemmodel.SelectedTaskTemplate, error) {
	return workitemmodel.SelectedTaskTemplate{Template: "template", HoldsInitialNode: true}, nil
}
func (s *creationStub) Finish(_ context.Context, hold bool) error { s.held = hold; return nil }
func (*creationStub) ApplyTaskTemplate(context.Context, Record, workitemmodel.SelectedTaskTemplate) (*workitemmodel.CreatedTaskTemplateApplication, string, error) {
	return &workitemmodel.CreatedTaskTemplateApplication{TemplateID: "template", TaskIDs: []string{"child"}}, "selector", nil
}
func (*creationStub) ApplyDateRules(_ context.Context, r Record) (Record, error) { return r, nil }
func (s *creationStub) ReconcileAutomaticNodes(_ context.Context, seeds []string) (bool, error) {
	s.seeds = seeds
	return true, nil
}
func (*creationStub) Reload(_ context.Context, id string) (Record, error) {
	return Record{ID: id, Title: "updated"}, nil
}

func TestCreationPreservesTemplateAcrossReconciliation(t *testing.T) {
	write := &creationStub{}
	record, selector, err := (CreationUsecase{}).Execute(t.Context(), write)
	if err != nil || !write.held || !slices.Equal(write.seeds, []string{"root", "child"}) || selector != "selector" || record.Title != "updated" || record.TaskTemplateApplication == nil || record.TaskTemplateApplication.TemplateID != "template" {
		t.Fatalf("write %+v, record %+v, selector %q, err %v", write, record, selector, err)
	}
}

func TestNodeBatchPreflightsAllAttachmentClaimsBeforeApplying(t *testing.T) {
	conflict := errors.New("already claimed")
	applied := 0
	apply := func() error { applied++; return nil }
	steps := []NodeIntentStep{
		{Preview: func(claims map[string]string) error { claims["file"] = "first"; return nil }, Apply: apply},
		{Preview: func(claims map[string]string) error {
			if claims["file"] == "first" {
				return conflict
			}
			return nil
		}, Apply: apply},
	}
	if err := ExecuteNodeBatch(steps); !errors.Is(err, conflict) || applied != 0 {
		t.Fatalf("applied %d, err %v", applied, err)
	}
}
