package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"

	"ones.local/backend/internal/authz"
	"ones.local/backend/internal/authzread"
	"ones.local/backend/internal/authzsql"
)

// entityTypeUnrestricted reports whether a live entity type loaded in the same
// transaction has project-wide read visibility with no group or rule filters.
// projectTypeColumns normalizes visibility='project' to "".
func entityTypeUnrestricted(kind Type) bool {
	return (kind.Visibility == "" || kind.Visibility == "project") && len(kind.ReadGroupIDs) == 0 && len(kind.VisibilityRules) == 0
}

type permissionGroupScope struct {
	projectID string
	spaceID   string
}

func activePermissionGroupIDs(ctx context.Context, tx *sql.Tx, actor Principal, scope permissionGroupScope) ([]string, error) {
	if actor.IsApplication() || actor.MemberID == "" {
		return nil, nil
	}
	subject, err := authz.NewMemberSubject(actor.TenantID, actor.MemberID)
	if err != nil {
		return nil, err
	}
	return authzread.ActivePermissionGroupIDs(ctx, tx, subject, scope.projectID, scope.spaceID)
}

type recordAccess struct {
	tx               *sql.Tx
	actor            Principal
	projectID        string
	admin            bool
	projectEditor    bool
	writing          bool
	publicMetricRead bool
	rollupProof      func(ProjectRollup, calculatedRecordRollup) error
	fieldAccess      map[string]map[string]recordFieldAccess
	groupAccess      *recordGroupAccess
	formulaAccess    *recordFormulaAccess
}

type recordGroupAccess struct {
	loaded bool
	ids    []string
}

func newRecordAccess(tx *sql.Tx, actor Principal, projectID string) recordAccess {
	return recordAccess{tx: tx, actor: actor, projectID: projectID, fieldAccess: make(map[string]map[string]recordFieldAccess),
		groupAccess: &recordGroupAccess{}, formulaAccess: &recordFormulaAccess{}}
}

func loadRecordAccess(ctx context.Context, tx *sql.Tx, actor Principal, projectID string) (recordAccess, error) {
	access := newRecordAccess(tx, actor, projectID)
	if actor.IsApplication() {
		_, err := applicationProjectRevision(ctx, tx, actor, projectID, "", false)
		return access, err
	}
	_, _, role, err := projectAccessWithRole(ctx, tx, actor, projectID, false)
	access.admin = role == "admin"
	access.projectEditor = role == "editor"
	return access, err
}

func loadRecordWriteAccess(ctx context.Context, tx *sql.Tx, actor Principal, projectID string) (recordAccess, error) {
	access, err := loadRecordAccess(ctx, tx, actor, projectID)
	access.writing = true
	return access, err
}

func projectRecordReadAccess(ctx context.Context, tx *sql.Tx, actor Principal, projectID string) (int64, bool, error) {
	var revision int64
	var role string
	var err error
	if actor.IsApplication() {
		revision, err = applicationProjectRevision(ctx, tx, actor, projectID, ApplicationScopeWorkItemsRead, false)
	} else {
		_, revision, role, err = projectAccessWithRole(ctx, tx, actor, projectID, false)
	}
	if err == nil && revision == 0 {
		err = conflict("project_unpublished", "项目尚未发布工作项配置")
	}
	return revision, role == "admin", err
}

func (access recordAccess) memberID() string {
	if access.actor.IsApplication() {
		return ""
	}
	return access.actor.MemberID
}

func (access recordAccess) requireVisible(ctx context.Context, recordID string) error {
	return access.requireRecordVisibility(ctx, recordID, false)
}

func recordReadLifecycle(activeOnly bool) authzsql.Lifecycle {
	if activeOnly {
		return authzsql.Active
	}
	return authzsql.NotDeleted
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
		authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(4), authzsql.Param(5), lifecycle)+`)`, access.actor.TenantID, access.projectID, recordID, access.memberID(), access.admin).Scan(&visible)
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
	err := access.tx.QueryRowContext(ctx, `SELECT to_jsonb(kind.read_group_ids || `+recordAudienceGroupIDsSQL+`) FROM records r
		JOIN entity_types kind ON (kind.tenant_id,kind.project_id,kind.id)=(r.tenant_id,r.project_id,r.type_id)
		WHERE (r.tenant_id,r.project_id,r.id)=($1,$2,$3)
		AND `+authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(4), authzsql.Ref("false"), lifecycle), access.actor.TenantID, access.projectID,
		recordID, access.memberID()).Scan(&raw)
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

func invisibleRecord() error {
	return missing("record_not_found", "工作项不存在或无法访问")
}

func (access recordAccess) canReadTypeGroups(ctx context.Context, groups []string, lock bool) (bool, error) {
	if access.admin || len(groups) == 0 {
		return true, nil
	}
	return access.matchesGroups(ctx, groups, lock)
}

type recordFieldAccess struct {
	id    string
	read  recordFieldGrant
	write recordFieldGrant
}

type recordFieldGrant struct {
	roles  []string
	groups []string
}

func fieldDefinitionAccess(field Field) recordFieldAccess {
	return recordFieldAccess{
		id:    field.ID,
		read:  recordFieldGrant{roles: field.ReadRoleIDs, groups: field.ReadGroupIDs},
		write: recordFieldGrant{roles: field.WriteRoleIDs, groups: field.WriteGroupIDs},
	}
}

func (access recordAccess) fieldPolicies(ctx context.Context, typeID string) (map[string]recordFieldAccess, error) {
	if fields, exists := access.fieldAccess[typeID]; exists {
		return fields, nil
	}
	raw, err := authzread.AllEffectiveFieldPolicies(ctx, access.tx, access.actor.TenantID, access.projectID, typeID)
	if err != nil {
		return nil, err
	}
	policy := make(map[string]recordFieldAccess, len(raw))
	for id, item := range raw {
		policy[id] = recordFieldAccess{
			id:    id,
			read:  recordFieldGrant{roles: item.ReadRoles, groups: item.ReadGroups},
			write: recordFieldGrant{roles: item.WriteRoles, groups: item.WriteGroups},
		}
	}
	access.fieldAccess[typeID] = policy
	return policy, nil
}

func (access recordAccess) matchesGroups(ctx context.Context, groups []string, lock bool) (bool, error) {
	if len(groups) == 0 || access.memberID() == "" {
		return false, nil
	}
	if lock {
		return matchesPermissionGroup(ctx, access.tx, access.actor, permissionGroupScope{projectID: access.projectID}, groups, true)
	}
	if !access.groupAccess.loaded {
		ids, err := activePermissionGroupIDs(ctx, access.tx, access.actor, permissionGroupScope{projectID: access.projectID})
		if err != nil {
			return false, err
		}
		access.groupAccess.ids, access.groupAccess.loaded = ids, true
	}
	return slices.ContainsFunc(groups, func(id string) bool { return slices.Contains(access.groupAccess.ids, id) }), nil
}

func (access recordAccess) allowsField(ctx context.Context, record Record, grant recordFieldGrant, lock bool) (bool, error) {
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

func (access recordAccess) readableFieldIDs(ctx context.Context, record Record) (map[string]bool, error) {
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

func fieldWriteForbidden() error {
	return &Error{Code: "field_write_forbidden", Message: "当前身份没有部分字段的读写权限", Status: 403}
}
