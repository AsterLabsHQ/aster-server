package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"ones.local/backend/internal/authz"
)

type MetricBoardScope struct {
	SpaceID   string `json:"spaceId,omitempty"`
	ProjectID string `json:"projectId,omitempty"`
}

type MetricBoard struct {
	MetricBoardScope
	ID                string             `json:"id"`
	Name              string             `json:"name"`
	Filters           MetricBoardFilters `json:"filters,omitzero"`
	Revision          int64              `json:"revision"`
	AccessMode        string             `json:"accessMode"`
	CanEdit           bool               `json:"canEdit"`
	CanDelete         bool               `json:"canDelete"`
	CanManageAccess   bool               `json:"canManageAccess"`
	memberGrantDirect bool
}

type MetricBoardInput struct {
	Name     string              `json:"name"`
	Filters  MetricBoardFilters  `json:"filters"`
	Access   *ViewAccessSettings `json:"access,omitempty"`
	Revision int64               `json:"revision,omitempty"`
}

// ValidMetricBoardID reports whether id is a canonical UUIDv7 board identifier.
func ValidMetricBoardID(id string) bool {
	return validSystemID(id)
}

func validateMetricBoardScope(scope MetricBoardScope) error {
	if (scope.SpaceID == "") == (scope.ProjectID == "") ||
		(scope.SpaceID != "" && !configIdentifier.MatchString(scope.SpaceID)) ||
		(scope.ProjectID != "" && !configIdentifier.MatchString(scope.ProjectID)) {
		return invalid("invalid_metric_board", "请选择一个有效的空间或项目作为度量看板归属")
	}
	return nil
}

func (scope MetricBoardScope) defaultAccessMode() string {
	if scope.ProjectID != "" {
		return viewAccessProject
	}
	return panoramaAccessSpace
}

func (scope MetricBoardScope) adminError(collaboratorAllowed bool) error {
	message, code := "需要空间管理员权限", "space_admin_required"
	if scope.ProjectID != "" {
		message, code = "需要项目管理员权限", "project_admin_required"
	}
	if collaboratorAllowed {
		message = strings.TrimSuffix(message, "权限") + "或度量看板协作者权限"
	}
	return &Error{Code: code, Message: message, Status: 403}
}

