package workitem

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"slices"
	"time"

	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/authzsql"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
)

const myWorkAssignedRecordsSQL = `WITH potential_node_work AS MATERIALIZED (
	SELECT project_id, record_id FROM record_node_assignees WHERE tenant_id=$1 AND member_id=$2
	UNION
	SELECT project_id, record_id FROM record_role_assignments WHERE tenant_id=$1 AND member_id=$2
), assigned_work AS (
	SELECT project_id, record_id, NULL::text AS node_id, NULL::text AS node_name, NULL::date AS node_due
	FROM record_assignees WHERE tenant_id=$1 AND member_id=$2
	UNION ALL
	SELECT r.project_id, r.id, attempt.current_node_id, node.definition->>'name', plan.due_date FROM potential_node_work candidate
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
	LEFT JOIN automation_record_node_dates plan ON (plan.tenant_id,plan.project_id,plan.record_id,plan.node_id,plan.flow_key,plan.flow_config_revision)
		=(r.tenant_id,r.project_id,r.id,attempt.current_node_id,r.flow_key,r.flow_config_revision)
	WHERE r.archived_at IS NULL AND r.terminated_at IS NULL AND COALESCE(node.definition->>'completion','any')<>'automatic'
		AND COALESCE(node.definition->>'assigneeMode','') IN ('','role_linked','direct','role_scope')
		AND (COALESCE(node.definition->>'assigneeMode','') IN ('','role_linked') OR EXISTS (
			SELECT 1 FROM record_node_assignees assigned WHERE
			(assigned.tenant_id,assigned.project_id,assigned.record_id,assigned.type_id,assigned.flow_config_revision,assigned.flow_key)
			=(r.tenant_id,r.project_id,r.id,r.type_id,r.flow_config_revision,r.flow_key)
			AND (assigned.node_id,assigned.member_id)=(attempt.current_node_id,$2)))
		AND (node.definition->>'assigneeMode'='direct' OR EXISTS (
			SELECT 1 FROM record_role_assignments role WHERE (role.tenant_id,role.project_id,role.record_id,role.member_id)=(r.tenant_id,r.project_id,r.id,$2)
			AND node.definition->'roleIds' ? role.role_id))
), work AS (
	SELECT r.project_id, r.id AS record_id, bool_or(assigned.node_id IS NULL) AS as_assignee,
		COALESCE(jsonb_agg(jsonb_build_object('kind','node','nodeId',assigned.node_id,'nodeName',assigned.node_name,
			'dueDate',COALESCE(to_char(COALESCE(assigned.node_due,r.planned_due_date),'YYYY-MM-DD'),''))
			ORDER BY COALESCE(assigned.node_due,r.planned_due_date) NULLS LAST, assigned.node_id COLLATE "C")
			FILTER (WHERE assigned.node_id IS NOT NULL), '[]'::jsonb) AS nodes,
		min(COALESCE(assigned.node_due,r.planned_due_date)) AS due_date
	FROM assigned_work assigned
	JOIN records r ON (r.tenant_id,r.project_id,r.id)=($1,assigned.project_id,assigned.record_id)
	GROUP BY r.project_id, r.id
) `

// myWorkVisibleSQL follows the columns of a statement. The caller of
// visibleMyWork adds the visibility of the item.
const myWorkVisibleSQL = `
	JOIN work ON (work.project_id, work.record_id) = (r.project_id, r.id)
	JOIN project_members member ON (member.tenant_id, member.project_id, member.member_id) = (r.tenant_id, r.project_id, $2)
	JOIN active_projects p ON (p.tenant_id, p.id) = (r.tenant_id, r.project_id)
	JOIN entity_types kind ON (kind.tenant_id, kind.project_id, kind.id) = (r.tenant_id, r.project_id, r.type_id)
	LEFT JOIN LATERAL (
		SELECT item->>'name' AS name, item->>'category' AS category
		FROM jsonb_array_elements(flow.snapshot->'statuses') AS item WHERE item->>'id' = r.status LIMIT 1
	) status ON true
	WHERE r.tenant_id = $1 AND r.archived_at IS NULL AND ($3::boolean OR (r.terminated_at IS NULL AND status.category IS DISTINCT FROM 'done'))
		AND ` + tenantMemberActiveSQL + ` AND `

// Work without a due date comes last. The project order ignores the dates.
const (
	myWorkPlaceSQL = `(CASE WHEN $4::boolean THEN COALESCE(work.due_date, 'infinity'::date) ELSE '-infinity'::date END, work.project_id, work.record_id)`
	myWorkPageSQL  = `
		AND ($7::uuid IS NULL OR ` + myWorkPlaceSQL + ` > ($5::date, $6::text, $7::uuid))
		ORDER BY ` + myWorkPlaceSQL + ` LIMIT $8`
)

