package workitem

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"strings"

	"ones.local/backend/internal/authz"
	platformdb "ones.local/backend/internal/platform/db"
	"ones.local/backend/internal/platform/errs"
)

// Service provides read-only single-project work-item queries, cross-project
// work-item queries, and CSV/XLSX record exports.
type Service struct {
	tx *platformdb.TxManager
}

// NewService constructs a read-only work-item query service backed by tx.
func NewService(tx *platformdb.TxManager) *Service {
	return &Service{tx: tx}
}

const tenantMemberActiveSQL = `EXISTS (SELECT 1 FROM tenant_members tm LEFT JOIN users u ON u.id = tm.user_id
	WHERE tm.tenant_id = $1 AND tm.id = $2 AND tm.disabled_at IS NULL AND (tm.user_id IS NULL OR u.status = 'active'))`

type readAccess struct {
	tx            *sql.Tx
	caller        Caller
	projectID     string
	admin         bool
	projectEditor bool
	canEdit       bool
	groupAccess   *groupAccessCache
	formulaAccess *formulaAccessCache
	fieldAccess   map[string]map[string]fieldAccessPolicy
}

type groupAccessCache struct {
	loaded bool
	ids    []string
}

type formulaAccessCache struct {
	byType  map[string][]fieldDef
	rollups map[string]projectRollup
}

type fieldAccessPolicy struct {
	id         string
	readRoles  []string
	readGroups []string
}

func newReadAccess(tx *sql.Tx, caller Caller, projectID string) readAccess {
	return readAccess{
		tx:            tx,
		caller:        caller,
		projectID:     projectID,
		groupAccess:   &groupAccessCache{},
		formulaAccess: &formulaAccessCache{},
		fieldAccess:   make(map[string]map[string]fieldAccessPolicy),
	}
}

func (access readAccess) tenantID() string {
	return access.caller.Subject.TenantID()
}

func (access readAccess) isApplication() bool {
	return access.caller.Subject.Kind() == authz.Installation
}

func (access readAccess) memberID() string {
	if access.caller.Subject.Kind() != authz.Member {
		return ""
	}
	return access.caller.Subject.MemberID()
}

func invalidApplicationToken() error {
	return errs.Unauthorized("invalid_token", "应用访问令牌无效或已过期")
}

func projectNotFound() error {
	return errs.Concealed("project_not_found", "项目不存在或无法访问")
}

func invisibleRecord() error {
	return errs.Concealed("record_not_found", "工作项不存在或无法访问")
}

func authorizeProjectRead(ctx context.Context, tx *sql.Tx, caller Caller, projectID string) (readAccess, int64, error) {
	subject := caller.Subject
	if subject.Kind() == 0 {
		if caller.InstallationTokenDigest != [32]byte{} {
			return readAccess{}, 0, invalidApplicationToken()
		}
		return readAccess{}, 0, projectNotFound()
	}
	if projectID == "" || strings.TrimSpace(projectID) != projectID {
		return readAccess{}, 0, projectNotFound()
	}
	access := newReadAccess(tx, caller, projectID)
	if subject.Kind() == authz.Installation {
		scopes, err := liveApplicationScopes(ctx, tx, caller)
		if err != nil {
			return readAccess{}, 0, err
		}
		if !slices.Contains(scopes, scopeWorkItemsRead) {
			return readAccess{}, 0, errs.Forbidden("insufficient_scope", "应用访问令牌未获得此权限")
		}
		var revision int64
		var role string
		err = tx.QueryRowContext(ctx, `SELECT COALESCE(p.current_config_revision, 0), grant_role.role
			FROM active_projects p
			JOIN application_project_grants grant_role
				ON (grant_role.tenant_id, grant_role.project_id) = (p.tenant_id, p.id)
			WHERE p.tenant_id = $1 AND p.id = $2 AND grant_role.installation_id = $3`,
			subject.TenantID(), projectID, subject.InstallationID()).Scan(&revision, &role)
		if errors.Is(err, sql.ErrNoRows) {
			return readAccess{}, 0, projectNotFound()
		}
		if err != nil {
			return readAccess{}, 0, err
		}
		access.canEdit = role == "editor" && slices.Contains(scopes, scopeWorkItemsWrite)
		return access, revision, nil
	}
	if subject.Kind() != authz.Member || subject.TenantID() == "" || subject.MemberID() == "" {
		return readAccess{}, 0, projectNotFound()
	}
	var revision int64
	var role string
	err := tx.QueryRowContext(ctx, `SELECT COALESCE(p.current_config_revision, 0), m.role
		FROM projects p
		JOIN project_members m ON (m.tenant_id, m.project_id) = (p.tenant_id, p.id)
		WHERE p.tenant_id = $1 AND p.id = $3 AND project_scope_is_active(p.tenant_id, p.id)
		AND m.member_id = $2 AND `+tenantMemberActiveSQL,
		subject.TenantID(), subject.MemberID(), projectID).Scan(&revision, &role)
	if errors.Is(err, sql.ErrNoRows) {
		return readAccess{}, 0, projectNotFound()
	}
	if err != nil {
		return readAccess{}, 0, err
	}
	access.admin = role == "admin"
	access.projectEditor = role == "editor"
	access.canEdit = role != "viewer"
	return access, revision, nil
}

