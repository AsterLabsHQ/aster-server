package views

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"strings"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
)

const metricBoardGrantJoinSQL = ` LEFT JOIN LATERAL (
	SELECT candidate.role,candidate.is_direct FROM (
		SELECT grant_row.role,true AS is_direct FROM metric_board_member_grants grant_row
		WHERE (grant_row.tenant_id,grant_row.board_id,grant_row.member_id)=(b.tenant_id,b.id,$2)
		UNION ALL
		SELECT grant_row.role,false FROM metric_board_group_grants grant_row
		JOIN tenant_permission_groups g ON (g.tenant_id,g.id)=(grant_row.tenant_id,grant_row.group_id)
		JOIN tenant_permission_group_effective_members roster ON (roster.tenant_id,roster.group_id,roster.member_id)=(g.tenant_id,g.id,$2)
		WHERE (grant_row.tenant_id,grant_row.board_id)=(b.tenant_id,b.id) AND g.active
		AND permission_group_space_allows(g.tenant_id,g.space_id,b.project_id,CASE WHEN b.project_id IS NULL THEN b.space_id END,$2)
	) candidate ORDER BY (candidate.role='collaborator') DESC,candidate.is_direct DESC LIMIT 1
) board_grant ON $2<>''`

const metricBoardVisibilitySQL = `b.deleted_at IS NULL
	AND (b.access_mode<>'restricted' OR ($3)::boolean OR board_grant.role IS NOT NULL)
	AND ($2<>'' OR b.access_mode='project')`

const metricBoardSelectSQL = `SELECT b.id,b.space_id,COALESCE(b.project_id,''),b.name,b.filters,b.revision,b.access_mode,
	($3::boolean OR COALESCE(board_grant.role,'')='collaborator'),$3::boolean,$3::boolean,COALESCE(board_grant.is_direct,false)
	FROM metric_boards b` + metricBoardGrantJoinSQL + `
	WHERE b.tenant_id=$1 AND ` + metricBoardVisibilitySQL

const metricBoardRecycleSelectSQL = `SELECT id,space_id,COALESCE(project_id,''),name,revision,deleted_at,COALESCE(deleted_by_member_id,'')
	FROM metric_boards WHERE tenant_id=$1 AND deleted_at IS NOT NULL`

func validateMetricBoardScope(scope MetricBoardScope) error {
	if (scope.SpaceID == "") == (scope.ProjectID == "") ||
		(scope.SpaceID != "" && !configIdentifier.MatchString(scope.SpaceID)) ||
		(scope.ProjectID != "" && !configIdentifier.MatchString(scope.ProjectID)) {
		return invalid("invalid_metric_board", "请选择一个有效的空间或项目作为度量看板归属")
	}
	return nil
}

func metricBoardDefaultAccessMode(scope MetricBoardScope) string {
	if scope.ProjectID != "" {
		return viewAccessProject
	}
	return panoramaAccessSpace
}

func metricBoardAdminError(scope MetricBoardScope, collaboratorAllowed bool) error {
	message, code := "需要空间管理员权限", "space_admin_required"
	if scope.ProjectID != "" {
		message, code = "需要项目管理员权限", "project_admin_required"
	}
	if collaboratorAllowed {
		message = strings.TrimSuffix(message, "权限") + "或度量看板协作者权限"
	}
	return forbidden(code, message)
}

