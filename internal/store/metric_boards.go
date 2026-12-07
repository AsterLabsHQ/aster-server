package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"ones.local/backend/internal/authz"
	"ones.local/backend/internal/viewskit"
)

type (
	MetricBoardScope = viewskit.MetricBoardScope
	MetricBoard      = viewskit.MetricBoard
	MetricBoardInput = viewskit.MetricBoardInput
)

// ValidMetricBoardID reports whether id is a canonical UUIDv7 board identifier.
func ValidMetricBoardID(id string) bool {
	return viewskit.ValidMetricBoardID(id)
}

func metricBoardAdminError(scope MetricBoardScope, collaboratorAllowed bool) error {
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
		&board.AccessMode, &board.CanEdit, &board.CanDelete, &board.CanManageAccess, &board.MemberGrantDirect); err != nil {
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

func metricBoardScopeError(err error) error {
	var problem *Error
	if errors.As(err, &problem) && (problem.Code == "space_not_found" || problem.Code == "project_not_found") {
		return metricBoardMissing()
	}
	return err
}

func metricBoardMissing() error {
	return missing("metric_board_not_found", "度量看板不存在或无法访问")
}
