// Package openplatform owns applications, installations, project grants, and
// customer event integration.
package openplatform

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"ones.local/backend/internal/authz"
	platformdb "ones.local/backend/internal/platform/db"
	"ones.local/backend/internal/platform/errs"
	platformid "ones.local/backend/internal/platform/id"
)

const (
	ApplicationScopeProjectsRead      = "projects:read"
	ApplicationScopeWorkItemsRead     = "work_items:read"
	ApplicationScopeDownloadOriginals = "work_items:download_originals"
	ApplicationScopeWorkItemsWrite    = "work_items:write"
	ApplicationScopeEventsRead        = "events:read"
	ApplicationScopeEventsManage      = "events:manage"
)

// Service owns OpenPlatform operations.
type Service struct {
	tx *platformdb.TxManager
}

func NewService(tx *platformdb.TxManager) *Service {
	return &Service{tx: tx}
}

type Application struct {
	ID            string    `json:"id"`
	Name          string    `json:"name"`
	OwnerTenantID string    `json:"ownerTenantId"`
	Visibility    string    `json:"visibility"`
	Scopes        []string  `json:"scopes"`
	CreatedAt     time.Time `json:"createdAt"`
}

type CreateApplicationInput struct {
	Name       string   `json:"name"`
	Visibility string   `json:"visibility"`
	Scopes     []string `json:"scopes"`
}

type InstallApplicationInput struct {
	ApplicationID string   `json:"applicationId"`
	Scopes        []string `json:"scopes"`
}

type ApplicationInstallation struct {
	ID                 string     `json:"id"`
	ApplicationID      string     `json:"applicationId"`
	Name               string     `json:"name"`
	TenantID           string     `json:"tenantId"`
	AuthorizedScopes   []string   `json:"authorizedScopes"`
	CredentialRevision int64      `json:"credentialRevision"`
	CreatedAt          time.Time  `json:"createdAt"`
	RevokedAt          *time.Time `json:"revokedAt,omitempty"`
}

type ApplicationInstallationCredential struct {
	Installation ApplicationInstallation `json:"installation"`
	ClientID     string                  `json:"clientId"`
	ClientSecret string                  `json:"clientSecret"`
}

func normalizeApplicationScopes(input []string) ([]string, bool) {
	if len(input) == 0 {
		return nil, false
	}
	scopes := make([]string, 0, 5)
	for _, scope := range input {
		switch scope {
		case ApplicationScopeProjectsRead, ApplicationScopeWorkItemsRead, ApplicationScopeWorkItemsWrite,
			ApplicationScopeEventsRead, ApplicationScopeEventsManage, ApplicationScopeDownloadOriginals:
			if !slices.Contains(scopes, scope) {
				scopes = append(scopes, scope)
			}
		default:
			return nil, false
		}
	}
	slices.Sort(scopes)
	return scopes, true
}

func allowsApplicationScopes(approved, requested []string) bool {
	for _, scope := range requested {
		if !slices.Contains(approved, scope) {
			return false
		}
	}
	return true
}

func scanApplication(row platformdb.RowScanner) (Application, error) {
	var app Application
	var scopes []byte
	if err := row.Scan(&app.ID, &app.Name, &app.OwnerTenantID, &app.Visibility, &scopes, &app.CreatedAt); err != nil {
		return Application{}, err
	}
	err := json.Unmarshal(scopes, &app.Scopes)
	return app, err
}

const applicationColumns = `id, name, tenant_id, visibility, array_to_json(scopes), created_at`

func (s *Service) Applications(ctx context.Context, subject authz.Subject) ([]Application, error) {
	var apps []Application
	err := s.tx.ReadOnly(ctx, func(tx *sql.Tx) error {
		scope, err := authorizeApplicationManagement(ctx, tx, subject, false)
		if err != nil {
			return err
		}
		rows, err := tx.QueryContext(ctx, `SELECT `+applicationColumns+`
			FROM applications WHERE tenant_id = $1 ORDER BY created_at, id`, scope.TenantID())
		if err != nil {
			return err
		}
		apps, err = platformdb.ScanRows(rows, scanApplication)
		return err
	})
	return apps, err
}

