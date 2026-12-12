package planning

import (
	"database/sql"
	"errors"
	"testing"

	"ones.local/backend/internal/contracts/planningcontract"
	"ones.local/backend/internal/kernel/authz"
	"ones.local/backend/internal/platform/errs"
)

func TestPlanTopologyProofIsBoundToItsTransactionAndTenant(t *testing.T) {
	subject, err := authz.NewMemberSubject("tenant", "member")
	if err != nil {
		t.Fatal(err)
	}
	tx := new(sql.Tx)
	scope, err := authz.NewTenantContext(tx, subject, subject.TenantID(), planningcontract.PlanTopologyManagePermission)
	if err != nil {
		t.Fatal(err)
	}
	authorized := planningcontract.WithPlanTopologyContext(t.Context(), scope)
	if err := requirePlanTopology(authorized, tx, subject.TenantID()); err != nil {
		t.Fatal(err)
	}
	for _, denied := range []error{
		requirePlanTopology(t.Context(), tx, subject.TenantID()),
		requirePlanTopology(authorized, new(sql.Tx), subject.TenantID()),
		requirePlanTopology(authorized, tx, "other-tenant"),
	} {
		var problem *errs.Error
		if !errors.As(denied, &problem) || problem.Code != "record_plan_topology_admin_required" {
			t.Fatalf("unexpected topology proof result: %v", denied)
		}
	}
}
