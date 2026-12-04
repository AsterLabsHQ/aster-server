package store

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"

	"ones.local/backend/internal/authzsql"
)

type MyWorkQuery struct {
	Limit  int
	Cursor string
}

type MyWorkItem struct {
	Project  Project `json:"project"`
	Record   Record  `json:"record"`
	TypeName string  `json:"typeName"`
}

type MyWorkPage struct {
	Items      []MyWorkItem `json:"items"`
	NextCursor string       `json:"nextCursor,omitempty"`
}

const myWorkAssignedRecordsSQL = `WITH potential_node_work AS MATERIALIZED (
	SELECT project_id, record_id FROM record_node_assignees WHERE tenant_id=$1 AND member_id=$2
	UNION
	SELECT project_id, record_id FROM record_role_assignments WHERE tenant_id=$1 AND member_id=$2
), assigned_work AS (
	SELECT project_id, record_id FROM record_assignees WHERE tenant_id=$1 AND member_id=$2
	UNION
	SELECT r.project_id, r.id FROM potential_node_work candidate
	JOIN records r ON (r.tenant_id,r.project_id,r.id)=($1,candidate.project_id,candidate.record_id)
	JOIN project_members writer ON (writer.tenant_id,writer.project_id,writer.member_id)=($1,r.project_id,$2)
		AND writer.role IN ('admin','editor')
	JOIN project_record_flows pinned ON (pinned.tenant_id,pinned.project_id,pinned.config_revision,pinned.type_id,pinned.flow_key)
		=(r.tenant_id,r.project_id,r.flow_config_revision,r.type_id,r.flow_key)
	JOIN LATERAL (
		SELECT attempt.current_node_id
		FROM record_node_attempts attempt
		WHERE (attempt.tenant_id,attempt.project_id,attempt.record_id)=(r.tenant_id,r.project_id,r.id)
			AND attempt.current_node_id IS NOT NULL AND attempt.snapshot->>'state'='active'
			AND attempt.snapshot->>'archivedByWorkflowMigration' IS DISTINCT FROM 'true'
	) attempt ON true
	JOIN LATERAL jsonb_array_elements(pinned.snapshot#>'{nodeFlow,nodes}') node(definition)
		ON node.definition->>'id'=attempt.current_node_id
	WHERE r.archived_at IS NULL AND COALESCE(node.definition->>'completion','any')<>'automatic'
		AND ($4::uuid IS NULL OR (r.project_id,r.id)>($3,$4::uuid))
		AND COALESCE(node.definition->>'assigneeMode','') IN ('','role_linked','direct','role_scope')
		AND (COALESCE(node.definition->>'assigneeMode','') IN ('','role_linked') OR EXISTS (
			SELECT 1 FROM record_node_assignees assigned WHERE
			(assigned.tenant_id,assigned.project_id,assigned.record_id,assigned.type_id,assigned.flow_config_revision,assigned.flow_key)
			=(r.tenant_id,r.project_id,r.id,r.type_id,r.flow_config_revision,r.flow_key)
			AND (assigned.node_id,assigned.member_id)=(attempt.current_node_id,$2)))
		AND (node.definition->>'assigneeMode'='direct' OR EXISTS (
			SELECT 1 FROM record_role_assignments role WHERE (role.tenant_id,role.project_id,role.record_id,role.member_id)=(r.tenant_id,r.project_id,r.id,$2)
			AND node.definition->'roleIds' ? role.role_id))
) `

func (s *Store) MyWork(ctx context.Context, principal Principal, input MyWorkQuery) (MyWorkPage, error) {
	if principal.IsApplication() {
		return MyWorkPage{}, applicationOperationForbidden()
	}
	if input.Limit == 0 {
		input.Limit = 50
	}
	if input.Limit < 1 || input.Limit > 100 {
		return MyWorkPage{}, invalid("invalid_limit", "每页工作项数量须为 1 至 100")
	}
	projectID, recordID, err := myWorkPosition(input.Cursor)
	if err != nil {
		return MyWorkPage{}, err
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return MyWorkPage{}, err
	}
	defer tx.Rollback()
	items, err := queryRows(ctx, tx, scanMyWorkItem, myWorkAssignedRecordsSQL+`SELECT `+projectRowColumns+`, kind.name, `+recordColumns+recordFrom+`
		JOIN assigned_work assigned ON (assigned.project_id, assigned.record_id) = (r.project_id, r.id)
		JOIN project_members member
			ON (member.tenant_id, member.project_id, member.member_id) =
				(r.tenant_id, r.project_id, $2)
		JOIN active_projects p ON (p.tenant_id, p.id) = (r.tenant_id, r.project_id)
		JOIN entity_types kind ON (kind.tenant_id, kind.project_id, kind.id) = (r.tenant_id, r.project_id, r.type_id)
		WHERE r.tenant_id = $1 AND r.archived_at IS NULL AND `+tenantMemberActiveSQL+`
			AND `+authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(2), authzsql.Ref("member.role = 'admin'"), authzsql.NotDeleted)+`
			AND ($4::uuid IS NULL OR (assigned.project_id, assigned.record_id) > ($3, $4::uuid))
		ORDER BY assigned.project_id, assigned.record_id LIMIT $5`,
		principal.TenantID, principal.MemberID, projectID, sql.NullString{String: recordID, Valid: recordID != ""}, input.Limit+1)
	if err != nil {
		return MyWorkPage{}, err
	}
	page := MyWorkPage{Items: items}
	if len(items) > input.Limit {
		page.Items = items[:input.Limit]
		last := page.Items[len(page.Items)-1]
		raw, err := json.Marshal([2]string{last.Project.ID, last.Record.ID})
		if err != nil {
			return MyWorkPage{}, err
		}
		page.NextCursor = base64.RawURLEncoding.EncodeToString(raw)
	}
	for start := 0; start < len(page.Items); {
		projectID := page.Items[start].Project.ID
		end := start + 1
		for end < len(page.Items) && page.Items[end].Project.ID == projectID {
			end++
		}
		access, err := loadRecordAccess(ctx, tx, principal, projectID)
		if err != nil {
			return MyWorkPage{}, err
		}
		projectItems := page.Items[start:end]
		records := make([]Record, len(projectItems))
		for i, item := range projectItems {
			records[i] = item.Record
		}
		if err := access.projectRecords(ctx, records); err != nil {
			return MyWorkPage{}, err
		}
		for i, record := range records {
			projectItems[i].Record = record
		}
		start = end
	}
	return page, tx.Commit()
}

func scanMyWorkItem(row scanner) (MyWorkItem, error) {
	var item MyWorkItem
	var project projectRow
	record, err := scanRecordWithPrefix(row, append(project.targets(), &item.TypeName)...)
	item.Record, item.Project = record, project.value()
	return item, err
}

func myWorkPosition(cursor string) (string, string, error) {
	if cursor == "" {
		return "", "", nil
	}
	if len(cursor) > 512 {
		return "", "", invalid("invalid_cursor", "待办分页标识无效")
	}
	raw, err := base64.RawURLEncoding.DecodeString(cursor)
	if err != nil {
		return "", "", invalid("invalid_cursor", "待办分页标识无效")
	}
	var position []string
	if err := json.Unmarshal(raw, &position); err != nil || len(position) != 2 ||
		!configIdentifier.MatchString(position[0]) || !ValidWorkItemID(position[1]) {
		return "", "", invalid("invalid_cursor", "待办分页标识无效")
	}
	return position[0], position[1], nil
}