func liveApplicationScopes(ctx context.Context, tx *sql.Tx, caller Caller) ([]string, error) {
	subject := caller.Subject
	if subject.Kind() != authz.Installation || subject.TenantID() == "" || subject.ApplicationID() == "" ||
		subject.InstallationID() == "" || caller.InstallationTokenDigest == [32]byte{} {
		return nil, invalidApplicationToken()
	}
	var rawScopes []byte
	err := tx.QueryRowContext(ctx, `SELECT array_to_json(t.scopes)
		FROM application_access_tokens t
		JOIN application_installations i ON (i.tenant_id, i.id) = (t.tenant_id, t.installation_id)
		JOIN applications a ON a.id = i.application_id
		WHERE t.digest = $1 AND t.expires_at > clock_timestamp() AND i.revoked_at IS NULL
		AND t.credential_revision = i.credential_revision AND t.scopes <@ i.authorized_scopes AND t.scopes <@ a.scopes
		AND i.tenant_id = $2 AND i.id = $3 AND i.application_id = $4`,
		caller.InstallationTokenDigest[:], subject.TenantID(), subject.InstallationID(), subject.ApplicationID()).Scan(&rawScopes)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, invalidApplicationToken()
	}
	if err != nil {
		return nil, err
	}
	var scopes []string
	if err := json.Unmarshal(rawScopes, &scopes); err != nil {
		return nil, err
	}
	return scopes, nil
}

func (access readAccess) matchesGroups(ctx context.Context, groups []string) (bool, error) {
	if len(groups) == 0 || access.memberID() == "" {
		return false, nil
	}
	if !access.groupAccess.loaded {
		rows, err := access.tx.QueryContext(ctx, `SELECT permission_group.id FROM tenant_permission_groups permission_group
			JOIN tenant_permission_group_effective_members roster
				ON (roster.tenant_id, roster.group_id) = (permission_group.tenant_id, permission_group.id)
			JOIN tenant_members member ON (member.tenant_id, member.id) = (roster.tenant_id, roster.member_id)
			WHERE roster.tenant_id = $1 AND roster.member_id = $2 AND permission_group.active AND member.disabled_at IS NULL
			AND permission_group_space_allows(permission_group.tenant_id, permission_group.space_id,
				NULLIF($3, ''), NULLIF($4, ''), roster.member_id)
			ORDER BY permission_group.id`,
			access.tenantID(), access.memberID(), access.projectID, "")
		if err != nil {
			return false, err
		}
		ids, err := platformdb.ScanRows(rows, scanString)
		if err != nil {
			return false, err
		}
		access.groupAccess.ids = ids
		access.groupAccess.loaded = true
	}
	return slices.ContainsFunc(groups, func(id string) bool { return slices.Contains(access.groupAccess.ids, id) }), nil
}