func (s *Service) CreateApplication(ctx context.Context, subject authz.Subject, requestID string, input CreateApplicationInput) (Application, error) {
	input.Name = strings.TrimSpace(input.Name)
	if input.Name == "" || strings.ContainsRune(input.Name, 0) || utf8.RuneCountInString(input.Name) > 120 {
		return Application{}, errs.Invalid("invalid_application_name", "应用名称须为 1 至 120 字")
	}
	if input.Visibility == "" {
		input.Visibility = "private"
	}
	if input.Visibility != "private" && input.Visibility != "shared" {
		return Application{}, errs.Invalid("invalid_application_visibility", "请选择私有或允许凭标识安装的应用")
	}
	scopes, ok := normalizeApplicationScopes(input.Scopes)
	if !ok {
		return Application{}, errs.Invalid("invalid_application_scopes", "请选择至少一个有效的应用权限范围")
	}
	var app Application
	err := s.tx.ReadWrite(ctx, func(tx *sql.Tx) error {
		scope, err := authorizeApplicationManagement(ctx, tx, subject, true)
		if err != nil {
			return err
		}
		id, err := platformid.NewString()
		if err != nil {
			return err
		}
		app, err = scanApplication(tx.QueryRowContext(ctx, `INSERT INTO applications (id, tenant_id, name, visibility, scopes)
			VALUES ($1, $2, $3, $4, $5) RETURNING `+applicationColumns,
			id, scope.TenantID(), input.Name, input.Visibility, scopes))
		if err != nil {
			return err
		}
		return appendApplicationManagementAudit(ctx, tx, subject, requestID, "application.created", app.ID, "", "", map[string]any{
			"visibility": app.Visibility, "scopes": app.Scopes,
		})
	})
	if err != nil {
		return Application{}, err
	}
	return app, nil
}

const applicationInstallationColumns = `i.id, i.application_id, a.name, i.tenant_id, array_to_json(i.authorized_scopes), i.credential_revision, i.created_at, i.revoked_at`

func scanApplicationInstallation(row platformdb.RowScanner) (ApplicationInstallation, error) {
	var install ApplicationInstallation
	var scopes []byte
	if err := row.Scan(&install.ID, &install.ApplicationID, &install.Name, &install.TenantID, &scopes,
		&install.CredentialRevision, &install.CreatedAt, &install.RevokedAt); err != nil {
		return ApplicationInstallation{}, err
	}
	err := json.Unmarshal(scopes, &install.AuthorizedScopes)
	return install, err
}

func (s *Service) ApplicationInstallations(ctx context.Context, subject authz.Subject) ([]ApplicationInstallation, error) {
	var installations []ApplicationInstallation
	err := s.tx.ReadOnly(ctx, func(tx *sql.Tx) error {
		scope, err := authorizeApplicationManagement(ctx, tx, subject, false)
		if err != nil {
			return err
		}
		rows, err := tx.QueryContext(ctx, `SELECT `+applicationInstallationColumns+`
			FROM application_installations i JOIN applications a ON a.id = i.application_id
			WHERE i.tenant_id = $1 ORDER BY i.created_at, i.id`, scope.TenantID())
		if err != nil {
			return err
		}
		installations, err = platformdb.ScanRows(rows, scanApplicationInstallation)
		return err
	})
	return installations, err
}

func (s *Service) InstallApplication(ctx context.Context, subject authz.Subject, requestID string, input InstallApplicationInput) (ApplicationInstallationCredential, error) {
	scopes, ok := normalizeApplicationScopes(input.Scopes)
	if !ok {
		return ApplicationInstallationCredential{}, errs.Invalid("invalid_application_scopes", "安装须明确批准至少一个有效权限范围")
	}
	var credential ApplicationInstallationCredential
	err := s.tx.ReadWrite(ctx, func(tx *sql.Tx) error {
		scope, err := authorizeApplicationManagement(ctx, tx, subject, true)
		if err != nil {
			return err
		}
		app, err := scanApplication(tx.QueryRowContext(ctx, `SELECT `+applicationColumns+`
			FROM applications WHERE id = $1 AND (tenant_id = $2 OR visibility = 'shared')`, input.ApplicationID, scope.TenantID()))
		if errors.Is(err, sql.ErrNoRows) {
			return errs.NotFound("application_not_found", "应用不存在或无法安装")
		}
		if err != nil {
			return err
		}
		if !allowsApplicationScopes(app.Scopes, scopes) {
			return errs.Invalid("invalid_application_scopes", "安装批准的权限范围须由应用声明")
		}
		id, err := platformid.NewString()
		if err != nil {
			return err
		}
		install := ApplicationInstallation{ID: id, ApplicationID: app.ID, Name: app.Name, TenantID: scope.TenantID(),
			AuthorizedScopes: scopes, CredentialRevision: 1}
		secret := newOpaqueCredential(applicationSecretPrefix)
		digest := applicationSecretDigest(install.ID, install.CredentialRevision, secret)
		err = tx.QueryRowContext(ctx, `INSERT INTO application_installations (tenant_id, id, application_id, authorized_scopes, secret_digest)
			VALUES ($1, $2, $3, $4, $5)
			ON CONFLICT (tenant_id, application_id) WHERE revoked_at IS NULL DO NOTHING RETURNING created_at`,
			install.TenantID, install.ID, install.ApplicationID, scopes, digest[:]).Scan(&install.CreatedAt)
		if errors.Is(err, sql.ErrNoRows) {
			return errs.Conflict("application_already_installed", "当前租户已安装此应用")
		}
		if err != nil {
			return err
		}
		if err := appendApplicationManagementAudit(ctx, tx, subject, requestID, "application.installed", app.ID, install.ID, "", map[string]any{
			"authorizedScopes": scopes, "credentialRevision": install.CredentialRevision,
		}); err != nil {
			return err
		}
		credential = ApplicationInstallationCredential{Installation: install, ClientID: install.ID, ClientSecret: secret}
		return nil
	})
	if err != nil {
		return ApplicationInstallationCredential{}, err
	}
	return credential, nil
}

