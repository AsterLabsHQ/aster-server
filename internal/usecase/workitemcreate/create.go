package workitemcreate

import (
	"context"
	"database/sql"
	"errors"

	"ones.local/backend/internal/domain/workitem"
	platformdb "ones.local/backend/internal/platform/db"
)

// Commands coordinates work-item creation for HTTP and existing import transactions.
type Commands struct {
	tx *platformdb.TxManager
}

func New(tx *platformdb.TxManager) *Commands {
	return &Commands{tx: tx}
}

// Create opens a transaction and locks the full request scope before reading
// the idempotency receipt or staging any work.
func (c *Commands) Create(ctx context.Context, request *workitem.RecordCreationRequest) (workitem.Record, error) {
	result, err := c.create(ctx, request, true)
	if errors.Is(err, workitem.ErrRecordCreationNeedsExclusiveProject) {
		return c.create(ctx, request, false)
	}
	return result, err
}

func (c *Commands) create(ctx context.Context, request *workitem.RecordCreationRequest, allowShared bool) (workitem.Record, error) {
	var result workitem.Record
	err := c.tx.ReadWrite(ctx, func(tx *sql.Tx) error {
		locked, err := request.LockScope(ctx, tx, allowShared)
		if err != nil {
			return err
		}
		creation, replay, err := request.Authorize(ctx, locked)
		if err != nil {
			return err
		}
		if replay != nil {
			result = *replay
			return nil
		}
		record, selectorFieldID, err := c.Execute(ctx, creation)
		if err != nil {
			return err
		}
		result, err = request.Complete(ctx, creation, record, selectorFieldID)
		return err
	})
	if err != nil {
		return workitem.Record{}, err
	}
	return result, nil
}

// Execute creates a work item and applies its related planning changes in the
// transaction held by the caller. Import supplies its existing row savepoint.
func (*Commands) Execute(ctx context.Context, creation *workitem.RecordCreation) (workitem.Record, string, error) {
	record, err := creation.Stage(ctx)
	if err != nil {
		return workitem.Record{}, "", err
	}
	selected, err := creation.SelectTaskTemplate(ctx, record)
	if err != nil {
		return workitem.Record{}, "", err
	}
	if err := creation.Finish(ctx, selected.Template != nil && selected.HoldsInitialNode); err != nil {
		return workitem.Record{}, "", err
	}
	var selectorFieldID string
	if selected.Template != nil {
		record.TaskTemplateApplication, selectorFieldID, err = creation.ApplyTaskTemplate(ctx, record, selected)
		if err != nil {
			return workitem.Record{}, "", err
		}
	}
	record, err = creation.ApplyDateRules(ctx, record)
	if err != nil {
		return workitem.Record{}, "", err
	}
	seeds := []string{record.ID}
	if record.TaskTemplateApplication != nil {
		seeds = append(seeds, record.TaskTemplateApplication.TaskIDs...)
	}
	changed, err := creation.ReconcileAutomaticNodes(ctx, seeds)
	if err != nil {
		return workitem.Record{}, "", err
	}
	if changed {
		application := record.TaskTemplateApplication
		record, err = creation.Reload(ctx, record.ID)
		if err != nil {
			return workitem.Record{}, "", err
		}
		record.TaskTemplateApplication = application
	}
	if err := creation.AddFirstVersion(ctx, &record); err != nil {
		return workitem.Record{}, "", err
	}
	return record, selectorFieldID, nil
}
