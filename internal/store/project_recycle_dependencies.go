package store

import (
	"context"
	"database/sql"
)

// The caller holds the tenant directory's exclusive lock and the project row
// lock. Relationship writers acquire the shared directory lock before locking
// project rows, so the check and the tombstone form one transition.
func checkProjectRecycleDependencies(ctx context.Context, tx *sql.Tx, tenantID, projectID string) error {
	var blocker string
	err := tx.QueryRowContext(ctx, `SELECT CASE
		WHEN EXISTS (SELECT 1 FROM cross_project_plan_dependencies dependency WHERE dependency.tenant_id = $1
			AND (dependency.target_project_id = $2 OR dependency.predecessor_project_id = $2))
			THEN 'cross_project_plan_dependencies'
		WHEN EXISTS (SELECT 1 FROM cross_project_plan_date_rules rule WHERE rule.tenant_id = $1
			AND (rule.target_project_id = $2 OR rule.source_project_id = $2))
			THEN 'cross_project_date_rules'
		WHEN EXISTS (SELECT 1 FROM project_cross_project_date_rule_bindings binding JOIN active_projects owner
			ON (owner.tenant_id, owner.id) = (binding.tenant_id, binding.project_id)
			WHERE binding.tenant_id = $1 AND binding.project_id <> $2
			AND binding.bindings @> jsonb_build_array(jsonb_build_object('projectId', $2::text)))
			THEN 'cross_project_date_rule_bindings'
		WHEN EXISTS (SELECT 1 FROM cross_space_relations relation WHERE relation.tenant_id = $1
			AND relation.state IN ('pending', 'active') AND (relation.source_project_id = $2 OR relation.target_project_id = $2))
			THEN 'cross_space_relations'
		WHEN EXISTS (SELECT 1 FROM cross_space_record_links edge JOIN cross_space_relations relation
			ON (relation.tenant_id, relation.id) = (edge.tenant_id, edge.relation_id)
			WHERE edge.tenant_id = $1 AND relation.state = 'active' AND (edge.source_project_id = $2 OR edge.target_project_id = $2))
			THEN 'cross_space_links'
		ELSE '' END`, tenantID, projectID).Scan(&blocker)
	if err != nil {
		return err
	}
	switch blocker {
	case "cross_project_plan_dependencies":
		return conflict("project_has_cross_project_plan_dependencies", "请先解除涉及此项目的跨项目计划依赖")
	case "cross_project_date_rules":
		return conflict("project_has_cross_project_date_rules", "请先解除涉及此项目的跨项目日期规则")
	case "cross_project_date_rule_bindings":
		return conflict("project_has_cross_project_date_rule_bindings", "请先解除其他项目对本项目的日期规则默认绑定")
	case "cross_space_relations":
		return conflict("project_has_cross_space_relations", "请先撤销引用此项目的跨空间关系")
	case "cross_space_links":
		return conflict("project_has_cross_space_links", "请先解除涉及此项目的跨空间工作项关联")
	default:
		return nil
	}
}
