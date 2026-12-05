package store

import (
	"context"
	"database/sql"
	"errors"
	"slices"

	"ones.local/backend/internal/authzsql"
)

const (
	viewScopeCondition         = "condition"
	viewScopeFixed             = "fixed"
	maxFixedViewMembershipEdit = 500
	maxFixedViewMembership     = 5000
)

type FixedViewMembershipInput struct {
	Revision        ProjectViewMembershipRevision `json:"revision"`
	AddRecordIDs    []string                      `json:"addRecordIds,omitempty"`
	RemoveRecordIDs []string                      `json:"removeRecordIds,omitempty"`
}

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

func fixedViewSeed(input ViewInput) ([]string, error) {
	if input.RecordIDs == nil {
		return nil, nil
	}
	if input.Scope != viewScopeFixed || !validRecordIDs(*input.RecordIDs, maxFixedViewMembershipEdit) {
		return nil, invalidFixedViewMembership()
	}
	return slices.Sorted(slices.Values(*input.RecordIDs)), nil
}

func normalizeFixedViewMembership(input FixedViewMembershipInput) (FixedViewMembershipInput, error) {
	if !ValidProjectViewMembershipRevision(input.Revision) {
		return FixedViewMembershipInput{}, invalid("invalid_view_revision", "请提供视图版本号")
	}
	total := len(input.AddRecordIDs) + len(input.RemoveRecordIDs)
	if total == 0 || total > maxFixedViewMembershipEdit || !validRecordIDs(input.AddRecordIDs, maxFixedViewMembershipEdit) ||
		!validRecordIDs(input.RemoveRecordIDs, maxFixedViewMembershipEdit) {
		return FixedViewMembershipInput{}, invalidFixedViewMembership()
	}
	input.AddRecordIDs = slices.Sorted(slices.Values(input.AddRecordIDs))
	input.RemoveRecordIDs = slices.Sorted(slices.Values(input.RemoveRecordIDs))
	for _, id := range input.RemoveRecordIDs {
		if _, overlaps := slices.BinarySearch(input.AddRecordIDs, id); overlaps {
			return FixedViewMembershipInput{}, invalidFixedViewMembership()
		}
	}
	return input, nil
}

func invalidFixedViewMembership() error {
	return invalid("invalid_fixed_view_membership", "请提交有效、可访问且属于视图类型的工作项，单次最多 500 项且增删不能重复")
}

func (s *Store) View(ctx context.Context, actor Principal, projectID, viewID string) (SavedView, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return SavedView{}, err
	}
	defer tx.Rollback()
	role, err := projectViewRole(ctx, tx, actor, projectID, "project_view.read", false)
	if err != nil {
		return SavedView{}, err
	}
	view, err := findView(ctx, tx, actor, projectID, viewID, role == "admin")
	if errors.Is(err, sql.ErrNoRows) {
		return SavedView{}, missing("view_not_found", "视图不存在或无法访问")
	}
	if err != nil {
		return SavedView{}, err
	}
	access := newRecordAccess(tx, actor, projectID)
	access.admin = role == "admin"
	if err := projectViewMetadata(ctx, access, role, &view); err != nil {
		return SavedView{}, err
	}
	if err := projectViewMembershipMetadata(ctx, access, &view); err != nil {
		return SavedView{}, err
	}
	return view, tx.Commit()
}

func projectViewMetadata(ctx context.Context, access recordAccess, role string, view *SavedView) error {
	catalog, err := readViewCatalog(ctx, access.tx, access.actor.TenantID, access.projectID, []SavedView{*view})
	if err != nil {
		return err
	}
	return newProjectViewSettingsProjection(access, catalog, role).metadata(ctx, view)
}

func (s *Store) UpdateFixedViewMembership(ctx context.Context, actor Principal, projectID, viewID string,
	input FixedViewMembershipInput,
) (SavedView, error) {
	input, err := normalizeFixedViewMembership(input)
	if err != nil {
		return SavedView{}, err
	}
	if len(input.AddRecordIDs) != 0 {
		var result SavedView
		// The physical membership limit includes rows outside an ordinary
		// collaborator's scope. Admit complete authority before any lookup.
		err := s.writeCompleteProject(ctx, actor, projectID, fixedViewAddAuthorityRequired(), func(access recordAccess, _ int64) error {
			var err error
			result, err = access.updateFixedViewMembership(ctx, "admin", viewID, input)
			return err
		})
		return result, err
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return SavedView{}, err
	}
	defer tx.Rollback()
	if err := lockTenantDirectory(ctx, tx, actor.TenantID, false); err != nil {
		return SavedView{}, err
	}
	role, err := projectViewRole(ctx, tx, actor, projectID, "project_view.edit_membership", true)
	if err != nil {
		return SavedView{}, err
	}
	access := newRecordAccess(tx, actor, projectID)
	access.admin, access.writing = role == "admin", true
	view, err := access.updateFixedViewMembership(ctx, role, viewID, input)
	if err != nil {
		return SavedView{}, err
	}
	return view, tx.Commit()
}

