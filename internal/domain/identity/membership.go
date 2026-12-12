package identity

import (
	"context"
	"database/sql"
	"errors"

	"ones.local/backend/internal/kernel/authz"
)

type Member struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

func (s *Service) Me(ctx context.Context, subject authz.Subject) (Member, error) {
	switch subject.Kind() {
	case authz.Member:
	case authz.Installation, authz.Delegated:
		return Member{}, applicationOperationForbidden()
	default:
		return Member{}, tenantMembershipRequired()
	}
	var member Member
	err := s.tx.DB().QueryRowContext(ctx, `SELECT m.id, COALESCE(m.name, u.nickname, u.name)
		FROM tenant_members m LEFT JOIN users u ON u.id = m.user_id
		WHERE m.tenant_id = $1 AND m.id = $2 AND m.disabled_at IS NULL`, subject.TenantID(), subject.MemberID()).Scan(&member.ID, &member.Name)
	if errors.Is(err, sql.ErrNoRows) {
		return Member{}, tenantMembershipRequired()
	}
	return member, err
}
