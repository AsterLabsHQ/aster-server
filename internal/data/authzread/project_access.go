// Package authzread provides shared read-only authorization and formula/rollup
// query helpers with read-only SQL so domains and read models share
// one authoritative implementation.
package authzread

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	definitionmodel "github.com/AsterLabsHQ/aster-server/internal/biz/definition/model"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	"github.com/AsterLabsHQ/aster-server/internal/data/authzsql"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
)

// FieldPolicy represents the effective role/group read and write restrictions on a field.
type FieldPolicy struct {
	ReadRoles   []string
	WriteRoles  []string
	ReadGroups  []string
	WriteGroups []string
}

// FieldPolicyCache caches active and on-demand retired field policies within one transaction.
type FieldPolicyCache struct {
	active  map[string]map[string]FieldPolicy
	retired map[string]map[string]*FieldPolicy
}

// NewFieldPolicyCache initializes an empty per-transaction field policy cache.
func NewFieldPolicyCache() *FieldPolicyCache {
	return &FieldPolicyCache{
		active:  make(map[string]map[string]FieldPolicy),
		retired: make(map[string]map[string]*FieldPolicy),
	}
}

// ProjectRoleAccess verifies active project membership for subject in projectID,
// optionally acquiring FOR UPDATE OF p, m and rechecking the writer post-lock.
func ProjectRoleAccess(ctx context.Context, tx *sql.Tx, subject authz.Subject, projectID string, lock bool) (int64, string, error) {
	if lock {
		return projectRoleAccess(ctx, tx, subject, projectID, projectRoleExclusive)
	}
	return projectRoleAccess(ctx, tx, subject, projectID, projectRoleRead)
}

// ShareProjectRoleAccess verifies the writer under shared project and membership locks.
func ShareProjectRoleAccess(ctx context.Context, tx *sql.Tx, subject authz.Subject, projectID string) (int64, string, error) {
	return projectRoleAccess(ctx, tx, subject, projectID, projectRoleShared)
}

// ShareProjectParticipantRoleAccess pins a command target (such as a new
// follower). The target need not be able to issue the command themselves.
func ShareProjectParticipantRoleAccess(ctx context.Context, tx *sql.Tx, participant authz.Subject, projectID string) (int64, string, error) {
	return projectRoleAccess(ctx, tx, participant, projectID, projectRoleParticipant)
}

// ShareMemberIdentities pins members and their account bindings before project authorization is checked.
func ShareMemberIdentities(ctx context.Context, tx *sql.Tx, tenantID string, memberIDs ...string) error {
	if _, err := tx.ExecContext(ctx, `SELECT id FROM tenant_members
		WHERE tenant_id = $1 AND id = ANY($2::text[]) ORDER BY id COLLATE "C" FOR SHARE`, tenantID, memberIDs); err != nil {
		return err
	}
	// Identity binding takes member locks before account locks, too.
	_, err := tx.ExecContext(ctx, `SELECT account.id FROM tenant_members member
		JOIN users account ON account.id = member.user_id
		WHERE member.tenant_id = $1 AND member.id = ANY($2::text[])
		ORDER BY account.id FOR SHARE OF account`, tenantID, memberIDs)
	return err
}

type projectRoleLock int

const (
	projectRoleRead projectRoleLock = iota
	projectRoleExclusive
	projectRoleShared
	projectRoleParticipant
)

func projectRoleAccess(ctx context.Context, tx *sql.Tx, subject authz.Subject, projectID string, mode projectRoleLock) (int64, string, error) {
	if subject.Kind() == authz.Installation {
		return 0, "", errs.Forbidden("application_operation_forbidden", "应用身份不能执行此操作")
	}
	if subject.Kind() != authz.Member {
		return 0, "", authz.ErrSubjectNotAllowed
	}
	var revision int64
	var role string
	var row *sql.Row
	switch mode {
	case projectRoleExclusive:
		row = tx.QueryRowContext(ctx, authzsql.ProjectRoleAccessLockSQL, subject.TenantID(), subject.MemberID(), projectID)
	case projectRoleShared, projectRoleParticipant:
		row = tx.QueryRowContext(ctx, authzsql.ProjectRoleAccessShareSQL, subject.TenantID(), subject.MemberID(), projectID)
	default:
		row = tx.QueryRowContext(ctx, authzsql.ProjectRoleAccessReadSQL, subject.TenantID(), subject.MemberID(), projectID)
	}
	err := row.Scan(&revision, &role)
	if err == nil && mode != projectRoleRead {
		err = recheckLockedProjectMember(ctx, tx, subject, projectID, mode != projectRoleParticipant)
	}
	if errors.Is(err, sql.ErrNoRows) {
		return 0, "", errs.NotFound("project_not_found", "项目不存在或无法访问")
	}
	if err != nil {
		return 0, "", err
	}
	return revision, role, nil
}

