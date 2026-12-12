package planningcontract

import (
	"context"
	"database/sql"
	"net/http"

	"ones.local/backend/internal/kernel/authz"
	"ones.local/backend/internal/platform/errs"
)

// PlanTopologyManagePermission is the tenant permission ID required to inspect
// or mutate the tenant-wide cross-plan dependency graph.
const PlanTopologyManagePermission = "plan_topology.manage"

type planTopologyContextKey struct{}

// PlanTopologyAuthorityRequired returns the canonical 403 error when a caller
// lacks tenant-administrator authority for plan topology operations.
func PlanTopologyAuthorityRequired() error {
	return &errs.Error{
		Code:    "record_plan_topology_admin_required",
		Message: "需要租户管理员权限才能操作完整排期依赖图",
		Status:  http.StatusForbidden,
	}
}

// WithPlanTopologyContext attaches a verified tenant-scoped plan_topology.manage
// authorization context to ctx.
func WithPlanTopologyContext(ctx context.Context, scope authz.Context) context.Context {
	return context.WithValue(ctx, planTopologyContextKey{}, scope)
}

// RequirePlanTopology verifies that ctx carries a plan_topology.manage
// authorization context bound to tx and tenantID.
func RequirePlanTopology(ctx context.Context, tx *sql.Tx, tenantID string) error {
	scope, ok := ctx.Value(planTopologyContextKey{}).(authz.Context)
	if !ok || scope.Transaction() != tx || scope.TenantID() != tenantID || scope.Permission().ID() != PlanTopologyManagePermission {
		return PlanTopologyAuthorityRequired()
	}
	return nil
}