func findApplicationInstallation(ctx context.Context, tx *sql.Tx, tenantID, installationID string, lock, includeRevoked bool) (ApplicationInstallation, error) {
	const query = `SELECT ` + applicationInstallationColumns + ` FROM application_installations i JOIN applications a ON a.id = i.application_id
		WHERE i.tenant_id = $1 AND i.id = $2`
	const active = ` AND i.revoked_at IS NULL`
	const locked = ` FOR UPDATE OF i`
	var row *sql.Row
	switch {
	case lock && includeRevoked:
		row = tx.QueryRowContext(ctx, query+locked, tenantID, installationID)
	case lock:
		row = tx.QueryRowContext(ctx, query+active+locked, tenantID, installationID)
	case includeRevoked:
		row = tx.QueryRowContext(ctx, query, tenantID, installationID)
	default:
		row = tx.QueryRowContext(ctx, query+active, tenantID, installationID)
	}
	install, err := scanApplicationInstallation(row)
	if errors.Is(err, sql.ErrNoRows) {
		return ApplicationInstallation{}, errs.Concealed("application_installation_not_found", "应用安装不存在或无法访问")
	}
	return install, err
}

func (s *Service) RotateApplicationSecret(ctx context.Context, subject authz.Subject, requestID, installationID string) (ApplicationInstallationCredential, error) {
	var credential ApplicationInstallationCredential
	err := s.tx.ReadWrite(ctx, func(tx *sql.Tx) error {
		scope, err := authorizeApplicationManagement(ctx, tx, subject, true)
		if err != nil {
			return err
		}
		install, err := findApplicationInstallation(ctx, tx, scope.TenantID(), installationID, true, false)
		if err != nil {
			return err
		}
		install.CredentialRevision++
		secret := newOpaqueCredential(applicationSecretPrefix)
		digest := applicationSecretDigest(install.ID, install.CredentialRevision, secret)
		if _, err := tx.ExecContext(ctx, `UPDATE application_installations SET credential_revision = $3, secret_digest = $4
			WHERE tenant_id = $1 AND id = $2`, scope.TenantID(), install.ID, install.CredentialRevision, digest[:]); err != nil {
			return err
		}
		if err := deleteApplicationTokens(ctx, tx, scope.TenantID(), install.ID); err != nil {
			return err
		}
		if err := appendApplicationManagementAudit(ctx, tx, subject, requestID, "application.secret_rotated", install.ApplicationID, install.ID, "", map[string]any{
			"credentialRevision": install.CredentialRevision,
		}); err != nil {
			return err
		}
		credential = ApplicationInstallationCredential{Installation: install, ClientID: install.ID, ClientSecret: secret}
		return nil
	})
	if err != nil {
		return ApplicationInstallationCredential{}, err
	}
	return credential, nil
}

func (s *Service) UninstallApplication(ctx context.Context, subject authz.Subject, requestID, installationID string) error {
	return s.tx.ReadWrite(ctx, func(tx *sql.Tx) error {
		scope, err := authorizeApplicationManagement(ctx, tx, subject, true)
		if err != nil {
			return err
		}
		install, err := findApplicationInstallation(ctx, tx, scope.TenantID(), installationID, true, true)
		if err != nil || install.RevokedAt != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE application_installations SET revoked_at = clock_timestamp()
			WHERE tenant_id = $1 AND id = $2`, scope.TenantID(), install.ID); err != nil {
			return err
		}
		if err := deleteApplicationTokens(ctx, tx, scope.TenantID(), install.ID); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM application_project_grants WHERE tenant_id = $1 AND installation_id = $2`,
			scope.TenantID(), install.ID); err != nil {
			return err
		}
		if err := revokeEventSubscriptionsForGrant(ctx, tx, scope.TenantID(), install.ID, ""); err != nil {
			return err
		}
		return appendApplicationManagementAudit(ctx, tx, subject, requestID, "application.uninstalled", install.ApplicationID, install.ID, "", nil)
	})
}

func appendApplicationManagementAudit(ctx context.Context, tx *sql.Tx, subject authz.Subject, requestID, action, applicationID, installationID, projectID string, details map[string]any) error {
	if details == nil {
		details = map[string]any{}
	}
	encoded, err := json.Marshal(details)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO application_management_audit (tenant_id, actor_member_id, request_id, event_type, application_id, installation_id, project_id, details)
		VALUES ($1, $2, $3, $4, $5, NULLIF($6, ''), NULLIF($7, ''), $8)`, subject.TenantID(), subject.MemberID(),
		requestID, action, applicationID, installationID, projectID, string(encoded))
	return err
}
