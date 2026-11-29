package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
)

const (
	ApplicationScopeProjectsRead   = "projects:read"
	ApplicationScopeWorkItemsRead  = "work_items:read"
	ApplicationScopeWorkItemsWrite = "work_items:write"
	ApplicationScopeEventsRead     = "events:read"
	ApplicationScopeEventsManage   = "events:manage"
)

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
			ApplicationScopeEventsRead, ApplicationScopeEventsManage:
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

func requireApplicationTenantAdmin(ctx context.Context, tx *sql.Tx, actor Principal) error {
	denied := &Error{Code: "tenant_admin_required", Message: "需要租户管理员权限", Status: 403}
	if actor.MemberID == "" || actor.IsApplication() {
		return denied
	}
	var allowed bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM tenant_admins a
		JOIN tenant_members m ON (m.tenant_id, m.id) = (a.tenant_id, a.member_id)
		LEFT JOIN users u ON u.id = m.user_id
		WHERE a.tenant_id = $1 AND a.member_id = $2 AND m.disabled_at IS NULL
		AND (m.user_id IS NULL OR u.status = 'active'))`,
		actor.TenantID, actor.MemberID).Scan(&allowed)
	if err == nil && !allowed {
		return denied
	}
	return err
}

func requireApplicationTenantAdminWrite(ctx context.Context, tx *sql.Tx, actor Principal) error {
	// Tenant-only mutations have no project lock to serialize against deactivation.
	if err := lockTenantDirectory(ctx, tx, actor.TenantID, false); err != nil {
		return err
	}
	return requireApplicationTenantAdmin(ctx, tx, actor)
}

// GrantTenantAdmin is a trusted operator command; it is not reachable via the application API.
func (s *Store) GrantTenantAdmin(ctx context.Context, tenantID, memberID string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := lockTenantDirectory(ctx, tx, tenantID, false); err != nil {
		return err
	}
	var exists bool
	err = tx.QueryRowContext(ctx, `WITH member AS (
		SELECT tenant_id, id FROM tenant_members WHERE tenant_id = $1 AND id = $2 AND disabled_at IS NULL
	), added AS (
		INSERT INTO tenant_admins (tenant_id, member_id) SELECT tenant_id, id FROM member ON CONFLICT DO NOTHING
	) SELECT EXISTS (SELECT 1 FROM member)`, tenantID, memberID).Scan(&exists)
	if err == nil && !exists {
		return missing("tenant_member_not_found", "租户成员不存在")
	}
	if err != nil {
		return err
	}
	return tx.Commit()
}

func ensureFixtureTenantAdmin(ctx context.Context, tx *sql.Tx, tenantID, memberID string, userID uuid.UUID) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO tenant_admins (tenant_id, member_id)
		SELECT tenant_id, id FROM tenant_members WHERE tenant_id = $1 AND id = $2 AND user_id = $3
		AND disabled_at IS NULL ON CONFLICT DO NOTHING`,
		tenantID, memberID, userID)
	return err
}

func scanApplication(row scanner) (Application, error) {
	var app Application
	var scopes []byte
	if err := row.Scan(&app.ID, &app.Name, &app.OwnerTenantID, &app.Visibility, &scopes, &app.CreatedAt); err != nil {
		return Application{}, err
	}
	err := json.Unmarshal(scopes, &app.Scopes)
	return app, err
}

const applicationColumns = `id, name, tenant_id, visibility, array_to_json(scopes), created_at`

func (s *Store) Applications(ctx context.Context, actor Principal) ([]Application, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if err := requireApplicationTenantAdmin(ctx, tx, actor); err != nil {
		return nil, err
	}
	apps, err := queryRows(ctx, tx, scanApplication, `SELECT `+applicationColumns+`
		FROM applications WHERE tenant_id = $1 ORDER BY created_at, id`, actor.TenantID)
	if err != nil {
		return nil, err
	}
	return apps, tx.Commit()
}