func (access readAccess) canReadTypeGroups(ctx context.Context, groups []string) (bool, error) {
	if access.admin || len(groups) == 0 {
		return true, nil
	}
	return access.matchesGroups(ctx, groups)
}

func (access readAccess) allowsUnscopedFieldRead(ctx context.Context, readRoles, readGroups []string) (bool, error) {
	if access.admin || (len(readRoles) == 0 && len(readGroups) == 0) {
		return true, nil
	}
	return access.matchesGroups(ctx, readGroups)
}

const effectiveFieldAccessQuery = `WITH active AS MATERIALIZED (
	SELECT id, to_jsonb(read_role_ids) AS read_roles, to_jsonb(read_group_ids) AS read_groups
	FROM field_defs WHERE tenant_id = $1 AND project_id = $2 AND type_id = $3
), retired AS (
	SELECT DISTINCT ON (field->>'id') field->>'id' AS id,
		COALESCE(field->'readRoleIds', '[]'::jsonb) AS read_roles,
		COALESCE(field->'readGroupIds', '[]'::jsonb) AS read_groups
	FROM project_config_revisions config
	CROSS JOIN LATERAL jsonb_array_elements(CASE WHEN jsonb_typeof(config.snapshot->'types') = 'array'
		THEN config.snapshot->'types' ELSE '[]'::jsonb END) kind
	CROSS JOIN LATERAL jsonb_array_elements(CASE WHEN jsonb_typeof(kind.value->'fields') = 'array'
		THEN kind.value->'fields' ELSE '[]'::jsonb END) field
	WHERE config.tenant_id = $1 AND config.project_id = $2 AND kind.value->>'id' = $3 AND field->>'id' IS NOT NULL
	AND NOT EXISTS (SELECT 1 FROM active WHERE id = field->>'id')
	ORDER BY field->>'id', config.revision DESC
)
SELECT id, read_roles, read_groups FROM active
UNION ALL SELECT id, read_roles, read_groups FROM retired`

func (access readAccess) fieldPolicies(ctx context.Context, typeID string) (map[string]fieldAccessPolicy, error) {
	if cached, ok := access.fieldAccess[typeID]; ok {
		return cached, nil
	}
	rows, err := access.tx.QueryContext(ctx, effectiveFieldAccessQuery, access.tenantID(), access.projectID, typeID)
	if err != nil {
		return nil, err
	}
	items, err := platformdb.ScanRows(rows, func(row platformdb.RowScanner) (fieldAccessPolicy, error) {
		var policy fieldAccessPolicy
		var readRoles, readGroups []byte
		if err := row.Scan(&policy.id, &readRoles, &readGroups); err != nil {
			return fieldAccessPolicy{}, err
		}
		if err := json.Unmarshal(readRoles, &policy.readRoles); err != nil {
			return fieldAccessPolicy{}, err
		}
		if err := json.Unmarshal(readGroups, &policy.readGroups); err != nil {
			return fieldAccessPolicy{}, err
		}
		return policy, nil
	})
	if err != nil {
		return nil, err
	}
	byID := indexBy(items, func(policy fieldAccessPolicy) string { return policy.id })
	access.fieldAccess[typeID] = byID
	return byID, nil
}

func scanString(row platformdb.RowScanner) (string, error) {
	var value string
	err := row.Scan(&value)
	return value, err
}

func indexBy[T any, K comparable](items []T, key func(T) K) map[K]T {
	result := make(map[K]T, len(items))
	for _, item := range items {
		result[key(item)] = item
	}
	return result
}

func sliceOrEmpty[T any](items []T) []T {
	if items == nil {
		return []T{}
	}
	return items
}
