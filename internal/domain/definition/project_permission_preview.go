package definition

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"time"

	"ones.local/backend/internal/authzsql"
	platformid "ones.local/backend/internal/platform/id"
)

type ProjectPermissionPreviewInput struct {
	MemberID string `json:"memberId"`
	TypeID   string `json:"typeId"`
	RecordID string `json:"recordId,omitempty"`
}

type ProjectPermissionPreview struct {
	ConfigRevision int64                           `json:"configRevision"`
	MemberID       string                          `json:"memberId"`
	ProjectRole    string                          `json:"projectRole,omitempty"`
	TypeID         string                          `json:"typeId"`
	RecordID       string                          `json:"recordId,omitempty"`
	Modules        []ProjectPermissionModule       `json:"modules"`
	Create         ProjectPermissionDecision       `json:"create"`
	Record         *ProjectRecordPermissionPreview `json:"record,omitempty"`
}

type ProjectPermissionModule struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Visible bool   `json:"visible"`
	Reason  string `json:"reason,omitempty"`
}

type ProjectPermissionDecision struct {
	Allowed bool   `json:"allowed"`
	Reason  string `json:"reason,omitempty"`
}

type ProjectRecordPermissionPreview struct {
	Read         ProjectPermissionDecision `json:"read"`
	Update       ProjectPermissionDecision `json:"update"`
	BatchUpdate  ProjectPermissionDecision `json:"batchUpdate"`
	Export       ProjectPermissionDecision `json:"export"`
	TeamWorkTime ProjectPermissionDecision `json:"teamWorkTime"`
	TeamWorkload ProjectPermissionDecision `json:"teamWorkload"`
	Transition   ProjectPermissionDecision `json:"transition"`
	Archive      ProjectPermissionDecision `json:"archive"`
	Restore      ProjectPermissionDecision `json:"restore"`
	Delete       ProjectPermissionDecision `json:"delete"`
	Fields       []ProjectPermissionField  `json:"fields"`
}

type ProjectPermissionField struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Readable    bool   `json:"readable"`
	Writable    bool   `json:"writable"`
	ReadReason  string `json:"readReason,omitempty"`
	WriteReason string `json:"writeReason,omitempty"`
}

const (
	previewParticipantsVisibility = "participants"
	previewFormulaFieldKind       = "formula"
	previewWorkItemTypeDisabled   = "work_item_type_disabled"
)

type previewActionPolicy struct {
	Create       *previewActionRule `json:"create,omitempty"`
	Update       *previewActionRule `json:"update,omitempty"`
	BatchUpdate  *previewActionRule `json:"batchUpdate,omitempty"`
	Export       *previewActionRule `json:"export,omitempty"`
	Transition   *previewActionRule `json:"transition,omitempty"`
	Archive      *previewActionRule `json:"archive,omitempty"`
	Restore      *previewActionRule `json:"restore,omitempty"`
	Delete       *previewActionRule `json:"delete,omitempty"`
	Recover      *previewActionRule `json:"recover,omitempty"`
	TeamWorkTime *previewActionRule `json:"teamWorkTime,omitempty"`
	TeamWorkload *previewActionRule `json:"teamWorkload,omitempty"`
}

type previewActionRule struct {
	ProjectEditors bool     `json:"projectEditors,omitempty"`
	Creator        bool     `json:"creator,omitempty"`
	Assignees      bool     `json:"assignees,omitempty"`
	Applications   bool     `json:"applications,omitempty"`
	RoleIDs        []string `json:"roleIds,omitempty"`
	GroupIDs       []string `json:"groupIds,omitempty"`
}

type previewFormulaDefinition struct {
	Expression previewFormulaExpression `json:"expression"`
}

type previewFormulaExpression struct {
	Op      string                     `json:"op"`
	FieldID string                     `json:"fieldId,omitempty"`
	Args    []previewFormulaExpression `json:"args,omitempty"`
}

type previewFieldDef struct {
	ID            string                    `json:"id"`
	Name          string                    `json:"name"`
	Kind          string                    `json:"kind"`
	Formula       *previewFormulaDefinition `json:"formula,omitempty"`
	ReadRoleIDs   []string                  `json:"readRoleIds,omitempty"`
	WriteRoleIDs  []string                  `json:"writeRoleIds,omitempty"`
	ReadGroupIDs  []string                  `json:"readGroupIds,omitempty"`
	WriteGroupIDs []string                  `json:"writeGroupIds,omitempty"`
}

