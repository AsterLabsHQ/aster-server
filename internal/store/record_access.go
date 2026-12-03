package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
)

type recordRowLifecycle uint8

const (
	recordLifecycleActive recordRowLifecycle = iota + 1
	recordLifecycleNotDeleted
	recordLifecycleDeleted
	recordLifecycleHistorical // Retained rows still require the current audience decision.
)

// These SQL expressions come from static queries; caller input is supplied as separate parameters.
func recordLifecycleSQL(recordAlias string, lifecycle recordRowLifecycle) string {
	switch lifecycle {
	case recordLifecycleActive:
		return recordAlias + ".deleted_at IS NULL AND " + recordAlias + ".archived_at IS NULL"
	case recordLifecycleNotDeleted:
		return recordAlias + ".deleted_at IS NULL"
	case recordLifecycleDeleted:
		return recordAlias + ".deleted_at IS NOT NULL"
	case recordLifecycleHistorical:
		return "true"
	default:
		return "false"
	}
}

func recordVisibilityInLifecycleSQL(recordAlias, memberExpression, adminExpression string, lifecycle recordRowLifecycle) string {
	audience := recordRowAudienceSQL(recordAlias, memberExpression, adminExpression)
	if lifecycle == recordLifecycleHistorical {
		return audience
	}
	return "(" + recordLifecycleSQL(recordAlias, lifecycle) + " AND " + audience + ")"
}

// Ordinary read visibility includes archived work items when the caller does not require activity.
func recordVisibilitySQL(recordAlias, memberExpression, adminExpression string) string {
	return recordVisibilityInLifecycleSQL(recordAlias, memberExpression, adminExpression, recordLifecycleNotDeleted)
}

// entityTypeUnrestricted reports whether a live entity type loaded in the same
// transaction has project-wide read visibility with no group or rule filters.
// projectTypeColumns normalizes visibility='project' to "".
func entityTypeUnrestricted(kind Type) bool {
	return (kind.Visibility == "" || kind.Visibility == "project") && len(kind.ReadGroupIDs) == 0 && len(kind.VisibilityRules) == 0
}

// recordRowAudienceSQL applies the current record and type policy to a row.
func recordRowAudienceSQL(recordAlias, memberExpression, adminExpression string) string {
	return fmt.Sprintf(`(COALESCE((%[2]s), false) OR EXISTS (
		SELECT 1 FROM entity_types visibility_type
		WHERE (visibility_type.tenant_id, visibility_type.project_id, visibility_type.id)
			= (%[1]s.tenant_id, %[1]s.project_id, %[1]s.type_id)
		AND %[3]s))`, recordAlias, adminExpression, recordTypeVisibilitySQL(recordAlias, "visibility_type", memberExpression))
}

// The type row must be the record's type in the same tenant and project.
func recordTypeVisibilitySQL(recordAlias, typeAlias, memberExpression string) string {
	groupGrant := activePermissionGroupSQL(recordAlias+".tenant_id", recordAlias+".project_id", memberExpression, typeAlias+".read_group_ids")
	return fmt.Sprintf(`((cardinality(%[2]s.read_group_ids) = 0 OR %[4]s)
		AND (%[2]s.visibility = 'project' OR project_record_is_participant(
			%[1]s.tenant_id, %[1]s.project_id, %[1]s.id, %[1]s.created_by_member_id, (%[3]s)::text))
		AND %[5]s)`, recordAlias, typeAlias, memberExpression, groupGrant,
		recordAudienceSQL(recordAlias, typeAlias, memberExpression))
}

func recordAudienceSQL(recordAlias, typeAlias, memberExpression string) string {
	return fmt.Sprintf(`(%[2]s.visibility_rules = '[]'::jsonb OR project_record_audience_allows(
		%[1]s.tenant_id, %[1]s.project_id, %[1]s.id, %[1]s.created_by_member_id,
		%[1]s.attributes, %[2]s.visibility_rules, (%[3]s)::text))`, recordAlias, typeAlias, memberExpression)
}

func activePermissionGroupSQL(tenantExpression, projectExpression, memberExpression, groupIDsExpression string) string {
	return fmt.Sprintf(`(NULLIF((%[3]s)::text, '') IS NOT NULL AND EXISTS (
		SELECT 1 FROM tenant_permission_groups access_group
		JOIN tenant_permission_group_effective_members access_group_member
			ON (access_group_member.tenant_id, access_group_member.group_id) = (access_group.tenant_id, access_group.id)
		JOIN tenant_members access_member
			ON (access_member.tenant_id, access_member.id) = (access_group_member.tenant_id, access_group_member.member_id)
		WHERE access_group.tenant_id = %[1]s AND access_group_member.member_id = (%[3]s)::text
			AND access_group.active AND access_member.disabled_at IS NULL
			AND access_group.id = ANY(%[4]s)
			AND permission_group_space_allows(access_group.tenant_id, access_group.space_id,
				%[2]s, NULL, access_group_member.member_id)))`, tenantExpression, projectExpression, memberExpression, groupIDsExpression)
}

