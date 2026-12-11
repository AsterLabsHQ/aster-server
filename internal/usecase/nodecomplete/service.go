// Package nodecomplete runs member node commands under the original member
// authority and coordinates the group preflight and writes in one transaction.
package nodecomplete

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"ones.local/backend/internal/domain/workitem"
	platformdb "ones.local/backend/internal/platform/db"
)

type Service struct {
	tx        *platformdb.TxManager
	workItems *workitem.Service
}

func New(tx *platformdb.TxManager, workItems *workitem.Service) *Service {
	return &Service{tx: tx, workItems: workItems}
}

func (s *Service) RunNextRecordNodeIntent(ctx context.Context) (bool, error) {
	candidates, err := s.workItems.DueNodeIntentCandidates(ctx)
	if err != nil {
		return false, err
	}
	for _, candidate := range candidates {
		var processed bool
		var runErr error
		apply := func(shared bool) error {
			return s.tx.ReadWrite(ctx, func(tx *sql.Tx) error {
				var txErr error
				processed, runErr, txErr = s.workItems.ApplyNodeIntentTx(ctx, tx, candidate, shared, executeBatch)
				return txErr
			})
		}
		err := apply(true)
		if errors.Is(err, workitem.ErrNodeIntentNeedsExclusiveProject) {
			err = apply(false)
		}
		if errors.Is(err, workitem.ErrNodeIntentScopeBusy) {
			continue
		}
		if err != nil {
			if processed {
				return false, errors.Join(runErr, err)
			}
			return false, err
		}
		if runErr != nil {
			return true, fmt.Errorf("node intent technical failure: %w", runErr)
		}
		if processed {
			return true, nil
		}
	}
	return false, nil
}

func executeBatch(steps []workitem.NodeIntentStep) error {
	attachments := make(map[string]string)
	for _, step := range steps {
		if err := step.Preview(attachments); err != nil {
			return err
		}
	}
	for _, step := range steps {
		if err := step.Apply(); err != nil {
			return err
		}
	}
	return nil
}