type previewTypeDef struct {
	id           string
	isTask       bool
	disabled     bool
	visibility   string
	actionPolicy *previewActionPolicy
	readGroupIDs []string
	fields       []previewFieldDef
}

type previewModuleDef struct {
	id              string
	name            string
	hidden          bool
	visibleGroupIDs []string
}

type previewRecord struct {
	id              string
	typeID          string
	archivedAt      *time.Time
	creatorMemberID string
	assigneeIDs     []string
	roleAssignments map[string][]string
}

type previewFieldGrant struct {
	roles  []string
	groups []string
}

type previewFieldPolicy struct {
	id    string
	read  previewFieldGrant
	write previewFieldGrant
}

type previewRecordAccess struct {
	tx            *sql.Tx
	tenantID      string
	memberID      string
	projectID     string
	admin         bool
	projectEditor bool
	groupsLoaded  bool
	groupIDs      []string
}

// PreviewProjectPermissions evaluates a member's current policies in a read-only transaction.
// Individual transition and data validation still run when a work item command is submitted.
func (s *Service) PreviewProjectPermissions(ctx context.Context, admin Actor, projectID string, input ProjectPermissionPreviewInput) (ProjectPermissionPreview, error) {
	if !configIdentifier.MatchString(input.MemberID) || !configIdentifier.MatchString(input.TypeID) ||
		(input.RecordID != "" && !configIdentifier.MatchString(input.RecordID)) {
		return ProjectPermissionPreview{}, invalid("invalid_permission_preview", "请提供有效的成员、工作项类型和工作项标识")
	}
	return readSpaceValue(ctx, s, func(tx *sql.Tx) (ProjectPermissionPreview, error) {
		authorization, err := projectAuthorizationContext(tx, admin, projectID, "permission_preview.explain")
		if err != nil {
			return ProjectPermissionPreview{}, err
		}
		revision, err := requireConfigAdmin(ctx, authorization.Transaction(), admin, authorization.ProjectID(), false)
		if err != nil {
			return ProjectPermissionPreview{}, err
		}
		role, denied, err := permissionPreviewMember(ctx, tx, admin.TenantID(), input.MemberID, projectID)
		if err != nil {
			return ProjectPermissionPreview{}, err
		}
		kind, err := loadPreviewType(ctx, tx, admin.TenantID(), projectID, input.TypeID)
		if err != nil {
			return ProjectPermissionPreview{}, err
		}
		var record previewRecord
		if input.RecordID != "" {
			record, err = findPreviewRecordIncludingArchived(ctx, tx, admin.TenantID(), projectID, input.RecordID)
			if err != nil {
				return ProjectPermissionPreview{}, err
			}
			if record.typeID != kind.id {
				return ProjectPermissionPreview{}, invalid("permission_preview_type_mismatch", "请选择该类型下的工作项")
			}
		}
		var access previewRecordAccess
		if denied == "" {
			access = previewRecordAccess{
				tx:            tx,
				tenantID:      admin.TenantID(),
				memberID:      input.MemberID,
				projectID:     projectID,
				admin:         role == "admin",
				projectEditor: role == "editor",
			}
		}
		modules, err := previewPermissionModules(ctx, tx, admin.TenantID(), projectID, kind, &access, denied)
		if err != nil {
			return ProjectPermissionPreview{}, err
		}
		result := ProjectPermissionPreview{
			ConfigRevision: revision,
			MemberID:       input.MemberID,
			ProjectRole:    role,
			TypeID:         kind.id,
			RecordID:       input.RecordID,
			Modules:        modules,
		}
		switch {
		case denied != "":
			result.Create.Reason = denied
		case role == "viewer":
			result.Create.Reason = "project_read_only"
		default:
			result.Create, err = permissionPreviewDecision(previewCanCreateType(ctx, &access, kind))
			if err != nil {
				return ProjectPermissionPreview{}, err
			}
		}
		if input.RecordID != "" {
			result.Record, err = previewRecordPermissions(ctx, &access, kind, record, role, denied)
			if err != nil {
				return ProjectPermissionPreview{}, err
			}
		}
		return result, nil
	})
}

