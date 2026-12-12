package identity

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"ones.local/backend/internal/kernel/authz"
)

type TenantProfile struct {
	ID        string     `json:"id"`
	Name      string     `json:"name"`
	Slug      string     `json:"slug,omitempty"`
	CreatedAt *time.Time `json:"createdAt"`
	UpdatedAt *time.Time `json:"updatedAt"`
}

func (s *Service) TenantProfile(ctx context.Context, actor authz.Subject) (TenantProfile, error) {
	switch actor.Kind() {
	case authz.Member:
	case authz.Installation, authz.Delegated:
		return TenantProfile{}, applicationOperationForbidden()
	default:
		return TenantProfile{}, tenantMembershipRequired()
	}
	var profile TenantProfile
	err := s.tx.DB().QueryRowContext(ctx, `SELECT tenant.id, tenant.name, COALESCE(tenant.slug,''), tenant.created_at, tenant.updated_at
		FROM tenant_members member JOIN tenants tenant ON tenant.id = member.tenant_id
		WHERE (member.tenant_id, member.id) = ($1,$2) AND member.disabled_at IS NULL`, actor.TenantID(), actor.MemberID()).
		Scan(&profile.ID, &profile.Name, &profile.Slug, &profile.CreatedAt, &profile.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return TenantProfile{}, tenantMembershipRequired()
	}
	if err != nil {
		return TenantProfile{}, err
	}
	if profile.CreatedAt != nil {
		created := profile.CreatedAt.UTC()
		profile.CreatedAt = &created
	}
	if profile.UpdatedAt != nil {
		updated := profile.UpdatedAt.UTC()
		profile.UpdatedAt = &updated
	}
	return profile, nil
}
