package workitem

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"

	"ones.local/backend/internal/authz"
	"ones.local/backend/internal/authzsql"
	"ones.local/backend/internal/automationkit"
	"ones.local/backend/internal/definitionkit/configmodel"
	"ones.local/backend/internal/importexportkit"
	"ones.local/backend/internal/platform/errs"
)

const (
	applicationScopeWorkItemsRead  = "work_items:read"
	applicationScopeWorkItemsWrite = "work_items:write"

	participantsRecordVisibility = "participants"
	workItemTypeDisabledCode     = "work_item_type_disabled"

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

	relationColumns = `id, name, reverse_name, source_type_id, target_type_id,
		COALESCE(target_field_id, ''), COALESCE(target_option_id, ''), source_max, target_max, hierarchy`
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

func automationContractActor(actor Actor) automationkit.Actor {
	return automationkit.Actor{
		TenantID: actor.TenantID(), MemberID: actor.MemberID(), RequestID: actor.RequestID,
		AppID: actor.ApplicationID(), InstallationID: actor.InstallationID(), TokenDigest: actor.Bearer.TokenDigest(),
	}
}

func automationExecutionForActor(ctx context.Context, actor Actor) *automationkit.InstallationExecution {
	return automationkit.InstallationExecutionForActor(ctx, automationContractActor(actor))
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
	if execution := importexportkit.ApplicationExecutionFrom(ctx); execution != nil {
		return execution.RequireInstallation(tx, actor.Subject, actor.Bearer.TokenDigest(), requiredScope, lock)
	}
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
	if execution := automationExecutionForActor(ctx, actor); execution != nil {
		// Only the worker's action command can perform a mutation.
		if write {
			return 0, automationkit.AuthorityUnavailable()
		}
		return automationProjectAccess(ctx, execution, tx, actor, projectID, scope)
	}
	if execution := importexportkit.ApplicationExecutionFrom(ctx); execution != nil {
		if err := execution.RequireProject(tx, actor.Subject, actor.Bearer.TokenDigest(), projectID, write); err != nil {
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

func projectRecordReadAccess(ctx context.Context, tx *sql.Tx, actor Actor, projectID string) (int64, bool, error) {
	var revision int64
	var role string
	var err error
	if actor.IsApplication() {
		revision, err = applicationProjectRevision(ctx, tx, actor, projectID, applicationScopeWorkItemsRead, false)
	} else {
		revision, role, err = projectAccessWithRole(ctx, tx, actor, projectID, false)
	}
	if err == nil && revision == 0 {
		err = conflict("project_unpublished", "项目尚未发布工作项配置")
	}
	return revision, role == "admin", err
}

func authorizeRecordForm(ctx context.Context, tx *sql.Tx, actor Actor, projectID string, create bool) (int64, bool, error) {
	scope := applicationScopeWorkItemsRead
	if create {
		scope = applicationScopeWorkItemsWrite
	}
	if !actor.IsApplication() {
		revision, role, err := projectRoleAccess(ctx, tx, actor, projectID, false)
		if err == nil && create && role == "viewer" {
			err = forbidden("project_read_only", "当前成员没有项目写权限")
		}
		return revision, role != "viewer", err
	}
	revision, err := applicationProjectRevision(ctx, tx, actor, projectID, scope, false)
	if err != nil {
		return 0, false, err
	}
	var canEdit bool
	if err := tx.QueryRowContext(ctx, `SELECT role = 'editor' FROM application_project_grants
		WHERE tenant_id = $1 AND project_id = $2 AND installation_id = $3`, actor.TenantID(), projectID, actor.InstallationID()).Scan(&canEdit); err != nil {
		return 0, false, err
	}
	if create && !canEdit {
		return 0, false, forbidden("project_read_only", "当前应用没有项目写权限")
	}
	if !create && canEdit {
		if err := appInstallationAccess(ctx, tx, actor, applicationScopeWorkItemsWrite, false); err != nil {
			var domain *errs.Error
			if errors.As(err, &domain) && domain.Code == "insufficient_scope" {
				return revision, false, nil
			}
			return 0, false, err
		}
	}
	return revision, canEdit, nil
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

type recordFieldGrant struct {
	roles  []string
	groups []string
}

type recordFieldAccess struct {
	id    string
	read  recordFieldGrant
	write recordFieldGrant
}

type recordGroupAccess struct {
	loaded bool
	ids    []string
}

type recordAccess struct {
	tx            *sql.Tx
	actor         Actor
	projectID     string
	admin         bool
	projectEditor bool
	writing       bool
	fieldAccess   map[string]map[string]recordFieldAccess
	groupAccess   *recordGroupAccess
	formulaAccess *recordFormulaAccess
	roleDefaults  *recordRoleDefaultsSnapshot
}

func newRecordAccess(tx *sql.Tx, actor Actor, projectID string) recordAccess {
	return recordAccess{
		tx:            tx,
		actor:         actor,
		projectID:     projectID,
		fieldAccess:   make(map[string]map[string]recordFieldAccess),
		groupAccess:   &recordGroupAccess{},
		formulaAccess: &recordFormulaAccess{},
		roleDefaults:  &recordRoleDefaultsSnapshot{},
	}
}

func authorizeRecordRead(ctx context.Context, tx *sql.Tx, actor Actor, projectID string) (recordAccess, error) {
	access, _, err := authorizeRecordResourceRead(ctx, tx, actor, projectID, "work_item.read")
	return access, err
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
	access.projectEditor = role == "editor"
	return access, revision, err
}

func loadRecordAccess(ctx context.Context, tx *sql.Tx, actor Actor, projectID string) (recordAccess, error) {
	access := newRecordAccess(tx, actor, projectID)
	if actor.IsApplication() {
		_, err := applicationProjectRevision(ctx, tx, actor, projectID, "", false)
		return access, err
	}
	_, role, err := projectAccessWithRole(ctx, tx, actor, projectID, false)
	access.admin = role == "admin"
	access.projectEditor = role == "editor"
	return access, err
}

func loadRecordWriteAccess(ctx context.Context, tx *sql.Tx, actor Actor, projectID string) (recordAccess, error) {
	access, err := loadRecordAccess(ctx, tx, actor, projectID)
	access.writing = true
	return access, err
}

func (access recordAccess) memberID() string {
	if access.actor.IsApplication() {
		return ""
	}
	return access.actor.MemberID()
}

func recordReadLifecycle(activeOnly bool) authzsql.Lifecycle {
	if activeOnly {
		return authzsql.Active
	}
	return authzsql.NotDeleted
}

func (access recordAccess) requireVisible(ctx context.Context, recordID string) error {
	return access.requireRecordVisibility(ctx, recordID, false)
}

func (access recordAccess) requireRecordVisibility(ctx context.Context, recordID string, activeOnly bool) error {
	lifecycle := recordReadLifecycle(activeOnly)
	if access.writing && !access.admin && !access.actor.IsApplication() {
		return access.requireWritableRecordVisibility(ctx, recordID, lifecycle)
	}
	return access.checkRecordVisibility(ctx, recordID, lifecycle)
}

func (access recordAccess) checkRecordVisibility(ctx context.Context, recordID string, lifecycle authzsql.Lifecycle) error {
	if !ValidWorkItemID(recordID) {
		return invisibleRecord()
	}
	var visible bool
	err := access.tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM records r
		WHERE r.tenant_id = $1 AND r.project_id = $2 AND r.id = $3 AND `+
		authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(4), authzsql.Param(5), lifecycle)+`)`,
		access.actor.TenantID(), access.projectID, recordID, access.memberID(), access.admin).Scan(&visible)
	if err == nil && !visible {
		return invisibleRecord()
	}
	return err
}

func (access recordAccess) requireWritableRecordVisibility(ctx context.Context, recordID string, lifecycle authzsql.Lifecycle) error {
	if !ValidWorkItemID(recordID) {
		return invisibleRecord()
	}
	var raw []byte
	err := access.tx.QueryRowContext(ctx, `SELECT to_jsonb(kind.read_group_ids || `+authzsql.RecordAudienceGroupIDsSQL+`) FROM records r
		JOIN entity_types kind ON (kind.tenant_id,kind.project_id,kind.id)=(r.tenant_id,r.project_id,r.type_id)
		WHERE (r.tenant_id,r.project_id,r.id)=($1,$2,$3)
		AND `+authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(4), authzsql.Ref("false"), lifecycle),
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
	return access.checkRecordVisibility(ctx, recordID, lifecycle)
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

const effectiveRecordFieldAccessQuery = `WITH active AS MATERIALIZED (
	SELECT id, to_jsonb(read_role_ids) AS read_roles, to_jsonb(write_role_ids) AS write_roles,
		to_jsonb(read_group_ids) AS read_groups, to_jsonb(write_group_ids) AS write_groups
	FROM field_defs WHERE tenant_id = $1 AND project_id = $2 AND type_id = $3
), retired AS (
	SELECT DISTINCT ON (field->>'id') field->>'id' AS id,
		COALESCE(field->'readRoleIds', '[]'::jsonb) AS read_roles, COALESCE(field->'writeRoleIds', '[]'::jsonb) AS write_roles,
		COALESCE(field->'readGroupIds', '[]'::jsonb) AS read_groups, COALESCE(field->'writeGroupIds', '[]'::jsonb) AS write_groups
	FROM project_config_revisions config
	CROSS JOIN LATERAL jsonb_array_elements(CASE WHEN jsonb_typeof(config.snapshot->'types') = 'array'
		THEN config.snapshot->'types' ELSE '[]'::jsonb END) kind
	CROSS JOIN LATERAL jsonb_array_elements(CASE WHEN jsonb_typeof(kind.value->'fields') = 'array'
		THEN kind.value->'fields' ELSE '[]'::jsonb END) field
	WHERE config.tenant_id = $1 AND config.project_id = $2 AND kind.value->>'id' = $3 AND field->>'id' IS NOT NULL
	AND NOT EXISTS (SELECT 1 FROM active WHERE id = field->>'id')
	ORDER BY field->>'id', config.revision DESC
)
SELECT id, read_roles, write_roles, read_groups, write_groups FROM active
UNION ALL SELECT id, read_roles, write_roles, read_groups, write_groups FROM retired`

func activePermissionGroupIDs(ctx context.Context, tx *sql.Tx, actor Actor, projectID, spaceID string) ([]string, error) {
	if actor.IsApplication() || actor.MemberID() == "" {
		return nil, nil
	}
	rows, err := tx.QueryContext(ctx, `SELECT permission_group.id FROM tenant_permission_groups permission_group
		JOIN tenant_permission_group_effective_members roster
			ON (roster.tenant_id, roster.group_id) = (permission_group.tenant_id, permission_group.id)
		JOIN tenant_members member ON (member.tenant_id, member.id) = (roster.tenant_id, roster.member_id)
		WHERE roster.tenant_id = $1 AND roster.member_id = $2 AND permission_group.active AND member.disabled_at IS NULL
		AND permission_group_space_allows(permission_group.tenant_id, permission_group.space_id,
			NULLIF($3, ''), NULLIF($4, ''), roster.member_id)
		ORDER BY permission_group.id`, actor.TenantID(), actor.MemberID(), projectID, spaceID)
	return scanRows(rows, err, func(row scanner) (string, error) {
		var id string
		err := row.Scan(&id)
		return id, err
	})
}

func matchesPermissionGroup(ctx context.Context, tx *sql.Tx, actor Actor, projectID, spaceID string, ids []string, lock bool) (bool, error) {
	if actor.IsApplication() || actor.MemberID() == "" || len(ids) == 0 {
		return false, nil
	}
	const matchGroups = ` FROM tenant_permission_groups g
		WHERE g.tenant_id = $1 AND g.id = ANY($2::text[]) AND g.active
		AND permission_group_space_allows(g.tenant_id, g.space_id, NULLIF($4, ''), NULLIF($5, ''), $3)
		AND EXISTS (
			SELECT 1 FROM tenant_permission_group_effective_members gm
			JOIN tenant_members tm ON (tm.tenant_id, tm.id) = (gm.tenant_id, gm.member_id)
			WHERE (gm.tenant_id, gm.group_id, gm.member_id) = (g.tenant_id, g.id, $3)
			AND tm.disabled_at IS NULL)`
	if lock {
		lockRows, err := tx.QueryContext(ctx, `SELECT g.id`+matchGroups+` ORDER BY g.id FOR SHARE OF g`, actor.TenantID(), ids, actor.MemberID(), projectID, spaceID)
		locked, err := scanRows(lockRows, err, func(row scanner) (string, error) {
			var id string
			err := row.Scan(&id)
			return id, err
		})
		if err != nil || len(locked) == 0 {
			return false, err
		}
		ids = locked
	}
	var matches bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1`+matchGroups+`)`, actor.TenantID(), ids, actor.MemberID(), projectID, spaceID).Scan(&matches)
	return matches, err
}

func (access recordAccess) matchesGroups(ctx context.Context, groups []string, lock bool) (bool, error) {
	if len(groups) == 0 || access.memberID() == "" {
		return false, nil
	}
	if lock {
		return matchesPermissionGroup(ctx, access.tx, access.actor, access.projectID, "", groups, true)
	}
	if access.groupAccess == nil {
		access.groupAccess = &recordGroupAccess{}
	}
	if !access.groupAccess.loaded {
		ids, err := activePermissionGroupIDs(ctx, access.tx, access.actor, access.projectID, "")
		if err != nil {
			return false, err
		}
		access.groupAccess.ids, access.groupAccess.loaded = ids, true
	}
	return slices.ContainsFunc(groups, func(id string) bool { return slices.Contains(access.groupAccess.ids, id) }), nil
}

func (access recordAccess) canReadTypeGroups(ctx context.Context, groups []string, lock bool) (bool, error) {
	if access.admin || len(groups) == 0 {
		return true, nil
	}
	return access.matchesGroups(ctx, groups, lock)
}

func (access recordAccess) fieldPolicies(ctx context.Context, typeID string) (map[string]recordFieldAccess, error) {
	if access.fieldAccess == nil {
		access.fieldAccess = make(map[string]map[string]recordFieldAccess)
	}
	if fields, exists := access.fieldAccess[typeID]; exists {
		return fields, nil
	}
	fieldRows, err := access.tx.QueryContext(ctx, effectiveRecordFieldAccessQuery, access.actor.TenantID(), access.projectID, typeID)
	fields, err := scanRows(fieldRows, err, func(row scanner) (recordFieldAccess, error) {
		var field recordFieldAccess
		var readRoles, writeRoles, readGroups, writeGroups []byte
		if err := row.Scan(&field.id, &readRoles, &writeRoles, &readGroups, &writeGroups); err != nil {
			return recordFieldAccess{}, err
		}
		for _, item := range []struct {
			raw    []byte
			target *[]string
		}{
			{readRoles, &field.read.roles}, {writeRoles, &field.write.roles},
			{readGroups, &field.read.groups}, {writeGroups, &field.write.groups},
		} {
			if err := json.Unmarshal(item.raw, item.target); err != nil {
				return recordFieldAccess{}, err
			}
		}
		return field, nil
	})
	if err != nil {
		return nil, err
	}
	policy := indexBy(fields, func(field recordFieldAccess) string { return field.id })
	access.fieldAccess[typeID] = policy
	return policy, nil
}

func (access recordAccess) allowsField(ctx context.Context, record linkRecord, grant recordFieldGrant, lock bool) (bool, error) {
	if access.admin || (len(grant.roles) == 0 && len(grant.groups) == 0) {
		return true, nil
	}
	memberID := access.memberID()
	if memberID != "" && slices.ContainsFunc(grant.roles, func(id string) bool {
		return slices.Contains(record.RoleAssignments[id], memberID)
	}) {
		return true, nil
	}
	return access.matchesGroups(ctx, grant.groups, lock)
}

func (access recordAccess) readableFieldIDs(ctx context.Context, record linkRecord) (map[string]bool, error) {
	if access.admin {
		return nil, nil
	}
	fields, err := access.fieldPolicies(ctx, record.TypeID)
	if err != nil {
		return nil, err
	}
	readable := make(map[string]bool, len(fields))
	for id, field := range fields {
		allowed, err := access.allowsField(ctx, record, field.read, false)
		if err != nil {
			return nil, err
		}
		if allowed {
			readable[id] = true
		}
	}
	return readable, nil
}

func fieldReadableByID(readable map[string]bool, fieldID string) bool {
	return readable == nil || readable[fieldID]
}

func fieldWriteForbidden() error {
	return forbidden("field_write_forbidden", "当前身份无权修改该字段")
}

func workItemTypeDisabled() error {
	return conflict(workItemTypeDisabledCode, "此工作项类型已停用，无法新建工作项")
}

func recordActionForbidden() error {
	return forbidden("record_action_forbidden", "当前身份没有此工作项类型的操作权限")
}

func (access recordAccess) loadCreatableRecordType(ctx context.Context, typeID string, lockGroups bool) error {
	_, _, err := access.loadCreatableRecordTypeWithWorkflow(ctx, typeID, lockGroups)
	return err
}

func (access recordAccess) loadCreatableRecordTypeWithWorkflow(ctx context.Context, typeID string, lockGroups bool) (bool, []byte, error) {
	var isTask, disabled bool
	var visibility string
	var workflowJSON, rawPolicy, rawGroups []byte
	err := access.tx.QueryRowContext(ctx, `SELECT is_task, disabled, visibility, workflow, action_policy, to_jsonb(read_group_ids) FROM entity_types
		WHERE tenant_id = $1 AND project_id = $2 AND id = $3`, access.actor.TenantID(), access.projectID, typeID).
		Scan(&isTask, &disabled, &visibility, &workflowJSON, &rawPolicy, &rawGroups)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil, invalid("unknown_type", "请选择当前项目的工作项类型")
	}
	if err != nil {
		return false, nil, err
	}
	if access.actor.IsApplication() && visibility == participantsRecordVisibility {
		return false, nil, forbidden("record_type_access_forbidden", "应用不能创建仅对参与人员可见的工作项")
	}
	var groups []string
	if err := json.Unmarshal(rawGroups, &groups); err != nil {
		return false, nil, err
	}
	allowed, err := access.canReadTypeGroups(ctx, groups, lockGroups)
	if err != nil {
		return false, nil, err
	}
	if !allowed {
		return false, nil, forbidden("record_type_access_forbidden", "当前身份无法访问此工作项类型")
	}
	if !access.admin && len(rawPolicy) != 0 {
		var policy configmodel.WorkItemActionPolicy
		if err := json.Unmarshal(rawPolicy, &policy); err != nil {
			return false, nil, err
		}
		allowed, err := access.allowsCreateAction(ctx, policy.Create, lockGroups)
		if err != nil {
			return false, nil, err
		}
		if !allowed {
			return false, nil, recordActionForbidden()
		}
	}
	if disabled {
		return false, nil, workItemTypeDisabled()
	}
	return isTask, workflowJSON, nil
}

func (access recordAccess) allowsCreateAction(ctx context.Context, rule *configmodel.WorkItemActionRule, lockGroups bool) (bool, error) {
	if access.admin || rule == nil {
		return true, nil
	}
	if access.actor.IsApplication() {
		return rule.Applications, nil
	}
	if access.actor.MemberID() == "" {
		return false, nil
	}
	if rule.ProjectEditors && access.projectEditor {
		return true, nil
	}
	if !access.projectEditor {
		return false, nil
	}
	return matchesPermissionGroup(ctx, access.tx, access.actor, access.projectID, "", rule.GroupIDs, lockGroups)
}

type linkRecord struct {
	ID              string
	TypeID          string
	Title           string
	Status          string
	Revision        int64
	Values          map[string]json.RawMessage
	RoleAssignments map[string][]string
	BusinessLineID  string
	ArchivedAt      *time.Time
}

func findRecord(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID string) (linkRecord, error) {
	return lookupLinkRecord(ctx, tx, tenantID, projectID, recordID, false)
}

func findRecordIncludingArchived(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID string) (linkRecord, error) {
	return lookupLinkRecord(ctx, tx, tenantID, projectID, recordID, true)
}

func lookupLinkRecord(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID string, includeArchived bool) (linkRecord, error) {
	if !ValidWorkItemID(recordID) {
		return linkRecord{}, invisibleRecord()
	}
	var result linkRecord
	var values, roles []byte
	err := tx.QueryRowContext(ctx, `SELECT r.id, r.type_id, r.title, r.status, r.attributes, r.revision, r.archived_at,
		(SELECT jsonb_object_agg(roles.role_id, roles.member_ids) FROM (
			SELECT a.role_id, jsonb_agg(a.member_id ORDER BY a.member_id) AS member_ids FROM record_role_assignments a
			WHERE (a.tenant_id, a.project_id, a.record_id) = (r.tenant_id, r.project_id, r.id) GROUP BY a.role_id
		) roles), COALESCE(r.business_line_id, '')
		FROM records r
		WHERE r.tenant_id = $1 AND r.project_id = $2 AND r.id = $3 AND `+
		authzsql.RecordLifecycle(authzsql.Table("r"), recordReadLifecycle(!includeArchived)),
		tenantID, projectID, recordID).
		Scan(&result.ID, &result.TypeID, &result.Title, &result.Status, &values, &result.Revision, &result.ArchivedAt, &roles, &result.BusinessLineID)
	if errors.Is(err, sql.ErrNoRows) {
		return linkRecord{}, invisibleRecord()
	}
	if err != nil {
		return linkRecord{}, err
	}
	if len(values) > 0 {
		if err := json.Unmarshal(values, &result.Values); err != nil {
			return linkRecord{}, err
		}
	}
	if len(roles) > 0 {
		if err := json.Unmarshal(roles, &result.RoleAssignments); err != nil {
			return linkRecord{}, err
		}
	}
	return result, nil
}

func scanRelation(row scanner) (configmodel.Relation, error) {
	var item configmodel.Relation
	err := row.Scan(&item.ID, &item.Name, &item.ReverseName, &item.SourceTypeID, &item.TargetTypeID,
		&item.TargetFieldID, &item.TargetOptionID, &item.SourceMax, &item.TargetMax, &item.Hierarchy)
	return item, err
}

func configuredProjectType(config configmodel.ProjectDefinition, typeID string) (configmodel.ProjectWorkItemType, error) {
	index := slices.IndexFunc(config.Types, func(kind configmodel.ProjectWorkItemType) bool { return kind.ID == typeID })
	if index < 0 {
		return configmodel.ProjectWorkItemType{}, invalid("unknown_type", "请选择项目采用的工作项类型")
	}
	return config.Types[index], nil
}

func projectTypeFields(config configmodel.ProjectDefinition, kind configmodel.ProjectWorkItemType) map[string]configmodel.Field {
	fields := indexBy(config.Fields, func(field configmodel.ProjectField) string { return field.ID })
	result := make(map[string]configmodel.Field, len(kind.FieldBindings))
	for _, binding := range kind.FieldBindings {
		result[binding.FieldID] = binding.AsProjectField(fields[binding.FieldID])
	}
	return result
}

func loadTypeOrderedFields(ctx context.Context, tx *sql.Tx, tenantID, projectID, typeID string) ([]configmodel.Field, error) {
	var raw []byte
	err := tx.QueryRowContext(ctx, `SELECT COALESCE((
		SELECT jsonb_agg(jsonb_build_object('id', f.id, 'key', f.key, 'name', f.name, 'kind', f.kind,
			'required', f.required, 'options', COALESCE((SELECT jsonb_agg(jsonb_build_object('id', o.id, 'label', o.label)
				ORDER BY o.position, o.id) FROM field_options o WHERE
				(o.tenant_id, o.project_id, o.type_id, o.field_id) = (f.tenant_id, f.project_id, f.type_id, f.id)
			), '[]'::jsonb)) ORDER BY f.position, f.id)
		FROM field_defs f WHERE (f.tenant_id, f.project_id, f.type_id) = (t.tenant_id, t.project_id, t.id)
	), '[]'::jsonb)
	FROM entity_types t WHERE t.tenant_id = $1 AND t.project_id = $2 AND t.id = $3`,
		tenantID, projectID, typeID).Scan(&raw)
	if err != nil {
		return nil, err
	}
	var fields []configmodel.Field
	if err := json.Unmarshal(raw, &fields); err != nil {
		return nil, err
	}
	return fields, nil
}

func selectedDetailFormID(kind configmodel.ProjectWorkItemType, memberID string, assignments map[string][]string, businessLineKey string) string {
	for _, variant := range kind.DetailFormVariants {
		if variant.BusinessLineKey != "" && variant.BusinessLineKey != businessLineKey {
			continue
		}
		if len(variant.RoleIDs) == 0 {
			if variant.BusinessLineKey != "" {
				return variant.FormID
			}
			continue
		}
		if memberID != "" && slices.ContainsFunc(variant.RoleIDs, func(roleID string) bool { return slices.Contains(assignments[roleID], memberID) }) {
			return variant.FormID
		}
	}
	return kind.DetailFormID
}

func readRecordDetailFormID(ctx context.Context, tx *sql.Tx, tenantID, projectID string, kind configmodel.ProjectWorkItemType, memberID string, record linkRecord) (string, error) {
	var routingKey string
	if record.BusinessLineID != "" && slices.ContainsFunc(kind.DetailFormVariants, func(variant configmodel.ProjectDetailFormVariant) bool {
		return variant.BusinessLineKey != ""
	}) {
		if err := tx.QueryRowContext(ctx, `SELECT COALESCE(line.routing_key, '')
			FROM records r
			JOIN space_business_lines line ON (line.tenant_id, line.space_id, line.id) =
				(r.tenant_id, r.business_line_space_id, r.business_line_id)
			WHERE (r.tenant_id, r.project_id, r.id) = ($1, $2, $3)`, tenantID, projectID, record.ID).Scan(&routingKey); err != nil {
			return "", err
		}
	}
	return selectedDetailFormID(kind, memberID, record.RoleAssignments, routingKey), nil
}

func definitionRecordForm(config configmodel.ProjectDefinition, formID string) *configmodel.ProjectForm {
	if formID != "" {
		for i := range config.Forms {
			if config.Forms[i].ID == formID {
				return &config.Forms[i]
			}
		}
	}
	return nil
}

type workItemRevisionKey struct {
	projectID string
	recordID  string
}

type workItemRevisionTarget struct {
	workItemRevisionKey
	admin bool
}

type workItemRevisionFacts struct {
	projectID, recordID string
	headerGeneration    int64
	fields              json.RawMessage
	assigneeGeneration  int64
	roles               json.RawMessage
}

func (facts workItemRevisionFacts) revision(actor Actor, projectID string) (WorkItemRevision, error) {
	memberID := actor.MemberID()
	if actor.IsApplication() {
		memberID = ""
	}
	encoded, err := json.Marshal(struct {
		Domain, TenantID, ProjectID, RecordID, MemberID, AppID, InstallationID string
		HeaderGeneration                                                       int64
		AssigneeGeneration                                                     int64
		Fields, Roles                                                          json.RawMessage
	}{
		Domain:   "work-item-mutation-v1",
		TenantID: actor.TenantID(), ProjectID: projectID, RecordID: facts.recordID,
		MemberID: memberID, AppID: actor.ApplicationID(), InstallationID: actor.InstallationID(),
		HeaderGeneration: facts.headerGeneration, Fields: facts.fields, AssigneeGeneration: facts.assigneeGeneration, Roles: facts.roles,
	})
	if err != nil {
		return "", err
	}
	digest := sha256.Sum256(encoded)
	return WorkItemRevision(hex.EncodeToString(digest[:])), nil
}

func loadWorkItemRevisionScope(ctx context.Context, tx *sql.Tx, actor Actor, targets []workItemRevisionTarget,
	lifecycle authzsql.Lifecycle) (map[workItemRevisionKey]WorkItemRevision, error) {
	revisions := make(map[workItemRevisionKey]WorkItemRevision, len(targets))
	if len(targets) == 0 {
		return revisions, nil
	}
	projects, ids, admins := make([]string, 0, len(targets)), make([]string, 0, len(targets)), make([]bool, 0, len(targets))
	for _, target := range targets {
		projects, ids, admins = append(projects, target.projectID), append(ids, target.recordID), append(admins, target.admin)
	}
	member := actor.MemberID()
	if actor.IsApplication() {
		member = ""
	}
	factRows, err := tx.QueryContext(ctx, `SELECT r.project_id, r.id, r.record_header_generation,
		COALESCE((SELECT jsonb_agg(jsonb_build_array(field.id, COALESCE(clock.generation,0)) ORDER BY field.id COLLATE "C")
			FROM field_defs field
			LEFT JOIN record_field_clocks clock ON (clock.tenant_id,clock.project_id,clock.record_id,clock.field_id)
				=(r.tenant_id,r.project_id,r.id,field.id)
			WHERE (field.tenant_id,field.project_id,field.type_id)=(r.tenant_id,r.project_id,r.type_id)
				AND field.kind<>'formula' AND `+authzsql.FieldReadable(authzsql.Table("r"), authzsql.Table("field"), authzsql.Param(5), authzsql.Ref("target.admin"))+`), '[]'::jsonb),
		CASE WHEN $5::text<>'' THEN COALESCE(assignee_clock.generation,0) ELSE 0 END,
		CASE WHEN $5::text<>'' THEN COALESCE((
			SELECT jsonb_agg(jsonb_build_array(role.item->>'id',COALESCE(role_clock.generation,0)) ORDER BY (role.item->>'id') COLLATE "C")
			FROM jsonb_array_elements(COALESCE(NULLIF(pinned.snapshot->'roles','null'::jsonb),'[]'::jsonb)) AS role(item)
			LEFT JOIN record_assignment_clocks role_clock ON (role_clock.tenant_id,role_clock.project_id,role_clock.record_id,role_clock.role_id)
				=(r.tenant_id,r.project_id,r.id,role.item->>'id')
			WHERE NOT (COALESCE(r.inactive_role_ids,'[]'::jsonb) ? (role.item->>'id'))
		), '[]'::jsonb) ELSE '[]'::jsonb END
		FROM unnest($2::text[],$3::uuid[],$4::boolean[]) AS target(project_id,id,admin)
		JOIN records r ON (r.tenant_id,r.project_id,r.id)=($1,target.project_id,target.id)
		JOIN project_record_flows pinned ON (pinned.tenant_id,pinned.project_id,pinned.config_revision,pinned.type_id,pinned.flow_key)
			=(r.tenant_id,r.project_id,r.flow_config_revision,r.type_id,r.flow_key)
		LEFT JOIN record_assignment_clocks assignee_clock ON (assignee_clock.tenant_id,assignee_clock.project_id,assignee_clock.record_id,assignee_clock.role_id)
			=(r.tenant_id,r.project_id,r.id,'')
		WHERE `+authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(5), authzsql.Ref("target.admin"), lifecycle),
		actor.TenantID(), projects, ids, admins, member)
	rows, err := scanRows(factRows, err, func(row scanner) (workItemRevisionFacts, error) {
		var facts workItemRevisionFacts
		err := row.Scan(&facts.projectID, &facts.recordID, &facts.headerGeneration, &facts.fields, &facts.assigneeGeneration, &facts.roles)
		return facts, err
	})
	if err != nil {
		return nil, err
	}
	for _, row := range rows {
		revision, err := row.revision(actor, row.projectID)
		if err != nil {
			return nil, err
		}
		revisions[workItemRevisionKey{row.projectID, row.recordID}] = revision
	}
	return revisions, nil
}

func (access recordAccess) workItemRevision(ctx context.Context, recordID string, lifecycle authzsql.Lifecycle) (WorkItemRevision, error) {
	revisions, err := loadWorkItemRevisionScope(ctx, access.tx, access.actor,
		[]workItemRevisionTarget{{workItemRevisionKey: workItemRevisionKey{access.projectID, recordID}, admin: access.admin}}, lifecycle)
	if err != nil {
		return "", err
	}
	revision, available := revisions[workItemRevisionKey{access.projectID, recordID}]
	if !available {
		return "", invisibleRecord()
	}
	return revision, nil
}
