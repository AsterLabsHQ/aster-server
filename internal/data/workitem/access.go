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

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	automationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/automation/model"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
	"github.com/AsterLabsHQ/aster-server/internal/data/authzread"
	"github.com/AsterLabsHQ/aster-server/internal/data/authzsql"
	automationtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/automation"
	importexporttx "github.com/AsterLabsHQ/aster-server/internal/data/tx/importexport"
)

const (
	applicationScopeWorkItemsRead  = "work_items:read"
	applicationScopeWorkItemsWrite = "work_items:write"

	participantsRecordVisibility = "participants"
	workItemTypeDisabledCode     = "work_item_type_disabled"

	tenantMemberActiveSQL = authzsql.TenantMemberActiveSQL

	recordDisplayCodeSQL = `COALESCE((
		SELECT series.prefix || '-' || r.record_number::text
		FROM project_record_number_series series
		WHERE (series.tenant_id, series.project_id, series.id) = (r.tenant_id, r.project_id, r.number_series_id)
	), '')`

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

func requireTenantMember(ctx context.Context, tx *sql.Tx, actor workitembiz.Actor) error {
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

func projectRoleAccess(ctx context.Context, tx *sql.Tx, actor workitembiz.Actor, projectID string, lock bool) (int64, string, error) {
	if actor.IsApplication() {
		return 0, "", applicationOperationForbidden()
	}
	if actor.Kind() != authz.Member {
		return 0, "", missing("project_not_found", "项目不存在或无法访问")
	}
	return authzread.ProjectRoleAccess(ctx, tx, actor.Subject, projectID, lock)
}

func projectAccessWithRole(ctx context.Context, tx *sql.Tx, actor workitembiz.Actor, projectID string, write bool) (int64, string, error) {
	revision, role, err := projectRoleAccess(ctx, tx, actor, projectID, write)
	if err == nil && write && role == "viewer" {
		err = forbidden("project_read_only", "当前成员没有项目写权限")
	}
	return revision, role, err
}

func requireConfigAdmin(ctx context.Context, tx *sql.Tx, actor workitembiz.Actor, projectID string, write bool) (int64, error) {
	if actor.IsApplication() {
		return 0, applicationOperationForbidden()
	}
	if actor.Kind() != authz.Member {
		return 0, missing("project_not_found", "项目不存在或无法访问")
	}
	return authzread.RequireConfigAdmin(ctx, tx, actor.Subject, projectID, write)
}

func automationContractActor(actor workitembiz.Actor) automationmodel.Actor {
	return automationmodel.Actor{
		TenantID: actor.TenantID(), MemberID: actor.MemberID(), RequestID: actor.RequestID,
		AppID: actor.ApplicationID(), InstallationID: actor.InstallationID(), TokenDigest: actor.Bearer.TokenDigest(),
	}
}

func automationExecutionForActor(ctx context.Context, actor workitembiz.Actor) *automationtx.InstallationExecution {
	return automationtx.InstallationExecutionForActor(ctx, automationContractActor(actor))
}

func validApplicationActor(actor workitembiz.Actor) bool {
	return actor.Kind() == authz.Installation && actor.Bearer.Subject() == actor.Subject && actor.Bearer.TokenDigest() != [32]byte{}
}

func liveApplicationScopesForActor(ctx context.Context, tx *sql.Tx, actor workitembiz.Actor) ([]string, error) {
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

func appInstallationAccess(ctx context.Context, tx *sql.Tx, actor workitembiz.Actor, requiredScope string, lock bool) error {
	mode := applicationRead
	if lock {
		mode = applicationWriteExclusive
	}
	return appInstallationAccessWithLock(ctx, tx, actor, requiredScope, mode)
}

type applicationLockMode int

const (
	applicationRead applicationLockMode = iota
	applicationWriteExclusive
	applicationWriteShared
)

func appInstallationAccessWithLock(ctx context.Context, tx *sql.Tx, actor workitembiz.Actor, requiredScope string, mode applicationLockMode) error {
	if execution := importexporttx.ApplicationExecutionFrom(ctx); execution != nil {
		return execution.RequireInstallation(tx, actor.Subject, actor.Bearer.TokenDigest(), requiredScope, mode != applicationRead)
	}
	if !validApplicationActor(actor) {
		return invalidApplicationToken()
	}
	if mode != applicationRead {
		const installationSQL = `SELECT 1 FROM application_installations
			WHERE tenant_id = $1 AND id = $2 AND application_id = $3 AND revoked_at IS NULL`
		var row *sql.Row
		if mode == applicationWriteShared {
			row = tx.QueryRowContext(ctx, installationSQL+` FOR SHARE`, actor.TenantID(), actor.InstallationID(), actor.ApplicationID())
		} else {
			row = tx.QueryRowContext(ctx, installationSQL+` FOR UPDATE`, actor.TenantID(), actor.InstallationID(), actor.ApplicationID())
		}
		var locked int
		err := row.Scan(&locked)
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

func applicationProjectRevision(ctx context.Context, tx *sql.Tx, actor workitembiz.Actor, projectID, scope string, write bool) (int64, error) {
	mode := applicationRead
	if write {
		mode = applicationWriteExclusive
	}
	return applicationProjectRevisionWithLock(ctx, tx, actor, projectID, scope, mode)
}

func applicationProjectRevisionWithLock(ctx context.Context, tx *sql.Tx, actor workitembiz.Actor, projectID, scope string, mode applicationLockMode) (int64, error) {
	write := mode != applicationRead
	if execution := automationExecutionForActor(ctx, actor); execution != nil {
		// Only the worker's action command can perform a mutation.
		if write {
			return 0, automationmodel.AuthorityUnavailable()
		}
		return automationProjectAccess(ctx, execution, tx, actor, projectID, scope)
	}
	if execution := importexporttx.ApplicationExecutionFrom(ctx); execution != nil {
		if err := execution.RequireProject(tx, actor.Subject, actor.Bearer.TokenDigest(), projectID, write); err != nil {
			return 0, err
		}
	}
	found := true
	if write {
		// Use the same project, installation, grant order as authorization changes.
		const applicationProjectSQL = `SELECT p.id FROM projects p JOIN application_project_grants g
			ON (g.tenant_id, g.project_id) = (p.tenant_id, p.id)
			WHERE p.tenant_id = $1 AND p.id = $2 AND project_scope_is_active(p.tenant_id,p.id) AND g.installation_id = $3`
		var row *sql.Row
		if mode == applicationWriteShared {
			row = tx.QueryRowContext(ctx, applicationProjectSQL+` FOR SHARE OF p`, actor.TenantID(), projectID, actor.InstallationID())
		} else {
			row = tx.QueryRowContext(ctx, applicationProjectSQL+` FOR UPDATE OF p`, actor.TenantID(), projectID, actor.InstallationID())
		}
		var id string
		err := row.Scan(&id)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return 0, err
		}
		found = err == nil
	}
	installMode := mode
	if !found {
		installMode = applicationRead
	}
	if err := appInstallationAccessWithLock(ctx, tx, actor, scope, installMode); err != nil {
		return 0, err
	}
	if !found {
		return 0, missing("project_not_found", "项目不存在或无法访问")
	}
	var revision int64
	var role string
	const applicationGrantSQL = `SELECT COALESCE(p.current_config_revision, 0), grant_role.role
		FROM active_projects p JOIN application_project_grants grant_role
			ON (grant_role.tenant_id, grant_role.project_id) = (p.tenant_id, p.id)
		WHERE p.tenant_id = $1 AND p.id = $2 AND grant_role.installation_id = $3`
	var row *sql.Row
	if mode == applicationWriteShared {
		row = tx.QueryRowContext(ctx, applicationGrantSQL+` FOR SHARE OF grant_role`, actor.TenantID(), projectID, actor.InstallationID())
	} else {
		row = tx.QueryRowContext(ctx, applicationGrantSQL, actor.TenantID(), projectID, actor.InstallationID())
	}
	err := row.Scan(&revision, &role)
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

func projectRevisionForScope(ctx context.Context, tx *sql.Tx, actor workitembiz.Actor, projectID, applicationScope string, write bool) (int64, error) {
	if actor.IsApplication() && applicationScope != "" {
		return applicationProjectRevision(ctx, tx, actor, projectID, applicationScope, write)
	}
	revision, _, err := projectAccessWithRole(ctx, tx, actor, projectID, write)
	return revision, err
}

// AuthorizeProjectWorkItemsReadTx checks project membership or the live work
// item read scope and project grant in an existing transaction.
func AuthorizeProjectWorkItemsReadTx(ctx context.Context, tx *sql.Tx, actor workitembiz.Actor, projectID string) error {
	_, err := projectRevisionForScope(ctx, tx, actor, projectID, applicationScopeWorkItemsRead, false)
	return err
}

func projectRecordReadAccess(ctx context.Context, tx *sql.Tx, actor workitembiz.Actor, projectID string) (int64, bool, error) {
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

func authorizeRecordForm(ctx context.Context, tx *sql.Tx, actor workitembiz.Actor, projectID string, create bool) (int64, bool, error) {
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

func recordAuthorizationContext(tx *sql.Tx, actor workitembiz.Actor, projectID, permissionID string) (authz.Context[sql.Tx], error) {
	if actor.Subject == (authz.Subject{}) {
		if actor.IsApplication() {
			return authz.Context[sql.Tx]{}, invalidApplicationToken()
		}
		return authz.Context[sql.Tx]{}, missing("project_not_found", "项目不存在或无法访问")
	}
	if projectID == "" || strings.TrimSpace(projectID) != projectID {
		return authz.Context[sql.Tx]{}, missing("project_not_found", "项目不存在或无法访问")
	}
	scope, err := authz.NewProjectContext(tx, actor.Subject, actor.TenantID(), projectID, permissionID)
	if errors.Is(err, authz.ErrSubjectNotAllowed) {
		return authz.Context[sql.Tx]{}, applicationOperationForbidden()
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
	tx                 *sql.Tx
	actor              workitembiz.Actor
	projectID          string
	admin              bool
	projectEditor      bool
	writing            bool
	fieldCache         *authzread.FieldPolicyCache
	groupAccess        *recordGroupAccess
	formulaAccess      *recordFormulaAccess
	roleDefaults       *recordRoleDefaultsSnapshot
	projectDefinitions recordProjectDefinitions
	// checking holds the rows of a batch while it is only checked.
	checking *recordBatchState
}

func newRecordAccess(tx *sql.Tx, actor workitembiz.Actor, projectID string) recordAccess {
	return recordAccess{
		tx:            tx,
		actor:         actor,
		projectID:     projectID,
		fieldCache:    authzread.NewFieldPolicyCache(),
		groupAccess:   &recordGroupAccess{},
		formulaAccess: &recordFormulaAccess{},
		roleDefaults:  &recordRoleDefaultsSnapshot{},
	}
}

func authorizeRecordRead(ctx context.Context, tx *sql.Tx, actor workitembiz.Actor, projectID string) (recordAccess, error) {
	access, _, err := authorizeRecordResourceRead(ctx, tx, actor, projectID, "work_item.read")
	return access, err
}

func authorizeRecordResourceRead(ctx context.Context, tx *sql.Tx, actor workitembiz.Actor, projectID, permissionID string) (recordAccess, int64, error) {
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

func loadRecordAccess(ctx context.Context, tx *sql.Tx, actor workitembiz.Actor, projectID string) (recordAccess, error) {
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

func loadRecordWriteAccess(ctx context.Context, tx *sql.Tx, actor workitembiz.Actor, projectID string) (recordAccess, error) {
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

func (access recordAccess) lockOrdinaryRecordWrite(ctx context.Context, recordID string) error {
	if !workitembiz.ValidWorkItemID(recordID) {
		return invisibleRecord()
	}
	// Check visibility before waiting on the row. The caller rechecks it in a
	// fresh statement under the record lock and, when needed, the group locks.
	var id string
	err := access.tx.QueryRowContext(ctx, `SELECT r.id FROM records r
		WHERE (r.tenant_id,r.project_id,r.id)=($1,$2,$3) AND `+
		authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(4), authzsql.Param(5), authzsql.NotDeleted)+
		` FOR NO KEY UPDATE OF r`, access.actor.TenantID(), access.projectID, recordID, access.memberID(), access.admin).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return invisibleRecord()
	}
	return err
}

func fenceRelatedFieldAudience(ctx context.Context, access recordAccess) error {
	// A field can change the visibility of a different record through a
	// related-participant rule. Such changes must exclude peer record writes.
	var relatedAudience bool
	err := access.tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM entity_types
		WHERE (tenant_id, project_id)=($1,$2)
		AND visibility_rules @? '$[*].relatedParticipants[*]')`,
		access.actor.TenantID(), access.projectID).Scan(&relatedAudience)
	if err == nil && relatedAudience {
		return errFieldsRequireExclusiveProject
	}
	return err
}

func (access recordAccess) requireRecordVisibility(ctx context.Context, recordID string, activeOnly bool) error {
	lifecycle := recordReadLifecycle(activeOnly)
	if access.writing && !access.admin && !access.actor.IsApplication() {
		return access.requireWritableRecordVisibility(ctx, recordID, lifecycle)
	}
	if access.checking != nil {
		if _, visible := access.checking.revisions[recordID]; !visible {
			return invisibleRecord()
		}
		return nil
	}
	return access.checkRecordVisibility(ctx, recordID, lifecycle)
}

func (access recordAccess) checkRecordVisibility(ctx context.Context, recordID string, lifecycle authzsql.Lifecycle) error {
	if !workitembiz.ValidWorkItemID(recordID) {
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
	if !workitembiz.ValidWorkItemID(recordID) {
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

func (s *Service) writeProjectWithTenantGuard(ctx context.Context, actor workitembiz.Actor, projectID, applicationScope string,
	guardTenant bool, fn func(*sql.Tx, int64) error,
) error {
	return s.tx.ReadWrite(ctx, func(tx *sql.Tx) error {
		revision, err := lockProjectWriteRevision(ctx, tx, actor, projectID, applicationScope, guardTenant)
		if err != nil {
			return err
		}
		return fn(tx, revision)
	})
}

func lockProjectWriteRevision(ctx context.Context, tx *sql.Tx, actor workitembiz.Actor, projectID, applicationScope string, guardTenant bool) (int64, error) {
	if guardTenant {
		if err := lockTenantDirectory(ctx, tx, actor.TenantID(), false); err != nil {
			return 0, err
		}
	}
	revision, err := projectRevisionForScope(ctx, tx, actor, projectID, applicationScope, true)
	if err != nil {
		return 0, err
	}
	if revision == 0 {
		return 0, conflict("project_unpublished", "项目配置尚未发布")
	}
	return revision, nil
}

func (s *Service) writeOrdinaryProjectRecord(ctx context.Context, actor workitembiz.Actor, projectID, applicationScope string, sharedProjectLock bool,
	fn func(*sql.Tx, int64) error,
) error {
	return s.tx.ReadWrite(ctx, func(tx *sql.Tx) error {
		var revision int64
		var err error
		if actor.IsApplication() {
			mode := applicationWriteExclusive
			if sharedProjectLock {
				mode = applicationWriteShared
			}
			revision, err = applicationProjectRevisionWithLock(ctx, tx, actor, projectID, applicationScope, mode)
		} else {
			if err := lockTenantDirectory(ctx, tx, actor.TenantID(), false); err != nil {
				return err
			}
			if err := authzread.ShareMemberIdentities(ctx, tx, actor.TenantID(), actor.MemberID()); err != nil {
				return err
			}
			if sharedProjectLock {
				var role string
				revision, role, err = authzread.ShareProjectRoleAccess(ctx, tx, actor.Subject, projectID)
				if err == nil && role == "viewer" {
					err = forbidden("project_read_only", "当前成员没有项目写权限")
				}
			} else {
				revision, _, err = projectAccessWithRole(ctx, tx, actor, projectID, true)
			}
		}
		if err != nil {
			return err
		}
		if revision == 0 {
			return conflict("project_unpublished", "项目配置尚未发布")
		}
		return fn(tx, revision)
	})
}

func activePermissionGroupIDs(ctx context.Context, tx *sql.Tx, actor workitembiz.Actor, projectID, spaceID string) ([]string, error) {
	return authzread.ActivePermissionGroupIDs(ctx, tx, actor.Subject, projectID, spaceID)
}

func matchesPermissionGroup(ctx context.Context, tx *sql.Tx, actor workitembiz.Actor, projectID, spaceID string, ids []string, lock bool) (bool, error) {
	return authzread.MatchesPermissionGroup(ctx, tx, actor.Subject, projectID, spaceID, ids, lock)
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

func convertFieldPolicies(raw map[string]authzread.FieldPolicy) map[string]recordFieldAccess {
	policy := make(map[string]recordFieldAccess, len(raw))
	for id, item := range raw {
		policy[id] = recordFieldAccess{
			id:    id,
			read:  recordFieldGrant{roles: item.ReadRoles, groups: item.ReadGroups},
			write: recordFieldGrant{roles: item.WriteRoles, groups: item.WriteGroups},
		}
	}
	return policy
}

func (access recordAccess) fieldPolicies(ctx context.Context, typeID string) (map[string]recordFieldAccess, error) {
	raw, err := authzread.ActiveFieldPolicies(ctx, access.tx, access.fieldCache, access.actor.TenantID(), access.projectID, typeID)
	if err != nil {
		return nil, err
	}
	return convertFieldPolicies(raw), nil
}

func (access recordAccess) fieldPoliciesFor(ctx context.Context, typeID string, candidateIDs []string) (map[string]recordFieldAccess, error) {
	raw, err := authzread.EffectiveFieldPolicies(ctx, access.tx, access.fieldCache, access.actor.TenantID(), access.projectID, typeID, candidateIDs)
	if err != nil {
		return nil, err
	}
	return convertFieldPolicies(raw), nil
}

func (access recordAccess) allFieldPolicies(ctx context.Context, typeID string) (map[string]recordFieldAccess, error) {
	raw, err := authzread.AllEffectiveFieldPolicies(ctx, access.tx, access.actor.TenantID(), access.projectID, typeID)
	if err != nil {
		return nil, err
	}
	return convertFieldPolicies(raw), nil
}

func mapKeys(values map[string]json.RawMessage) []string {
	if len(values) == 0 {
		return nil
	}
	keys := make([]string, 0, len(values))
	for id := range values {
		keys = append(keys, id)
	}
	return keys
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
	fields, err := access.fieldPoliciesFor(ctx, record.TypeID, mapKeys(record.Values))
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

// loadUpdatableRecordType checks that a type exists and is accessible to the
// caller without requiring creation permission or an enabled type.
func (access recordAccess) loadUpdatableRecordType(ctx context.Context, typeID string, lockGroups bool) error {
	if access.actor.IsApplication() {
		// Update imports inspect existing items, so installations need work_items:read too.
		if err := appInstallationAccess(ctx, access.tx, access.actor, applicationScopeWorkItemsRead, lockGroups); err != nil {
			return err
		}
	}
	var visibility string
	var rawGroups []byte
	err := access.tx.QueryRowContext(ctx, `SELECT visibility, to_jsonb(read_group_ids) FROM entity_types
		WHERE tenant_id = $1 AND project_id = $2 AND id = $3`, access.actor.TenantID(), access.projectID, typeID).
		Scan(&visibility, &rawGroups)
	if errors.Is(err, sql.ErrNoRows) {
		return invalid("unknown_type", "请选择当前项目的工作项类型")
	}
	if err != nil {
		return err
	}
	if access.actor.IsApplication() && visibility == participantsRecordVisibility {
		return forbidden("record_type_access_forbidden", "应用无法访问仅对参与人员可见的工作项类型")
	}
	var groups []string
	if err := json.Unmarshal(rawGroups, &groups); err != nil {
		return err
	}
	allowed, err := access.canReadTypeGroups(ctx, groups, lockGroups)
	if err != nil {
		return err
	}
	if !allowed {
		return forbidden("record_type_access_forbidden", "当前身份无法访问此工作项类型")
	}
	return nil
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
	TerminatedAt    *time.Time
	FrozenAt        *time.Time
}

func findRecord(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID string) (linkRecord, error) {
	return lookupLinkRecordWithLifecycle(ctx, tx, tenantID, projectID, recordID, authzsql.Active)
}

func findRecordIncludingArchived(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID string) (linkRecord, error) {
	return lookupLinkRecordWithLifecycle(ctx, tx, tenantID, projectID, recordID, authzsql.NotDeleted)
}

func findRecordIncludingDeleted(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID string) (linkRecord, error) {
	return lookupLinkRecordWithLifecycle(ctx, tx, tenantID, projectID, recordID, authzsql.Historical)
}

func lookupLinkRecordWithLifecycle(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID string, lifecycle authzsql.Lifecycle) (linkRecord, error) {
	if !workitembiz.ValidWorkItemID(recordID) {
		return linkRecord{}, invisibleRecord()
	}
	var result linkRecord
	var values, roles []byte
	err := tx.QueryRowContext(ctx, `SELECT r.id, r.type_id, r.title, r.status, r.attributes, r.revision, r.archived_at,
		r.terminated_at, r.frozen_at,
		(SELECT jsonb_object_agg(roles.role_id, roles.member_ids) FROM (
			SELECT a.role_id, jsonb_agg(a.member_id ORDER BY a.member_id) AS member_ids FROM record_role_assignments a
			WHERE (a.tenant_id, a.project_id, a.record_id) = (r.tenant_id, r.project_id, r.id) GROUP BY a.role_id
		) roles), COALESCE(r.business_line_id, '')
		FROM records r
		WHERE r.tenant_id = $1 AND r.project_id = $2 AND r.id = $3 AND `+
		authzsql.RecordLifecycle(authzsql.Table("r"), lifecycle),
		tenantID, projectID, recordID).
		Scan(&result.ID, &result.TypeID, &result.Title, &result.Status, &values, &result.Revision, &result.ArchivedAt,
			&result.TerminatedAt, &result.FrozenAt, &roles, &result.BusinessLineID)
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
			'required', f.required, 'numberFormat', f.number_format, 'options', COALESCE((SELECT jsonb_agg(jsonb_build_object('id', o.id, 'label', o.label, 'color', o.color, 'disabled', o.disabled, 'parentId', o.parent_id)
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

func (facts workItemRevisionFacts) revision(actor workitembiz.Actor, projectID string) (workitembiz.WorkItemRevision, error) {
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
	return workitembiz.WorkItemRevision(hex.EncodeToString(digest[:])), nil
}

func loadWorkItemRevisionScope(ctx context.Context, tx *sql.Tx, actor workitembiz.Actor, targets []workItemRevisionTarget,
	lifecycle authzsql.Lifecycle) (map[workItemRevisionKey]workitembiz.WorkItemRevision, error) {
	revisions := make(map[workItemRevisionKey]workitembiz.WorkItemRevision, len(targets))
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

func (access recordAccess) workItemRevision(ctx context.Context, recordID string, lifecycle authzsql.Lifecycle) (workitembiz.WorkItemRevision, error) {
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