func recheckLockedProjectMember(ctx context.Context, tx *sql.Tx, subject authz.Subject, projectID string, writer bool) error {
	var active, human bool
	err := tx.QueryRowContext(ctx, authzsql.ProjectScopeAndMemberActiveSQL+", "+activeHumanMemberSQL,
		subject.TenantID(), subject.MemberID(), projectID).Scan(&active, &human)
	if err != nil {
		return err
	}
	if !active {
		return sql.ErrNoRows
	}
	if writer && !human {
		return errs.Forbidden("agent_token_read_only", "智能体成员令牌仅可用于获准的读取操作")
	}
	return nil
}

// ProjectRoleAccessWithProject verifies active project membership and returns the Project summary.
func ProjectRoleAccessWithProject(ctx context.Context, tx *sql.Tx, subject authz.Subject, projectID string, lock bool) (definitionmodel.Project, int64, string, error) {
	if subject.Kind() == authz.Installation {
		return definitionmodel.Project{}, 0, "", errs.Forbidden("application_operation_forbidden", "应用身份不能执行此操作")
	}
	if subject.Kind() != authz.Member {
		return definitionmodel.Project{}, 0, "", authz.ErrSubjectNotAllowed
	}
	var project definitionmodel.Project
	var templateID sql.NullString
	var templateRevision sql.NullInt64
	var revision int64
	var role string
	var row *sql.Row
	if lock {
		row = tx.QueryRowContext(ctx, authzsql.ProjectRoleAccessWithProjectLockSQL, subject.TenantID(), subject.MemberID(), projectID)
	} else {
		row = tx.QueryRowContext(ctx, authzsql.ProjectRoleAccessWithProjectReadSQL, subject.TenantID(), subject.MemberID(), projectID)
	}
	err := row.Scan(
		&project.ID, &project.Name, &project.SpaceID, &templateID, &templateRevision, &project.LifecycleRevision,
		&revision, &role,
	)
	if err == nil && lock {
		err = recheckLockedProjectMember(ctx, tx, subject, projectID, true)
	}
	if errors.Is(err, sql.ErrNoRows) {
		return definitionmodel.Project{}, 0, "", errs.NotFound("project_not_found", "项目不存在或无法访问")
	}
	if err != nil {
		return definitionmodel.Project{}, 0, "", err
	}
	if templateID.Valid {
		project.TemplateID = templateID.String
	}
	if templateRevision.Valid {
		project.TemplateRevision = templateRevision.Int64
	}
	return project, revision, role, nil
}

// RequireConfigAdmin enforces direct project administrator authority (locking project + member on writes).
func RequireConfigAdmin(ctx context.Context, tx *sql.Tx, subject authz.Subject, projectID string, write bool) (int64, error) {
	revision, role, err := ProjectRoleAccess(ctx, tx, subject, projectID, write)
	if err != nil {
		return 0, err
	}
	if write && role == "viewer" {
		return 0, errs.Forbidden("project_read_only", "当前成员没有项目写权限")
	}
	if role != "admin" {
		return 0, errs.Forbidden("project_admin_required", "需要项目管理员权限")
	}
	return revision, nil
}

// ActivePermissionGroupIDs returns the sorted active permission group IDs for memberID
// allowed within projectID or spaceID.
func ActivePermissionGroupIDs(ctx context.Context, tx *sql.Tx, subject authz.Subject, projectID, spaceID string) ([]string, error) {
	if subject.Kind() != authz.Member {
		return nil, nil
	}
	rows, err := tx.QueryContext(ctx, `SELECT permission_group.id FROM tenant_permission_groups permission_group
		JOIN tenant_permission_group_effective_members roster
			ON (roster.tenant_id, roster.group_id) = (permission_group.tenant_id, permission_group.id)
		JOIN tenant_members member ON (member.tenant_id, member.id) = (roster.tenant_id, roster.member_id)
		WHERE roster.tenant_id = $1 AND roster.member_id = $2 AND permission_group.active AND member.disabled_at IS NULL
		AND permission_group_space_allows(permission_group.tenant_id, permission_group.space_id,
			NULLIF($3, ''), NULLIF($4, ''), roster.member_id)
		ORDER BY permission_group.id`, subject.TenantID(), subject.MemberID(), projectID, spaceID)
	if err != nil {
		return nil, err
	}
	return platformdb.ScanRows(rows, func(row platformdb.RowScanner) (string, error) {
		var id string
		err := row.Scan(&id)
		return id, err
	})
}

