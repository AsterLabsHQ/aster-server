package planning

import (
	"database/sql"
	"errors"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	planningmodel "github.com/AsterLabsHQ/aster-server/internal/biz/planning/model"
	planningtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/planning"
)

func TestPlanTopologyProofIsBoundToItsTransactionAndTenant(t *testing.T) {
	subject, err := authz.NewMemberSubject("tenant", "member")
	if err != nil {
		t.Fatal(err)
	}
	tx := new(sql.Tx)
	scope, err := authz.NewTenantContext(tx, subject, subject.TenantID(), planningmodel.PlanTopologyManagePermission)
	if err != nil {
		t.Fatal(err)
	}
	authorized := planningtx.WithPlanTopologyContext(t.Context(), scope)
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