func (s *Store) CreateApplication(ctx context.Context, actor Principal, input CreateApplicationInput) (Application, error) {
	input.Name = strings.TrimSpace(input.Name)
	if !configText(input.Name, 120) {
		return Application{}, invalid("invalid_application_name", "应用名称须为 1 至 120 字")
	}
	if input.Visibility == "" {
		input.Visibility = "private"
	}
	if input.Visibility != "private" && input.Visibility != "shared" {
		return Application{}, invalid("invalid_application_visibility", "请选择私有或允许凭标识安装的应用")
	}
	scopes, ok := normalizeApplicationScopes(input.Scopes)
	if !ok {
		return Application{}, invalid("invalid_application_scopes", "请选择至少一个有效的应用权限范围")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Application{}, err
	}
	defer tx.Rollback()
	if err := requireApplicationTenantAdminWrite(ctx, tx, actor); err != nil {
		return Application{}, err
	}
	app, err := scanApplication(tx.QueryRowContext(ctx, `INSERT INTO applications (id, tenant_id, name, visibility, scopes)
		VALUES ($1, $2, $3, $4, $5) RETURNING `+applicationColumns,
		uuid.NewString(), actor.TenantID, input.Name, input.Visibility, scopes))
	if err != nil {
		return Application{}, err
	}
	if err := appendApplicationManagementAudit(ctx, tx, actor, "application.created", app.ID, "", "", map[string]any{
		"visibility": app.Visibility, "scopes": app.Scopes,
	}); err != nil {
		return Application{}, err
	}
	if err := tx.Commit(); err != nil {
		return Application{}, err
	}
	return app, nil
}

const applicationInstallationColumns = `i.id, i.application_id, a.name, i.tenant_id, array_to_json(i.authorized_scopes), i.credential_revision, i.created_at, i.revoked_at`

func scanApplicationInstallation(row scanner) (ApplicationInstallation, error) {
	var install ApplicationInstallation
	var scopes []byte
	if err := row.Scan(&install.ID, &install.ApplicationID, &install.Name, &install.TenantID, &scopes,
		&install.CredentialRevision, &install.CreatedAt, &install.RevokedAt); err != nil {
		return ApplicationInstallation{}, err
	}
	err := json.Unmarshal(scopes, &install.AuthorizedScopes)
	return install, err
}

func (s *Store) ApplicationInstallations(ctx context.Context, actor Principal) ([]ApplicationInstallation, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if err := requireApplicationTenantAdmin(ctx, tx, actor); err != nil {
		return nil, err
	}
	installations, err := queryRows(ctx, tx, scanApplicationInstallation, `SELECT `+applicationInstallationColumns+`
		FROM application_installations i JOIN applications a ON a.id = i.application_id
		WHERE i.tenant_id = $1 ORDER BY i.created_at, i.id`, actor.TenantID)
	if err != nil {
		return nil, err
	}
	return installations, tx.Commit()
}

func (s *Store) InstallApplication(ctx context.Context, actor Principal, input InstallApplicationInput) (ApplicationInstallationCredential, error) {
	scopes, ok := normalizeApplicationScopes(input.Scopes)
	if !ok {
		return ApplicationInstallationCredential{}, invalid("invalid_application_scopes", "安装须明确批准至少一个有效权限范围")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return ApplicationInstallationCredential{}, err
	}
	defer tx.Rollback()
	if err := requireApplicationTenantAdminWrite(ctx, tx, actor); err != nil {
		return ApplicationInstallationCredential{}, err
	}
	app, err := scanApplication(tx.QueryRowContext(ctx, `SELECT `+applicationColumns+`
		FROM applications WHERE id = $1 AND (tenant_id = $2 OR visibility = 'shared')`, input.ApplicationID, actor.TenantID))
	if errors.Is(err, sql.ErrNoRows) {
		return ApplicationInstallationCredential{}, missing("application_not_found", "应用不存在或无法安装")
	}
	if err != nil {
		return ApplicationInstallationCredential{}, err
	}
	if !allowsApplicationScopes(app.Scopes, scopes) {
		return ApplicationInstallationCredential{}, invalid("invalid_application_scopes", "安装批准的权限范围须由应用声明")
	}
	install := ApplicationInstallation{ID: uuid.NewString(), ApplicationID: app.ID, Name: app.Name, TenantID: actor.TenantID,
		AuthorizedScopes: scopes, CredentialRevision: 1}
	secret := newOpaqueCredential(applicationSecretPrefix)
	digest := applicationSecretDigest(install.ID, install.CredentialRevision, secret)
	err = tx.QueryRowContext(ctx, `INSERT INTO application_installations (tenant_id, id, application_id, authorized_scopes, secret_digest)
		VALUES ($1, $2, $3, $4, $5)
		ON CONFLICT (tenant_id, application_id) WHERE revoked_at IS NULL DO NOTHING RETURNING created_at`,
		install.TenantID, install.ID, install.ApplicationID, scopes, digest[:]).Scan(&install.CreatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return ApplicationInstallationCredential{}, conflict("application_already_installed", "当前租户已安装此应用")
	}
	if err != nil {
		return ApplicationInstallationCredential{}, err
	}
	if err := appendApplicationManagementAudit(ctx, tx, actor, "application.installed", app.ID, install.ID, "", map[string]any{
		"authorizedScopes": scopes, "credentialRevision": install.CredentialRevision,
	}); err != nil {
		return ApplicationInstallationCredential{}, err
	}
	if err := tx.Commit(); err != nil {
		return ApplicationInstallationCredential{}, err
	}
	return ApplicationInstallationCredential{Installation: install, ClientID: install.ID, ClientSecret: secret}, nil
}