func normalizeMetricBoardFilters(input MetricBoardFilters) (MetricBoardFilters, error) {
	if len(input.AssigneeMemberIDs) > MaxPanoramaSources || len(input.WorkItemTypes) > MaxPanoramaSources {
		return MetricBoardFilters{}, invalid("invalid_metric_board_filters", "看板筛选最多选择 200 个成员及 200 个工作项类型")
	}
	if input.CreatedFrom != nil {
		value := input.CreatedFrom.UTC()
		input.CreatedFrom = &value
	}
	if input.CreatedBefore != nil {
		value := input.CreatedBefore.UTC()
		input.CreatedBefore = &value
	}
	if input.CreatedFrom != nil && input.CreatedBefore != nil && !input.CreatedFrom.Before(*input.CreatedBefore) {
		return MetricBoardFilters{}, invalid("invalid_metric_board_filters", "创建时间的起点须早于截止时间")
	}
	input.AssigneeMemberIDs = slices.Clone(input.AssigneeMemberIDs)
	slices.Sort(input.AssigneeMemberIDs)
	for i, id := range input.AssigneeMemberIDs {
		if !configIdentifier.MatchString(id) || i > 0 && id == input.AssigneeMemberIDs[i-1] {
			return MetricBoardFilters{}, invalid("invalid_metric_board_filters", "看板成员筛选须使用有效且唯一的成员标识")
		}
	}
	input.WorkItemTypes = slices.Clone(input.WorkItemTypes)
	slices.SortFunc(input.WorkItemTypes, func(a, b MetricBoardTypeFilter) int {
		if project := cmp.Compare(a.ProjectID, b.ProjectID); project != 0 {
			return project
		}
		return cmp.Compare(a.TypeID, b.TypeID)
	})
	for i, kind := range input.WorkItemTypes {
		if !configIdentifier.MatchString(kind.ProjectID) || !configIdentifier.MatchString(kind.TypeID) ||
			i > 0 && kind == input.WorkItemTypes[i-1] {
			return MetricBoardFilters{}, invalid("invalid_metric_board_filters", "工作项类型筛选须指定有效且唯一的项目和类型组合")
		}
	}
	return input, nil
}

func normalizeMetricBoardInput(input MetricBoardInput) (MetricBoardInput, []byte, error) {
	input.Name = strings.TrimSpace(input.Name)
	if !configText(input.Name, 120) {
		return MetricBoardInput{}, nil, invalid("invalid_metric_board", "度量看板名称须为 1 至 120 字")
	}
	var err error
	input.Filters, err = normalizeMetricBoardFilters(input.Filters)
	if err != nil {
		return MetricBoardInput{}, nil, err
	}
	filters, err := json.Marshal(input.Filters)
	return input, filters, err
}

func normalizeMetricBoardAccess(scope MetricBoardScope, access ViewAccessSettings) (ViewAccessSettings, error) {
	if access.Mode != metricBoardDefaultAccessMode(scope) && access.Mode != viewAccessRestricted {
		return ViewAccessSettings{}, invalidViewAccess("度量看板可选择归属范围内全部成员或指定成员可见")
	}
	return normalizeViewAccessGrants(access)
}

func metricBoardScopeError(err error) error {
	var problem *Error
	if errors.Is(err, sql.ErrNoRows) || (errors.As(err, &problem) && (problem.Code == "project_not_found" || problem.Code == "space_not_found")) {
		return metricBoardMissing()
	}
	return err
}

func metricBoardMissing() error {
	return missing("metric_board_not_found", "度量看板不存在或无法访问")
}

func staleMetricBoardRevision() error {
	return conflict("stale_metric_board_revision", "度量看板已变更，请刷新后再编辑")
}

func projectMetricBoardForReader(board *MetricBoard) {
	if !board.CanEdit {
		board.Filters = MetricBoardFilters{}
	}
}

func metricBoardActorMember(actor Actor) string {
	if actor.IsApplication() {
		return ""
	}
	return actor.MemberID()
}

func scanMetricBoard(row scanner) (MetricBoard, error) {
	var board MetricBoard
	var filters []byte
	if err := row.Scan(&board.ID, &board.SpaceID, &board.ProjectID, &board.Name, &filters, &board.Revision,
		&board.AccessMode, &board.CanEdit, &board.CanDelete, &board.CanManageAccess, &board.MemberGrantDirect); err != nil {
		return MetricBoard{}, err
	}
	err := json.Unmarshal(filters, &board.Filters)
	return board, err
}

func scanMetricBoardRecycleEntry(row scanner) (MetricBoardRecycleBinEntry, error) {
	var entry MetricBoardRecycleBinEntry
	err := row.Scan(&entry.ID, &entry.SpaceID, &entry.ProjectID, &entry.Name, &entry.Revision, &entry.DeletedAt, &entry.DeletedByMemberID)
	if entry.DeletedAt != nil {
		stamp := entry.DeletedAt.UTC()
		entry.DeletedAt = &stamp
	}
	return entry, err
}

