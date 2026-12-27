package workitem

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"strings"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	workitemquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/workitem"
	"github.com/AsterLabsHQ/aster-server/internal/data/authzread"
	"github.com/AsterLabsHQ/aster-server/internal/data/authzsql"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
)

// Service provides read-only single-project work-item queries, cross-project
// work-item queries, and CSV/XLSX record exports.
type Service struct {
	tx    *platformdb.TxManager
	cards workitemtx.CardReader
}

// NewService constructs a read-only work-item query service backed by tx.
func NewService(tx *platformdb.TxManager, cards workitemtx.CardReader) *Service {
	return &Service{tx: tx, cards: cards}
}

const tenantMemberActiveSQL = authzsql.TenantMemberActiveSQL

type readAccess struct {
	tx            *sql.Tx
	caller        workitemquery.Caller
	projectID     string
	admin         bool
	projectEditor bool
	canEdit       bool
	groupAccess   *groupAccessCache
	formulaAccess *formulaAccessCache
	fieldCache    *authzread.FieldPolicyCache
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

func newReadAccess(tx *sql.Tx, caller workitemquery.Caller, projectID string) readAccess {
	return readAccess{
		tx:            tx,
		caller:        caller,
		projectID:     projectID,
		groupAccess:   &groupAccessCache{},
		formulaAccess: &formulaAccessCache{},
		fieldCache:    authzread.NewFieldPolicyCache(),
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

func authorizeProjectRead(ctx context.Context, tx *sql.Tx, caller workitemquery.Caller, projectID string) (readAccess, int64, error) {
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
		if !slices.Contains(scopes, workitemquery.ScopeWorkItemsRead) {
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
		access.canEdit = role == "editor" && slices.Contains(scopes, workitemquery.ScopeWorkItemsWrite)
		return access, revision, nil
	}
	if subject.Kind() != authz.Member || subject.TenantID() == "" || subject.MemberID() == "" {
		return readAccess{}, 0, projectNotFound()
	}
	revision, role, err := authzread.ProjectRoleAccess(ctx, tx, subject, projectID, false)
	if err != nil {
		return readAccess{}, 0, err
	}
	access.admin = role == "admin"
	access.projectEditor = role == "editor"
	access.canEdit = role != "viewer"
	return access, revision, nil
}

func liveApplicationScopes(ctx context.Context, tx *sql.Tx, caller workitemquery.Caller) ([]string, error) {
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
		ids, err := authzread.ActivePermissionGroupIDs(ctx, access.tx, access.caller.Subject, access.projectID, "")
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

func (access readAccess) fieldPolicies(ctx context.Context, typeID string) (map[string]fieldAccessPolicy, error) {
	raw, err := authzread.ActiveFieldPolicies(ctx, access.tx, access.fieldCache, access.tenantID(), access.projectID, typeID)
	if err != nil {
		return nil, err
	}
	byID := make(map[string]fieldAccessPolicy, len(raw))
	for id, policy := range raw {
		byID[id] = fieldAccessPolicy{id: id, readRoles: policy.ReadRoles, readGroups: policy.ReadGroups}
	}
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