// MatchesPermissionGroup checks whether subject belongs to at least one active group in ids,
// optionally acquiring FOR SHARE OF g before re-checking membership.
func MatchesPermissionGroup(ctx context.Context, tx *sql.Tx, subject authz.Subject, projectID, spaceID string, ids []string, lock bool) (bool, error) {
	if subject.Kind() != authz.Member || len(ids) == 0 {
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
		lockRows, err := tx.QueryContext(ctx, `SELECT g.id`+matchGroups+` ORDER BY g.id FOR SHARE OF g`,
			subject.TenantID(), ids, subject.MemberID(), projectID, spaceID)
		if err != nil {
			return false, err
		}
		locked, err := platformdb.ScanRows(lockRows, func(row platformdb.RowScanner) (string, error) {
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
	err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1`+matchGroups+`)`,
		subject.TenantID(), ids, subject.MemberID(), projectID, spaceID).Scan(&matches)
	return matches, err
}

// ActiveFieldPolicies returns current field policies from field_defs (never scanning config history).
func ActiveFieldPolicies(ctx context.Context, tx *sql.Tx, cache *FieldPolicyCache, tenantID, projectID, typeID string) (map[string]FieldPolicy, error) {
	if cache != nil {
		if cached, ok := cache.active[typeID]; ok {
			return cached, nil
		}
	}
	rows, err := tx.QueryContext(ctx, authzsql.ActiveFieldPoliciesSQL, tenantID, projectID, typeID)
	if err != nil {
		return nil, err
	}
	policies, err := scanFieldPolicies(rows)
	if err != nil {
		return nil, err
	}
	if cache != nil {
		cache.active[typeID] = policies
	}
	return policies, nil
}

// EffectiveFieldPolicies returns active policies plus on-demand retired policies ONLY for
// field IDs present in candidateFieldIDs that are absent from active field_defs.
// This avoids scanning historical project_config_revisions snapshots on the common path.
func EffectiveFieldPolicies(ctx context.Context, tx *sql.Tx, cache *FieldPolicyCache, tenantID, projectID, typeID string, candidateFieldIDs []string) (map[string]FieldPolicy, error) {
	active, err := ActiveFieldPolicies(ctx, tx, cache, tenantID, projectID, typeID)
	if err != nil {
		return nil, err
	}
	if len(candidateFieldIDs) == 0 {
		return active, nil
	}
	var uncachedMissing []string
	var hasRetired bool
	var typeRetired map[string]*FieldPolicy
	if cache != nil {
		typeRetired = cache.retired[typeID]
	}
	for _, id := range candidateFieldIDs {
		if _, isActive := active[id]; isActive {
			continue
		}
		if typeRetired != nil {
			if cachedPolicy, known := typeRetired[id]; known {
				if cachedPolicy != nil {
					hasRetired = true
				}
				continue
			}
		}
		if !slices.Contains(uncachedMissing, id) {
			uncachedMissing = append(uncachedMissing, id)
		}
	}
	if len(uncachedMissing) > 0 {
		rows, err := tx.QueryContext(ctx, authzsql.RetiredFieldPoliciesForIDsSQL, tenantID, projectID, typeID, uncachedMissing)
		if err != nil {
			return nil, err
		}
		fetched, err := scanFieldPolicies(rows)
		if err != nil {
			return nil, err
		}
		if cache != nil {
			if typeRetired == nil {
				typeRetired = make(map[string]*FieldPolicy, len(uncachedMissing))
				cache.retired[typeID] = typeRetired
			}
			for _, id := range uncachedMissing {
				if policy, found := fetched[id]; found {
					p := policy
					typeRetired[id] = &p
					hasRetired = true
				} else {
					typeRetired[id] = nil
				}
			}
		} else if len(fetched) > 0 {
			merged := make(map[string]FieldPolicy, len(active)+len(fetched))
			for id, policy := range active {
				merged[id] = policy
			}
			for id, policy := range fetched {
				merged[id] = policy
			}
			return merged, nil
		}
	}
	if !hasRetired {
		return active, nil
	}
	merged := make(map[string]FieldPolicy, len(active)+len(typeRetired))
	for id, policy := range active {
		merged[id] = policy
	}
	for _, id := range candidateFieldIDs {
		if _, isActive := merged[id]; isActive {
			continue
		}
		if p := typeRetired[id]; p != nil {
			merged[id] = *p
		}
	}
	return merged, nil
}

// AllEffectiveFieldPolicies returns all active and historical retired policies for a type.
// Reserved for explicit permission-preview diagnostics; hot record read/write paths must use EffectiveFieldPolicies.
func AllEffectiveFieldPolicies(ctx context.Context, tx *sql.Tx, tenantID, projectID, typeID string) (map[string]FieldPolicy, error) {
	rows, err := tx.QueryContext(ctx, authzsql.AllEffectiveFieldPoliciesSQL, tenantID, projectID, typeID)
	if err != nil {
		return nil, err
	}
	return scanFieldPolicies(rows)
}

// Preload resolves all types in a single page, including the pinned fields that
// are missing from the current definitions.
func (cache *FieldPolicyCache) Preload(ctx context.Context, tx *sql.Tx, tenantID, projectID string, fields map[string]map[string]bool) error {
	types := make([]string, 0, len(fields))
	for typeID := range fields {
		types = append(types, typeID)
		cache.active[typeID] = make(map[string]FieldPolicy)
		cache.retired[typeID] = make(map[string]*FieldPolicy)
	}
	rows, err := tx.QueryContext(ctx, authzsql.BatchFieldPoliciesSQL, tenantID, projectID, types)
	if err != nil {
		return err
	}
	items, err := platformdb.ScanRows(rows, scanBatchFieldPolicy)
	if err != nil {
		return err
	}
	for _, item := range items {
		cache.active[item.typeID][item.id] = item.policy
	}
	missing := make(map[string][]string)
	for typeID, ids := range fields {
		for id := range ids {
			if _, found := cache.active[typeID][id]; !found {
				missing[typeID] = append(missing[typeID], id)
				cache.retired[typeID][id] = nil
			}
		}
	}
	if len(missing) == 0 {
		return nil
	}
	raw, err := json.Marshal(missing)
	if err != nil {
		return err
	}
	rows, err = tx.QueryContext(ctx, authzsql.BatchRetiredFieldPoliciesSQL, tenantID, projectID, string(raw))
	if err != nil {
		return err
	}
	items, err = platformdb.ScanRows(rows, scanBatchFieldPolicy)
	if err != nil {
		return err
	}
	for _, item := range items {
		cache.retired[item.typeID][item.id] = &item.policy
	}
	return nil
}

type fieldPolicyRow struct {
	id, typeID string
	policy     FieldPolicy
}

func scanBatchFieldPolicy(row platformdb.RowScanner) (fieldPolicyRow, error) {
	return scanFieldPolicy(row, true)
}

func scanFieldPolicy(row platformdb.RowScanner, withType bool) (fieldPolicyRow, error) {
	var item fieldPolicyRow
	var readRoles, writeRoles, readGroups, writeGroups []byte
	targets := []any{&item.id, &readRoles, &writeRoles, &readGroups, &writeGroups}
	if withType {
		targets = append(targets, &item.typeID)
	}
	if err := row.Scan(targets...); err != nil {
		return fieldPolicyRow{}, err
	}
	if err := json.Unmarshal(readRoles, &item.policy.ReadRoles); err != nil {
		return fieldPolicyRow{}, err
	}
	if err := json.Unmarshal(writeRoles, &item.policy.WriteRoles); err != nil {
		return fieldPolicyRow{}, err
	}
	if err := json.Unmarshal(readGroups, &item.policy.ReadGroups); err != nil {
		return fieldPolicyRow{}, err
	}
	if err := json.Unmarshal(writeGroups, &item.policy.WriteGroups); err != nil {
		return fieldPolicyRow{}, err
	}
	return item, nil
}

func scanFieldPolicies(rows *sql.Rows) (map[string]FieldPolicy, error) {
	items, err := platformdb.ScanRows(rows, func(row platformdb.RowScanner) (fieldPolicyRow, error) {
		return scanFieldPolicy(row, false)
	})
	if err != nil {
		return nil, err
	}
	policies := make(map[string]FieldPolicy, len(items))
	for _, item := range items {
		policies[item.id] = item.policy
	}
	return policies, nil
}
