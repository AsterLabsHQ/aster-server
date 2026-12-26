package authzread

import (
	"context"
	"database/sql"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
)

const activeHumanMemberSQL = `EXISTS (
	SELECT 1 FROM tenant_members m JOIN users u ON u.id = m.user_id
	WHERE m.tenant_id = $1 AND m.id = $2 AND m.kind = 'human'
		AND m.disabled_at IS NULL AND m.left_at IS NULL AND u.status = 'active'
)`

// IsHumanMember requires positive evidence of a live human membership. A
// missing or suspended account must never turn a bearer into a human caller.
func IsHumanMember(ctx context.Context, db *sql.DB, member authz.Subject) (bool, error) {
	if db == nil || member.Kind() != authz.Member {
		return false, authz.ErrInvalidSubject
	}
	var human bool
	err := db.QueryRowContext(ctx, "SELECT "+activeHumanMemberSQL, member.TenantID(), member.MemberID()).Scan(&human)
	return human, err
}

// IsHumanMemberTx checks live human membership within an existing transaction.
func IsHumanMemberTx(ctx context.Context, tx *sql.Tx, member authz.Subject) (bool, error) {
	if tx == nil || member.Kind() != authz.Member {
		return false, authz.ErrInvalidSubject
	}
	var human bool
	err := tx.QueryRowContext(ctx, "SELECT "+activeHumanMemberSQL, member.TenantID(), member.MemberID()).Scan(&human)
	return human, err
}
