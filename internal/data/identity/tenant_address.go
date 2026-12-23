package identity

import (
	"context"
	"database/sql"
	"errors"

	"github.com/AsterLabsHQ/aster-server/internal/conf"
)

func (s *Service) TenantBySlug(ctx context.Context, slug string) (string, error) {
	var id string
	err := s.tx.DB().QueryRowContext(ctx, "SELECT id FROM tenants WHERE slug=$1", slug).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return id, err
}

type tenantSlugReader interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func readTenantSlug(ctx context.Context, db tenantSlugReader, tenantID string) (string, error) {
	var slug string
	err := db.QueryRowContext(ctx, "SELECT slug FROM tenants WHERE id=$1", tenantID).Scan(&slug)
	return slug, err
}

func (s *Service) TenantSlug(ctx context.Context, tenantID string) (string, error) {
	return readTenantSlug(ctx, s.tx.DB(), tenantID)
}

// TenantName returns the name that a sign-in page shows for an organization.
func (s *Service) TenantName(ctx context.Context, tenantID string) (string, error) {
	var name string
	err := s.tx.DB().QueryRowContext(ctx, "SELECT name FROM tenants WHERE id=$1", tenantID).Scan(&name)
	return name, err
}

func OrganizationOriginTx(ctx context.Context, tx *sql.Tx, addresses conf.TenantAddresses, tenantID string) (string, error) {
	slug, err := readTenantSlug(ctx, tx, tenantID)
	if err != nil {
		return "", err
	}
	return addresses.OrganizationOrigin(slug)
}

func (s *Service) SingleTenant(ctx context.Context) (string, error) {
	var count int
	var id string
	err := s.tx.DB().QueryRowContext(ctx, "SELECT count(*),COALESCE(min(id),'') FROM (SELECT id FROM tenants LIMIT 2) configured").Scan(&count, &id)
	if err == nil && count > 1 {
		return "", errors.New("single address mode requires at most one tenant")
	}
	return id, err
}

// OrganizationOrigin is shared by browser entry, setup links, and notifications.
func (s *Service) OrganizationOrigin(ctx context.Context, addresses conf.TenantAddresses, tenantID string) (string, error) {
	slug, err := s.TenantSlug(ctx, tenantID)
	if err != nil {
		return "", err
	}
	return addresses.OrganizationOrigin(slug)
}
