package workitem

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"

	"ones.local/backend/internal/authz"
	"ones.local/backend/internal/authzread"
	"ones.local/backend/internal/authzsql"
)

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

// MyWork returns one cursor-paginated page of active work items assigned to
// the calling member across all accessible projects.
func (s *Service) MyWork(ctx context.Context, actor Actor, input MyWorkQuery) (MyWorkPage, error) {
	if actor.IsApplication() {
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
	var page MyWorkPage
	err = s.tx.ReadOnly(ctx, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, myWorkAssignedRecordsSQL+`SELECT `+projectRowColumns+`, kind.name, member.role, `+recordColumns+recordFrom+`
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
			actor.TenantID(), actor.MemberID(), projectID, sql.NullString{String: recordID, Valid: recordID != ""}, input.Limit+1)
		roles := make(map[string]string)
		items, err := scanRows(rows, err, func(row scanner) (MyWorkItem, error) {
			var item MyWorkItem
			var project projectRow
			var role string
			record, err := scanFullRecordWithPrefix(row, append(project.targets(), &item.TypeName, &role)...)
			item.Record, item.Project = record, project.value()
			roles[item.Project.ID] = role
			return item, err
		})
		if err != nil {
			return err
		}
		page = MyWorkPage{Items: items}
		if len(items) > input.Limit {
			page.Items = items[:input.Limit]
			last := page.Items[len(page.Items)-1]
			raw, err := json.Marshal([2]string{last.Project.ID, last.Record.ID})
			if err != nil {
				return err
			}
			page.NextCursor = base64.RawURLEncoding.EncodeToString(raw)
		}
		return projectMyWorkPage(ctx, tx, actor, page.Items, roles)
	})
	return page, err
}

func projectMyWorkPage(ctx context.Context, tx *sql.Tx, actor Actor, items []MyWorkItem, roles map[string]string) error {
	if len(items) == 0 {
		return nil
	}
	// The page is ordered by project. Ignore the extra row used to detect
	// continuation when choosing the single-project path and loading fields.
	var accesses map[string]recordAccess
	if items[0].Project.ID != items[len(items)-1].Project.ID {
		var err error
		accesses, err = preloadMyWorkAccess(ctx, tx, actor, items, roles)
		if err != nil {
			return err
		}
	}
	targets := make([]workItemRevisionTarget, 0, len(items))
	for start := 0; start < len(items); {
		projectID := items[start].Project.ID
		end := start + 1
		for end < len(items) && items[end].Project.ID == projectID {
			end++
		}
		access, ok := accesses[projectID]
		if !ok {
			var err error
			access, err = loadRecordAccess(ctx, tx, actor, projectID)
			if err != nil {
				return err
			}
		}
		records := make([]Record, end-start)
		for i, item := range items[start:end] {
			records[i] = item.Record
			targets = append(targets, workItemRevisionTarget{
				workItemRevisionKey: workItemRevisionKey{projectID: projectID, recordID: item.Record.ID},
				admin:               access.admin,
			})
		}
		if err := access.projectRecords(ctx, records); err != nil {
			return err
		}
		for i, record := range records {
			items[start+i].Record = record
		}
		start = end
	}
	revisions, err := loadWorkItemRevisionScope(ctx, tx, actor, targets, authzsql.Active)
	if err != nil {
		return err
	}
	for i, target := range targets {
		items[i].Record.WorkItemRevision = revisions[target.workItemRevisionKey]
	}
	return nil
}

func preloadMyWorkAccess(ctx context.Context, tx *sql.Tx, actor Actor, items []MyWorkItem, roles map[string]string) (map[string]recordAccess, error) {
	// Reuse the role from the very membership row used by RowVisible. The
	// candidate query checks both active_projects and TenantMemberActiveSQL
	// in this transaction, just like the single-project read.
	accesses := make(map[string]recordAccess, len(roles))
	var types []authzread.ProjectType
	for _, item := range items {
		id := item.Project.ID
		access, ok := accesses[id]
		if !ok {
			role, found := roles[id]
			if actor.Kind() != authz.Member || !found {
				return nil, missing("project_not_found", "项目不存在或无法访问")
			}
			access = newRecordAccess(tx, actor, id).withProjectRole(role)
			accesses[id] = access
		}
		if !access.admin {
			types = append(types, authzread.ProjectType{ProjectID: id, TypeID: item.Record.TypeID})
		}
	}
	if err := preloadFormulaFields(ctx, tx, actor.TenantID(), accesses); err != nil {
		return nil, err
	}
	caches, err := authzread.ActiveFieldPolicyCaches(ctx, tx, actor.TenantID(), types)
	if err != nil {
		return nil, err
	}
	for id, cache := range caches {
		access := accesses[id]
		access.fieldCache = cache
		accesses[id] = access
	}
	return accesses, nil
}
