package workitem

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"strings"

	"ones.local/backend/internal/authz"
	"ones.local/backend/internal/authzsql"
)

const (
	applicationScopeWorkItemsWrite = "work_items:write"

	tenantMemberActiveSQL = `EXISTS (SELECT 1 FROM tenant_members m LEFT JOIN users u ON u.id = m.user_id
		WHERE m.tenant_id = $1 AND m.id = $2 AND m.disabled_at IS NULL AND (m.user_id IS NULL OR u.status = 'active'))`

	recordDisplayCodeSQL = `COALESCE((
		SELECT series.prefix || '-' || r.record_number::text
		FROM project_record_number_series series
		WHERE (series.tenant_id, series.project_id, series.id) = (r.tenant_id, r.project_id, r.number_series_id)
	), '')`

	projectRoleAccessReadSQL = `SELECT COALESCE(p.current_config_revision, 0), m.role
		FROM projects p
		JOIN project_members m ON (m.tenant_id, m.project_id) = (p.tenant_id, p.id)
		WHERE p.tenant_id = $1 AND p.id = $3 AND project_scope_is_active(p.tenant_id,p.id)
		AND m.member_id = $2 AND ` + tenantMemberActiveSQL

	projectRoleAccessLockSQL = projectRoleAccessReadSQL + ` FOR UPDATE OF p, m`
)

func lockTenantDirectory(ctx context.Context, tx *sql.Tx, tenantID string, exclusive bool) error {
	var id string
	var err error
	if exclusive {
		err = tx.QueryRowContext(ctx, `SELECT id FROM tenants WHERE id = $1 FOR NO KEY UPDATE`, tenantID).Scan(&id)
	} else {
		err = tx.QueryRowContext(ctx, `SELECT id FROM tenants WHERE id = $1 FOR SHARE`, tenantID).Scan(&id)
	}
	if errors.Is(err, sql.ErrNoRows) {
		return missing("tenant_not_found", "组织不存在或无法访问")
	}
	return err
}

func requireTenantMember(ctx context.Context, tx *sql.Tx, actor Actor) error {
	if actor.IsApplication() {
		return applicationOperationForbidden()
	}
	if actor.Kind() != authz.Member {
		return forbidden("tenant_membership_required", "需要组织成员权限")
	}
	var active bool
	if err := tx.QueryRowContext(ctx, `SELECT `+tenantMemberActiveSQL, actor.TenantID(), actor.MemberID()).Scan(&active); err != nil {
		return err
	}
	if !active {
		return forbidden("tenant_membership_required", "需要组织成员权限")
	}
	return nil
}

func projectRoleAccess(ctx context.Context, tx *sql.Tx, actor Actor, projectID string, lock bool) (int64, string, error) {
	if actor.IsApplication() {
		return 0, "", applicationOperationForbidden()
	}
	if actor.Kind() != authz.Member {
		return 0, "", missing("project_not_found", "项目不存在或无法访问")
	}
	var revision int64
	var role string
	var err error
	if lock {
		// All writes take the project lock before checking mutable constraints or allocating outbox positions.
		err = tx.QueryRowContext(ctx, projectRoleAccessLockSQL, actor.TenantID(), actor.MemberID(), projectID).Scan(&revision, &role)
	} else {
		err = tx.QueryRowContext(ctx, projectRoleAccessReadSQL, actor.TenantID(), actor.MemberID(), projectID).Scan(&revision, &role)
	}
	if err == nil && lock {
		// The lock might have waited for a member or space lifecycle change after taking its statement snapshot.
		var active bool
		err = tx.QueryRowContext(ctx, `SELECT project_scope_is_active($1,$3) AND `+tenantMemberActiveSQL,
			actor.TenantID(), actor.MemberID(), projectID).Scan(&active)
		if err == nil && !active {
			err = sql.ErrNoRows
		}
	}
	if errors.Is(err, sql.ErrNoRows) {
		return 0, "", missing("project_not_found", "项目不存在或无法访问")
	}
	return revision, role, err
}

func projectAccessWithRole(ctx context.Context, tx *sql.Tx, actor Actor, projectID string, write bool) (int64, string, error) {
	revision, role, err := projectRoleAccess(ctx, tx, actor, projectID, write)
	if err == nil && write && role == "viewer" {
		err = forbidden("project_read_only", "当前成员没有项目写权限")
	}
	return revision, role, err
}

func requireConfigAdmin(ctx context.Context, tx *sql.Tx, actor Actor, projectID string, write bool) (int64, error) {
	revision, role, err := projectAccessWithRole(ctx, tx, actor, projectID, write)
	if err != nil {
		return 0, err
	}
	if role != "admin" {
		return 0, forbidden("project_admin_required", "需要项目管理员权限")
	}
	return revision, nil
}

func validApplicationActor(actor Actor) bool {
	return actor.Kind() == authz.Installation && actor.Bearer.Subject() == actor.Subject && actor.Bearer.TokenDigest() != [32]byte{}
}

