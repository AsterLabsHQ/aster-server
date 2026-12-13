package files

import (
	"context"
	"database/sql"

	filesbiz "github.com/AsterLabsHQ/aster-server/internal/biz/files"
	"github.com/AsterLabsHQ/aster-server/internal/data/jobs"
)

// Expose short-lived stores and a deterministic heartbeat to PostgreSQL tests only.
func (c Client) RunWithPolicy(ctx context.Context, db *sql.DB, policy jobs.Policy) (bool, error) {
	return c.runWithStore(ctx, db, "", jobs.NewStore(db, policy))
}

func ClaimWithRenewal(ctx context.Context, db *sql.DB, store *jobs.Store, queue string) (*jobs.Lease, func() error, error) {
	var t task
	lease, err := t.claim(ctx, db, store, queue, filesbiz.Limits{})
	if err != nil || lease == nil {
		return nil, nil, err
	}
	return lease, func() error { return t.renew(ctx, db, store, lease) }, nil
}
