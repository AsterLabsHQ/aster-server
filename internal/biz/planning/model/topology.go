package model

import (
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
)

// PlanTopologyManagePermission is the tenant permission ID required to inspect
// or mutate the tenant-wide cross-plan dependency graph.
const PlanTopologyManagePermission = "plan_topology.manage"

// PlanTopologyAuthorityRequired returns the canonical 403 error when a caller
// lacks tenant-administrator authority for plan topology operations.
func PlanTopologyAuthorityRequired() error {
	return &errs.Error{
		Code:    "record_plan_topology_admin_required",
		Message: "需要租户管理员权限才能操作完整排期依赖图",
		Status:  errs.StatusForbidden,
	}
}
