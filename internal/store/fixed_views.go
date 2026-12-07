package store

import (
	"context"
	"database/sql"

	"ones.local/backend/internal/authzsql"
	"ones.local/backend/internal/viewskit"
)

const (
	viewScopeCondition         = "condition"
	viewScopeFixed             = "fixed"
	maxFixedViewMembershipEdit = 500
	maxFixedViewMembership     = 5000
)

type FixedViewMembershipInput = viewskit.FixedViewMembershipInput

func normalizeViewScope(input *ViewInput) error {
	switch input.Scope {
	case "", viewScopeCondition:
		input.Scope = ""
	case viewScopeFixed:
		if input.TypeID == "" {
			return invalid("invalid_fixed_view_type", "请为固定范围视图选择工作项类型")
		}
	default:
		return invalid("invalid_view_scope", "请选择条件范围或固定范围视图")
	}
	return nil
}

func invalidFixedViewMembership() error {
	return invalid("invalid_fixed_view_membership", "请提交有效、可访问且属于视图类型的工作项，单次最多 500 项且增删不能重复")
}

func projectViewMetadata(ctx context.Context, access recordAccess, role string, view *SavedView) error {
	catalog, err := readViewCatalog(ctx, access.tx, access.actor.TenantID, access.projectID, []SavedView{*view})
	if err != nil {
		return err
	}
	return newProjectViewSettingsProjection(access, catalog, role).metadata(ctx, view)
}

func checkFixedViewRecords(ctx context.Context, tx *sql.Tx, actor Principal, projectID, typeID, role string, ids []string, activeOnly bool) error {
	if len(ids) == 0 {
		return nil
	}
	access := recordAccess{tx: tx, actor: actor, projectID: projectID, admin: role == "admin"}
	args := []any{actor.TenantID, projectID, typeID, ids, activeOnly}
	const scope = ` (r.tenant_id, r.project_id, r.type_id) = ($1,$2,$3) AND r.id = ANY($4::uuid[])
		AND (NOT $5::boolean OR r.archived_at IS NULL)`
	if !access.admin {
		// Keep live type and related-audience group grants stable for the write.
		// The project lock already fixes records, their links, and reporting grants.
		groups, err := queryRows(ctx, tx, func(row scanner) (string, error) {
			var id string
			err := row.Scan(&id)
			return id, err
		}, `SELECT DISTINCT groups.id FROM records r JOIN entity_types kind
			ON (kind.tenant_id,kind.project_id,kind.id)=(r.tenant_id,r.project_id,r.type_id)
			CROSS JOIN LATERAL unnest(kind.read_group_ids || `+recordAudienceGroupIDsSQL+`) AS groups(id) WHERE`+scope, args...)
		if err != nil {
			return err
		}
		if err := access.lockRecordVisibilityGroups(ctx, groups); err != nil {
			return err
		}
	}
	var count int
	err := tx.QueryRowContext(ctx, `SELECT count(*) FROM records r WHERE`+scope+` AND `+authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(6), authzsql.Param(7), authzsql.NotDeleted),
		append(args, access.memberID(), access.admin)...).Scan(&count)
	if err != nil {
		return err
	}
	if count != len(ids) {
		return invalidFixedViewMembership()
	}
	return nil
}