func (access recordAccess) updateFixedViewMembership(ctx context.Context, role, viewID string, input FixedViewMembershipInput) (SavedView, error) {
	tx, actor, projectID := access.tx, access.actor, access.projectID
	view, err := findView(ctx, tx, actor, projectID, viewID, access.admin)
	if errors.Is(err, sql.ErrNoRows) {
		return SavedView{}, missing("view_not_found", "视图不存在或无法访问")
	}
	if err != nil {
		return SavedView{}, err
	}
	if err := allowViewEdit(ctx, tx, actor, projectID, view, role); err != nil {
		return SavedView{}, err
	}
	if err := requireViewTypeWriteAccess(ctx, tx, actor, projectID, view.TypeID, role); err != nil {
		return SavedView{}, err
	}
	if view.Scope != viewScopeFixed {
		return SavedView{}, conflict("view_not_fixed", "仅固定范围视图可以增删指定工作项")
	}
	if err := checkFixedViewRecords(ctx, tx, actor, projectID, view.TypeID, role, input.AddRecordIDs, true); err != nil {
		return SavedView{}, err
	}
	if err := checkFixedViewRecords(ctx, tx, actor, projectID, view.TypeID, role, input.RemoveRecordIDs, false); err != nil {
		return SavedView{}, err
	}
	catalog, err := readViewCatalog(ctx, tx, actor.TenantID, projectID, []SavedView{view})
	if err != nil {
		return SavedView{}, err
	}
	projection := newProjectViewSettingsProjection(access, catalog, role)
	visible := view
	if err := projection.metadata(ctx, &visible); err != nil {
		return SavedView{}, err
	}
	revision, err := projectViewMembershipRevision(ctx, access, visible)
	if err != nil {
		return SavedView{}, err
	}
	if revision != input.Revision {
		return SavedView{}, conflict("stale_view_revision", "视图已更改，请刷新后重试")
	}
	if err := applyFixedViewMembership(ctx, tx, actor, projectID, &view, input); err != nil {
		return SavedView{}, err
	}
	if err := projection.commandMetadata(ctx, &view); err != nil {
		return SavedView{}, err
	}
	return view, nil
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

func addFixedViewRecords(ctx context.Context, tx *sql.Tx, tenantID, projectID, viewID string, ids []string) (int64, error) {
	if len(ids) == 0 {
		return 0, nil
	}
	result, err := tx.ExecContext(ctx, `INSERT INTO project_view_records (tenant_id,project_id,view_id,record_id)
		SELECT $1,$2,$3,selection.id FROM unnest($4::uuid[]) AS selection(id) ON CONFLICT DO NOTHING`, tenantID, projectID, viewID, ids)
	if err != nil {
		return 0, err
	}
	return result.RowsAffected()
}

func applyFixedViewMembership(ctx context.Context, tx *sql.Tx, actor Principal, projectID string, view *SavedView, input FixedViewMembershipInput) error {
	args := []any{actor.TenantID, projectID, view.ID}
	var removed int64
	if len(input.RemoveRecordIDs) != 0 {
		result, err := tx.ExecContext(ctx, `DELETE FROM project_view_records
			WHERE (tenant_id,project_id,view_id)=($1,$2,$3) AND record_id=ANY($4::uuid[])`, append(args, input.RemoveRecordIDs)...)
		if err != nil {
			return err
		}
		removed, err = result.RowsAffected()
		if err != nil {
			return err
		}
	}
	added, err := addFixedViewRecords(ctx, tx, actor.TenantID, projectID, view.ID, input.AddRecordIDs)
	if err != nil {
		return err
	}
	if added+removed == 0 {
		return nil
	}
	if added > 0 {
		var count int
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM project_view_records WHERE (tenant_id,project_id,view_id)=($1,$2,$3)`, args...).Scan(&count); err != nil {
			return err
		}
		if count > maxFixedViewMembership {
			return conflict("fixed_view_membership_limit", "固定范围视图最多包含 5000 项工作项")
		}
	}
	err = tx.QueryRowContext(ctx, `UPDATE project_views SET revision=revision+1
		WHERE (tenant_id,project_id,id,revision)=($1,$2,$3,$4) RETURNING revision`, append(args, view.Revision)...).Scan(&view.Revision)
	if errors.Is(err, sql.ErrNoRows) {
		return conflict("stale_view_revision", "视图已更改，请刷新后重试")
	}
	if err != nil {
		return err
	}
	return appendSharedViewEvent(ctx, tx, actor, projectID, *view, "project.view_updated")
}