func liveApplicationScopesForActor(ctx context.Context, tx *sql.Tx, actor Actor) ([]string, error) {
	if !validApplicationActor(actor) {
		return nil, invalidApplicationToken()
	}
	digest := actor.Bearer.TokenDigest()
	var rawScopes []byte
	err := tx.QueryRowContext(ctx, `SELECT array_to_json(t.scopes)
		FROM application_access_tokens t
		JOIN application_installations i ON (i.tenant_id, i.id) = (t.tenant_id, t.installation_id)
		JOIN applications a ON a.id = i.application_id
		WHERE t.digest = $1 AND t.expires_at > clock_timestamp() AND i.revoked_at IS NULL
		AND t.credential_revision = i.credential_revision AND t.scopes <@ i.authorized_scopes AND t.scopes <@ a.scopes
		AND i.tenant_id = $2 AND i.id = $3 AND i.application_id = $4`,
		digest[:], actor.TenantID(), actor.InstallationID(), actor.ApplicationID()).Scan(&rawScopes)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, invalidApplicationToken()
	}
	if err != nil {
		return nil, err
	}
	var scopes []string
	err = json.Unmarshal(rawScopes, &scopes)
	return scopes, err
}

func appInstallationAccess(ctx context.Context, tx *sql.Tx, actor Actor, requiredScope string, lock bool) error {
	if !validApplicationActor(actor) {
		return invalidApplicationToken()
	}
	if lock {
		var locked int
		err := tx.QueryRowContext(ctx, `SELECT 1 FROM application_installations
			WHERE tenant_id = $1 AND id = $2 AND application_id = $3 AND revoked_at IS NULL FOR UPDATE`,
			actor.TenantID(), actor.InstallationID(), actor.ApplicationID()).Scan(&locked)
		if errors.Is(err, sql.ErrNoRows) {
			return invalidApplicationToken()
		}
		if err != nil {
			return err
		}
	}
	scopes, err := liveApplicationScopesForActor(ctx, tx, actor)
	if err != nil {
		return err
	}
	if requiredScope != "" && !slices.Contains(scopes, requiredScope) {
		return forbidden("insufficient_scope", "应用访问令牌未获得此权限")
	}
	return nil
}

func applicationProjectRevision(ctx context.Context, tx *sql.Tx, actor Actor, projectID, scope string, write bool) (int64, error) {
	found := true
	if write {
		// Match grant changes and other command paths by locking the project before the installation.
		var id string
		err := tx.QueryRowContext(ctx, `SELECT p.id FROM projects p JOIN application_project_grants g
			ON (g.tenant_id, g.project_id) = (p.tenant_id, p.id)
			WHERE p.tenant_id = $1 AND p.id = $2 AND project_scope_is_active(p.tenant_id,p.id) AND g.installation_id = $3 FOR UPDATE OF p`,
			actor.TenantID(), projectID, actor.InstallationID()).Scan(&id)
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
		actor.TenantID(), projectID, actor.InstallationID()).Scan(&revision, &role)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, missing("project_not_found", "项目不存在或无法访问")
	}
	if err != nil {
		return 0, err
	}
	if write && role != "editor" {
		return 0, forbidden("project_read_only", "当前应用没有项目写权限")
	}
	return revision, nil
}

func projectRevisionForScope(ctx context.Context, tx *sql.Tx, actor Actor, projectID, applicationScope string, write bool) (int64, error) {
	if actor.IsApplication() && applicationScope != "" {
		return applicationProjectRevision(ctx, tx, actor, projectID, applicationScope, write)
	}
	revision, _, err := projectAccessWithRole(ctx, tx, actor, projectID, write)
	return revision, err
}

func recordAuthorizationContext(tx *sql.Tx, actor Actor, projectID, permissionID string) (authz.Context, error) {
	if actor.Subject == (authz.Subject{}) {
		if actor.IsApplication() {
			return authz.Context{}, invalidApplicationToken()
		}
		return authz.Context{}, missing("project_not_found", "项目不存在或无法访问")
	}
	if projectID == "" || strings.TrimSpace(projectID) != projectID {
		return authz.Context{}, missing("project_not_found", "项目不存在或无法访问")
	}
	scope, err := authz.NewProjectContext(tx, actor.Subject, actor.TenantID(), projectID, permissionID)
	if errors.Is(err, authz.ErrSubjectNotAllowed) {
		return authz.Context{}, applicationOperationForbidden()
	}
	return scope, err
}

type recordAccess struct {
	tx        *sql.Tx
	actor     Actor
	projectID string
	admin     bool
	writing   bool
}

func newRecordAccess(tx *sql.Tx, actor Actor, projectID string) recordAccess {
	return recordAccess{tx: tx, actor: actor, projectID: projectID}
}

