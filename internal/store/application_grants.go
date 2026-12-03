package store

import (
	"context"
	"database/sql"
	"strings"

	"ones.local/backend/internal/authz"
)

type ApplicationProjectGrant struct {
	InstallationID string `json:"installationId"`
	ProjectID      string `json:"projectId"`
	Role           string `json:"role"`
}

func scanApplicationProjectGrant(row scanner) (ApplicationProjectGrant, error) {
	var grant ApplicationProjectGrant
	err := row.Scan(&grant.InstallationID, &grant.ProjectID, &grant.Role)
	return grant, err
}

func (s *Store) ApplicationProjectGrants(ctx context.Context, actor Principal, installationID string) ([]ApplicationProjectGrant, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	scope, err := authorizeApplicationManagement(ctx, tx, actor, false)
	if err != nil {
		return nil, err
	}
	if _, err := findApplicationInstallation(ctx, scope.Transaction(), scope.TenantID(), installationID, false, false); err != nil {
		return nil, err
	}
	grants, err := queryRows(ctx, scope.Transaction(), scanApplicationProjectGrant, `SELECT g.installation_id, g.project_id, g.role FROM application_project_grants g
		JOIN active_projects p ON (p.tenant_id, p.id) = (g.tenant_id, g.project_id)
		WHERE g.tenant_id = $1 AND g.installation_id = $2 ORDER BY g.project_id`, scope.TenantID(), installationID)
	if err != nil {
		return nil, err
	}
	return grants, tx.Commit()
}

func (s *Store) SetApplicationProjectGrant(ctx context.Context, actor Principal, installationID, projectID, role string) (ApplicationProjectGrant, error) {
	if role != "viewer" && role != "editor" {
		return ApplicationProjectGrant{}, invalid("invalid_application_project_role", "应用项目权限只能是观察者或编辑者")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return ApplicationProjectGrant{}, err
	}
	defer tx.Rollback()
	scope, install, err := lockApplicationProjectGrant(ctx, tx, actor, installationID, projectID)
	if err != nil {
		return ApplicationProjectGrant{}, err
	}
	result, err := scope.Transaction().ExecContext(ctx, `INSERT INTO application_project_grants (tenant_id, installation_id, project_id, role)
		VALUES ($1, $2, $3, $4)
		ON CONFLICT (tenant_id, installation_id, project_id) DO UPDATE SET role = excluded.role
		WHERE application_project_grants.role IS DISTINCT FROM excluded.role`, scope.TenantID(), install.ID, scope.ProjectID(), role)
	if err != nil {
		return ApplicationProjectGrant{}, err
	}
	changed, err := result.RowsAffected()
	if err != nil {
		return ApplicationProjectGrant{}, err
	}
	if changed > 0 {
		if err := appendApplicationManagementAudit(ctx, tx, actor, "application.project_granted", install.ApplicationID, install.ID, scope.ProjectID(),
			map[string]any{"role": role}); err != nil {
			return ApplicationProjectGrant{}, err
		}
	}
	if err := tx.Commit(); err != nil {
		return ApplicationProjectGrant{}, err
	}
	return ApplicationProjectGrant{InstallationID: install.ID, ProjectID: scope.ProjectID(), Role: role}, nil
}

func (s *Store) RemoveApplicationProjectGrant(ctx context.Context, actor Principal, installationID, projectID string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	scope, install, err := lockApplicationProjectGrant(ctx, tx, actor, installationID, projectID)
	if err != nil {
		return err
	}
	result, err := scope.Transaction().ExecContext(ctx, `DELETE FROM application_project_grants WHERE tenant_id = $1 AND installation_id = $2 AND project_id = $3`,
		scope.TenantID(), install.ID, scope.ProjectID())
	if err != nil {
		return err
	}
	changed, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if changed > 0 {
		if err := revokeEventSubscriptionsForGrant(ctx, scope.Transaction(), scope.TenantID(), install.ID, scope.ProjectID()); err != nil {
			return err
		}
		if err := appendApplicationManagementAudit(ctx, tx, actor, "application.project_grant_removed", install.ApplicationID, install.ID, scope.ProjectID(), nil); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func lockApplicationProjectGrant(ctx context.Context, tx *sql.Tx, actor Principal, installationID, projectID string) (authz.Context, ApplicationInstallation, error) {
	subject, err := lockTenantAdminSubject(ctx, tx, actor)
	if err != nil {
		return authz.Context{}, ApplicationInstallation{}, err
	}
	if projectID == "" || strings.TrimSpace(projectID) != projectID {
		return authz.Context{}, ApplicationInstallation{}, missing("project_not_found", "项目不存在或无法访问")
	}
	scope, err := authz.NewProjectContext(tx, subject, actor.TenantID, projectID, applicationProjectGrantManagePermission)
	if err != nil {
		return authz.Context{}, ApplicationInstallation{}, err
	}
	// Keep the project before the installation, as in application-authored record writes.
	if _, err := requireConfigAdmin(ctx, scope.Transaction(), actor, scope.ProjectID(), true); err != nil {
		return authz.Context{}, ApplicationInstallation{}, err
	}
	installation, err := findApplicationInstallation(ctx, scope.Transaction(), scope.TenantID(), installationID, true, false)
	return scope, installation, err
}