func readMetricBoardScope(ctx context.Context, tx *sql.Tx, tenantID, id string, deleted bool) (MetricBoardScope, error) {
	var scope MetricBoardScope
	err := tx.QueryRowContext(ctx, `SELECT space_id,COALESCE(project_id,'') FROM metric_boards
		WHERE (tenant_id,id)=($1,$2) AND (deleted_at IS NOT NULL)=$3`, tenantID, id, deleted).Scan(&scope.SpaceID, &scope.ProjectID)
	if errors.Is(err, sql.ErrNoRows) {
		return MetricBoardScope{}, metricBoardMissing()
	}
	return scope, err
}

func (s *Service) resolveMetricBoardScope(ctx context.Context, tx *sql.Tx, actor Actor, scope MetricBoardScope, write bool) (MetricBoardScope, string, error) {
	if actor.IsApplication() && (write || scope.ProjectID == "") {
		return MetricBoardScope{}, "", applicationOperationForbidden()
	}
	subject, err := actorSubjectForProject(actor)
	if err != nil {
		if !actor.IsApplication() && scope.ProjectID == "" {
			err = missing("space_not_found", "空间不存在或无法访问")
		}
		return MetricBoardScope{}, "", err
	}
	if scope.ProjectID == "" {
		permissionID := "metric_board.read_space"
		if write {
			permissionID = "metric_board.edit_space"
		}
		authorization, err := authz.NewSpaceContext(tx, subject, actor.TenantID(), scope.SpaceID, permissionID)
		if err != nil {
			return MetricBoardScope{}, "", err
		}
		space, err := spaceAccess(ctx, authorization.Transaction(), actor, authorization.SpaceID(), write)
		return scope, space.Role, err
	}
	permissionID := "metric_board.read"
	if write {
		permissionID = "metric_board.edit"
	}
	authorization, err := authz.NewProjectContext(tx, subject, actor.TenantID(), scope.ProjectID, permissionID)
	if err != nil {
		return MetricBoardScope{}, "", err
	}
	if authorization.Subject().Kind() == authz.Installation {
		if _, err := s.collaborators.Metrics.AuthorizeInstallationProject(ctx, authorization.Transaction(), actor, authorization.ProjectID(), authorization.Permission().InstallationScope, false); err != nil {
			return MetricBoardScope{}, "", err
		}
		err := authorization.Transaction().QueryRowContext(ctx, `SELECT space_id FROM active_projects WHERE (tenant_id,id)=($1,$2)`,
			authorization.TenantID(), authorization.ProjectID()).Scan(&scope.SpaceID)
		return scope, "", err
	}
	project, _, role, err := projectRoleAccess(ctx, authorization.Transaction(), actor, authorization.ProjectID(), write)
	if err != nil {
		return MetricBoardScope{}, "", err
	}
	scope.SpaceID = project.SpaceID
	if write {
		if err := tx.QueryRowContext(ctx, `SELECT id FROM spaces WHERE (tenant_id,id)=($1,$2) AND deleted_at IS NULL FOR SHARE`,
			actor.TenantID(), scope.SpaceID).Scan(&scope.SpaceID); err != nil {
			return MetricBoardScope{}, "", err
		}
	}
	return scope, role, nil
}

