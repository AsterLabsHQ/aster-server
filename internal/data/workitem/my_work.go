package workitem

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"

	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
	"github.com/AsterLabsHQ/aster-server/internal/data/authzsql"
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
func (s *Service) MyWork(ctx context.Context, actor workitembiz.Actor, input workitembiz.MyWorkQuery) (workitembiz.MyWorkPage, error) {
	if actor.IsApplication() {
		return workitembiz.MyWorkPage{}, applicationOperationForbidden()
	}
	if input.Limit == 0 {
		input.Limit = 50
	}
	if input.Limit < 1 || input.Limit > 100 {
		return workitembiz.MyWorkPage{}, invalid("invalid_limit", "每页工作项数量须为 1 至 100")
	}
	projectID, recordID, err := myWorkPosition(input.Cursor)
	if err != nil {
		return workitembiz.MyWorkPage{}, err
	}
	var page workitembiz.MyWorkPage
	err = s.tx.ReadOnly(ctx, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, myWorkAssignedRecordsSQL+`SELECT `+projectRowColumns+`, kind.name, `+recordColumns+recordFrom+`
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
		items, err := scanRows(rows, err, scanMyWorkItem)
		if err != nil {
			return err
		}
		page = workitembiz.MyWorkPage{Items: items}
		if len(items) > input.Limit {
			page.Items = items[:input.Limit]
			last := page.Items[len(page.Items)-1]
			raw, err := json.Marshal([2]string{last.Project.ID, last.Record.ID})
			if err != nil {
				return err
			}
			page.NextCursor = base64.RawURLEncoding.EncodeToString(raw)
		}
		for start := 0; start < len(page.Items); {
			currentProjectID := page.Items[start].Project.ID
			end := start + 1
			for end < len(page.Items) && page.Items[end].Project.ID == currentProjectID {
				end++
			}
			access, err := loadRecordAccess(ctx, tx, actor, currentProjectID)
			if err != nil {
				return err
			}
			projectItems := page.Items[start:end]
			records := make([]workitembiz.Record, len(projectItems))
			recordIDs := make([]string, len(projectItems))
			for i, item := range projectItems {
				records[i] = item.Record
				recordIDs[i] = item.Record.ID
			}
			if err := access.projectRecords(ctx, records); err != nil {
				return err
			}
			revisions, err := access.loadWorkItemRevisions(ctx, recordIDs, authzsql.Active)
			if err != nil {
				return err
			}
			for i, record := range records {
				record.WorkItemRevision = revisions[record.ID]
				projectItems[i].Record = record
			}
			start = end
		}
		return nil
	})
	return page, err
}

func scanMyWorkItem(row scanner) (workitembiz.MyWorkItem, error) {
	var item workitembiz.MyWorkItem
	var project projectRow
	record, err := scanFullRecordWithPrefix(row, append(project.targets(), &item.TypeName)...)
	item.Record, item.Project = record, project.value()
	return item, err
}