func authorizeRecordResourceRead(ctx context.Context, tx *sql.Tx, actor Actor, projectID, permissionID string) (recordAccess, int64, error) {
	scope, err := recordAuthorizationContext(tx, actor, projectID, permissionID)
	if err != nil {
		return recordAccess{}, 0, err
	}
	access := newRecordAccess(scope.Transaction(), actor, scope.ProjectID())
	if scope.Subject().Kind() == authz.Installation {
		revision, err := applicationProjectRevision(ctx, tx, actor, projectID, scope.Permission().InstallationScope, false)
		return access, revision, err
	}
	revision, role, err := projectAccessWithRole(ctx, tx, actor, projectID, false)
	access.admin = role == "admin"
	return access, revision, err
}

func loadRecordWriteAccess(ctx context.Context, tx *sql.Tx, actor Actor, projectID string) (recordAccess, error) {
	access := newRecordAccess(tx, actor, projectID)
	access.writing = true
	if actor.IsApplication() {
		_, err := applicationProjectRevision(ctx, tx, actor, projectID, "", false)
		return access, err
	}
	_, role, err := projectAccessWithRole(ctx, tx, actor, projectID, false)
	access.admin = role == "admin"
	return access, err
}

func (access recordAccess) memberID() string {
	if access.actor.IsApplication() {
		return ""
	}
	return access.actor.MemberID()
}

func (access recordAccess) requireVisible(ctx context.Context, recordID string) error {
	if access.writing && !access.admin && !access.actor.IsApplication() {
		return access.requireWritableRecordVisibility(ctx, recordID)
	}
	return access.checkRecordVisibility(ctx, recordID)
}

func (access recordAccess) checkRecordVisibility(ctx context.Context, recordID string) error {
	if !ValidWorkItemID(recordID) {
		return invisibleRecord()
	}
	var visible bool
	err := access.tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM records r
		WHERE r.tenant_id = $1 AND r.project_id = $2 AND r.id = $3 AND `+
		authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(4), authzsql.Param(5), authzsql.NotDeleted)+`)`,
		access.actor.TenantID(), access.projectID, recordID, access.memberID(), access.admin).Scan(&visible)
	if err == nil && !visible {
		return invisibleRecord()
	}
	return err
}

func (access recordAccess) requireWritableRecordVisibility(ctx context.Context, recordID string) error {
	if !ValidWorkItemID(recordID) {
		return invisibleRecord()
	}
	var raw []byte
	err := access.tx.QueryRowContext(ctx, `SELECT to_jsonb(kind.read_group_ids || `+authzsql.RecordAudienceGroupIDsSQL+`) FROM records r
		JOIN entity_types kind ON (kind.tenant_id,kind.project_id,kind.id)=(r.tenant_id,r.project_id,r.type_id)
		WHERE (r.tenant_id,r.project_id,r.id)=($1,$2,$3)
		AND `+authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(4), authzsql.Ref("false"), authzsql.NotDeleted),
		access.actor.TenantID(), access.projectID, recordID, access.memberID()).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return invisibleRecord()
	}
	if err != nil {
		return err
	}
	var groups []string
	if err := json.Unmarshal(raw, &groups); err != nil {
		return err
	}
	if len(groups) == 0 {
		return nil
	}
	if err := access.lockRecordVisibilityGroups(ctx, groups); err != nil {
		return err
	}
	return access.checkRecordVisibility(ctx, recordID)
}

func (access recordAccess) lockRecordVisibilityGroups(ctx context.Context, groups []string) error {
	if len(groups) == 0 || access.actor.IsApplication() {
		return nil
	}
	rows, err := access.tx.QueryContext(ctx, `SELECT g.id FROM tenant_permission_groups g WHERE g.tenant_id = $1 AND g.id = ANY($2::text[])
		AND (g.space_id IS NULL OR g.space_id = (
			SELECT p.space_id FROM projects p WHERE (p.tenant_id, p.id) = ($1, $3)
		))
		ORDER BY g.id FOR SHARE OF g`, access.actor.TenantID(), groups, access.projectID)
	_, err = scanRows(rows, err, func(row scanner) (string, error) {
		var id string
		err := row.Scan(&id)
		return id, err
	})
	return err
}

func (s *Service) writeProjectWithTenantGuard(ctx context.Context, actor Actor, projectID, applicationScope string,
	guardTenant bool, fn func(*sql.Tx, int64) error,
) error {
	return s.tx.ReadWrite(ctx, func(tx *sql.Tx) error {
		if guardTenant {
			if err := lockTenantDirectory(ctx, tx, actor.TenantID(), false); err != nil {
				return err
			}
		}
		revision, err := projectRevisionForScope(ctx, tx, actor, projectID, applicationScope, true)
		if err != nil {
			return err
		}
		if revision == 0 {
			return conflict("project_unpublished", "项目配置尚未发布")
		}
		return fn(tx, revision)
	})
}