func (s *Service) findMetricBoard(ctx context.Context, tx *sql.Tx, actor Actor, id string, write bool) (MetricBoard, error) {
	if !ValidMetricBoardID(id) {
		return MetricBoard{}, invalid("invalid_metric_board", "请选择有效的度量看板")
	}
	if write && actor.IsApplication() {
		return MetricBoard{}, applicationOperationForbidden()
	}
	authorization, err := tenantAuthContext(tx, actor, "metric_board.lookup")
	if err != nil {
		return MetricBoard{}, metricBoardScopeError(err)
	}
	installation := authorization.Subject().Kind() == authz.Installation
	if installation {
		if err := s.collaborators.Metrics.AuthorizeInstallation(ctx, authorization.Transaction(), actor, authorization.Permission().InstallationScope, false); err != nil {
			return MetricBoard{}, err
		}
	}
	if write {
		if err := lockTenantDirectory(ctx, tx, actor.TenantID()); err != nil {
			return MetricBoard{}, err
		}
	}
	scope, err := readMetricBoardScope(ctx, authorization.Transaction(), authorization.TenantID(), id, false)
	if err != nil {
		return MetricBoard{}, err
	}
	if installation && scope.ProjectID == "" {
		return MetricBoard{}, metricBoardMissing()
	}
	scope, role, err := s.resolveMetricBoardScope(ctx, tx, actor, scope, write)
	if err != nil {
		return MetricBoard{}, metricBoardScopeError(err)
	}
	var board MetricBoard
	if write {
		board, err = scanMetricBoard(tx.QueryRowContext(ctx,
			metricBoardSelectSQL+` AND (b.id,b.space_id)=($4,$5) AND b.project_id IS NOT DISTINCT FROM NULLIF($6,'') FOR UPDATE OF b`,
			authorization.TenantID(), authorization.Subject().MemberID(), role == "admin", id, scope.SpaceID, scope.ProjectID))
	} else {
		board, err = scanMetricBoard(tx.QueryRowContext(ctx,
			metricBoardSelectSQL+` AND (b.id,b.space_id)=($4,$5) AND b.project_id IS NOT DISTINCT FROM NULLIF($6,'')`,
			authorization.TenantID(), authorization.Subject().MemberID(), role == "admin", id, scope.SpaceID, scope.ProjectID))
	}
	if errors.Is(err, sql.ErrNoRows) {
		return MetricBoard{}, metricBoardMissing()
	}
	if err != nil {
		return MetricBoard{}, err
	}
	if write {
		if !board.CanEdit {
			return MetricBoard{}, metricBoardAdminError(scope, true)
		}
		if !board.CanManageAccess && !board.MemberGrantDirect {
			if err := lockMetricBoardGroupCollaborator(ctx, tx, actor, board); err != nil {
				return MetricBoard{}, err
			}
		}
	}
	return board, nil
}

func lockMetricBoardGroupCollaborator(ctx context.Context, tx *sql.Tx, actor Actor, board MetricBoard) error {
	rows, err := tx.QueryContext(ctx, `SELECT group_id FROM metric_board_group_grants WHERE (tenant_id,board_id)=($1,$2) AND role='collaborator'`,
		actor.TenantID(), board.ID)
	groups, err := scanRows(rows, err, func(row scanner) (string, error) {
		var id string
		err := row.Scan(&id)
		return id, err
	})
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
		return metricBoardAdminError(board.MetricBoardScope, true)
	}
	return nil
}

func (s *Service) appendMetricBoardEvent(ctx context.Context, tx *sql.Tx, actor Actor, board MetricBoard, action string) error {
	data := map[string]any{"boardId": board.ID, "revision": board.Revision}
	if board.ProjectID != "" {
		return s.appendProjectEvent(ctx, tx, actor, board.ProjectID, "project.metric_board_"+action, "metric_board", board.ID, board.Revision, data)
	}
	return s.appendSpaceEvent(ctx, tx, actor, board.SpaceID, "space.metric_board_"+action, "metric_board", board.ID, board.Name, board.Revision, data, data)
}

func (s *Service) MetricBoards(ctx context.Context, actor Actor, scope MetricBoardScope) ([]MetricBoard, error) {
	if err := validateMetricBoardScope(scope); err != nil {
		return nil, err
	}
	return readValue(ctx, s, func(tx *sql.Tx) ([]MetricBoard, error) {
		resolved, role, err := s.resolveMetricBoardScope(ctx, tx, actor, scope, false)
		if err != nil {
			return nil, err
		}
		var rows *sql.Rows
		if resolved.ProjectID == "" {
			rows, err = tx.QueryContext(ctx, metricBoardSelectSQL+` AND b.space_id=$4 AND b.project_id IS NULL ORDER BY b.name COLLATE "C",b.id`,
				actor.TenantID(), metricBoardActorMember(actor), role == "admin", resolved.SpaceID)
		} else {
			rows, err = tx.QueryContext(ctx, metricBoardSelectSQL+` AND b.space_id=$4 AND b.project_id=$5 ORDER BY b.name COLLATE "C",b.id`,
				actor.TenantID(), metricBoardActorMember(actor), role == "admin", resolved.SpaceID, resolved.ProjectID)
		}
		boards, err := scanRows(rows, err, scanMetricBoard)
		if err != nil {
			return nil, err
		}
		for i := range boards {
			projectMetricBoardForReader(&boards[i])
		}
		return sliceOrEmpty(boards), nil
	})
}

func (s *Service) MetricBoard(ctx context.Context, actor Actor, id string) (MetricBoard, error) {
	return readValue(ctx, s, func(tx *sql.Tx) (MetricBoard, error) {
		board, err := s.findMetricBoard(ctx, tx, actor, id, false)
		if err != nil {
			return MetricBoard{}, err
		}
		projectMetricBoardForReader(&board)
		return board, nil
	})
}