func permissionPreviewMember(ctx context.Context, tx *sql.Tx, tenantID, memberID, projectID string) (role, denied string, err error) {
	var disabled bool
	err = tx.QueryRowContext(ctx, `SELECT NOT (`+tenantMemberActiveSQL+`), COALESCE(pm.role, '')
		FROM tenant_members tm LEFT JOIN project_members pm ON
		(pm.tenant_id, pm.project_id, pm.member_id) = (tm.tenant_id, $3, tm.id)
		WHERE (tm.tenant_id, tm.id) = ($1, $2)`, tenantID, memberID, projectID).Scan(&disabled, &role)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return "", "", missing("tenant_member_not_found", "组织成员不存在或无法访问")
	case err != nil:
		return "", "", err
	case disabled:
		return "", "member_disabled", nil
	case role == "":
		return "", "project_membership_required", nil
	default:
		return role, "", nil
	}
}

func loadPreviewType(ctx context.Context, tx *sql.Tx, tenantID, projectID, typeID string) (previewTypeDef, error) {
	var kind previewTypeDef
	var policyRaw, readGroupsRaw, fieldsRaw []byte
	err := tx.QueryRowContext(ctx, `SELECT t.id, t.is_task, t.disabled, COALESCE(NULLIF(t.visibility, 'project'), ''),
		t.action_policy, to_jsonb(t.read_group_ids), COALESCE((
			SELECT jsonb_agg(jsonb_build_object(
				'id', f.id, 'name', f.name, 'kind', f.kind, 'formula', f.formula,
				'readRoleIds', NULLIF(f.read_role_ids, '{}'::text[]),
				'writeRoleIds', NULLIF(f.write_role_ids, '{}'::text[]),
				'readGroupIds', NULLIF(f.read_group_ids, '{}'::text[]),
				'writeGroupIds', NULLIF(f.write_group_ids, '{}'::text[])
			) ORDER BY f.position, f.id)
			FROM field_defs f WHERE (f.tenant_id, f.project_id, f.type_id) = (t.tenant_id, t.project_id, t.id)
		), '[]'::jsonb)
		FROM entity_types t WHERE t.tenant_id = $1 AND t.project_id = $2 AND t.id = $3`,
		tenantID, projectID, typeID).Scan(&kind.id, &kind.isTask, &kind.disabled, &kind.visibility, &policyRaw, &readGroupsRaw, &fieldsRaw)
	if errors.Is(err, sql.ErrNoRows) {
		return previewTypeDef{}, invalid("unknown_type", "请选择当前项目的工作项类型")
	}
	if err != nil {
		return previewTypeDef{}, err
	}
	if len(policyRaw) != 0 {
		if err := json.Unmarshal(policyRaw, &kind.actionPolicy); err != nil {
			return previewTypeDef{}, err
		}
	}
	if err := json.Unmarshal(readGroupsRaw, &kind.readGroupIDs); err != nil {
		return previewTypeDef{}, err
	}
	if len(kind.readGroupIDs) == 0 {
		kind.readGroupIDs = nil
	}
	if err := json.Unmarshal(fieldsRaw, &kind.fields); err != nil {
		return previewTypeDef{}, err
	}
	return kind, nil
}

