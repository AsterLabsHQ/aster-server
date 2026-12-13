package planning

import (
	"context"
	"database/sql"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	planningmodel "github.com/AsterLabsHQ/aster-server/internal/biz/planning/model"
)

type planTopologyContextKey struct{}

// WithPlanTopologyContext attaches a verified tenant-scoped plan_topology.manage
// authorization context to ctx.
func WithPlanTopologyContext(ctx context.Context, scope authz.Context[sql.Tx]) context.Context {
	return context.WithValue(ctx, planTopologyContextKey{}, scope)
}

// RequirePlanTopology verifies that ctx carries a plan_topology.manage
// authorization context bound to tx and tenantID.
func RequirePlanTopology(ctx context.Context, tx *sql.Tx, tenantID string) error {
	scope, ok := ctx.Value(planTopologyContextKey{}).(authz.Context[sql.Tx])
	if !ok || scope.Transaction() != tx || scope.TenantID() != tenantID || scope.Permission().ID() != planningmodel.PlanTopologyManagePermission {
		return planningmodel.PlanTopologyAuthorityRequired()
	}
	return nil
}
