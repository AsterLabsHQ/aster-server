package identity

import (
	"context"
	"database/sql"
	"errors"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	identitybiz "github.com/AsterLabsHQ/aster-server/internal/biz/identity"
)

func (s *Service) Me(ctx context.Context, subject authz.Subject) (identitybiz.Member, error) {
	switch subject.Kind() {
	case authz.Member:
	case authz.Installation, authz.Delegated:
		return identitybiz.Member{}, applicationOperationForbidden()
	default:
		return identitybiz.Member{}, tenantMembershipRequired()
	}
	var member identitybiz.Member
	err := s.tx.DB().QueryRowContext(ctx, `SELECT m.id, COALESCE(m.name, u.nickname, u.name)
		FROM tenant_members m LEFT JOIN users u ON u.id = m.user_id
		WHERE m.tenant_id = $1 AND m.id = $2 AND m.disabled_at IS NULL`, subject.TenantID(), subject.MemberID()).Scan(&member.ID, &member.Name)
	if errors.Is(err, sql.ErrNoRows) {
		return identitybiz.Member{}, tenantMembershipRequired()
	}
	return member, err
}
