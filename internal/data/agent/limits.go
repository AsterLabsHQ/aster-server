package agent

import (
	"context"
	"database/sql"
	"errors"

	agentbiz "github.com/AsterLabsHQ/aster-server/internal/biz/agent"
	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
)

// Limits reports revision zero until explicitly configured or the first
// agent is published. A read must not provision a tenant.
func (s *Service) Limits(ctx context.Context, subject authz.Subject) (agentbiz.Limits, error) {
	var limits agentbiz.Limits
	err := s.read(ctx, subject, func(tx *sql.Tx) error {
		err := tx.QueryRowContext(ctx, `SELECT revision,max_parallel,max_seconds
			FROM agent_limits WHERE tenant_id=$1`, subject.TenantID()).Scan(&limits.Revision, &limits.MaxParallel, &limits.MaxSeconds)
		if errors.Is(err, sql.ErrNoRows) {
			limits = agentbiz.Limits{MaxParallel: 4, MaxSeconds: agentbiz.DefaultMaxSeconds}
			return nil
		}
		return err
	})
	return limits, err
}

func (s *Service) SetLimits(ctx context.Context, cmd agentbiz.Command, input agentbiz.LimitsInput) (agentbiz.Result, error) {
	if err := input.Validate(); err != nil {
		return agentbiz.Result{}, err
	}
	tenantID := cmd.Subject.TenantID()
	result, _, err := s.write(ctx, cmd, "agent_limits.update", tenantID, input, func(tx *sql.Tx) (agentbiz.Result, error) {
		var row *sql.Row
		if input.ExpectedRevision == 0 {
			row = tx.QueryRowContext(ctx, `INSERT INTO agent_limits (tenant_id,max_parallel,max_seconds)
				VALUES ($1,$2,$3) ON CONFLICT DO NOTHING RETURNING revision`, tenantID, input.MaxParallel, input.MaxSeconds)
		} else {
			row = tx.QueryRowContext(ctx, `UPDATE agent_limits SET max_parallel=$2,max_seconds=$3,revision=revision+1
				WHERE tenant_id=$1 AND revision=$4 RETURNING revision`, tenantID, input.MaxParallel, input.MaxSeconds, input.ExpectedRevision)
		}
		out := agentbiz.Result{ID: tenantID}
		if err := row.Scan(&out.Revision); errors.Is(err, sql.ErrNoRows) {
			return agentbiz.Result{}, revisionConflict()
		} else if err != nil {
			return agentbiz.Result{}, err
		}
		return out, shortenDeadlines(ctx, tx, tenantID, "", input.MaxSeconds)
	})
	return result, err
}
