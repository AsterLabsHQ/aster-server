package definition

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
)

type PermissionGroupHistoricalUsageQuery struct {
	ProjectID    string
	Limit        int
	Cursor       string
	IncludeAudit bool
}

type PermissionGroupHistoricalUsagePage struct {
	GroupID               string                               `json:"groupId"`
	Active                bool                                 `json:"active"`
	ProjectID             string                               `json:"projectId"`
	CurrentConfigRevision int64                                `json:"currentConfigRevision"`
	Items                 []PermissionGroupHistoricalReference `json:"items"`
	NextCursor            string                               `json:"nextCursor,omitempty"`
}

type PermissionGroupHistoricalReference struct {
	Kind                          string `json:"kind"`
	ConfigRevision                int64  `json:"configRevision"`
	TypeID                        string `json:"typeId"`
	FieldID                       string `json:"fieldId"`
	FieldName                     string `json:"fieldName"`
	WorkflowID                    string `json:"workflowId,omitempty"`
	FormID                        string `json:"formId,omitempty"`
	FormName                      string `json:"formName,omitempty"`
	Permission                    string `json:"permission"`
	ActiveRecordCount             int64  `json:"activeRecordCount"`
	ArchivedRecordCount           int64  `json:"archivedRecordCount"`
	ActivePinnedFormRecordCount   int64  `json:"activePinnedFormRecordCount,omitempty"`
	ArchivedPinnedFormRecordCount int64  `json:"archivedPinnedFormRecordCount,omitempty"`
}

type permissionGroupHistoricalPosition struct {
	Scope      string `json:"scope"`
	Kind       string `json:"kind"`
	Revision   int64  `json:"revision"`
	TypeID     string `json:"typeId"`
	FieldID    string `json:"fieldId"`
	WorkflowID string `json:"workflowId,omitempty"`
	FormID     string `json:"formId,omitempty"`
	Permission string `json:"permission"`
}

func (s *Service) SpacePermissionGroupHistoricalUsage(ctx context.Context, actor Actor, spaceID, groupID string,
	query PermissionGroupHistoricalUsageQuery,
) (PermissionGroupHistoricalUsagePage, error) {
	if actor.IsApplication() {
		return PermissionGroupHistoricalUsagePage{}, applicationOperationForbidden()
	}
	if !configIdentifier.MatchString(query.ProjectID) {
		return PermissionGroupHistoricalUsagePage{}, invalid("invalid_project", "请选择需要核查的项目")
	}
	if query.Limit == 0 {
		query.Limit = 20
	}
	if query.Limit < 1 || query.Limit > 100 {
		return PermissionGroupHistoricalUsagePage{}, invalid("invalid_limit", "每页可读取 1 至 100 条历史权限引用")
	}
	filter := "historical:" + query.ProjectID
	if query.IncludeAudit {
		filter += ":audit"
	}
	scope := permissionGroupUsageCursorScope(actor, spaceID, groupID, filter)
	position, err := decodePermissionGroupHistoricalCursor(query.Cursor, scope, query.IncludeAudit)
	if err != nil {
		return PermissionGroupHistoricalUsagePage{}, err
	}
	return readSpaceValue(ctx, s, func(tx *sql.Tx) (PermissionGroupHistoricalUsagePage, error) {
		if _, err := requireSpaceAdmin(ctx, tx, actor, spaceID, false); err != nil {
			return PermissionGroupHistoricalUsagePage{}, err
		}
		revision, err := historicalUsageProjectRevision(ctx, tx, actor, spaceID, query.ProjectID)
		if err != nil {
			return PermissionGroupHistoricalUsagePage{}, err
		}
		active, err := loadSpacePermissionGroupActive(ctx, tx, actor.TenantID(), spaceID, groupID)
		if err != nil {
			return PermissionGroupHistoricalUsagePage{}, err
		}
		items, err := queryPermissionGroupHistoricalReferences(ctx, tx, actor.TenantID(), groupID, query, position)
		if err != nil {
			return PermissionGroupHistoricalUsagePage{}, err
		}
		page := PermissionGroupHistoricalUsagePage{GroupID: groupID, Active: active, ProjectID: query.ProjectID,
			CurrentConfigRevision: revision, Items: items}
		if len(items) > query.Limit {
			page.Items = items[:query.Limit]
			last := page.Items[len(page.Items)-1]
			raw, err := json.Marshal(permissionGroupHistoricalPosition{
				Scope: scope, Kind: last.Kind, Revision: last.ConfigRevision, TypeID: last.TypeID, FieldID: last.FieldID,
				WorkflowID: last.WorkflowID, FormID: last.FormID, Permission: last.Permission,
			})
			if err != nil {
				return PermissionGroupHistoricalUsagePage{}, err
			}
			page.NextCursor = base64.RawURLEncoding.EncodeToString(raw)
		}
		return page, nil
	})
}

