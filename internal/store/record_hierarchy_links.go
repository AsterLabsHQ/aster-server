package store

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5/pgconn"
)

const maxRecordHierarchyDepth = 10

func recordHierarchyParentConflict() error {
	return conflict("record_hierarchy_parent_exists", "此工作项已有父项，请先解除现有关系或换父")
}

func isRecordHierarchyParentConflict(err error) bool {
	var violation *pgconn.PgError
	return errors.As(err, &violation) && violation.Code == "23505" &&
		violation.ConstraintName == "record_links_hierarchy_single_parent"
}

// Hold the project write lock for the check and insertion. Archived and deleted
// records retain their links, so restoring them must leave a valid hierarchy.
func checkRecordHierarchyInsert(ctx context.Context, access recordAccess, edge Link) error {
	var hasParent, hasCycle bool
	var depth int
	err := access.tx.QueryRowContext(ctx, `WITH RECURSIVE
		ancestors(id, depth) AS (
			SELECT $3::uuid, 0
			UNION ALL
			SELECT link.source_id, ancestors.depth+1 FROM ancestors
			JOIN record_links link ON link.target_id=ancestors.id
			WHERE (link.tenant_id,link.project_id)=($1,$2) AND link.hierarchy AND ancestors.depth<$5
		),
		descendants(id, depth) AS (
			SELECT $4::uuid, 0
			UNION ALL
			SELECT link.target_id, descendants.depth+1 FROM descendants
			JOIN record_links link ON link.source_id=descendants.id
			WHERE (link.tenant_id,link.project_id)=($1,$2) AND link.hierarchy AND descendants.depth<$5
		)
		SELECT EXISTS (SELECT 1 FROM record_links
			WHERE (tenant_id,project_id,target_id)=($1,$2,$4) AND hierarchy),
			EXISTS (SELECT 1 FROM ancestors WHERE id=$4),
			(SELECT max(depth) FROM ancestors) + 1 + (SELECT max(depth) FROM descendants)`,
		access.actor.TenantID, access.projectID, edge.SourceID, edge.TargetID, maxRecordHierarchyDepth).Scan(&hasParent, &hasCycle, &depth)
	if err != nil {
		return err
	}
	if hasCycle {
		return conflict("record_hierarchy_cycle", "父子关系不能形成循环")
	}
	if hasParent {
		return recordHierarchyParentConflict()
	}
	if depth > maxRecordHierarchyDepth {
		return conflict("record_hierarchy_too_deep", "父子关系最多支持 10 层父子链接")
	}
	return nil
}
