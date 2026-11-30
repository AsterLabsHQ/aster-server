package store

import "context"

func normalizeRecordHierarchyRelation(relation *Relation) error {
	if !relation.Hierarchy {
		return nil
	}
	if relation.SourceMax != nil || (relation.TargetMax != nil && *relation.TargetMax != 1) ||
		relation.TargetFieldID != "" || relation.TargetOptionID != "" {
		return invalid("invalid_record_hierarchy_relation", "层级关系只允许一个父项，子项数量不限，且不能设置目标字段或选项限制")
	}
	one := 1
	relation.TargetMax = &one
	return nil
}

func (scope configScope) checkRecordHierarchyPublication(ctx context.Context, previous, next []Relation) error {
	old := indexBy(previous, func(relation Relation) string { return relation.ID })
	var hierarchical []string
	promoted := false
	for _, relation := range next {
		if relation.Hierarchy {
			hierarchical = append(hierarchical, relation.ID)
			promoted = promoted || !old[relation.ID].Hierarchy
		}
	}
	if !promoted {
		return nil
	}

	// Validate the final graph, including links in existing ordinary relations
	// being promoted and excluding edges in relations being demoted.
	var multipleParents, cycle, tooDeep bool
	err := scope.tx.QueryRowContext(ctx, `WITH RECURSIVE hierarchy_edges AS MATERIALIZED (
		SELECT source_id, target_id FROM record_links
		WHERE (tenant_id, project_id)=($1,$2) AND relation_id=ANY($3::text[])
	), multiple_parents AS (
		SELECT EXISTS (SELECT 1 FROM hierarchy_edges GROUP BY target_id HAVING count(*) > 1) AS present
	), ancestors(ancestor_id, visited, depth, cycle) AS (
		SELECT source_id, ARRAY[target_id, source_id], 1, false
		FROM hierarchy_edges WHERE NOT (SELECT present FROM multiple_parents)
		UNION ALL
		SELECT edge.source_id, walk.visited || edge.source_id, walk.depth + 1, edge.source_id=ANY(walk.visited)
		FROM ancestors walk JOIN hierarchy_edges edge ON edge.target_id=walk.ancestor_id
		WHERE walk.depth <= $4 AND NOT walk.cycle
	)
	SELECT (SELECT present FROM multiple_parents),
		EXISTS(SELECT 1 FROM ancestors WHERE cycle),
		EXISTS(SELECT 1 FROM ancestors WHERE depth > $4)`, scope.args(hierarchical, maxRecordHierarchyDepth)...).
		Scan(&multipleParents, &cycle, &tooDeep)
	if err != nil {
		return err
	}
	switch {
	case multipleParents:
		return conflict("record_hierarchy_parent_exists", "已有链接会为同一工作项建立多个父项")
	case cycle:
		return conflict("record_hierarchy_cycle", "已有链接会形成父子循环")
	case tooDeep:
		return conflict("record_hierarchy_too_deep", "已有链接会超过父子层级深度上限")
	}
	return nil
}

func (scope configScope) demoteRecordHierarchyRelations(ctx context.Context, previous, next []Relation) error {
	retained := indexBy(next, func(relation Relation) string { return relation.ID })
	var demoted []string
	for _, relation := range previous {
		if relation.Hierarchy && !retained[relation.ID].Hierarchy {
			demoted = append(demoted, relation.ID)
		}
	}
	if len(demoted) == 0 {
		return nil
	}
	// A demoted edge must release its single-parent slot before a promoted
	// relation claims it, regardless of the order of definitions in the draft.
	return scope.exec(ctx, `UPDATE relation_defs SET hierarchy=false
		WHERE (tenant_id, project_id)=($1,$2) AND id=ANY($3::text[])`, demoted)
}
