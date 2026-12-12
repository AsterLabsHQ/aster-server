package projectfixture

import (
	"context"

	"ones.local/backend/internal/tools/testworld/identityfixture"
)

// BootstrapTenantAdmin seeds authorization in this world's isolated test database.
func (w *World) BootstrapTenantAdmin(ctx context.Context, tenantID, memberID string) error {
	return identityfixture.BootstrapTenantAdmin(ctx, w.db, tenantID, memberID)
}
