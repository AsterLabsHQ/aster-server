// Package nodecomplete runs member node commands under the original member
// authority and coordinates the group preflight and writes in one transaction.
package nodecomplete

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"ones.local/backend/internal/domain/workitem"
	platformdb "ones.local/backend/internal/platform/db"
	"ones.local/backend/internal/platform/jobs"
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
	store := jobs.NewStore(s.tx.DB(), jobs.Policy{RetryBase: 2 * time.Second, RetryLimit: 2 * time.Minute})
	for _, candidate := range candidates {
		lease, err := store.Claim(ctx, candidate.BackgroundJobKey())
		if err != nil {
			return false, err
		}
		if lease == nil {
			continue
		}
		processed, err := s.runClaimedNodeIntent(ctx, store, lease, candidate)
		if processed || err != nil {
			return processed, err
		}
	}
	return false, nil
}

func (s *Service) runClaimedNodeIntent(ctx context.Context, store *jobs.Store, lease *jobs.Lease, candidate workitem.NodeIntentCandidate) (bool, error) {
	ctx, stop := store.KeepAlive(ctx, lease)
	defer func() {
		stop()
		_ = store.Release(ctx, lease)
	}()
	var processed bool
	var runErr error
	apply := func(shared bool) error {
		return s.tx.ReadWrite(ctx, func(tx *sql.Tx) error {
			var applyErr error
			processed, runErr, applyErr = s.workItems.ApplyNodeIntentTx(ctx, tx, candidate, shared, executeBatch)
			if applyErr != nil || !processed {
				return applyErr
			}
			if runErr != nil {
				_, err := store.FailTx(ctx, tx, lease, "node_intent_technical_failure")
				return err
			}
			return store.Complete(ctx, tx, lease)
		})
	}
	err := apply(true)
	if errors.Is(err, workitem.ErrNodeIntentNeedsExclusiveProject) {
		err = apply(false)
	}
	if errors.Is(err, workitem.ErrNodeIntentScopeBusy) || errors.Is(err, jobs.ErrLeaseLost) {
		return false, nil
	}
	if err != nil {
		settle, cancel := jobs.SettlementContext(ctx)
		defer cancel()
		settleErr := s.tx.ReadWrite(settle, func(tx *sql.Tx) error {
			return s.workItems.SettleNodeIntentFailureTx(settle, tx, candidate, store, lease)
		})
		if errors.Is(settleErr, jobs.ErrLeaseLost) {
			return false, nil
		}
		return true, fmt.Errorf("node intent technical failure: %w", errors.Join(runErr, err, settleErr))
	}
	if runErr != nil {
		return true, fmt.Errorf("node intent technical failure: %w", runErr)
	}
	return processed, nil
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