func findPreviewRecordIncludingArchived(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID string) (previewRecord, error) {
	if !platformid.IsValidUUIDv7(recordID) {
		return previewRecord{}, missing("record_not_found", "工作项不存在或无法访问")
	}
	var record previewRecord
	var assigneesRaw, rolesRaw []byte
	err := tx.QueryRowContext(ctx, `SELECT r.id, r.type_id, r.archived_at, COALESCE(r.created_by_member_id, ''),
		COALESCE((SELECT jsonb_agg(a.member_id ORDER BY a.member_id) FROM record_assignees a
			WHERE (a.tenant_id, a.project_id, a.record_id) = (r.tenant_id, r.project_id, r.id)), '[]'::jsonb),
		(SELECT jsonb_object_agg(roles.role_id, roles.member_ids) FROM (
			SELECT a.role_id, jsonb_agg(a.member_id ORDER BY a.member_id) AS member_ids FROM record_role_assignments a
			WHERE (a.tenant_id, a.project_id, a.record_id) = (r.tenant_id, r.project_id, r.id) GROUP BY a.role_id
		) roles)
		FROM records r
		JOIN project_record_flows flow ON (flow.tenant_id, flow.project_id, flow.config_revision, flow.type_id, flow.flow_key)
			= (r.tenant_id, r.project_id, r.flow_config_revision, r.type_id, r.flow_key)
		WHERE r.tenant_id = $1 AND r.project_id = $2 AND r.id = $3 AND `+
		authzsql.RecordLifecycle(authzsql.Table("r"), authzsql.NotDeleted),
		tenantID, projectID, recordID).
		Scan(&record.id, &record.typeID, &record.archivedAt, &record.creatorMemberID, &assigneesRaw, &rolesRaw)
	if errors.Is(err, sql.ErrNoRows) {
		return previewRecord{}, missing("record_not_found", "工作项不存在或无法访问")
	}
	if err != nil {
		return previewRecord{}, err
	}
	if record.archivedAt != nil {
		archivedAt := record.archivedAt.UTC()
		record.archivedAt = &archivedAt
	}
	if err := json.Unmarshal(assigneesRaw, &record.assigneeIDs); err != nil {
		return previewRecord{}, err
	}
	if len(rolesRaw) > 0 {
		if err := json.Unmarshal(rolesRaw, &record.roleAssignments); err != nil {
			return previewRecord{}, err
		}
	}
	return record, nil
}

func (access *previewRecordAccess) activeGroupIDs(ctx context.Context) ([]string, error) {
	if access.groupsLoaded {
		return access.groupIDs, nil
	}
	if access.memberID == "" {
		access.groupsLoaded = true
		return nil, nil
	}
	rows, err := access.tx.QueryContext(ctx, `SELECT permission_group.id FROM tenant_permission_groups permission_group
		JOIN tenant_permission_group_effective_members roster
			ON (roster.tenant_id, roster.group_id) = (permission_group.tenant_id, permission_group.id)
		JOIN tenant_members member ON (member.tenant_id, member.id) = (roster.tenant_id, roster.member_id)
		WHERE roster.tenant_id = $1 AND roster.member_id = $2 AND permission_group.active AND member.disabled_at IS NULL
		AND permission_group_space_allows(permission_group.tenant_id, permission_group.space_id,
			NULLIF($3, ''), NULLIF($4, ''), roster.member_id)
		ORDER BY permission_group.id`, access.tenantID, access.memberID, access.projectID, "")
	ids, err := querySpaceRows(rows, err, func(row scanner) (string, error) {
		var id string
		err := row.Scan(&id)
		return id, err
	})
	if err != nil {
		return nil, err
	}
	access.groupIDs, access.groupsLoaded = ids, true
	return ids, nil
}

func (access *previewRecordAccess) matchesGroups(ctx context.Context, groups []string) (bool, error) {
	if len(groups) == 0 || access.memberID == "" {
		return false, nil
	}
	memberGroups, err := access.activeGroupIDs(ctx)
	if err != nil {
		return false, err
	}
	return slices.ContainsFunc(groups, func(id string) bool { return slices.Contains(memberGroups, id) }), nil
}

func (access *previewRecordAccess) canReadTypeGroups(ctx context.Context, groups []string) (bool, error) {
	if access.admin || len(groups) == 0 {
		return true, nil
	}
	return access.matchesGroups(ctx, groups)
}

func (access *previewRecordAccess) allowsAction(ctx context.Context, record previewRecord, rule *previewActionRule, viewerGroups bool) (bool, error) {
	if access.admin || rule == nil {
		return true, nil
	}
	memberID := access.memberID
	if memberID == "" {
		return false, nil
	}
	if (rule.ProjectEditors && access.projectEditor) || (rule.Creator && record.creatorMemberID == memberID) ||
		(rule.Assignees && slices.Contains(record.assigneeIDs, memberID)) ||
		slices.ContainsFunc(rule.RoleIDs, func(roleID string) bool { return slices.Contains(record.roleAssignments[roleID], memberID) }) {
		return true, nil
	}
	if !access.projectEditor && !viewerGroups {
		return false, nil
	}
	return access.matchesGroups(ctx, rule.GroupIDs)
}

