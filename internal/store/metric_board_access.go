package store

import (
	"context"
	"database/sql"
	"errors"
	"slices"
)

func normalizeMetricBoardAccess(scope MetricBoardScope, access ViewAccessSettings) (ViewAccessSettings, error) {
	if access.Mode != scope.defaultAccessMode() && access.Mode != viewAccessRestricted {
		return ViewAccessSettings{}, invalidViewAccess("度量看板可选择归属范围内全部成员或指定成员可见")
	}
	return normalizeViewAccessGrants(access)
}

func lockMetricBoardGroupCollaborator(ctx context.Context, tx *sql.Tx, actor Principal, board MetricBoard) error {
	groups, err := queryRows(ctx, tx, func(row scanner) (string, error) {
		var id string
		err := row.Scan(&id)
		return id, err
	}, `SELECT group_id FROM metric_board_group_grants WHERE (tenant_id,board_id)=($1,$2) AND role='collaborator'`,
		actor.TenantID, board.ID)
	if err != nil {
		return err
	}
	scope := permissionGroupScope{projectID: board.ProjectID}
	if board.ProjectID == "" {
		scope.spaceID = board.SpaceID
	}
	allowed, err := matchesPermissionGroup(ctx, tx, actor, scope, groups, true)
	if err != nil {
		return err
	}
	if !allowed {
		return board.adminError(true)
	}
	return nil
}

func (s *Store) MetricBoardAccess(ctx context.Context, actor Principal, id string) (ViewAccessInput, error) {
	if actor.IsApplication() {
		return ViewAccessInput{}, applicationOperationForbidden()
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return ViewAccessInput{}, err
	}
	defer tx.Rollback()
	board, err := findMetricBoard(ctx, tx, actor, id, false)
	if err != nil {
		return ViewAccessInput{}, err
	}
	if !board.CanManageAccess {
		return ViewAccessInput{}, board.adminError(false)
	}
	access, err := readMetricBoardAccess(ctx, tx, actor.TenantID, board)
	if err != nil {
		return ViewAccessInput{}, err
	}
	return access, tx.Commit()
}

func (s *Store) UpdateMetricBoardAccess(ctx context.Context, actor Principal, id string, input ViewAccessInput) (ViewAccessInput, error) {
	if actor.IsApplication() {
		return ViewAccessInput{}, applicationOperationForbidden()
	}
	if input.Revision < 1 {
		return ViewAccessInput{}, invalid("invalid_metric_board", "请选择当前度量看板修订号")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return ViewAccessInput{}, err
	}
	defer tx.Rollback()
	board, err := findMetricBoard(ctx, tx, actor, id, true)
	if err != nil {
		return ViewAccessInput{}, err
	}
	if !board.CanManageAccess {
		return ViewAccessInput{}, board.adminError(false)
	}
	if board.Revision != input.Revision {
		return ViewAccessInput{}, staleMetricBoardRevision()
	}
	settings, err := normalizeMetricBoardAccess(board.MetricBoardScope, input.ViewAccessSettings)
	if err != nil {
		return ViewAccessInput{}, err
	}
	current, err := readMetricBoardAccess(ctx, tx, actor.TenantID, board)
	if err != nil {
		return ViewAccessInput{}, err
	}
	if settings.GroupGrants == nil {
		settings.GroupGrants = current.GroupGrants
	}
	if err := validateViewAccessLimit(settings); err != nil {
		return ViewAccessInput{}, err
	}
	if current.Mode == settings.Mode && slices.Equal(current.Grants, settings.Grants) && slices.Equal(current.GroupGrants, settings.GroupGrants) {
		return current, tx.Commit()
	}
	if err := replaceMetricBoardGrants(ctx, tx, actor.TenantID, board, current.ViewAccessSettings, settings); err != nil {
		return ViewAccessInput{}, err
	}
	err = tx.QueryRowContext(ctx, `UPDATE metric_boards SET access_mode=$4,updated_by_member_id=$5,revision=revision+1
		WHERE (tenant_id,id,revision)=($1,$2,$3) AND deleted_at IS NULL RETURNING revision`,
		actor.TenantID, id, board.Revision, settings.Mode, actor.MemberID).Scan(&board.Revision)
	if errors.Is(err, sql.ErrNoRows) {
		return ViewAccessInput{}, staleMetricBoardRevision()
	}
	if err != nil {
		return ViewAccessInput{}, err
	}
	if err := s.appendMetricBoardEvent(ctx, tx, actor, board, "access_updated"); err != nil {
		return ViewAccessInput{}, err
	}
	return ViewAccessInput{ViewAccessSettings: settings, Revision: board.Revision}, tx.Commit()
}

