package model

import "github.com/AsterLabsHQ/aster-server/internal/biz/errs"

// Termination takes precedence even when a link's other endpoint is frozen.
func RequireRecordMutable(terminated, frozen bool) error {
	if terminated {
		return errs.Conflict("record_terminated", "该工作项已终止，请先恢复后再操作")
	}
	if frozen {
		return errs.Conflict("record_frozen", "该工作项已冻结，请先解冻后再操作")
	}
	return nil
}
