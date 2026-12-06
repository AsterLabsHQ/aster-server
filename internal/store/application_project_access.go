package store

import (
	"context"
	"database/sql"
	"errors"
)

func applicationOperationForbidden() error {
	return &Error{Code: "application_operation_forbidden", Message: "应用身份不能执行此操作", Status: 403}
}

func projectRevisionForScope(ctx context.Context, tx *sql.Tx, actor Principal, projectID, applicationScope string, write bool) (int64, error) {
	if actor.IsApplication() && applicationScope != "" {
		return applicationProjectRevision(ctx, tx, actor, projectID, applicationScope, write)
	}
	_, revision, err := projectAccess(ctx, tx, actor, projectID, write)
	return revision, err
}

// AuthorizeProjectBusinessLinesTx checks live project and installation access.
func AuthorizeProjectBusinessLinesTx(ctx context.Context, tx *sql.Tx, actor Principal, projectID string) error {
	_, err := projectRevisionForScope(ctx, tx, actor, projectID, ApplicationScopeWorkItemsRead, false)
	return err
}

func applicationProjectRevision(ctx context.Context, tx *sql.Tx, actor Principal, projectID, scope string, write bool) (int64, error) {
	if read := metricDigestChartReadFrom(ctx); read != nil {
		if err := read.requireProject(tx, actor, projectID, scope, write); err != nil {
			return 0, err
		}
	}
	if execution := automationExecutionForActor(ctx, actor); execution != nil {
		// Only the worker's action command can perform a mutation.
		if write {
			return 0, automationAuthorityUnavailable()
		}
		return automationProjectAccess(ctx, execution, tx, actor, projectID, scope)
	}
	if execution := recordImportApplicationExecutionFrom(ctx); execution != nil {
		if err := execution.requireProject(tx, actor, projectID, write); err != nil {
			return 0, err
		}
	}
	found := true
	if write {
		// Match grant changes and other command paths by locking the project before the installation.
		var id string
		err := tx.QueryRowContext(ctx, `SELECT p.id FROM projects p JOIN application_project_grants g
			ON (g.tenant_id, g.project_id) = (p.tenant_id, p.id)
			WHERE p.tenant_id = $1 AND p.id = $2 AND project_scope_is_active(p.tenant_id,p.id) AND g.installation_id = $3 FOR UPDATE OF p`,
			actor.TenantID, projectID, actor.InstallationID).Scan(&id)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return 0, err
		}
		found = err == nil
	}
	if err := appInstallationAccess(ctx, tx, actor, scope, write && found); err != nil {
		return 0, err
	}
	if !found {
		return 0, missing("project_not_found", "项目不存在或无法访问")
	}
	var revision int64
	var role string
	err := tx.QueryRowContext(ctx, `SELECT COALESCE(p.current_config_revision, 0), grant_role.role
		FROM active_projects p JOIN application_project_grants grant_role
			ON (grant_role.tenant_id, grant_role.project_id) = (p.tenant_id, p.id)
		WHERE p.tenant_id = $1 AND p.id = $2 AND grant_role.installation_id = $3`,
		actor.TenantID, projectID, actor.InstallationID).Scan(&revision, &role)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, missing("project_not_found", "项目不存在或无法访问")
	}
	if err != nil {
		return 0, err
	}
	if write && role != "editor" {
		return 0, &Error{Code: "project_read_only", Message: "当前应用没有项目写权限", Status: 403}
	}
	return revision, nil
}

func (s *Store) applicationProjects(ctx context.Context, actor Principal) ([]Project, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if err := appInstallationAccess(ctx, tx, actor, ApplicationScopeProjectsRead, false); err != nil {
		return nil, err
	}
	projects, err := queryRows(ctx, tx, scanProject, `SELECT `+projectRowColumns+`
		FROM application_project_grants g JOIN active_projects p ON (p.tenant_id, p.id) = (g.tenant_id, g.project_id)
		WHERE g.tenant_id = $1 AND g.installation_id = $2 ORDER BY p.name, p.id`, actor.TenantID, actor.InstallationID)
	if err != nil {
		return nil, err
	}
	return projects, tx.Commit()
}