func (access *previewRecordAccess) allowsExplicitMemberRead(ctx context.Context, record previewRecord, rule *previewActionRule) (bool, error) {
	if rule == nil {
		return false, nil
	}
	return access.allowsAction(ctx, record, rule, true)
}

func (access *previewRecordAccess) requireAction(ctx context.Context, record previewRecord, rule *previewActionRule) error {
	allowed, err := access.allowsAction(ctx, record, rule, false)
	if err != nil {
		return err
	}
	if !allowed {
		return forbidden("record_action_forbidden", "当前身份没有此工作项类型的操作权限")
	}
	return nil
}

func (access *previewRecordAccess) requireVisible(ctx context.Context, recordID string) error {
	if !platformid.IsValidUUIDv7(recordID) {
		return missing("record_not_found", "工作项不存在或无法访问")
	}
	var visible bool
	err := access.tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM records r
		WHERE r.tenant_id = $1 AND r.project_id = $2 AND r.id = $3 AND `+
		authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(4), authzsql.Param(5), authzsql.NotDeleted)+`)`,
		access.tenantID, access.projectID, recordID, access.memberID, access.admin).Scan(&visible)
	if err == nil && !visible {
		return missing("record_not_found", "工作项不存在或无法访问")
	}
	return err
}

func (access *previewRecordAccess) describeRecordAudienceDenial(ctx context.Context, recordID string, requiresParticipant bool) (string, error) {
	var participant, allowed bool
	err := access.tx.QueryRowContext(ctx, `SELECT (NOT $5 OR project_record_is_participant(
		r.tenant_id, r.project_id, r.id, r.created_by_member_id, $4)),
		(true AND `+authzsql.TypeAudience(authzsql.Table("r"), authzsql.Table("kind"), authzsql.Param(4))+`)
		FROM records r JOIN entity_types kind ON (kind.tenant_id, kind.project_id, kind.id) = (r.tenant_id, r.project_id, r.type_id)
		WHERE (r.tenant_id, r.project_id, r.id) = ($1, $2, $3)`,
		access.tenantID, access.projectID, recordID, access.memberID, requiresParticipant).Scan(&participant, &allowed)
	if err != nil {
		return "", err
	}
	if !participant {
		return "record_participation_required", nil
	}
	if !allowed {
		return "record_visibility_rule_forbidden", nil
	}
	return "record_not_found", nil
}

func (access *previewRecordAccess) requireCompleteRecordLifecycleTopology(ctx context.Context) error {
	denied := forbidden("record_lifecycle_topology_authority_required", "此操作需要租户管理员和当前项目管理员权限")
	if !access.admin || access.memberID == "" {
		return denied
	}
	var allowed bool
	err := access.tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM tenant_admins a
		JOIN tenant_members m ON (m.tenant_id, m.id) = (a.tenant_id, a.member_id)
		LEFT JOIN users u ON u.id = m.user_id
		WHERE a.tenant_id = $1 AND a.member_id = $2 AND m.disabled_at IS NULL
		AND (m.user_id IS NULL OR u.status = 'active'))`,
		access.tenantID, access.memberID).Scan(&allowed)
	if err == nil && !allowed {
		return denied
	}
	return err
}

func (access *previewRecordAccess) allowsField(ctx context.Context, record previewRecord, grant previewFieldGrant) (bool, error) {
	if access.admin || (len(grant.roles) == 0 && len(grant.groups) == 0) {
		return true, nil
	}
	if access.memberID != "" && slices.ContainsFunc(grant.roles, func(id string) bool {
		return slices.Contains(record.roleAssignments[id], access.memberID)
	}) {
		return true, nil
	}
	return access.matchesGroups(ctx, grant.groups)
}

