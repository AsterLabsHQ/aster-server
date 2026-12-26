package workitem

import (
	"context"
	"database/sql"

	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
	"github.com/AsterLabsHQ/aster-server/internal/data/authzsql"
	"github.com/AsterLabsHQ/aster-server/internal/data/statussql"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
)

// Keep the reader on the same snapshot as the existing planning and field projections.
func ReadMyWorkAccessTx(tx *sql.Tx, actor workitembiz.Actor) workitemtx.MyWorkAccess {
	return workitemtx.MyWorkAccess{
		NodeDates: func(ctx context.Context, keys []workitemtx.MyWorkNodeKey) (map[workitemtx.MyWorkNodeKey]string, error) {
			return myWorkNodeDates(ctx, tx, actor.TenantID(), keys)
		},
		Records: func(ctx context.Context, items []workitembiz.MyWorkItem) error {
			return projectMyWorkRecords(ctx, tx, actor, items)
		},
	}
}

// Only the matching pinned plan can override a work item's date.
func myWorkNodeDates(ctx context.Context, tx *sql.Tx, tenantID string, keys []workitemtx.MyWorkNodeKey) (map[workitemtx.MyWorkNodeKey]string, error) {
	if len(keys) == 0 {
		return nil, nil
	}
	projects, records, nodes := make([]string, len(keys)), make([]string, len(keys)), make([]string, len(keys))
	for i, key := range keys {
		projects[i], records[i], nodes[i] = key.ProjectID, key.RecordID, key.NodeID
	}
	rows, err := tx.QueryContext(ctx, `SELECT plan.project_id, plan.record_id, plan.node_id, to_char(plan.due_date, 'YYYY-MM-DD')
		FROM unnest($2::text[], $3::uuid[], $4::text[]) AS target(project_id, record_id, node_id)
		JOIN automation_record_node_dates plan ON (plan.tenant_id,plan.project_id,plan.record_id,plan.node_id)
			=($1,target.project_id,target.record_id,target.node_id)
		JOIN records r ON (r.tenant_id,r.project_id,r.id,r.flow_key,r.flow_config_revision)
			=(plan.tenant_id,plan.project_id,plan.record_id,plan.flow_key,plan.flow_config_revision)
		WHERE plan.due_date IS NOT NULL`, tenantID, projects, records, nodes)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	dates := make(map[workitemtx.MyWorkNodeKey]string)
	for rows.Next() {
		var key workitemtx.MyWorkNodeKey
		var due string
		if err := rows.Scan(&key.ProjectID, &key.RecordID, &key.NodeID, &due); err != nil {
			return nil, err
		}
		dates[key] = due
	}
	return dates, rows.Err()
}

// Load full records only for the chosen page, keeping interleaved projects in one batch each.
func projectMyWorkRecords(ctx context.Context, tx *sql.Tx, actor workitembiz.Actor, items []workitembiz.MyWorkItem) error {
	if len(items) == 0 {
		return nil
	}
	projects, ids := make([]string, len(items)), make([]string, len(items))
	for i, item := range items {
		projects[i], ids[i] = item.Project.ID, item.Record.ID
	}
	rows, err := tx.QueryContext(ctx, `SELECT `+projectRowColumns+`, member.role, kind.name,
		COALESCE(status.name, ''), COALESCE(status.category, ''), `+statussql.Color+`, `+recordColumns+recordFrom+`
		JOIN unnest($3::text[], $4::uuid[]) WITH ORDINALITY AS target(project_id, record_id, ord)
			ON (r.tenant_id,r.project_id,r.id)=($1,target.project_id,target.record_id)
		JOIN project_members member ON (member.tenant_id, member.project_id, member.member_id) = (r.tenant_id, r.project_id, $2)
		JOIN active_projects p ON (p.tenant_id, p.id) = (r.tenant_id, r.project_id)
		JOIN entity_types kind ON (kind.tenant_id, kind.project_id, kind.id) = (r.tenant_id, r.project_id, r.type_id)
		LEFT JOIN LATERAL (
			SELECT item->>'name' AS name, item->>'category' AS category
			FROM jsonb_array_elements(flow.snapshot->'statuses') AS item WHERE item->>'id' = r.status LIMIT 1
		) status ON true
		WHERE `+tenantMemberActiveSQL+` AND `+
		authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(2), authzsql.Ref("member.role = 'admin'"), authzsql.Active)+`
		ORDER BY target.ord`, actor.TenantID(), actor.MemberID(), projects, ids)
	if err != nil {
		return err
	}
	defer rows.Close()
	positions := make(map[string][]int)
	roles := make(map[string]string)
	targets := make([]workItemRevisionTarget, 0, len(items))
	for rows.Next() {
		i := len(targets)
		if i >= len(items) {
			return invisibleRecord()
		}
		item := &items[i]
		var project projectRow
		var role string
		record, err := scanFullRecordWithPrefix(rows, append(project.targets(), &role, &item.TypeName, &item.StatusName, &item.StatusCategory, &item.StatusColor)...)
		if err != nil {
			return err
		}
		item.Project, item.Record = project.value(), record
		if item.Project.ID != projects[i] || record.ID != ids[i] {
			return invisibleRecord()
		}
		positions[projects[i]] = append(positions[projects[i]], i)
		roles[projects[i]] = role
		targets = append(targets, workItemRevisionTarget{workItemRevisionKey{projects[i], record.ID}, role == "admin"})
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if len(targets) != len(items) {
		return invisibleRecord()
	}
	revisions, err := loadWorkItemRevisionScope(ctx, tx, actor, targets, authzsql.Active)
	if err != nil {
		return err
	}
	for projectID, indexes := range positions {
		access := newRecordAccess(tx, actor, projectID)
		access.admin, access.projectEditor = roles[projectID] == "admin", roles[projectID] == "editor"
		records := make([]workitembiz.Record, len(indexes))
		for i, index := range indexes {
			records[i] = items[index].Record
		}
		if err := access.projectRecords(ctx, records); err != nil {
			return err
		}
		for i, index := range indexes {
			revision := revisions[targets[index].workItemRevisionKey]
			if revision == "" {
				return invisibleRecord()
			}
			records[i].WorkItemRevision = revision
			items[index].Record = records[i]
		}
	}
	return nil
}