// MyWork returns one cursor-paginated page of the work items that wait for the
// calling member in all accessible projects: those assigned to the member and
// those with an active node that the member handles.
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
	position, err := readMyWorkPosition(input.Cursor, input.ByDueDate)
	if err != nil {
		return workitembiz.MyWorkPage{}, err
	}
	var page workitembiz.MyWorkPage
	err = s.tx.ReadOnly(ctx, func(tx *sql.Tx) error {
		visible := authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(2), authzsql.Ref("member.role = 'admin'"), authzsql.NotDeleted)
		rows, err := tx.QueryContext(ctx, myWorkAssignedRecordsSQL+`SELECT `+projectRowColumns+`, kind.name,
			COALESCE(status.name, ''), COALESCE(status.category, ''), `+platformdb.RecordStatusColorSQL+`,
			COALESCE(to_char(work.due_date, 'YYYY-MM-DD'), ''), work.as_assignee, work.nodes, `+
			recordColumns+recordFrom+myWorkVisibleSQL+visible+myWorkPageSQL,
			actor.TenantID(), actor.MemberID(), input.IncludeCompleted, input.ByDueDate,
			position.dueDate, position.projectID, sql.NullString{String: position.recordID, Valid: position.recordID != ""}, input.Limit+1)
		items, err := scanRows(rows, err, scanMyWorkItem)
		if err != nil {
			return err
		}
		page = workitembiz.MyWorkPage{Items: items}
		if len(items) > input.Limit {
			page.Items = items[:input.Limit]
			page.NextCursor, err = myWorkCursor(page.Items[len(page.Items)-1], input.ByDueDate)
			if err != nil {
				return err
			}
		}
		if input.ByDueDate && input.Cursor == "" {
			rows, err := tx.QueryContext(ctx, myWorkAssignedRecordsSQL+`SELECT COALESCE(to_char(work.due_date, 'YYYY-MM-DD'), ''), count(*) `+
				recordFrom+myWorkVisibleSQL+visible+` GROUP BY work.due_date ORDER BY work.due_date NULLS LAST`,
				actor.TenantID(), actor.MemberID(), input.IncludeCompleted)
			page.DueDates, err = scanRows(rows, err, func(row scanner) (workitembiz.MyWorkDueDate, error) {
				var date workitembiz.MyWorkDueDate
				err := row.Scan(&date.DueDate, &date.Count)
				return date, err
			})
			if err != nil {
				return err
			}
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
	var assignee bool
	var nodes []byte
	record, err := scanFullRecordWithPrefix(row, append(project.targets(), &item.TypeName, &item.StatusName, &item.StatusCategory,
		&item.StatusColor, &item.DueDate, &assignee, &nodes)...)
	if err != nil {
		return item, err
	}
	item.Record, item.Project = record, project.value()
	if err := json.Unmarshal(nodes, &item.Reasons); err != nil {
		return item, err
	}
	if assignee {
		reason := workitembiz.MyWorkReason{Kind: workitemmodel.MyWorkReasonAssignee}
		if record.Schedule != nil {
			reason.DueDate = record.Schedule.DueDate
		}
		item.Reasons = slices.Insert(item.Reasons, 0, reason)
	}
	return item, nil
}

const noMyWorkDueDate = "infinity"

type myWorkPlace struct{ dueDate, projectID, recordID string }

// readMyWorkPosition reads a cursor of one order. The other order's cursors
// have another number of parts and are invalid.
func readMyWorkPosition(cursor string, byDueDate bool) (myWorkPlace, error) {
	// The project order compares the date that myWorkPlaceSQL has for all items.
	place := myWorkPlace{dueDate: "-infinity"}
	var err error
	if !byDueDate {
		place.projectID, place.recordID, err = myWorkPosition(cursor)
		return place, err
	}
	if cursor == "" {
		return place, nil
	}
	var parts []string
	raw, err := base64.RawURLEncoding.DecodeString(cursor)
	if err != nil || json.Unmarshal(raw, &parts) != nil || len(parts) != 3 ||
		!workitembiz.ConfigIdentifier.MatchString(parts[1]) || !workitembiz.ValidWorkItemID(parts[2]) {
		return place, invalid("invalid_cursor", "待办分页标识无效")
	}
	// PostgreSQL has no year zero, which time.Parse accepts.
	if due, err := time.Parse(time.DateOnly, parts[0]); (err != nil || due.Year() < 1) && parts[0] != noMyWorkDueDate {
		return place, invalid("invalid_cursor", "待办分页标识无效")
	}
	return myWorkPlace{dueDate: parts[0], projectID: parts[1], recordID: parts[2]}, nil
}

func myWorkCursor(last workitembiz.MyWorkItem, byDueDate bool) (string, error) {
	parts := []string{last.Project.ID, last.Record.ID}
	if byDueDate {
		parts = append([]string{cmp.Or(last.DueDate, noMyWorkDueDate)}, parts...)
	}
	raw, err := json.Marshal(parts)
	return base64.RawURLEncoding.EncodeToString(raw), err
}
