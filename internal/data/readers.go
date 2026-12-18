package data

import (
	"context"
	"database/sql"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	"github.com/AsterLabsHQ/aster-server/internal/data/authzread"
)

// NewMemberTokenHumanCheck checks the resolved membership, including for tokens
// issued before agent member tokens became read-only.
func NewMemberTokenHumanCheck(db *sql.DB) func(context.Context, authz.Subject) (bool, error) {
	return func(ctx context.Context, member authz.Subject) (bool, error) {
		return authzread.IsHumanMember(ctx, db, member)
	}
}