func findApplicationInstallation(ctx context.Context, tx *sql.Tx, tenantID, installationID string, lock, includeRevoked bool) (ApplicationInstallation, error) {
	query := `SELECT ` + applicationInstallationColumns + ` FROM application_installations i JOIN applications a ON a.id = i.application_id
		WHERE i.tenant_id = $1 AND i.id = $2`
	if !includeRevoked {
		query += ` AND i.revoked_at IS NULL`
	}
	if lock {
		query += ` FOR UPDATE OF i`
	}
	install, err := scanApplicationInstallation(tx.QueryRowContext(ctx, query, tenantID, installationID))
	if errors.Is(err, sql.ErrNoRows) {
		return ApplicationInstallation{}, missing("application_installation_not_found", "应用安装不存在或无法访问")
	}
	return install, err
}

func (s *Store) RotateApplicationSecret(ctx context.Context, actor Principal, installationID string) (ApplicationInstallationCredential, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return ApplicationInstallationCredential{}, err
	}
	defer tx.Rollback()
	if err := requireApplicationTenantAdminWrite(ctx, tx, actor); err != nil {
		return ApplicationInstallationCredential{}, err
	}
	install, err := findApplicationInstallation(ctx, tx, actor.TenantID, installationID, true, false)
	if err != nil {
		return ApplicationInstallationCredential{}, err
	}
	install.CredentialRevision++
	secret := newOpaqueCredential(applicationSecretPrefix)
	digest := applicationSecretDigest(install.ID, install.CredentialRevision, secret)
	if _, err := tx.ExecContext(ctx, `UPDATE application_installations SET credential_revision = $3, secret_digest = $4
		WHERE tenant_id = $1 AND id = $2`, actor.TenantID, install.ID, install.CredentialRevision, digest[:]); err != nil {
		return ApplicationInstallationCredential{}, err
	}
	if err := deleteApplicationTokens(ctx, tx, actor.TenantID, install.ID); err != nil {
		return ApplicationInstallationCredential{}, err
	}
	if err := appendApplicationManagementAudit(ctx, tx, actor, "application.secret_rotated", install.ApplicationID, install.ID, "", map[string]any{
		"credentialRevision": install.CredentialRevision,
	}); err != nil {
		return ApplicationInstallationCredential{}, err
	}
	if err := tx.Commit(); err != nil {
		return ApplicationInstallationCredential{}, err
	}
	return ApplicationInstallationCredential{Installation: install, ClientID: install.ID, ClientSecret: secret}, nil
}

func (s *Store) UninstallApplication(ctx context.Context, actor Principal, installationID string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := requireApplicationTenantAdminWrite(ctx, tx, actor); err != nil {
		return err
	}
	install, err := findApplicationInstallation(ctx, tx, actor.TenantID, installationID, true, true)
	if err != nil {
		return err
	}
	if install.RevokedAt != nil {
		return tx.Commit()
	}
	if _, err := tx.ExecContext(ctx, `UPDATE application_installations SET revoked_at = clock_timestamp()
		WHERE tenant_id = $1 AND id = $2`, actor.TenantID, install.ID); err != nil {
		return err
	}
	if err := deleteApplicationTokens(ctx, tx, actor.TenantID, install.ID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM application_project_grants WHERE tenant_id = $1 AND installation_id = $2`,
		actor.TenantID, install.ID); err != nil {
		return err
	}
	if err := revokeEventSubscriptionsForGrant(ctx, tx, actor.TenantID, install.ID, ""); err != nil {
		return err
	}
	if err := appendApplicationManagementAudit(ctx, tx, actor, "application.uninstalled", install.ApplicationID, install.ID, "", nil); err != nil {
		return err
	}
	return tx.Commit()
}

func appendApplicationManagementAudit(ctx context.Context, tx *sql.Tx, actor Principal, action, applicationID, installationID, projectID string, details map[string]any) error {
	if details == nil {
		details = map[string]any{}
	}
	encoded, err := json.Marshal(details)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO application_management_audit (tenant_id, actor_member_id, request_id, event_type, application_id, installation_id, project_id, details)
		VALUES ($1, $2, $3, $4, $5, NULLIF($6, ''), NULLIF($7, ''), $8)`, actor.TenantID, actor.MemberID,
		actor.RequestID, action, applicationID, installationID, projectID, string(encoded))
	return err
}
