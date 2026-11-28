package store

import (
	"context"
	"database/sql"
)

// The caller holds the exclusive tenant directory lock before locking child
// projects and the space. Live dependency writers take a shared tenant lock
// before endpoint locks, so no edge can be added between this check and recycle.
func checkSpaceRecycleDependencies(ctx context.Context, tx *sql.Tx, tenantID, spaceID string) error {
	var blocker string
	err := tx.QueryRowContext(ctx, `WITH owned_projects AS MATERIALIZED (
		SELECT id FROM projects WHERE (tenant_id, space_id) = ($1, $2)
	) SELECT CASE
		WHEN EXISTS (
			SELECT 1 FROM (
				SELECT dependency.predecessor_project_id AS peer_id FROM owned_projects local
				JOIN cross_project_plan_dependencies dependency
					ON (dependency.tenant_id, dependency.target_project_id) = ($1, local.id)
				UNION ALL
				SELECT dependency.target_project_id FROM owned_projects local
				JOIN cross_project_plan_dependencies dependency
					ON (dependency.tenant_id, dependency.predecessor_project_id) = ($1, local.id)
			) edge JOIN projects peer ON (peer.tenant_id, peer.id) = ($1, edge.peer_id)
			WHERE peer.space_id <> $2
		) THEN 'cross_project_plan_dependencies'
		WHEN EXISTS (
			SELECT 1 FROM (
				SELECT rule.source_project_id AS peer_id FROM owned_projects local
				JOIN cross_project_plan_date_rules rule ON (rule.tenant_id, rule.target_project_id) = ($1, local.id)
				UNION ALL
				SELECT rule.target_project_id FROM owned_projects local
				JOIN cross_project_plan_date_rules rule ON (rule.tenant_id, rule.source_project_id) = ($1, local.id)
			) edge JOIN projects peer ON (peer.tenant_id, peer.id) = ($1, edge.peer_id)
			WHERE peer.space_id <> $2
		) THEN 'cross_project_date_rules'
		WHEN EXISTS (
			SELECT 1 FROM project_cross_project_date_rule_bindings binding
			JOIN active_projects owner ON (owner.tenant_id, owner.id) = (binding.tenant_id, binding.project_id)
			CROSS JOIN LATERAL jsonb_array_elements(binding.bindings) entry(item)
			JOIN active_projects peer ON (peer.tenant_id, peer.id) = (binding.tenant_id, entry.item->>'projectId')
			WHERE binding.tenant_id = $1 AND owner.space_id <> peer.space_id AND $2 IN (owner.space_id, peer.space_id)
		) THEN 'cross_project_date_rule_bindings'
		-- A recorded cross-space edge always points to a relation with the same
		-- endpoint spaces. Revoked relations and their retained edges are historical.
		WHEN EXISTS (SELECT 1 FROM cross_space_relations relation WHERE relation.tenant_id = $1
			AND relation.state IN ('pending', 'active') AND $2 IN (relation.source_space_id, relation.target_space_id))
			THEN 'cross_space_relations'
		WHEN EXISTS (SELECT 1 FROM space_template_sync_links link WHERE link.tenant_id = $1
			AND link.detached_at IS NULL AND $2 IN (link.source_space_id, link.target_space_id))
			THEN 'template_sync_links'
		ELSE '' END`, tenantID, spaceID).Scan(&blocker)
	if err != nil {
		return err
	}
	switch blocker {
	case "cross_project_plan_dependencies":
		return conflict("space_has_cross_project_plan_dependencies", "请先解除跨越此空间的项目计划依赖")
	case "cross_project_date_rules":
		return conflict("space_has_cross_project_date_rules", "请先解除跨越此空间的项目日期规则")
	case "cross_project_date_rule_bindings":
		return conflict("space_has_cross_project_date_rule_bindings", "请先解除跨越此空间的日期规则默认绑定")
	case "cross_space_relations":
		return conflict("space_has_cross_space_relations", "请先撤销涉及此空间的跨空间关系")
	case "template_sync_links":
		return conflict("space_has_template_sync_links", "请先解除涉及此空间的模板同步")
	default:
		return nil
	}
}
