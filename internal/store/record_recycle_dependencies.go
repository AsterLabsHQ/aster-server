package store

import (
	"context"
	"database/sql"
)

func checkRecordDeletionReferences(ctx context.Context, tx *sql.Tx, tenantID, projectID string, record Record, earlier []string) error {
	var blocker string
	err := tx.QueryRowContext(ctx, `SELECT CASE
		WHEN EXISTS (SELECT 1 FROM tasks child JOIN records r USING (tenant_id,project_id,id)
			WHERE (child.tenant_id,child.project_id,child.owner_id)=($1,$2,$3) AND r.deleted_at IS NULL
			AND r.id <> ALL(COALESCE($4::uuid[], ARRAY[]::uuid[])))
			THEN '请先删除此工作项下的子任务，包括已归档的子任务'
		WHEN EXISTS (SELECT 1 FROM task_dependencies d JOIN records successor
			ON (successor.tenant_id,successor.project_id,successor.id)=(d.tenant_id,d.project_id,d.task_id)
			WHERE (d.tenant_id,d.project_id,d.predecessor_id)=($1,$2,$3) AND successor.deleted_at IS NULL
			AND successor.id <> ALL(COALESCE($4::uuid[], ARRAY[]::uuid[])))
			THEN '请先解除后续任务对此工作项的依赖'
		WHEN EXISTS (SELECT 1 FROM record_plan_activity_dependencies d
			WHERE (d.tenant_id,d.project_id)=($1,$2) AND $3 IN (d.root_record_id,d.target_record_id,d.predecessor_record_id)
			AND (d.target_record_id<>$3 OR d.predecessor_record_id<>$3))
			OR EXISTS (SELECT 1 FROM cross_project_plan_dependencies d WHERE d.tenant_id=$1
			AND ((d.target_project_id=$2 AND $3 IN (d.target_root_record_id,d.target_record_id))
			OR (d.predecessor_project_id=$2 AND $3 IN (d.predecessor_root_record_id,d.predecessor_record_id))))
			THEN '请先解除此工作项的计划活动依赖'
		WHEN EXISTS (SELECT 1 FROM cross_project_plan_date_rules d WHERE d.tenant_id=$1
			AND ((d.target_project_id=$2 AND $3 IN (d.target_root_record_id,d.target_record_id))
			OR (d.source_project_id=$2 AND $3 IN (d.source_root_record_id,d.source_record_id))))
			THEN '请先解除涉及此工作项的跨项目日期规则'
		WHEN EXISTS (SELECT 1 FROM cross_space_record_links edge WHERE edge.tenant_id=$1
			AND ((edge.source_project_id,edge.source_record_id)=($2,$3) OR (edge.target_project_id,edge.target_record_id)=($2,$3)))
			THEN '请先解除此工作项的跨空间关联'
		WHEN EXISTS (SELECT 1 FROM record_plan_generated_deliverables d
			WHERE (d.tenant_id,d.project_id)=($1,$2) AND d.binding_state='attached' AND $3 IN (d.source_id,d.deliverable_id))
			THEN '此工作项与生成的计划交付物仍有关联'
		WHEN EXISTS (SELECT 1 FROM record_plan_template_date_rules d
			WHERE (d.tenant_id,d.project_id)=($1,$2) AND $3 IN (d.parent_id,d.source_id,d.target_id))
			THEN '此工作项仍被任务模板生成的日期规则引用'
		ELSE '' END`, tenantID, projectID, record.ID, earlier).Scan(&blocker)
	if err != nil {
		return err
	}
	if blocker != "" {
		return conflict("record_delete_blocked", blocker)
	}
	if record.OwnerID == "" {
		return nil
	}
	// Any ancestor's current plan can reference a descendant, including a task
	// that has since been archived. Only the current flow pin uses the override.
	var planReferencesRecord bool
	err = tx.QueryRowContext(ctx, `WITH RECURSIVE owners(id) AS (
		SELECT $3::uuid
		UNION
		SELECT task.owner_id FROM owners
		JOIN tasks task ON (task.tenant_id,task.project_id,task.id)=($1,$2,owners.id)
		WHERE task.owner_id IS NOT NULL
	) SELECT EXISTS (SELECT 1 FROM owners
		JOIN records r ON (r.tenant_id,r.project_id,r.id)=($1,$2,owners.id)
		JOIN LATERAL (
			SELECT revision,flow_config_revision,flow_key,date_rules FROM record_plan_revisions plan
			WHERE (plan.tenant_id,plan.project_id,plan.record_id)=(r.tenant_id,r.project_id,r.id)
			ORDER BY revision DESC LIMIT 1
		) plan ON (plan.flow_config_revision,plan.flow_key) IS NOT DISTINCT FROM (r.flow_config_revision,r.flow_key)
		WHERE plan.date_rules @> jsonb_build_array(jsonb_build_object('sourceRowId',$4::text))
		OR plan.date_rules @> jsonb_build_array(jsonb_build_object('targetRowId',$4::text)))`,
		tenantID, projectID, record.OwnerID, recordPlanRowID(record.ID)).Scan(&planReferencesRecord)
	if err != nil {
		return err
	}
	if planReferencesRecord {
		return conflict("record_delete_blocked", "请先移除此工作项在所属计划表中的日期规则")
	}
	return nil
}

func checkRecoveredRecordReferences(ctx context.Context, tx *sql.Tx, tenantID, projectID string, record Record, earlier []string) error {
	if record.OwnerID == "" && len(record.PredecessorIDs) == 0 {
		return nil
	}
	var deletedReference bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM records r
		WHERE (r.tenant_id,r.project_id)=($1,$2) AND r.deleted_at IS NOT NULL
		AND (r.id=$3 OR r.id=ANY($4::uuid[]))
		AND r.id <> ALL(COALESCE($5::uuid[], ARRAY[]::uuid[])))`, tenantID, projectID,
		sql.NullString{String: record.OwnerID, Valid: record.OwnerID != ""}, record.PredecessorIDs, earlier).Scan(&deletedReference)
	if err != nil {
		return err
	}
	if deletedReference {
		return conflict("record_restore_blocked", "请先恢复此工作项的所属工作项和前置任务")
	}
	return nil
}
