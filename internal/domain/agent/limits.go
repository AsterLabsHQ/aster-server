package agent

import (
	"context"
	"database/sql"
	"errors"
	"math"

	"ones.local/backend/internal/kernel/authz"
	"ones.local/backend/internal/platform/errs"
)

const defaultMaxSeconds = 86400

type Limits struct {
	Revision    int64 `json:"revision"`
	MaxParallel int   `json:"maxParallel"`
	MaxSeconds  int   `json:"maxSeconds"`
}

type LimitsInput struct {
	ExpectedRevision int64 `json:"expectedRevision"`
	MaxParallel      int   `json:"maxParallel"`
	MaxSeconds       int   `json:"maxSeconds"`
}

// Limits reports revision zero until explicitly configured or the first
// agent is published. A read must not provision a tenant.
func (s *Service) Limits(ctx context.Context, subject authz.Subject) (Limits, error) {
	var limits Limits
	err := s.read(ctx, subject, func(tx *sql.Tx) error {
		err := tx.QueryRowContext(ctx, `SELECT revision,max_parallel,max_seconds
			FROM agent_limits WHERE tenant_id=$1`, subject.TenantID()).Scan(&limits.Revision, &limits.MaxParallel, &limits.MaxSeconds)
		if errors.Is(err, sql.ErrNoRows) {
			limits = Limits{MaxParallel: 4, MaxSeconds: defaultMaxSeconds}
			return nil
		}
		return err
	})
	return limits, err
}

func (s *Service) SetLimits(ctx context.Context, cmd Command, input LimitsInput) (Result, error) {
	if input.ExpectedRevision < 0 || input.MaxParallel < 1 || input.MaxParallel > math.MaxInt32 || input.MaxSeconds < 1 || input.MaxSeconds > math.MaxInt32 {
		return Result{}, errs.Invalid("invalid_agent_limits", "请提供有效版本和正整数并发数、执行时限")
	}
	tenantID := cmd.Subject.TenantID()
	result, _, err := s.write(ctx, cmd, "agent_limits.update", tenantID, input, func(tx *sql.Tx) (Result, error) {
		var row *sql.Row
		if input.ExpectedRevision == 0 {
			row = tx.QueryRowContext(ctx, `INSERT INTO agent_limits (tenant_id,max_parallel,max_seconds)
				VALUES ($1,$2,$3) ON CONFLICT DO NOTHING RETURNING revision`, tenantID, input.MaxParallel, input.MaxSeconds)
		} else {
			row = tx.QueryRowContext(ctx, `UPDATE agent_limits SET max_parallel=$2,max_seconds=$3,revision=revision+1
				WHERE tenant_id=$1 AND revision=$4 RETURNING revision`, tenantID, input.MaxParallel, input.MaxSeconds, input.ExpectedRevision)
		}
		out := Result{ID: tenantID}
		if err := row.Scan(&out.Revision); errors.Is(err, sql.ErrNoRows) {
			return Result{}, revisionConflict()
		} else if err != nil {
			return Result{}, err
		}
		return out, shortenDeadlines(ctx, tx, tenantID, "", input.MaxSeconds)
	})
	return result, err
}