func resolveMetricBoardScope(ctx context.Context, tx *sql.Tx, actor Principal, scope MetricBoardScope, write bool) (MetricBoardScope, string, error) {
	if actor.IsApplication() && (write || scope.ProjectID == "") {
		return MetricBoardScope{}, "", applicationOperationForbidden()
	}
	subject, err := recordAuthorizationSubject(actor)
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
		authorization, err := authz.NewSpaceContext(tx, subject, actor.TenantID, scope.SpaceID, permissionID)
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
	authorization, err := authz.NewProjectContext(tx, subject, actor.TenantID, scope.ProjectID, permissionID)
	if err != nil {
		return MetricBoardScope{}, "", err
	}
	if authorization.Subject().Kind() == authz.Installation {
		if _, err := applicationProjectRevision(ctx, authorization.Transaction(), actor, authorization.ProjectID(), authorization.Permission().InstallationScope, false); err != nil {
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
		// A space-local group can depend on members granted by the home space.
		// Lock that parent after the project, following project lifecycle order.
		if err := tx.QueryRowContext(ctx, `SELECT id FROM spaces WHERE (tenant_id,id)=($1,$2) AND deleted_at IS NULL FOR SHARE`,
			actor.TenantID, scope.SpaceID).Scan(&scope.SpaceID); err != nil {
			return MetricBoardScope{}, "", err
		}
	}
	return scope, role, nil
}

var metricBoardSelect = `SELECT b.id,b.space_id,COALESCE(b.project_id,''),b.name,b.filters,b.revision,b.access_mode,
	($3::boolean OR COALESCE(board_grant.role,'')='collaborator'),$3::boolean,$3::boolean,COALESCE(board_grant.is_direct,false)
	FROM metric_boards b` + metricBoardGrantJoinSQL("$2") + `
	WHERE b.tenant_id=$1 AND ` + metricBoardVisibilitySQL("$2", "$3")

func metricBoardGrantJoinSQL(memberExpression string) string {
	return fmt.Sprintf(` LEFT JOIN LATERAL (
		SELECT candidate.role,candidate.is_direct FROM (
			SELECT grant_row.role,true AS is_direct FROM metric_board_member_grants grant_row
			WHERE (grant_row.tenant_id,grant_row.board_id,grant_row.member_id)=(b.tenant_id,b.id,%[1]s)
			UNION ALL
			SELECT grant_row.role,false FROM metric_board_group_grants grant_row
			JOIN tenant_permission_groups g ON (g.tenant_id,g.id)=(grant_row.tenant_id,grant_row.group_id)
			JOIN tenant_permission_group_effective_members roster ON (roster.tenant_id,roster.group_id,roster.member_id)=(g.tenant_id,g.id,%[1]s)
			WHERE (grant_row.tenant_id,grant_row.board_id)=(b.tenant_id,b.id) AND g.active
			AND permission_group_space_allows(g.tenant_id,g.space_id,b.project_id,CASE WHEN b.project_id IS NULL THEN b.space_id END,%[1]s)
		) candidate ORDER BY (candidate.role='collaborator') DESC,candidate.is_direct DESC LIMIT 1
	) board_grant ON %[1]s<>''`, memberExpression)
}

func metricBoardVisibilitySQL(memberExpression, adminExpression string) string {
	return fmt.Sprintf(`b.deleted_at IS NULL
	AND (b.access_mode<>'restricted' OR (%[2]s)::boolean OR board_grant.role IS NOT NULL)
	AND (%[1]s<>'' OR b.access_mode='project')`, memberExpression, adminExpression)
}

func scanMetricBoard(row scanner) (MetricBoard, error) {
	var board MetricBoard
	var filters []byte
	if err := row.Scan(&board.ID, &board.SpaceID, &board.ProjectID, &board.Name, &filters, &board.Revision,
		&board.AccessMode, &board.CanEdit, &board.CanDelete, &board.CanManageAccess, &board.memberGrantDirect); err != nil {
		return MetricBoard{}, err
	}
	err := json.Unmarshal(filters, &board.Filters)
	return board, err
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

// findMetricBoard returns full settings after scope and board access checks.
// For writes the caller must enter before locking any board or group rows.
func findMetricBoard(ctx context.Context, tx *sql.Tx, actor Principal, id string, write bool) (MetricBoard, error) {
	if !ValidMetricBoardID(id) {
		return MetricBoard{}, invalid("invalid_metric_board", "请选择有效的度量看板")
	}
	if write && actor.IsApplication() {
		return MetricBoard{}, applicationOperationForbidden()
	}
	authorization, err := metricTenantLookup(tx, actor, "metric_board.lookup")
	if err != nil {
		return MetricBoard{}, metricBoardScopeError(err)
	}
	installation := authorization.Subject().Kind() == authz.Installation
	if installation {
		if err := appInstallationAccess(ctx, authorization.Transaction(), actor, authorization.Permission().InstallationScope, false); err != nil {
			return MetricBoard{}, err
		}
	}
	if write {
		if err := lockTenantDirectory(ctx, tx, actor.TenantID, false); err != nil {
			return MetricBoard{}, err
		}
	}
	scope, err := readMetricBoardScope(ctx, authorization.Transaction(), authorization.TenantID(), id, false)
	if err != nil {
		return MetricBoard{}, err
	}
	if installation && scope.ProjectID == "" {
		if read := metricDigestChartReadFrom(ctx); read != nil {
			return read.findSpaceBoard(ctx, tx, actor, id, scope.SpaceID)
		}
		return MetricBoard{}, metricBoardMissing()
	}
	scope, role, err := resolveMetricBoardScope(ctx, tx, actor, scope, write)
	if err != nil {
		return MetricBoard{}, metricBoardScopeError(err)
	}
	query := metricBoardSelect + ` AND (b.id,b.space_id)=($4,$5) AND b.project_id IS NOT DISTINCT FROM NULLIF($6,'')`
	if write {
		query += ` FOR UPDATE OF b`
	}
	board, err := scanMetricBoard(tx.QueryRowContext(ctx, query,
		authorization.TenantID(), authorization.Subject().MemberID(), role == "admin", id, scope.SpaceID, scope.ProjectID))
	if errors.Is(err, sql.ErrNoRows) {
		return MetricBoard{}, metricBoardMissing()
	}
	if err != nil {
		return MetricBoard{}, err
	}
	if write {
		if !board.CanEdit {
			return MetricBoard{}, scope.adminError(true)
		}
		if !board.CanManageAccess && !board.memberGrantDirect {
			if err := lockMetricBoardGroupCollaborator(ctx, tx, actor, board); err != nil {
				return MetricBoard{}, err
			}
		}
	}
	return board, nil
}

func metricBoardActorMember(actor Principal) string {
	if actor.IsApplication() {
		return ""
	}
	return actor.MemberID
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

func (s *Store) MetricBoards(ctx context.Context, actor Principal, scope MetricBoardScope) ([]MetricBoard, error) {
	if err := validateMetricBoardScope(scope); err != nil {
		return nil, err
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	scope, role, err := resolveMetricBoardScope(ctx, tx, actor, scope, false)
	if err != nil {
		return nil, err
	}
	query := metricBoardSelect + ` AND b.space_id=$4`
	args := []any{actor.TenantID, metricBoardActorMember(actor), role == "admin", scope.SpaceID}
	if scope.ProjectID == "" {
		query += ` AND b.project_id IS NULL`
	} else {
		query += ` AND b.project_id=$5`
		args = append(args, scope.ProjectID)
	}
	boards, err := queryRows(ctx, tx, scanMetricBoard, query+` ORDER BY b.name COLLATE "C",b.id`, args...)
	if err != nil {
		return nil, err
	}
	for i := range boards {
		projectMetricBoardForReader(&boards[i])
	}
	return sliceOrEmpty(boards), tx.Commit()
}

func (s *Store) MetricBoard(ctx context.Context, actor Principal, id string) (MetricBoard, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return MetricBoard{}, err
	}
	defer tx.Rollback()
	board, err := findMetricBoard(ctx, tx, actor, id, false)
	if err != nil {
		return MetricBoard{}, err
	}
	projectMetricBoardForReader(&board)
	return board, tx.Commit()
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

func (s *Store) CreateMetricBoard(ctx context.Context, actor Principal, scope MetricBoardScope, input MetricBoardInput) (MetricBoard, error) {
	ctx = s.withSearchWriter(ctx)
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
	access := ViewAccessSettings{Mode: scope.defaultAccessMode()}
	if input.Access != nil {
		access, err = normalizeMetricBoardAccess(scope, *input.Access)
		if err != nil {
			return MetricBoard{}, err
		}
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return MetricBoard{}, err
	}
	defer tx.Rollback()
	if err := lockTenantDirectory(ctx, tx, actor.TenantID, false); err != nil {
		return MetricBoard{}, err
	}
	scope, role, err := resolveMetricBoardScope(ctx, tx, actor, scope, true)
	if err != nil {
		return MetricBoard{}, err
	}
	if role != "admin" {
		return MetricBoard{}, scope.adminError(false)
	}
	id, err := newSystemID()
	if err != nil {
		return MetricBoard{}, err
	}
	board := MetricBoard{MetricBoardScope: scope, ID: id, Name: input.Name, Filters: input.Filters, Revision: 1,
		AccessMode: access.Mode, CanEdit: true, CanDelete: true, CanManageAccess: true}
	if _, err := tx.ExecContext(ctx, `INSERT INTO metric_boards (tenant_id,id,space_id,project_id,name,filters,access_mode,created_by_member_id,updated_by_member_id)
		VALUES ($1,$2,$3,NULLIF($4,''),$5,$6,$7,$8,$8)`, actor.TenantID, board.ID, board.SpaceID, board.ProjectID,
		board.Name, string(filters), board.AccessMode, actor.MemberID); err != nil {
		return MetricBoard{}, err
	}
	if err := writeCatalogSearchTitle(ctx, tx, actor.TenantID, board.ProjectID, "dashboard", board.ID, board.Name); err != nil {
		return MetricBoard{}, err
	}
	if err := replaceMetricBoardGrants(ctx, tx, actor.TenantID, board, ViewAccessSettings{}, access); err != nil {
		return MetricBoard{}, err
	}
	if err := s.appendMetricBoardEvent(ctx, tx, actor, board, "created"); err != nil {
		return MetricBoard{}, err
	}
	return board, tx.Commit()
}

func (s *Store) UpdateMetricBoard(ctx context.Context, actor Principal, id string, input MetricBoardInput) (MetricBoard, error) {
	ctx = s.withSearchWriter(ctx)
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
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return MetricBoard{}, err
	}
	defer tx.Rollback()
	board, err := findMetricBoard(ctx, tx, actor, id, true)
	if err != nil {
		return MetricBoard{}, err
	}
	if board.Revision != input.Revision {
		return MetricBoard{}, staleMetricBoardRevision()
	}
	if board.Name == input.Name && sameDefinition(board.Filters, input.Filters) {
		return board, tx.Commit()
	}
	err = tx.QueryRowContext(ctx, `UPDATE metric_boards SET name=$4,filters=$5,updated_by_member_id=$6,revision=revision+1
		WHERE (tenant_id,id,revision)=($1,$2,$3) AND deleted_at IS NULL RETURNING revision`,
		actor.TenantID, id, board.Revision, input.Name, string(filters), actor.MemberID).Scan(&board.Revision)
	if errors.Is(err, sql.ErrNoRows) {
		return MetricBoard{}, staleMetricBoardRevision()
	}
	if err != nil {
		return MetricBoard{}, err
	}
	if board.Name != input.Name {
		if err := writeCatalogSearchTitle(ctx, tx, actor.TenantID, board.ProjectID, "dashboard", board.ID, input.Name); err != nil {
			return MetricBoard{}, err
		}
	}
	board.Name, board.Filters = input.Name, input.Filters
	if err := s.appendMetricBoardEvent(ctx, tx, actor, board, "updated"); err != nil {
		return MetricBoard{}, err
	}
	return board, tx.Commit()
}

func (s *Store) appendMetricBoardEvent(ctx context.Context, tx *sql.Tx, actor Principal, board MetricBoard, action string) error {
	resource := eventResource{Type: "metric_board", ID: board.ID, Revision: board.Revision}
	data := map[string]any{"boardId": board.ID, "revision": board.Revision}
	if board.ProjectID != "" {
		return appendEvent(ctx, tx, actor, board.ProjectID, "project.metric_board_"+action, resource, data)
	}
	return s.appendSpaceEvent(ctx, tx, actor, board.SpaceID, "space.metric_board_"+action, resource, time.Now().UTC(), data, data)
}
