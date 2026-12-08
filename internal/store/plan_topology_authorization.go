package store

import (
	"context"
	"database/sql"

	"ones.local/backend/internal/authz"
	"ones.local/backend/internal/planningkit"
)

const planTopologyManagePermission = planningkit.PlanTopologyManagePermission

func planTopologyAuthorityRequired() error {
	return planningkit.PlanTopologyAuthorityRequired()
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
	return planningkit.WithPlanTopologyContext(ctx, scope), nil
}

func requirePlanTopology(ctx context.Context, tx *sql.Tx, tenantID string) error {
	return planningkit.RequirePlanTopology(ctx, tx, tenantID)
}