func readMetricBoardAccess(ctx context.Context, tx *sql.Tx, tenantID string, board MetricBoard) (ViewAccessInput, error) {
	members, err := queryRows(ctx, tx, func(row scanner) (ViewAccessGrant, error) {
		var grant ViewAccessGrant
		err := row.Scan(&grant.MemberID, &grant.Role)
		return grant, err
	}, `SELECT member_id,role FROM metric_board_member_grants WHERE (tenant_id,board_id)=($1,$2) ORDER BY member_id COLLATE "C"`, tenantID, board.ID)
	if err != nil {
		return ViewAccessInput{}, err
	}
	groups, err := queryRows(ctx, tx, func(row scanner) (ViewAccessGroupGrant, error) {
		var grant ViewAccessGroupGrant
		err := row.Scan(&grant.GroupID, &grant.Role)
		return grant, err
	}, `SELECT group_id,role FROM metric_board_group_grants WHERE (tenant_id,board_id)=($1,$2) ORDER BY group_id COLLATE "C"`, tenantID, board.ID)
	if err != nil {
		return ViewAccessInput{}, err
	}
	return ViewAccessInput{ViewAccessSettings: ViewAccessSettings{Mode: board.AccessMode, Grants: sliceOrEmpty(members), GroupGrants: groups},
		Revision: board.Revision}, nil
}

func replaceMetricBoardGrants(ctx context.Context, tx *sql.Tx, tenantID string, board MetricBoard, current, next ViewAccessSettings) error {
	if !slices.Equal(current.Grants, next.Grants) {
		if err := replaceMetricBoardMemberGrants(ctx, tx, tenantID, board, current.Grants, next.Grants); err != nil {
			return err
		}
	}
	if !slices.Equal(current.GroupGrants, next.GroupGrants) {
		return replaceMetricBoardGroupGrants(ctx, tx, tenantID, board, current.GroupGrants, next.GroupGrants)
	}
	return nil
}

func replaceMetricBoardMemberGrants(ctx context.Context, tx *sql.Tx, tenantID string, board MetricBoard, previous, desired []ViewAccessGrant) error {
	before := indexBy(previous, func(grant ViewAccessGrant) string { return grant.MemberID })
	ids, roles := make([]string, len(desired)), make([]string, len(desired))
	var changed []ViewAccessGrant
	for i, grant := range desired {
		ids[i], roles[i] = grant.MemberID, grant.Role
		if before[grant.MemberID].Role != grant.Role {
			changed = append(changed, grant)
		}
	}
	if err := validateMetricBoardMembers(ctx, tx, tenantID, board, changed); err != nil {
		return err
	}
	if len(previous) > 0 {
		if _, err := tx.ExecContext(ctx, `DELETE FROM metric_board_member_grants WHERE (tenant_id,board_id)=($1,$2)`, tenantID, board.ID); err != nil {
			return err
		}
	}
	if len(desired) == 0 {
		return nil
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO metric_board_member_grants (tenant_id,board_id,project_id,member_id,role)
		SELECT $1,$2,NULLIF($3,''),grant_row.member_id,grant_row.role FROM unnest($4::text[],$5::text[]) AS grant_row(member_id,role)`,
		tenantID, board.ID, board.ProjectID, ids, roles)
	return err
}

func validateMetricBoardMembers(ctx context.Context, tx *sql.Tx, tenantID string, board MetricBoard, grants []ViewAccessGrant) error {
	if len(grants) == 0 {
		return nil
	}
	if board.ProjectID != "" {
		return validateViewAccessMembers(ctx, tx, tenantID, board.ProjectID, grants)
	}
	ids := make([]string, len(grants))
	for i, grant := range grants {
		ids[i] = grant.MemberID
	}
	var count int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM space_effective_members WHERE (tenant_id,space_id)=($1,$2)
		AND member_id=ANY($3::text[])`, tenantID, board.SpaceID, ids).Scan(&count); err != nil {
		return err
	}
	if count != len(ids) {
		return invalidViewAccess("新增或修改授权时须选择当前空间的有效成员")
	}
	return nil
}

func replaceMetricBoardGroupGrants(ctx context.Context, tx *sql.Tx, tenantID string, board MetricBoard, previous, desired []ViewAccessGroupGrant) error {
	ids, roles := make([]string, len(desired)), make([]string, len(desired))
	for i, grant := range desired {
		ids[i], roles[i] = grant.GroupID, grant.Role
	}
	if len(desired) > 0 {
		if err := validatePanoramaViewGroups(ctx, tx, tenantID, board.SpaceID, ids, previous, desired); err != nil {
			return err
		}
	}
	if len(previous) > 0 {
		if _, err := tx.ExecContext(ctx, `DELETE FROM metric_board_group_grants WHERE (tenant_id,board_id)=($1,$2)`, tenantID, board.ID); err != nil {
			return err
		}
	}
	if len(desired) == 0 {
		return nil
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO metric_board_group_grants (tenant_id,board_id,group_id,role)
		SELECT $1,$2,grant_row.group_id,grant_row.role FROM unnest($3::text[],$4::text[]) AS grant_row(group_id,role)`,
		tenantID, board.ID, ids, roles)
	return err
}