func historicalUsageProjectRevision(ctx context.Context, tx *sql.Tx, actor Actor, spaceID, projectID string) (int64, error) {
	var revision int64
	var role string
	err := tx.QueryRowContext(ctx, `SELECT COALESCE(p.current_config_revision, 0), m.role
		FROM projects p JOIN project_members m ON (m.tenant_id,m.project_id)=(p.tenant_id,p.id)
		WHERE (p.tenant_id,p.id,p.space_id,m.member_id)=($1,$2,$3,$4)
			AND project_scope_is_active(p.tenant_id,p.id)
			AND EXISTS (SELECT 1 FROM tenant_members tm LEFT JOIN users u ON u.id = tm.user_id
				WHERE (tm.tenant_id,tm.id)=($1,$4) AND tm.disabled_at IS NULL AND (tm.user_id IS NULL OR u.status = 'active'))`,
		actor.TenantID(), projectID, spaceID, actor.MemberID()).Scan(&revision, &role)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, missing("project_not_found", "项目不存在或无法访问")
	}
	if err != nil {
		return 0, err
	}
	if role != "admin" {
		return 0, forbidden("project_admin_required", "需要项目管理员权限")
	}
	return revision, nil
}

func queryPermissionGroupHistoricalReferences(ctx context.Context, tx *sql.Tx, tenantID, groupID string,
	query PermissionGroupHistoricalUsageQuery, position permissionGroupHistoricalPosition,
) ([]PermissionGroupHistoricalReference, error) {
	args := []any{tenantID, query.ProjectID, groupID, position.Kind, position.Revision, position.TypeID,
		position.FieldID, position.WorkflowID, position.FormID, position.Permission, query.Limit + 1}
	// The C-collated kind leads the cursor. Earlier kinds cannot appear on this page.
	var rows *sql.Rows
	var err error
	switch {
	case !query.IncludeAudit || position.Kind == "pinned_form" || position.Kind == "retired_field":
		rows, err = tx.QueryContext(ctx, permissionGroupHistoricalReferencesSQL, args...)
	case position.Kind == "audit_retired_field":
		rows, err = tx.QueryContext(ctx, permissionGroupHistoricalReferencesWithRetiredAuditSQL, args...)
	default:
		rows, err = tx.QueryContext(ctx, permissionGroupHistoricalReferencesWithAuditSQL, args...)
	}
	return querySpaceRows(rows, err, scanPermissionGroupHistoricalReference)
}

