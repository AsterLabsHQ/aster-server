package store

import (
	"context"

	"ones.local/backend/internal/authzsql"
)

const recordAudienceGroupIDsSQL = authzsql.RecordAudienceGroupIDsSQL

func (access recordAccess) lockRecordVisibilityGroups(ctx context.Context, groups []string) error {
	if len(groups) == 0 || access.actor.IsApplication() {
		return nil
	}
	_, err := queryRows(ctx, access.tx, func(row scanner) (string, error) {
		var id string
		err := row.Scan(&id)
		return id, err
	}, `SELECT g.id FROM tenant_permission_groups g WHERE g.tenant_id = $1 AND g.id = ANY($2::text[])
		AND (g.space_id IS NULL OR g.space_id = (
			SELECT p.space_id FROM projects p WHERE (p.tenant_id, p.id) = ($1, $3)
		))
		ORDER BY g.id FOR SHARE OF g`, access.actor.TenantID, groups, access.projectID)
	return err
}

func recordAudienceForbidden() error {
	return &Error{Code: "record_visibility_rule_forbidden", Message: "此操作会使工作项超出当前身份的可见范围", Status: 403}
}
