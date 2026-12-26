package workitem

import (
	"context"
	"database/sql"

	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
)

// Field redaction must use the same snapshot as the type visibility check.
func ReadPresetAccessTx(ctx context.Context, tx *sql.Tx, actor workitemmodel.Actor, projectID string) (workitemtx.PresetAccess, error) {
	access, revision, err := authorizeRecordResourceRead(ctx, tx, actor, projectID, "record_preset.read")
	if err != nil {
		return workitemtx.PresetAccess{}, err
	}
	return workitemtx.PresetAccess{
		MemberID:  access.memberID(),
		Admin:     access.admin,
		Published: revision != 0,
		Project:   access.projectPresetValues,
	}, nil
}
