package store

import (
	"context"
	"database/sql"

	"ones.local/backend/internal/authz"
)

const planTopologyManagePermission = "plan_topology.manage"

type planTopologyContextKey struct{}

func planTopologyAuthorityRequired() error {
	return &Error{Code: "record_plan_topology_admin_required", Message: "需要租户管理员权限才能操作完整排期依赖图", Status: 403}
}

// A plan topology command can examine incidence across this tenant's plans.
// Its callers still check the named plans and rows under their own write rules.
// Writes resolve the topology grant before acquiring the project write locks.
func authorizePlanTopology(ctx context.Context, tx *sql.Tx, actor Principal, write bool) (context.Context, error) {
	denied := planTopologyAuthorityRequired()
	if actor.IsApplication() {
		return ctx, denied
	}
	if err := requireCompleteProjectTenantAdmin(ctx, tx, actor, write, denied); err != nil {
		return ctx, err
	}
	subject, err := actor.AuthorizationSubject()
	if err != nil {
		return ctx, err
	}
	scope, err := authz.NewTenantContext(tx, subject, actor.TenantID, planTopologyManagePermission)
	if err != nil {
		return ctx, err
	}
	return context.WithValue(ctx, planTopologyContextKey{}, scope), nil
}

func requirePlanTopology(ctx context.Context, tx *sql.Tx, tenantID string) error {
	scope, ok := ctx.Value(planTopologyContextKey{}).(authz.Context)
	if !ok || scope.Transaction() != tx || scope.TenantID() != tenantID || scope.Permission().ID() != planTopologyManagePermission {
		return planTopologyAuthorityRequired()
	}
	return nil
}