const previewEffectiveFieldAccessQuery = `WITH active AS MATERIALIZED (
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

func (access *previewRecordAccess) readableFieldIDs(ctx context.Context, record previewRecord) (map[string]bool, error) {
	if access.admin {
		return nil, nil
	}
	rows, err := access.tx.QueryContext(ctx, previewEffectiveFieldAccessQuery, access.tenantID, access.projectID, record.typeID)
	fields, err := querySpaceRows(rows, err, func(row scanner) (previewFieldPolicy, error) {
		var field previewFieldPolicy
		var readRoles, writeRoles, readGroups, writeGroups []byte
		if err := row.Scan(&field.id, &readRoles, &writeRoles, &readGroups, &writeGroups); err != nil {
			return previewFieldPolicy{}, err
		}
		for _, item := range []struct {
			raw    []byte
			target *[]string
		}{
			{readRoles, &field.read.roles}, {writeRoles, &field.write.roles},
			{readGroups, &field.read.groups}, {writeGroups, &field.write.groups},
		} {
			if err := json.Unmarshal(item.raw, item.target); err != nil {
				return previewFieldPolicy{}, err
			}
		}
		return field, nil
	})
	if err != nil {
		return nil, err
	}
	readable := make(map[string]bool, len(fields))
	for _, field := range fields {
		allowed, err := access.allowsField(ctx, record, field.read)
		if err != nil {
			return nil, err
		}
		if allowed {
			readable[field.id] = true
		}
	}
	return readable, nil
}

func previewCanCreateType(ctx context.Context, access *previewRecordAccess, kind previewTypeDef) error {
	allowed, err := access.canReadTypeGroups(ctx, kind.readGroupIDs)
	if err != nil {
		return err
	}
	if !allowed {
		return forbidden("record_type_access_forbidden", "当前身份无法访问此工作项类型")
	}
	if !access.admin && kind.actionPolicy != nil {
		if err := access.requireAction(ctx, previewRecord{}, kind.actionPolicy.Create); err != nil {
			return err
		}
	}
	if kind.disabled {
		return conflict(previewWorkItemTypeDisabled, "此工作项类型已停用，无法新建工作项")
	}
	return nil
}

func previewPermissionModules(ctx context.Context, tx *sql.Tx, tenantID, projectID string, kind previewTypeDef, access *previewRecordAccess, denied string) ([]ProjectPermissionModule, error) {
	rows, err := tx.QueryContext(ctx, `SELECT id, name, hidden, to_jsonb(visible_group_ids) FROM module_defs
		WHERE tenant_id = $1 AND project_id = $2 AND type_id = $3 ORDER BY position, id`, tenantID, projectID, kind.id)
	modules, err := querySpaceRows(rows, err, func(row scanner) (previewModuleDef, error) {
		var module previewModuleDef
		var groups []byte
		if err := row.Scan(&module.id, &module.name, &module.hidden, &groups); err != nil {
			return previewModuleDef{}, err
		}
		if err := json.Unmarshal(groups, &module.visibleGroupIDs); err != nil {
			return previewModuleDef{}, err
		}
		if len(module.visibleGroupIDs) == 0 {
			module.visibleGroupIDs = nil
		}
		return module, nil
	})
	if err != nil {
		return nil, err
	}
	visibleByID := make(map[string]bool, len(modules))
	if denied == "" && len(modules) != 0 {
		allowed, err := access.canReadTypeGroups(ctx, kind.readGroupIDs)
		if err != nil {
			return nil, err
		}
		if !allowed {
			denied = "record_type_access_forbidden"
		} else if access.admin || !slices.ContainsFunc(modules, func(module previewModuleDef) bool { return len(module.visibleGroupIDs) > 0 }) {
			for _, module := range modules {
				visibleByID[module.id] = true
			}
		} else {
			memberGroups, err := access.activeGroupIDs(ctx)
			if err != nil {
				return nil, err
			}
			for _, module := range modules {
				if len(module.visibleGroupIDs) == 0 || slices.ContainsFunc(module.visibleGroupIDs, func(group string) bool {
					return slices.Contains(memberGroups, group)
				}) {
					visibleByID[module.id] = true
				}
			}
		}
	}
	result := make([]ProjectPermissionModule, 0, len(modules))
	for _, module := range modules {
		item := ProjectPermissionModule{ID: module.id, Name: module.name}
		switch {
		case denied != "":
			item.Reason = denied
		case module.hidden:
			item.Reason = "module_hidden"
		case !visibleByID[module.id]:
			item.Reason = "module_group_required"
		case kind.disabled:
			item.Reason = previewWorkItemTypeDisabled
		default:
			item.Visible = true
		}
		result = append(result, item)
	}
	return result, nil
}

func previewRecordPermissions(ctx context.Context, access *previewRecordAccess, kind previewTypeDef, record previewRecord, role, denied string) (*ProjectRecordPermissionPreview, error) {
	read := ProjectPermissionDecision{Reason: denied}
	var err error
	if denied == "" {
		read, err = permissionPreviewDecision(access.requireVisible(ctx, record.id))
		if err != nil {
			return nil, err
		}
		if read.Reason == "record_not_found" {
			allowed, err := access.canReadTypeGroups(ctx, kind.readGroupIDs)
			if err != nil {
				return nil, err
			}
			if !allowed {
				read.Reason = "record_type_access_forbidden"
			} else {
				read.Reason, err = access.describeRecordAudienceDenial(ctx, record.id, kind.visibility == previewParticipantsVisibility)
				if err != nil {
					return nil, err
				}
			}
		}
	}
	result := &ProjectRecordPermissionPreview{
		Read: read, Update: read, BatchUpdate: read, Export: read,
		TeamWorkTime: read, TeamWorkload: read, Transition: read, Archive: read, Restore: read, Delete: read,
		Fields: make([]ProjectPermissionField, len(kind.fields)),
	}
	if read.Allowed {
		if err := previewRecordActionPermissions(ctx, access, kind, record, role, result); err != nil {
			return nil, err
		}
		var teamWorkTimeRule, teamWorkloadRule *previewActionRule
		if kind.actionPolicy != nil {
			teamWorkTimeRule = kind.actionPolicy.TeamWorkTime
			teamWorkloadRule = kind.actionPolicy.TeamWorkload
		}
		result.TeamWorkTime.Allowed, err = access.allowsExplicitMemberRead(ctx, record, teamWorkTimeRule)
		if err != nil {
			return nil, err
		}
		if !result.TeamWorkTime.Allowed {
			result.TeamWorkTime.Reason = "work_time_summary_forbidden"
		}
		result.TeamWorkload.Allowed, err = access.allowsExplicitMemberRead(ctx, record, teamWorkloadRule)
		if err != nil {
			return nil, err
		}
		if !result.TeamWorkload.Allowed {
			result.TeamWorkload.Reason = "team_workload_forbidden"
		}
	}
	var canReadFormula func(string) bool
	if read.Allowed && slices.ContainsFunc(kind.fields, func(field previewFieldDef) bool { return field.Kind == previewFormulaFieldKind }) {
		readable, err := access.readableFieldIDs(ctx, record)
		if err != nil {
			return nil, err
		}
		fieldsByID := make(map[string]previewFieldDef, len(kind.fields))
		for _, field := range kind.fields {
			fieldsByID[field.ID] = field
		}
		canReadFormula = previewFormulaReadability(fieldsByID, func(id string) bool { return readable == nil || readable[id] })
	}
	for i, field := range kind.fields {
		readGrant := previewFieldGrant{roles: field.ReadRoleIDs, groups: field.ReadGroupIDs}
		writeGrant := previewFieldGrant{roles: field.WriteRoleIDs, groups: field.WriteGroupIDs}
		item := ProjectPermissionField{ID: field.ID, Name: field.Name}
		if !read.Allowed {
			item.ReadReason = read.Reason
		} else if field.Kind == previewFormulaFieldKind {
			item.Readable = canReadFormula(field.ID)
			if !item.Readable {
				item.ReadReason = "field_read_forbidden"
			}
		} else {
			item.Readable, err = access.allowsField(ctx, record, readGrant)
			if err != nil {
				return nil, err
			}
			if !item.Readable {
				item.ReadReason = "field_read_forbidden"
			}
		}
		switch {
		case !item.Readable:
			item.WriteReason = item.ReadReason
		case field.Kind == previewFormulaFieldKind:
			item.WriteReason = "field_write_forbidden"
		case !result.Update.Allowed:
			item.WriteReason = result.Update.Reason
		default:
			item.Writable, err = access.allowsField(ctx, record, writeGrant)
			if err != nil {
				return nil, err
			}
			if !item.Writable {
				item.WriteReason = "field_write_forbidden"
			}
		}
		result.Fields[i] = item
	}
	return result, nil
}

func previewRecordActionPermissions(ctx context.Context, access *previewRecordAccess, kind previewTypeDef, record previewRecord, role string, result *ProjectRecordPermissionPreview) error {
	var policy previewActionPolicy
	if !access.admin && kind.actionPolicy != nil {
		policy = *kind.actionPolicy
	}
	for _, check := range []struct {
		decision *ProjectPermissionDecision
		rule     *previewActionRule
		restore  bool
	}{
		{&result.Update, policy.Update, false},
		{&result.Transition, policy.Transition, false},
		{&result.Archive, policy.Archive, false},
		{&result.Restore, policy.Restore, true},
	} {
		var decision ProjectPermissionDecision
		var err error
		switch {
		case role == "viewer":
			decision.Reason = "project_read_only"
		case record.archivedAt != nil && !check.restore:
			decision.Reason = "record_archived"
		case record.archivedAt == nil && check.restore:
			decision.Reason = "record_not_archived"
		default:
			decision, err = permissionPreviewDecision(access.requireAction(ctx, record, check.rule))
			if err != nil {
				return err
			}
		}
		if decision.Allowed && (check.decision == &result.Archive || (check.decision == &result.Restore && kind.isTask)) {
			decision, err = permissionPreviewDecision(access.requireCompleteRecordLifecycleTopology(ctx))
			if err != nil {
				return err
			}
		}
		*check.decision = decision
	}
	result.BatchUpdate = result.Update
	if result.Update.Allowed {
		var err error
		result.BatchUpdate, err = permissionPreviewDecision(access.requireAction(ctx, record, policy.BatchUpdate))
		if err != nil {
			return err
		}
	}
	if !access.admin && !access.projectEditor {
		result.Delete = ProjectPermissionDecision{Reason: "project_admin_required"}
	} else if access.admin {
		result.Delete = ProjectPermissionDecision{Allowed: true}
	} else if policy.Delete == nil {
		result.Delete = ProjectPermissionDecision{Reason: "record_action_forbidden"}
	} else {
		var err error
		result.Delete, err = permissionPreviewDecision(access.requireAction(ctx, record, policy.Delete))
		if err != nil {
			return err
		}
	}
	if result.Delete.Allowed {
		var err error
		result.Delete, err = permissionPreviewDecision(access.requireCompleteRecordLifecycleTopology(ctx))
		if err != nil {
			return err
		}
	}
	if record.archivedAt != nil {
		result.Export = ProjectPermissionDecision{Reason: "record_archived"}
		return nil
	}
	allowed, err := access.allowsAction(ctx, record, policy.Export, true)
	if err != nil {
		return err
	}
	result.Export = ProjectPermissionDecision{Allowed: allowed}
	if !allowed {
		result.Export.Reason = "record_action_forbidden"
	}
	return nil
}

func previewFormulaReadability(fields map[string]previewFieldDef, canRead func(string) bool) func(string) bool {
	checked := make(map[string]bool)
	var readable func(string) bool
	readable = func(id string) bool {
		if allowed, exists := checked[id]; exists {
			return allowed
		}
		checked[id] = false
		field, defined := fields[id]
		if !defined || !canRead(id) {
			return false
		}
		allowed := field.Kind != previewFormulaFieldKind || (field.Formula != nil && walkPreviewFormulaFields(field.Formula.Expression, readable))
		checked[id] = allowed
		return allowed
	}
	return readable
}

func walkPreviewFormulaFields(node previewFormulaExpression, visit func(string) bool) bool {
	if node.Op == "field" {
		return visit(node.FieldID)
	}
	for _, arg := range node.Args {
		if !walkPreviewFormulaFields(arg, visit) {
			return false
		}
	}
	return true
}

func permissionPreviewDecision(err error) (ProjectPermissionDecision, error) {
	if err == nil {
		return ProjectPermissionDecision{Allowed: true}, nil
	}
	var domain *Error
	if errors.As(err, &domain) && (domain.Status == 403 || domain.Status == 404 || domain.Code == previewWorkItemTypeDisabled) {
		return ProjectPermissionDecision{Reason: domain.Code}, nil
	}
	return ProjectPermissionDecision{}, err
}