// recordRoleGrantSQL matches an actual assignment on this record. The
// predicate uses role_grant.role_id and can match either SQL or JSON role sets.
func recordRoleGrantSQL(recordAlias, memberExpression, rolePredicate string) string {
	return fmt.Sprintf(`EXISTS (
		SELECT 1 FROM record_role_assignments role_grant
		WHERE (role_grant.tenant_id, role_grant.project_id, role_grant.record_id, role_grant.member_id)
			= (%[1]s.tenant_id, %[1]s.project_id, %[1]s.id, (%[2]s)::text)
			AND (%[3]s))`, recordAlias, memberExpression, rolePredicate)
}

type permissionGroupScope struct {
	projectID string
	spaceID   string
}

func activePermissionGroupIDs(ctx context.Context, tx *sql.Tx, actor Principal, scope permissionGroupScope) ([]string, error) {
	if actor.IsApplication() || actor.MemberID == "" {
		return nil, nil
	}
	return queryRows(ctx, tx, func(row scanner) (string, error) {
		var id string
		err := row.Scan(&id)
		return id, err
	}, `SELECT permission_group.id FROM tenant_permission_groups permission_group
		JOIN tenant_permission_group_effective_members roster
			ON (roster.tenant_id, roster.group_id) = (permission_group.tenant_id, permission_group.id)
		JOIN tenant_members member ON (member.tenant_id, member.id) = (roster.tenant_id, roster.member_id)
		WHERE roster.tenant_id = $1 AND roster.member_id = $2 AND permission_group.active AND member.disabled_at IS NULL
		AND permission_group_space_allows(permission_group.tenant_id, permission_group.space_id,
			NULLIF($3, ''), NULLIF($4, ''), roster.member_id)
		ORDER BY permission_group.id`, actor.TenantID, actor.MemberID, scope.projectID, scope.spaceID)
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
	roleDefaults     *recordRoleDefaultsSnapshot
}

type recordGroupAccess struct {
	loaded bool
	ids    []string
}

