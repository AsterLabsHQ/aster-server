package store

import (
	"database/sql"
	"errors"
	"testing"

	"ones.local/backend/internal/authz"
	"ones.local/backend/internal/planningkit"
)

func TestPlanTopologyProofIsBoundToItsTransactionAndTenant(t *testing.T) {
	actor := Principal{TenantID: "tenant", MemberID: "member"}
	subject, err := actor.AuthorizationSubject()
	if err != nil {
		t.Fatal(err)
	}
	tx := new(sql.Tx)
	scope, err := authz.NewTenantContext(tx, subject, actor.TenantID, planTopologyManagePermission)
	if err != nil {
		t.Fatal(err)
	}
	authorized := planningkit.WithPlanTopologyContext(t.Context(), scope)
	if err := requirePlanTopology(authorized, tx, actor.TenantID); err != nil {
		t.Fatal(err)
	}
	for _, denied := range []error{
		requirePlanTopology(t.Context(), tx, actor.TenantID),
		requirePlanTopology(authorized, new(sql.Tx), actor.TenantID),
		requirePlanTopology(authorized, tx, "other-tenant"),
	} {
		var problem *Error
		if !errors.As(denied, &problem) || problem.Code != "record_plan_topology_admin_required" {
			t.Fatalf("unexpected topology proof result: %v", denied)
		}
	}
}
