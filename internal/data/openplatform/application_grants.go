package openplatform

import (
	"context"
	"database/sql"
	"strings"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	openplatformbiz "github.com/AsterLabsHQ/aster-server/internal/biz/openplatform"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
)

func scanApplicationProjectGrant(row platformdb.RowScanner) (openplatformbiz.ApplicationProjectGrant, error) {
	var grant openplatformbiz.ApplicationProjectGrant
	err := row.Scan(&grant.InstallationID, &grant.ProjectID, &grant.Role)
	return grant, err
}

func (s *Service) ApplicationProjectGrants(ctx context.Context, subject authz.Subject, installationID string) ([]openplatformbiz.ApplicationProjectGrant, error) {
	var grants []openplatformbiz.ApplicationProjectGrant
	err := s.tx.ReadOnly(ctx, func(tx *sql.Tx) error {
		scope, err := authorizeApplicationManagement(ctx, tx, subject, false)
		if err != nil {
			return err
		}
		if _, err := findApplicationInstallation(ctx, tx, scope.TenantID(), installationID, false, false); err != nil {
			return err
		}
		rows, err := tx.QueryContext(ctx, `SELECT g.installation_id, g.project_id, g.role FROM application_project_grants g
			JOIN active_projects p ON (p.tenant_id, p.id) = (g.tenant_id, g.project_id)
			WHERE g.tenant_id = $1 AND g.installation_id = $2 ORDER BY g.project_id`, scope.TenantID(), installationID)
		if err != nil {
			return err
		}
		grants, err = platformdb.ScanRows(rows, scanApplicationProjectGrant)
		return err
	})
	return grants, err
}

func (s *Service) SetApplicationProjectGrant(ctx context.Context, subject authz.Subject, requestID, installationID, projectID, role string) (openplatformbiz.ApplicationProjectGrant, error) {
	if role != "viewer" && role != "editor" {
		return openplatformbiz.ApplicationProjectGrant{}, errs.Invalid("invalid_application_project_role", "应用项目权限只能是观察者或编辑者")
	}
	var grant openplatformbiz.ApplicationProjectGrant
	err := s.tx.ReadWrite(ctx, func(tx *sql.Tx) error {
		scope, install, err := lockApplicationProjectGrant(ctx, tx, subject, installationID, projectID)
		if err != nil {
			return err
		}
		result, err := tx.ExecContext(ctx, `INSERT INTO application_project_grants (tenant_id, installation_id, project_id, role)
			VALUES ($1, $2, $3, $4)
			ON CONFLICT (tenant_id, installation_id, project_id) DO UPDATE SET role = excluded.role
			WHERE application_project_grants.role IS DISTINCT FROM excluded.role`, scope.TenantID(), install.ID, scope.ProjectID(), role)
		if err != nil {
			return err
		}
		changed, err := result.RowsAffected()
		if err != nil {
			return err
		}
		if changed > 0 {
			if err := appendApplicationManagementAudit(ctx, tx, subject, requestID, "application.project_granted", install.ApplicationID, install.ID, scope.ProjectID(),
				map[string]any{"role": role}); err != nil {
				return err
			}
		}
		grant = openplatformbiz.ApplicationProjectGrant{InstallationID: install.ID, ProjectID: scope.ProjectID(), Role: role}
		return nil
	})
	if err != nil {
		return openplatformbiz.ApplicationProjectGrant{}, err
	}
	return grant, nil
}

func (s *Service) RemoveApplicationProjectGrant(ctx context.Context, subject authz.Subject, requestID, installationID, projectID string) error {
	return s.tx.ReadWrite(ctx, func(tx *sql.Tx) error {
		scope, install, err := lockApplicationProjectGrant(ctx, tx, subject, installationID, projectID)
		if err != nil {
			return err
		}
		result, err := tx.ExecContext(ctx, `DELETE FROM application_project_grants WHERE tenant_id = $1 AND installation_id = $2 AND project_id = $3`,
			scope.TenantID(), install.ID, scope.ProjectID())
		if err != nil {
			return err
		}
		changed, err := result.RowsAffected()
		if err != nil || changed == 0 {
			return err
		}
		if err := revokeEventSubscriptionsForGrant(ctx, tx, scope.TenantID(), install.ID, scope.ProjectID()); err != nil {
			return err
		}
		return appendApplicationManagementAudit(ctx, tx, subject, requestID, "application.project_grant_removed", install.ApplicationID, install.ID, scope.ProjectID(), nil)
	})
}

func lockApplicationProjectGrant(ctx context.Context, tx *sql.Tx, subject authz.Subject, installationID, projectID string) (authz.Context[sql.Tx], openplatformbiz.ApplicationInstallation, error) {
	if err := lockTenantAdmin(ctx, tx, subject); err != nil {
		return authz.Context[sql.Tx]{}, openplatformbiz.ApplicationInstallation{}, err
	}
	if projectID == "" || strings.TrimSpace(projectID) != projectID {
		return authz.Context[sql.Tx]{}, openplatformbiz.ApplicationInstallation{}, missingProject()
	}
	scope, err := authz.NewProjectContext(tx, subject, subject.TenantID(), projectID, applicationProjectGrantManagePermission)
	if err != nil {
		return authz.Context[sql.Tx]{}, openplatformbiz.ApplicationInstallation{}, err
	}
	// Match application-authored work item writes by locking the project
	// before the installation.
	if err := lockProjectAdmin(ctx, tx, subject, scope.ProjectID()); err != nil {
		return authz.Context[sql.Tx]{}, openplatformbiz.ApplicationInstallation{}, err
	}
	install, err := findApplicationInstallation(ctx, tx, scope.TenantID(), installationID, true, false)
	return scope, install, err
}

func revokeEventSubscriptionsForGrant(ctx context.Context, tx *sql.Tx, tenantID, installationID, projectID string) error {
	_, err := tx.ExecContext(ctx, `UPDATE event_subscriptions SET state = 'revoked', revoked_at = clock_timestamp(), signing_seed = NULL
		WHERE tenant_id = $1 AND installation_id = $2 AND ($3 = '' OR project_id = $3) AND state <> 'revoked'`,
		tenantID, installationID, projectID)
	return err
}