func decodePermissionGroupHistoricalCursor(cursor, scope string, includeAudit bool) (permissionGroupHistoricalPosition, error) {
	if cursor == "" {
		return permissionGroupHistoricalPosition{}, nil
	}
	invalidCursor := invalid("invalid_cursor", "历史权限引用的分页标识无效")
	if len(cursor) > 2048 {
		return permissionGroupHistoricalPosition{}, invalidCursor
	}
	raw, err := base64.RawURLEncoding.DecodeString(cursor)
	if err != nil {
		return permissionGroupHistoricalPosition{}, invalidCursor
	}
	var position permissionGroupHistoricalPosition
	if err := json.Unmarshal(raw, &position); err != nil || position.Scope != scope || position.Revision < 1 ||
		!configIdentifier.MatchString(position.TypeID) || !configIdentifier.MatchString(position.FieldID) ||
		(position.Permission != "field_read" && position.Permission != "field_write") {
		return permissionGroupHistoricalPosition{}, invalidCursor
	}
	if (position.Kind == "audit_pinned_form" || position.Kind == "audit_retired_field") && (!includeAudit || position.Permission != "field_read") {
		return permissionGroupHistoricalPosition{}, invalidCursor
	}
	switch position.Kind {
	case "pinned_form", "audit_pinned_form":
		if !configIdentifier.MatchString(position.WorkflowID) || !configIdentifier.MatchString(position.FormID) {
			return permissionGroupHistoricalPosition{}, invalidCursor
		}
	case "retired_field", "audit_retired_field":
		if position.WorkflowID != "" || position.FormID != "" {
			return permissionGroupHistoricalPosition{}, invalidCursor
		}
	default:
		return permissionGroupHistoricalPosition{}, invalidCursor
	}
	return position, nil
}

func scanPermissionGroupHistoricalReference(row scanner) (PermissionGroupHistoricalReference, error) {
	var ref PermissionGroupHistoricalReference
	err := row.Scan(&ref.Kind, &ref.ConfigRevision, &ref.TypeID, &ref.FieldID, &ref.FieldName, &ref.WorkflowID,
		&ref.FormID, &ref.FormName, &ref.Permission, &ref.ActiveRecordCount, &ref.ArchivedRecordCount,
		&ref.ActivePinnedFormRecordCount, &ref.ArchivedPinnedFormRecordCount)
	return ref, err
}

const permissionGroupHistoricalReferencesBaseCTEs = permissionGroupHistoricalPinnedCTEs + permissionGroupHistoricalRetiredCTEs

const permissionGroupHistoricalReferenceSelect = `
SELECT kind, config_revision, type_id, field_id, field_name, flow_key, form_id, form_name, permission,
	active_count, archived_count, active_pinned_count, archived_pinned_count
FROM (SELECT * FROM pinned_references UNION ALL SELECT * FROM retired_references`

const permissionGroupHistoricalReferencePage = `) refs
WHERE (kind COLLATE "C", config_revision, type_id COLLATE "C", field_id COLLATE "C", flow_key COLLATE "C", form_id COLLATE "C", permission COLLATE "C")
	> ($4::text COLLATE "C", $5::bigint, $6::text COLLATE "C", $7::text COLLATE "C", $8::text COLLATE "C", $9::text COLLATE "C", $10::text COLLATE "C")
ORDER BY kind COLLATE "C", config_revision, type_id COLLATE "C", field_id COLLATE "C", flow_key COLLATE "C", form_id COLLATE "C", permission COLLATE "C"
LIMIT $11`

const permissionGroupHistoricalReferencesSQL = permissionGroupHistoricalReferencesBaseCTEs +
	permissionGroupHistoricalReferenceSelect + permissionGroupHistoricalReferencePage

const permissionGroupHistoricalReferencesWithAuditSQL = permissionGroupHistoricalReferencesBaseCTEs +
	permissionGroupHistoricalAuditFormFieldsCTE + permissionGroupHistoricalAuditRelevantFieldsCTE +
	permissionGroupHistoricalAuditFieldCTEs + permissionGroupHistoricalAuditPinCTEs + permissionGroupHistoricalReferenceSelect +
	` UNION ALL SELECT * FROM audit_pinned_references UNION ALL SELECT * FROM audit_retired_references` + permissionGroupHistoricalReferencePage

const permissionGroupHistoricalReferencesWithRetiredAuditSQL = permissionGroupHistoricalReferencesBaseCTEs +
	permissionGroupHistoricalAuditRetiredOnlyFieldsCTE + permissionGroupHistoricalAuditFieldCTEs + permissionGroupHistoricalReferenceSelect +
	` UNION ALL SELECT * FROM audit_retired_references` + permissionGroupHistoricalReferencePage
