package workitem

import (
	"context"
	"errors"

	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
)

// ErrRecordCreationNeedsExclusiveProject asks the use case to restart before
// making any writes. Upgrading a project SHARE lock can deadlock two creators.
var ErrRecordCreationNeedsExclusiveProject = errors.New("record creation needs the exclusive project lock")

// Creation is a single authorized work item write. Its implementation owns
// the transaction or the row savepoint used by an import.
type Creation interface {
	Stage(context.Context) (Record, error)
	SelectTaskTemplate(context.Context, Record) (workitemmodel.SelectedTaskTemplate, error)
	Finish(ctx context.Context, holdInitialNode bool) error
	ApplyTaskTemplate(context.Context, Record, workitemmodel.SelectedTaskTemplate) (*workitemmodel.CreatedTaskTemplateApplication, string, error)
	ApplyDateRules(context.Context, Record) (Record, error)
	ReconcileAutomaticNodes(context.Context, []string) (bool, error)
	Reload(context.Context, string) (Record, error)
}

// CreationRepo locks the request and rechecks access before returning a replay
// or executing the creation steps. It persists the result and the receipt together.
type CreationRepo interface {
	WithinCreation(ctx context.Context, allowShared bool, run func(context.Context, Creation) (Record, string, error)) (Record, error)
}

// CreationUsecase applies the same creation rules to interactive and imported work items.
type CreationUsecase struct{}

// NewCreationUsecase provides the same creation policy to all write adapters.
func NewCreationUsecase() *CreationUsecase { return &CreationUsecase{} }

func (uc CreationUsecase) Create(ctx context.Context, repo CreationRepo) (Record, error) {
	result, err := repo.WithinCreation(ctx, true, uc.Execute)
	if errors.Is(err, ErrRecordCreationNeedsExclusiveProject) {
		return repo.WithinCreation(ctx, false, uc.Execute)
	}
	return result, err
}

// Execute creates a work item and applies its related planning changes in the
// transaction held by the caller. Import supplies its existing row savepoint.
func (CreationUsecase) Execute(ctx context.Context, creation Creation) (Record, string, error) {
	record, err := creation.Stage(ctx)
	if err != nil {
		return Record{}, "", err
	}
	selected, err := creation.SelectTaskTemplate(ctx, record)
	if err != nil {
		return Record{}, "", err
	}
	if err := creation.Finish(ctx, selected.Template != nil && selected.HoldsInitialNode); err != nil {
		return Record{}, "", err
	}
	var selectorFieldID string
	if selected.Template != nil {
		record.TaskTemplateApplication, selectorFieldID, err = creation.ApplyTaskTemplate(ctx, record, selected)
		if err != nil {
			return Record{}, "", err
		}
	}
	record, err = creation.ApplyDateRules(ctx, record)
	if err != nil {
		return Record{}, "", err
	}
	seeds := []string{record.ID}
	if record.TaskTemplateApplication != nil {
		seeds = append(seeds, record.TaskTemplateApplication.TaskIDs...)
	}
	changed, err := creation.ReconcileAutomaticNodes(ctx, seeds)
	if err != nil {
		return Record{}, "", err
	}
	if changed {
		application := record.TaskTemplateApplication
		record, err = creation.Reload(ctx, record.ID)
		if err != nil {
			return Record{}, "", err
		}
		record.TaskTemplateApplication = application
	}
	return record, selectorFieldID, nil
}