func (s *Service) CreateMetricBoard(ctx context.Context, actor Actor, scope MetricBoardScope, input MetricBoardInput) (MetricBoard, error) {
	if actor.IsApplication() {
		return MetricBoard{}, applicationOperationForbidden()
	}
	if err := validateMetricBoardScope(scope); err != nil {
		return MetricBoard{}, err
	}
	if input.Revision != 0 {
		return MetricBoard{}, invalid("invalid_metric_board", "新建度量看板时请省略修订号")
	}
	input, filters, err := normalizeMetricBoardInput(input)
	if err != nil {
		return MetricBoard{}, err
	}
	access := ViewAccessSettings{Mode: metricBoardDefaultAccessMode(scope)}
	if input.Access != nil {
		access, err = normalizeMetricBoardAccess(scope, *input.Access)
		if err != nil {
			return MetricBoard{}, err
		}
	}
	return writeValue(ctx, s, func(tx *sql.Tx) (MetricBoard, error) {
		if err := lockTenantDirectory(ctx, tx, actor.TenantID()); err != nil {
			return MetricBoard{}, err
		}
		resolved, role, err := s.resolveMetricBoardScope(ctx, tx, actor, scope, true)
		if err != nil {
			return MetricBoard{}, err
		}
		if role != "admin" {
			return MetricBoard{}, metricBoardAdminError(resolved, false)
		}
		id, err := newSystemID()
		if err != nil {
			return MetricBoard{}, err
		}
		board := MetricBoard{
			MetricBoardScope: resolved,
			ID:               id,
			Name:             input.Name,
			Filters:          input.Filters,
			Revision:         1,
			AccessMode:       access.Mode,
			CanEdit:          true,
			CanDelete:        true,
			CanManageAccess:  true,
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO metric_boards (tenant_id,id,space_id,project_id,name,filters,access_mode,created_by_member_id,updated_by_member_id)
			VALUES ($1,$2,$3,NULLIF($4,''),$5,$6,$7,$8,$8)`,
			actor.TenantID(), board.ID, board.SpaceID, board.ProjectID, board.Name, string(filters), board.AccessMode, actor.MemberID()); err != nil {
			return MetricBoard{}, err
		}
		if err := s.writeCatalogSearchTitle(ctx, tx, actor.TenantID(), board.ProjectID, "dashboard", board.ID, board.Name); err != nil {
			return MetricBoard{}, err
		}
		if err := replaceMetricBoardGrants(ctx, tx, actor.TenantID(), board, ViewAccessSettings{}, access); err != nil {
			return MetricBoard{}, err
		}
		if err := s.appendMetricBoardEvent(ctx, tx, actor, board, "created"); err != nil {
			return MetricBoard{}, err
		}
		return board, nil
	})
}

func (s *Service) UpdateMetricBoard(ctx context.Context, actor Actor, id string, input MetricBoardInput) (MetricBoard, error) {
	if actor.IsApplication() {
		return MetricBoard{}, applicationOperationForbidden()
	}
	if input.Revision < 1 || input.Access != nil {
		return MetricBoard{}, invalid("invalid_metric_board", "请选择当前度量看板修订号，授权须通过权限接口修改")
	}
	input, filters, err := normalizeMetricBoardInput(input)
	if err != nil {
		return MetricBoard{}, err
	}
	return writeValue(ctx, s, func(tx *sql.Tx) (MetricBoard, error) {
		board, err := s.findMetricBoard(ctx, tx, actor, id, true)
		if err != nil {
			return MetricBoard{}, err
		}
		if board.Revision != input.Revision {
			return MetricBoard{}, staleMetricBoardRevision()
		}
		if board.Name == input.Name && sameDefinition(board.Filters, input.Filters) {
			return board, nil
		}
		err = tx.QueryRowContext(ctx, `UPDATE metric_boards SET name=$4,filters=$5,updated_by_member_id=$6,revision=revision+1,
			search_metadata_changed_at=CASE WHEN name IS DISTINCT FROM $4
				THEN `+searchMetadataChangeClockSQL+` ELSE search_metadata_changed_at END
			WHERE (tenant_id,id,revision)=($1,$2,$3) AND deleted_at IS NULL RETURNING revision`,
			actor.TenantID(), id, board.Revision, input.Name, string(filters), actor.MemberID()).Scan(&board.Revision)
		if errors.Is(err, sql.ErrNoRows) {
			return MetricBoard{}, staleMetricBoardRevision()
		}
		if err != nil {
			return MetricBoard{}, err
		}
		if board.Name != input.Name {
			if err := s.writeCatalogSearchTitle(ctx, tx, actor.TenantID(), board.ProjectID, "dashboard", board.ID, input.Name); err != nil {
				return MetricBoard{}, err
			}
		}
		board.Name, board.Filters = input.Name, input.Filters
		if err := s.appendMetricBoardEvent(ctx, tx, actor, board, "updated"); err != nil {
			return MetricBoard{}, err
		}
		return board, nil
	})
}

func (s *Service) DeleteMetricBoard(ctx context.Context, actor Actor, id string, revision int64) error {
	if actor.IsApplication() {
		return applicationOperationForbidden()
	}
	if revision < 1 {
		return invalid("invalid_metric_board", "请选择当前度量看板修订号")
	}
	return s.tx.ReadWrite(ctx, func(tx *sql.Tx) error {
		board, err := s.findMetricBoard(ctx, tx, actor, id, true)
		if err != nil {
			return err
		}
		if !board.CanDelete {
			return metricBoardAdminError(board.MetricBoardScope, false)
		}
		if board.Revision != revision {
			return staleMetricBoardRevision()
		}
		err = tx.QueryRowContext(ctx, `UPDATE metric_boards SET deleted_at=clock_timestamp(),deleted_by_member_id=$4,
			updated_by_member_id=$4,revision=revision+1,search_metadata_changed_at=`+searchMetadataChangeClockSQL+`
			WHERE (tenant_id,id,revision)=($1,$2,$3) AND deleted_at IS NULL RETURNING revision`,
			actor.TenantID(), id, revision, actor.MemberID()).Scan(&board.Revision)
		if errors.Is(err, sql.ErrNoRows) {
			return staleMetricBoardRevision()
		}
		if err != nil {
			return err
		}
		if err := s.writeCatalogSearchTitle(ctx, tx, actor.TenantID(), board.ProjectID, "dashboard", board.ID, ""); err != nil {
			return err
		}
		return s.appendMetricBoardEvent(ctx, tx, actor, board, "deleted")
	})
}

func (s *Service) MetricBoardRecycleBin(ctx context.Context, actor Actor, scope MetricBoardScope, input RecordPageQuery) (MetricBoardRecycleBinPage, error) {
	if actor.IsApplication() {
		return MetricBoardRecycleBinPage{}, applicationOperationForbidden()
	}
	if err := validateMetricBoardScope(scope); err != nil {
		return MetricBoardRecycleBinPage{}, err
	}
	limit, position, err := recycleBinPagination(input, actor, "metric_board", scope.SpaceID+"/"+scope.ProjectID)
	if err != nil {
		return MetricBoardRecycleBinPage{}, err
	}
	if position.DeletedAt != nil && !ValidMetricBoardID(position.ID) {
		return MetricBoardRecycleBinPage{}, invalid("invalid_cursor", "回收站分页标识无效")
	}
	return readValue(ctx, s, func(tx *sql.Tx) (MetricBoardRecycleBinPage, error) {
		resolved, role, err := s.resolveMetricBoardScope(ctx, tx, actor, scope, false)
		if err != nil {
			return MetricBoardRecycleBinPage{}, err
		}
		if role != "admin" {
			return MetricBoardRecycleBinPage{}, metricBoardAdminError(resolved, false)
		}
		var rows *sql.Rows
		if resolved.ProjectID == "" {
			rows, err = tx.QueryContext(ctx, metricBoardRecycleSelectSQL+` AND space_id=$2
				AND ($3::timestamptz IS NULL OR (deleted_at,id)<($3,NULLIF($4,'')::uuid))
				AND project_id IS NULL ORDER BY deleted_at DESC,id DESC LIMIT $5`,
				actor.TenantID(), resolved.SpaceID, position.DeletedAt, position.ID, limit+1)
		} else {
			rows, err = tx.QueryContext(ctx, metricBoardRecycleSelectSQL+` AND space_id=$2
				AND ($3::timestamptz IS NULL OR (deleted_at,id)<($3,NULLIF($4,'')::uuid))
				AND project_id=$6 ORDER BY deleted_at DESC,id DESC LIMIT $5`,
				actor.TenantID(), resolved.SpaceID, position.DeletedAt, position.ID, limit+1, resolved.ProjectID)
		}
		items, err := scanRows(rows, err, scanMetricBoardRecycleEntry)
		if err != nil {
			return MetricBoardRecycleBinPage{}, err
		}
		page := MetricBoardRecycleBinPage{Items: sliceOrEmpty(items)}
		if len(items) > limit {
			page.Items = items[:limit]
			last := page.Items[limit-1]
			page.NextCursor, err = recycleBinCursor(position.Scope, last.ID, *last.DeletedAt)
			if err != nil {
				return MetricBoardRecycleBinPage{}, err
			}
		}
		return page, nil
	})
}

func (s *Service) RestoreMetricBoardFromRecycleBin(ctx context.Context, actor Actor, id string, revision int64) (MetricBoardRecycleBinEntry, error) {
	if actor.IsApplication() {
		return MetricBoardRecycleBinEntry{}, applicationOperationForbidden()
	}
	if !ValidMetricBoardID(id) || revision < 1 {
		return MetricBoardRecycleBinEntry{}, invalid("invalid_metric_board", "请选择有效的度量看板和当前修订号")
	}
	return writeValue(ctx, s, func(tx *sql.Tx) (MetricBoardRecycleBinEntry, error) {
		if err := lockTenantDirectory(ctx, tx, actor.TenantID()); err != nil {
			return MetricBoardRecycleBinEntry{}, err
		}
		scope, err := readMetricBoardScope(ctx, tx, actor.TenantID(), id, true)
		if err != nil {
			return MetricBoardRecycleBinEntry{}, err
		}
		resolved, role, err := s.resolveMetricBoardScope(ctx, tx, actor, scope, true)
		if err != nil {
			return MetricBoardRecycleBinEntry{}, metricBoardScopeError(err)
		}
		if role != "admin" {
			return MetricBoardRecycleBinEntry{}, metricBoardAdminError(resolved, false)
		}
		entry, err := scanMetricBoardRecycleEntry(tx.QueryRowContext(ctx, metricBoardRecycleSelectSQL+`
			AND (id,space_id)=($2,$3) AND project_id IS NOT DISTINCT FROM NULLIF($4,'') FOR UPDATE`,
			actor.TenantID(), id, resolved.SpaceID, resolved.ProjectID))
		if errors.Is(err, sql.ErrNoRows) {
			return MetricBoardRecycleBinEntry{}, metricBoardMissing()
		}
		if err != nil {
			return MetricBoardRecycleBinEntry{}, err
		}
		if entry.Revision != revision {
			return MetricBoardRecycleBinEntry{}, staleMetricBoardRevision()
		}
		err = tx.QueryRowContext(ctx, `UPDATE metric_boards SET deleted_at=NULL,deleted_by_member_id=NULL,updated_by_member_id=$4,revision=revision+1,
			search_metadata_changed_at=`+searchMetadataChangeClockSQL+`
			WHERE (tenant_id,id,revision)=($1,$2,$3) AND deleted_at IS NOT NULL RETURNING revision`,
			actor.TenantID(), id, revision, actor.MemberID()).Scan(&entry.Revision)
		if errors.Is(err, sql.ErrNoRows) {
			return MetricBoardRecycleBinEntry{}, staleMetricBoardRevision()
		}
		if err != nil {
			return MetricBoardRecycleBinEntry{}, err
		}
		if err := s.writeCatalogSearchTitle(ctx, tx, actor.TenantID(), entry.ProjectID, "dashboard", entry.ID, entry.Name); err != nil {
			return MetricBoardRecycleBinEntry{}, err
		}
		board := MetricBoard{MetricBoardScope: entry.MetricBoardScope, ID: entry.ID, Name: entry.Name, Revision: entry.Revision}
		if err := s.appendMetricBoardEvent(ctx, tx, actor, board, "restored"); err != nil {
			return MetricBoardRecycleBinEntry{}, err
		}
		return entry, nil
	})
}

func (s *Service) MetricBoardAccess(ctx context.Context, actor Actor, id string) (ViewAccessInput, error) {
	if actor.IsApplication() {
		return ViewAccessInput{}, applicationOperationForbidden()
	}
	return readValue(ctx, s, func(tx *sql.Tx) (ViewAccessInput, error) {
		board, err := s.findMetricBoard(ctx, tx, actor, id, false)
		if err != nil {
			return ViewAccessInput{}, err
		}
		if !board.CanManageAccess {
			return ViewAccessInput{}, metricBoardAdminError(board.MetricBoardScope, false)
		}
		return readMetricBoardAccess(ctx, tx, actor.TenantID(), board)
	})
}

func (s *Service) UpdateMetricBoardAccess(ctx context.Context, actor Actor, id string, input ViewAccessInput) (ViewAccessInput, error) {
	if actor.IsApplication() {
		return ViewAccessInput{}, applicationOperationForbidden()
	}
	if input.Revision < 1 {
		return ViewAccessInput{}, invalid("invalid_metric_board", "请选择当前度量看板修订号")
	}
	return writeValue(ctx, s, func(tx *sql.Tx) (ViewAccessInput, error) {
		board, err := s.findMetricBoard(ctx, tx, actor, id, true)
		if err != nil {
			return ViewAccessInput{}, err
		}
		if !board.CanManageAccess {
			return ViewAccessInput{}, metricBoardAdminError(board.MetricBoardScope, false)
		}
		if board.Revision != input.Revision {
			return ViewAccessInput{}, staleMetricBoardRevision()
		}
		settings, err := normalizeMetricBoardAccess(board.MetricBoardScope, input.ViewAccessSettings)
		if err != nil {
			return ViewAccessInput{}, err
		}
		current, err := readMetricBoardAccess(ctx, tx, actor.TenantID(), board)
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
			return current, nil
		}
		if err := replaceMetricBoardGrants(ctx, tx, actor.TenantID(), board, current.ViewAccessSettings, settings); err != nil {
			return ViewAccessInput{}, err
		}
		err = tx.QueryRowContext(ctx, `UPDATE metric_boards SET access_mode=$4,updated_by_member_id=$5,revision=revision+1
			WHERE (tenant_id,id,revision)=($1,$2,$3) AND deleted_at IS NULL RETURNING revision`,
			actor.TenantID(), id, board.Revision, settings.Mode, actor.MemberID()).Scan(&board.Revision)
		if errors.Is(err, sql.ErrNoRows) {
			return ViewAccessInput{}, staleMetricBoardRevision()
		}
		if err != nil {
			return ViewAccessInput{}, err
		}
		if err := s.appendMetricBoardEvent(ctx, tx, actor, board, "access_updated"); err != nil {
			return ViewAccessInput{}, err
		}
		return ViewAccessInput{ViewAccessSettings: settings, Revision: board.Revision}, nil
	})
}

func readMetricBoardAccess(ctx context.Context, tx *sql.Tx, tenantID string, board MetricBoard) (ViewAccessInput, error) {
	memberRows, err := tx.QueryContext(ctx, `SELECT member_id,role FROM metric_board_member_grants
		WHERE (tenant_id,board_id)=($1,$2) ORDER BY member_id COLLATE "C"`, tenantID, board.ID)
	members, err := scanRows(memberRows, err, func(row scanner) (ViewAccessGrant, error) {
		var grant ViewAccessGrant
		err := row.Scan(&grant.MemberID, &grant.Role)
		return grant, err
	})
	if err != nil {
		return ViewAccessInput{}, err
	}
	groupRows, err := tx.QueryContext(ctx, `SELECT group_id,role FROM metric_board_group_grants
		WHERE (tenant_id,board_id)=($1,$2) ORDER BY group_id COLLATE "C"`, tenantID, board.ID)
	groups, err := scanRows(groupRows, err, func(row scanner) (ViewAccessGroupGrant, error) {
		var grant ViewAccessGroupGrant
		err := row.Scan(&grant.GroupID, &grant.Role)
		return grant, err
	})
	if err != nil {
		return ViewAccessInput{}, err
	}
	return ViewAccessInput{
		ViewAccessSettings: ViewAccessSettings{Mode: board.AccessMode, Grants: sliceOrEmpty(members), GroupGrants: groups},
		Revision:           board.Revision,
	}, nil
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