func newRecordAccess(tx *sql.Tx, actor Principal, projectID string) recordAccess {
	return recordAccess{tx: tx, actor: actor, projectID: projectID, fieldAccess: make(map[string]map[string]recordFieldAccess),
		groupAccess: &recordGroupAccess{}, formulaAccess: &recordFormulaAccess{}, roleDefaults: &recordRoleDefaultsSnapshot{}}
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

func recordReadLifecycle(activeOnly bool) recordRowLifecycle {
	if activeOnly {
		return recordLifecycleActive
	}
	return recordLifecycleNotDeleted
}

func (access recordAccess) requireRecordVisibility(ctx context.Context, recordID string, activeOnly bool) error {
	lifecycle := recordReadLifecycle(activeOnly)
	if access.writing && !access.admin && !access.actor.IsApplication() {
		return access.requireWritableRecordVisibility(ctx, recordID, lifecycle)
	}
	return access.checkRecordVisibility(ctx, recordID, lifecycle)
}

func (access recordAccess) checkRecordVisibility(ctx context.Context, recordID string, lifecycle recordRowLifecycle) error {
	if !ValidWorkItemID(recordID) {
		return invisibleRecord()
	}
	var visible bool
	err := access.tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM records r
		WHERE r.tenant_id = $1 AND r.project_id = $2 AND r.id = $3 AND `+
		recordVisibilityInLifecycleSQL("r", "$4", "$5", lifecycle)+`)`, access.actor.TenantID, access.projectID, recordID, access.memberID(), access.admin).Scan(&visible)
	if err == nil && !visible {
		return invisibleRecord()
	}
	return err
}

func (access recordAccess) requireWritableRecordVisibility(ctx context.Context, recordID string, lifecycle recordRowLifecycle) error {
	if !ValidWorkItemID(recordID) {
		return invisibleRecord()
	}
	var raw []byte
	err := access.tx.QueryRowContext(ctx, `SELECT to_jsonb(kind.read_group_ids || `+recordAudienceGroupIDsSQL+`) FROM records r
		JOIN entity_types kind ON (kind.tenant_id,kind.project_id,kind.id)=(r.tenant_id,r.project_id,r.type_id)
		WHERE (r.tenant_id,r.project_id,r.id)=($1,$2,$3)
		AND `+recordVisibilityInLifecycleSQL("r", "$4", "false", lifecycle), access.actor.TenantID, access.projectID,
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

// Current policies take precedence. If a field is unbound, its last published policy
// continues to protect retained record data and historical form submissions.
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

func (access recordAccess) fieldPolicies(ctx context.Context, typeID string) (map[string]recordFieldAccess, error) {
	if fields, exists := access.fieldAccess[typeID]; exists {
		return fields, nil
	}
	fields, err := queryRows(ctx, access.tx, func(row scanner) (recordFieldAccess, error) {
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
	}, effectiveRecordFieldAccessQuery, access.actor.TenantID, access.projectID, typeID)
	if err != nil {
		return nil, err
	}
	policy := indexBy(fields, func(field recordFieldAccess) string { return field.id })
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

func (access recordAccess) allowsFieldWrite(ctx context.Context, record Record, field recordFieldAccess, lock bool) (bool, error) {
	allowed, err := access.allowsField(ctx, record, field.read, lock)
	if err != nil || !allowed {
		return allowed, err
	}
	return access.allowsField(ctx, record, field.write, lock)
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

func (access recordAccess) projectFieldValues(ctx context.Context, record Record, values map[string]json.RawMessage) (map[string]json.RawMessage, error) {
	if access.admin || len(values) == 0 {
		return values, nil
	}
	readable, err := access.readableFieldIDs(ctx, record)
	if err != nil {
		return nil, err
	}
	result := make(map[string]json.RawMessage, len(values))
	for id, value := range values {
		if readable[id] {
			result[id] = value
		}
	}
	return result, nil
}

func fieldWriteForbidden() error {
	return &Error{Code: "field_write_forbidden", Message: "当前身份没有部分字段的读写权限", Status: 403}
}

func (access recordAccess) checkFieldWrites(ctx context.Context, record Record, values map[string]json.RawMessage) error {
	if access.admin || len(values) == 0 {
		return nil
	}
	fields, err := access.fieldPolicies(ctx, record.TypeID)
	if err != nil {
		return err
	}
	for id := range values {
		// Ordinary shape validation still rejects IDs outside the applicable definitions.
		field, exists := fields[id]
		if !exists {
			continue
		}
		allowed, err := access.allowsFieldWrite(ctx, record, field, access.writing)
		if err != nil {
			return err
		}
		if !allowed {
			return fieldWriteForbidden()
		}
	}
	return nil
}

func (access recordAccess) checkPinnedFieldWrites(ctx context.Context, record Record, form *RecordTransitionForm, values map[string]json.RawMessage) error {
	if err := access.checkFieldWrites(ctx, record, values); err != nil {
		return err
	}
	if access.admin || form == nil || len(values) == 0 {
		return nil
	}
	for _, field := range form.Fields {
		if _, submitted := values[field.ID]; !submitted {
			continue
		}
		allowed, err := access.allowsFieldWrite(ctx, record, fieldDefinitionAccess(field), access.writing)
		if err != nil {
			return err
		}
		if !allowed {
			return fieldWriteForbidden()
		}
	}
	return nil
}

func (access recordAccess) projectFieldForm(ctx context.Context, record Record, form *RecordTransitionForm) (*RecordTransitionForm, error) {
	if access.admin || form == nil {
		return form, nil
	}
	readable, err := access.readableFieldIDs(ctx, record)
	if err != nil {
		return nil, err
	}
	projected := *form
	projected.Fields = make([]Field, 0, len(form.Fields))
	for _, field := range form.Fields {
		if !readable[field.ID] {
			continue
		}
		allowed, err := access.allowsField(ctx, record, fieldDefinitionAccess(field).read, false)
		if err != nil {
			return nil, err
		}
		if allowed {
			projected.Fields = append(projected.Fields, field)
		}
	}
	return &projected, nil
}

func (access recordAccess) projectRecord(ctx context.Context, record Record) (Record, error) {
	records := []Record{record}
	if err := access.projectRecords(ctx, records); err != nil {
		return Record{}, err
	}
	return records[0], nil
}

func (access recordAccess) projectRecords(ctx context.Context, records []Record) error {
	if err := access.projectRecordsFormulaValues(ctx, records); err != nil {
		return err
	}
	for i, record := range records {
		projected, err := access.projectRecordAfterValues(ctx, record)
		if err != nil {
			return err
		}
		records[i] = projected
	}
	return nil
}

func (access recordAccess) projectRecordAfterValues(ctx context.Context, record Record) (Record, error) {
	record.inactiveRoleIDs = nil
	if access.admin {
		return record, nil
	}
	record.FlowTransitions = slices.Clone(record.FlowTransitions)
	for index := range record.FlowTransitions {
		transition := &record.FlowTransitions[index]
		form, err := access.projectFieldForm(ctx, record, transition.Form)
		if err != nil {
			return Record{}, err
		}
		transition.Form = form
	}
	return access.projectRecordReferences(ctx, record)
}

func (access recordAccess) projectRecordReferences(ctx context.Context, record Record) (Record, error) {
	if record.OwnerID == "" && len(record.PredecessorIDs) == 0 {
		return record, nil
	}
	references := record.PredecessorIDs
	if record.OwnerID != "" {
		references = append(slices.Clone(references), record.OwnerID)
	}
	visible, err := queryRows(ctx, access.tx, func(row scanner) (string, error) {
		var id string
		err := row.Scan(&id)
		return id, err
	}, `SELECT r.id FROM records r WHERE r.tenant_id = $1 AND r.project_id = $2 AND `+
		recordVisibilitySQL("r", "$3", "false")+` AND r.id = ANY($4::uuid[])`, access.actor.TenantID, access.projectID, access.memberID(), references)
	if err != nil {
		return Record{}, err
	}
	if !slices.Contains(visible, record.OwnerID) {
		record.OwnerID = ""
	}
	record.PredecessorIDs = slices.DeleteFunc(slices.Clone(record.PredecessorIDs), func(id string) bool {
		return !slices.Contains(visible, id)
	})
	return record, nil
}
