package identity

import (
	"context"
	"database/sql"
	"errors"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	identitybiz "github.com/AsterLabsHQ/aster-server/internal/biz/identity"
)

func (s *Service) TenantProfile(ctx context.Context, actor authz.Subject) (identitybiz.TenantProfile, error) {
	switch actor.Kind() {
	case authz.Member:
	case authz.Installation, authz.Delegated:
		return identitybiz.TenantProfile{}, applicationOperationForbidden()
	default:
		return identitybiz.TenantProfile{}, tenantMembershipRequired()
	}
	var profile identitybiz.TenantProfile
	err := s.tx.DB().QueryRowContext(ctx, `SELECT tenant.id, tenant.name, tenant.slug, tenant.created_at, tenant.updated_at
		FROM tenant_members member JOIN tenants tenant ON tenant.id = member.tenant_id
		WHERE (member.tenant_id, member.id) = ($1,$2) AND member.disabled_at IS NULL`, actor.TenantID(), actor.MemberID()).
		Scan(&profile.ID, &profile.Name, &profile.Slug, &profile.CreatedAt, &profile.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return identitybiz.TenantProfile{}, tenantMembershipRequired()
	}
	if err != nil {
		return identitybiz.TenantProfile{}, err
	}
	profile.CreatedAt = profile.CreatedAt.UTC()
	profile.UpdatedAt = profile.UpdatedAt.UTC()
	return profile, nil
}
