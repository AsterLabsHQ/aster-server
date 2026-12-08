package workitem

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strconv"

	"ones.local/backend/internal/authzsql"
	"ones.local/backend/internal/definitionkit/configmodel"
)

const (
	rollupCount          = "count"
	rollupSum            = "sum"
	rollupStatusCount    = "status_counts"
	rollupChildrenHop    = "children"
	rollupDescendantsHop = "descendants"
	rollupReverse        = "reverse"
	maxRollupHopRecords  = 10000
)

// RecordRollups computes the caller-authorized rollup metrics for one active work item.
func (s *Service) RecordRollups(ctx context.Context, actor Actor, projectID, recordID string) (RecordRollups, error) {
	var result RecordRollups
	err := s.tx.ReadOnly(ctx, func(tx *sql.Tx) error {
		access, revision, err := authorizeRecordResourceRead(ctx, tx, actor, projectID, "work_item.read")
		if err != nil {
			return err
		}
		var sourceTypeID string
		err = tx.QueryRowContext(ctx, `SELECT r.type_id FROM records r WHERE r.tenant_id = $1 AND r.project_id = $2
			AND r.id = $3 AND r.archived_at IS NULL AND `+authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(4), authzsql.Param(5), authzsql.NotDeleted),
			actor.TenantID(), projectID, recordID, access.memberID(), access.admin).Scan(&sourceTypeID)
		if errors.Is(err, sql.ErrNoRows) {
			return missing("record_not_found", "工作项不存在或无法访问")
		}
		if err != nil {
			return err
		}
		result = RecordRollups{RecordID: recordID, ConfigRevision: revision, Items: []RecordRollupItem{}}
		definition, err := loadProjectDefinition(ctx, tx, actor.TenantID(), projectID, revision)
		if err != nil {
			return err
		}
		if len(definition.Rollups) != 0 {
			// Fast indexed paths still receive large cost estimates when planner statistics are stale.
			// Skip per-statement JIT compilation on this request-oriented path.
			if _, err := tx.ExecContext(ctx, `SET LOCAL jit = off`); err != nil {
				return err
			}
			for _, rollup := range definition.Rollups {
				if rollup.SourceTypeID != sourceTypeID {
					continue
				}
				value, err := calculateRecordRollup(ctx, access, recordID, rollup)
				if err != nil {
					return err
				}
				item := RecordRollupItem{
					ID: rollup.ID, Name: rollup.Name, Operation: rollup.Operation, Value: value,
				}
				if rollup.Operation == rollupSum && string(value) != "null" {
					// PostgreSQL supplies the decimal as JSON text without a binary float round trip.
					item.ExactValue = string(value)
				}
				result.Items = append(result.Items, item)
			}
		}
		return nil
	})
	return result, err
}

func calculateRecordRollup(ctx context.Context, access recordAccess, recordID string, definition configmodel.ProjectRollup) (json.RawMessage, error) {
	results, err := calculateRecordRollups(ctx, access, []string{recordID}, definition, false)
	if err != nil {
		return nil, err
	}
	if len(results) == 0 {
		return nil, invisibleRecord()
	}
	result := results[0]
	if result.overflow {
		return nil, conflict("rollup_traversal_limit", "汇总路径的一跳超出 10000 条可见工作项，无法计算完整结果")
	}
	return result.value, nil
}

type calculatedRecordRollup struct {
	id       string
	value    json.RawMessage
	overflow bool
	withheld bool
}

type rollupPair struct {
	originID  string
	currentID string
}

const rollupCandidateColumns = `candidate.id, candidate.tenant_id, candidate.project_id, candidate.type_id,
	candidate.archived_at, candidate.deleted_at, candidate.created_by_member_id, candidate.attributes`

func calculateRecordRollups(ctx context.Context, access recordAccess, recordIDs []string, definition configmodel.ProjectRollup, strictMeasure bool) ([]calculatedRecordRollup, error) {
	tenantID := access.actor.TenantID()
	memberID := access.memberID()
	originQuery := `SELECT r.id FROM unnest($3::uuid[]) requested(id)
		JOIN records r ON (r.tenant_id, r.project_id, r.type_id, r.id) = ($1, $2, $4, requested.id)
		WHERE ` + authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(5), authzsql.Param(6), authzsql.Active)
	rows, err := access.tx.QueryContext(ctx, originQuery, tenantID, access.projectID, recordIDs, definition.SourceTypeID, memberID, access.admin)
	origins, err := scanRows(rows, err, func(row scanner) (string, error) {
		var id string
		err := row.Scan(&id)
		return id, err
	})
	if err != nil || len(origins) == 0 {
		return nil, err
	}
	overflow := make(map[string]bool, len(origins))
	pairs := make([]rollupPair, 0, len(origins))
	for _, id := range origins {
		pairs = append(pairs, rollupPair{originID: id, currentID: id})
	}
	for _, hop := range definition.Path {
		if len(pairs) == 0 {
			break
		}
		nextPairs, err := runRollupHop(ctx, access, pairs, hop)
		if err != nil {
			return nil, err
		}
		counts := make(map[string]int, len(origins))
		for _, pair := range nextPairs {
			counts[pair.originID]++
		}
		filtered := nextPairs[:0]
		for _, pair := range nextPairs {
			if counts[pair.originID] > maxRollupHopRecords {
				overflow[pair.originID] = true
				continue
			}
			filtered = append(filtered, pair)
		}
		pairs = filtered
	}
	activeOrigins := make([]string, 0, len(origins))
	for _, id := range origins {
		if !overflow[id] {
			activeOrigins = append(activeOrigins, id)
		}
	}
	aggByOrigin, err := aggregateRollupTerminals(ctx, access, activeOrigins, pairs, definition, strictMeasure)
	if err != nil {
		return nil, err
	}
	results := make([]calculatedRecordRollup, 0, len(origins))
	for _, id := range origins {
		if overflow[id] {
			results = append(results, calculatedRecordRollup{id: id, overflow: true})
			continue
		}
		results = append(results, aggByOrigin[id])
	}
	return results, nil
}

func runRollupHop(ctx context.Context, access recordAccess, pairs []rollupPair, hop configmodel.ProjectRollupHop) ([]rollupPair, error) {
	tenantID := access.actor.TenantID()
	memberID := access.memberID()
	originIDs := make([]string, len(pairs))
	currentIDs := make([]string, len(pairs))
	for i, pair := range pairs {
		originIDs[i] = pair.originID
		currentIDs[i] = pair.currentID
	}
	limit := maxRollupHopRecords + 1
	var rows *sql.Rows
	var err error
	switch hop.Kind {
	case rollupChildrenHop:
		query := `WITH inputs AS (
			SELECT origin_id, current_id FROM unnest($3::uuid[], $4::uuid[]) AS t(origin_id, current_id)
		)
		SELECT origin.origin_id, reached.id
		FROM (SELECT DISTINCT origin_id FROM inputs) origin
		CROSS JOIN LATERAL (
			SELECT r.id FROM (
				SELECT DISTINCT edge.id
				FROM inputs previous
				JOIN tasks edge ON (edge.tenant_id, edge.project_id, edge.owner_id) = ($1, $2, previous.current_id)
				WHERE previous.origin_id = origin.origin_id
			) reachable
			JOIN LATERAL (
				SELECT ` + rollupCandidateColumns + `
				FROM records candidate
				WHERE (candidate.tenant_id, candidate.project_id, candidate.type_id, candidate.id) = ($1, $2, $5, reachable.id)
				LIMIT 1
			) r ON true
			WHERE ` + authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(6), authzsql.Param(7), authzsql.Active) + `
			LIMIT $8
		) reached`
		rows, err = access.tx.QueryContext(ctx, query, tenantID, access.projectID, originIDs, currentIDs, hop.TypeID, memberID, access.admin, limit)
	case rollupDescendantsHop:
		query := `WITH inputs AS (
			SELECT origin_id, current_id FROM unnest($3::uuid[], $4::uuid[]) AS t(origin_id, current_id)
		)
		SELECT origin.origin_id, reached.id
		FROM (SELECT DISTINCT origin_id FROM inputs) origin
		CROSS JOIN LATERAL (
			WITH RECURSIVE walk(frontier, seen, depth) AS (
				SELECT ARRAY(SELECT current_id FROM inputs WHERE origin_id = origin.origin_id), ARRAY[]::uuid[], 0
				UNION ALL
				SELECT next.ids, walk.seen || next.ids, walk.depth + 1
				FROM walk CROSS JOIN LATERAL (
					SELECT ARRAY(
						SELECT r.id FROM record_links edge
						JOIN LATERAL (
							SELECT ` + rollupCandidateColumns + ` FROM records candidate
							WHERE (candidate.tenant_id, candidate.project_id) = ($1, $2)
								AND candidate.id >= edge.target_id
							ORDER BY candidate.id
							LIMIT 1
						) r ON (r.id, r.type_id) = (edge.target_id, edge.target_type_id)
						LEFT JOIN unnest(walk.seen) visited(id) ON visited.id = r.id
						WHERE (edge.tenant_id, edge.project_id) = ($1, $2)
							AND edge.hierarchy AND edge.source_id = ANY(walk.frontier)
							AND edge.relation_id COLLATE "C" = ANY($5::text[])
							AND visited.id IS NULL AND ` + authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(6), authzsql.Param(7), authzsql.Active) + `
						LIMIT ($8::integer - cardinality(walk.seen))
					) AS ids OFFSET 0
				) next
				WHERE walk.depth < 10 AND cardinality(walk.seen) < $8 AND cardinality(next.ids) > 0
			)
			SELECT unnest(deepest.seen) AS id FROM (SELECT seen FROM walk ORDER BY depth DESC LIMIT 1) deepest
		) reached`
		rows, err = access.tx.QueryContext(ctx, query, tenantID, access.projectID, originIDs, currentIDs, hop.RelationIDs, memberID, access.admin, limit)
	default:
		if hop.Direction == rollupReverse {
			query := `WITH inputs AS (
				SELECT origin_id, current_id FROM unnest($3::uuid[], $4::uuid[]) AS t(origin_id, current_id)
			)
			SELECT origin.origin_id, reached.id
			FROM (SELECT DISTINCT origin_id FROM inputs) origin
			CROSS JOIN LATERAL (
				SELECT r.id FROM (
					SELECT DISTINCT edge.source_id AS id, edge.source_type_id AS type_id
					FROM inputs previous
					JOIN record_links edge ON (edge.tenant_id, edge.project_id, edge.relation_id, edge.target_id) = ($1, $2, $5, previous.current_id)
					WHERE previous.origin_id = origin.origin_id
				) reachable
				JOIN LATERAL (
					SELECT ` + rollupCandidateColumns + `
					FROM records candidate
					WHERE (candidate.tenant_id, candidate.project_id, candidate.type_id, candidate.id) = ($1, $2, reachable.type_id, reachable.id)
					LIMIT 1
				) r ON true
				WHERE ` + authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(6), authzsql.Param(7), authzsql.Active) + `
				LIMIT $8
			) reached`
			rows, err = access.tx.QueryContext(ctx, query, tenantID, access.projectID, originIDs, currentIDs, hop.RelationID, memberID, access.admin, limit)
		} else {
			query := `WITH inputs AS (
				SELECT origin_id, current_id FROM unnest($3::uuid[], $4::uuid[]) AS t(origin_id, current_id)
			)
			SELECT origin.origin_id, reached.id
			FROM (SELECT DISTINCT origin_id FROM inputs) origin
			CROSS JOIN LATERAL (
				SELECT r.id FROM (
					SELECT DISTINCT edge.target_id AS id, edge.target_type_id AS type_id
					FROM inputs previous
					JOIN record_links edge ON (edge.tenant_id, edge.project_id, edge.relation_id, edge.source_id) = ($1, $2, $5, previous.current_id)
					WHERE previous.origin_id = origin.origin_id
				) reachable
				JOIN LATERAL (
					SELECT ` + rollupCandidateColumns + `
					FROM records candidate
					WHERE (candidate.tenant_id, candidate.project_id, candidate.type_id, candidate.id) = ($1, $2, reachable.type_id, reachable.id)
					LIMIT 1
				) r ON true
				WHERE ` + authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(6), authzsql.Param(7), authzsql.Active) + `
				LIMIT $8
			) reached`
			rows, err = access.tx.QueryContext(ctx, query, tenantID, access.projectID, originIDs, currentIDs, hop.RelationID, memberID, access.admin, limit)
		}
	}
	return scanRows(rows, err, func(row scanner) (rollupPair, error) {
		var pair rollupPair
		err := row.Scan(&pair.originID, &pair.currentID)
		return pair, err
	})
}

func aggregateRollupTerminals(ctx context.Context, access recordAccess, origins []string, pairs []rollupPair, definition configmodel.ProjectRollup, strictMeasure bool) (map[string]calculatedRecordRollup, error) {
	results := make(map[string]calculatedRecordRollup, len(origins))
	if len(origins) == 0 {
		return results, nil
	}
	tenantID := access.actor.TenantID()
	memberID := access.memberID()
	pairOrigins := make([]string, len(pairs))
	pairTargets := make([]string, len(pairs))
	for i, pair := range pairs {
		pairOrigins[i] = pair.originID
		pairTargets[i] = pair.currentID
	}
	var rows *sql.Rows
	var err error
	switch definition.Operation {
	case rollupCount:
		for _, id := range origins {
			results[id] = calculatedRecordRollup{id: id, value: json.RawMessage("0")}
		}
		counts := make(map[string]int64, len(origins))
		for _, pair := range pairs {
			counts[pair.originID]++
		}
		for id, count := range counts {
			results[id] = calculatedRecordRollup{id: id, value: json.RawMessage(strconv.FormatInt(count, 10))}
		}
		return results, nil
	case rollupSum:
		query := `WITH terminal AS (
			SELECT origin_id, target_id FROM unnest($4::uuid[], $5::uuid[]) AS t(origin_id, target_id)
		)
		SELECT origin.id,
			CASE WHEN $9::boolean THEN COALESCE(bool_or(NOT grant_check.readable), false) ELSE false END AS withheld,
			CASE WHEN NOT (CASE WHEN $9::boolean THEN COALESCE(bool_or(NOT grant_check.readable), false) ELSE false END) THEN
				to_jsonb(sum(CASE WHEN grant_check.readable AND jsonb_typeof(r.attributes->$6::text) = 'number'
					THEN (r.attributes->>$6::text)::numeric END))::text
			END AS value
		FROM unnest($3::uuid[]) AS origin(id)
		LEFT JOIN terminal ON terminal.origin_id = origin.id
		LEFT JOIN records r ON (r.tenant_id, r.project_id, r.id) = ($1, $2, terminal.target_id)
		LEFT JOIN field_defs measure ON (measure.tenant_id, measure.project_id, measure.type_id, measure.id)
			= (r.tenant_id, r.project_id, r.type_id, $6::text) AND measure.kind = 'number'
		LEFT JOIN LATERAL (
			SELECT (measure.id IS NOT NULL AND ` + authzsql.FieldReadable(authzsql.Table("r"), authzsql.Table("measure"), authzsql.Param(7), authzsql.Param(8)) + `) AS readable
		) grant_check ON r.id IS NOT NULL
		GROUP BY origin.id`
		rows, err = access.tx.QueryContext(ctx, query, tenantID, access.projectID, origins, pairOrigins, pairTargets, definition.FieldID, memberID, access.admin, strictMeasure)
	case rollupStatusCount:
		query := `WITH terminal AS (
			SELECT origin_id, target_id FROM unnest($4::uuid[], $5::uuid[]) AS t(origin_id, target_id)
		)
		SELECT origin.id, false AS withheld,
			jsonb_build_object(
				'todo', count(*) FILTER (WHERE pinned_status.category = 'todo'),
				'inProgress', count(*) FILTER (WHERE pinned_status.category = 'in_progress'),
				'done', count(*) FILTER (WHERE pinned_status.category = 'done')
			)::text AS value
		FROM unnest($3::uuid[]) AS origin(id)
		LEFT JOIN terminal ON terminal.origin_id = origin.id
		LEFT JOIN records r ON (r.tenant_id, r.project_id, r.id) = ($1, $2, terminal.target_id)
		LEFT JOIN project_record_flows flow ON (flow.tenant_id, flow.project_id, flow.config_revision, flow.type_id, flow.flow_key)
			= (r.tenant_id, r.project_id, r.flow_config_revision, r.type_id, r.flow_key)
		LEFT JOIN LATERAL (
			SELECT candidates.definition->>'category' AS category
			FROM jsonb_array_elements(flow.snapshot->'statuses') AS candidates(definition)
			WHERE candidates.definition->>'id' = r.status LIMIT 1
		) pinned_status ON flow.tenant_id IS NOT NULL
		GROUP BY origin.id`
		rows, err = access.tx.QueryContext(ctx, query, tenantID, access.projectID, origins, pairOrigins, pairTargets)
	default:
		return nil, errors.New("unsupported record rollup operation")
	}
	scanned, err := scanRows(rows, err, func(row scanner) (calculatedRecordRollup, error) {
		var item calculatedRecordRollup
		var value sql.NullString
		if err := row.Scan(&item.id, &item.withheld, &value); err != nil {
			return calculatedRecordRollup{}, err
		}
		if !item.withheld {
			item.value = json.RawMessage("null")
			if value.Valid {
				item.value = json.RawMessage(value.String)
			}
		}
		return item, nil
	})
	if err != nil {
		return nil, err
	}
	for _, item := range scanned {
		results[item.id] = item
	}
	return results, nil
}

func rollupTerminalTypes(rollup configmodel.ProjectRollup, types map[string]configmodel.ProjectWorkItemType, relations map[string]configmodel.Relation) (map[string]bool, error) {
	if types[rollup.SourceTypeID].ID == "" {
		return nil, invalid("invalid_project_rollup_path", "汇总起始工作项类型不存在")
	}
	current := map[string]bool{rollup.SourceTypeID: true}
	for _, hop := range rollup.Path {
		switch hop.Kind {
		case rollupChildrenHop:
			if !types[hop.TypeID].IsTask {
				return nil, invalid("invalid_project_rollup_path", "子任务路径的目标须为已定义的子任务类型")
			}
			current = map[string]bool{hop.TypeID: true}
		case rollupDescendantsHop:
			var err error
			current, err = rollupDescendantTypes(current, hop.RelationIDs, types, relations)
			if err != nil {
				return nil, err
			}
		default:
			relation := relations[hop.RelationID]
			from, to := relation.SourceTypeID, relation.TargetTypeID
			if hop.Direction == rollupReverse {
				from, to = to, from
			}
			if relation.ID == "" || !current[from] || types[to].ID == "" {
				return nil, invalid("invalid_project_rollup_path", "汇总路径须使用已定义的关系，且前后类型连续")
			}
			current = map[string]bool{to: true}
		}
	}
	return current, nil
}

func rollupDescendantTypes(start map[string]bool, relationIDs []string, types map[string]configmodel.ProjectWorkItemType, relations map[string]configmodel.Relation) (map[string]bool, error) {
	bySource := make(map[string][]configmodel.Relation)
	for _, id := range relationIDs {
		relation := relations[id]
		source, target := types[relation.SourceTypeID], types[relation.TargetTypeID]
		if relation.ID == "" || !relation.Hierarchy || source.ID == "" || source.Disabled || target.ID == "" || target.Disabled {
			return nil, invalid("invalid_project_rollup_path", "后代路径只能引用连接已启用工作项类型的层级关系")
		}
		bySource[source.ID] = append(bySource[source.ID], relation)
	}
	terminal := make(map[string]bool)
	reachedRelations := make(map[string]bool)
	frontier := start
	for depth := 0; depth < maxRecordHierarchyDepth && len(frontier) != 0; depth++ {
		next := make(map[string]bool)
		for source := range frontier {
			for _, relation := range bySource[source] {
				reachedRelations[relation.ID] = true
				target := relation.TargetTypeID
				if !terminal[target] {
					terminal[target] = true
					next[target] = true
				}
			}
		}
		frontier = next
	}
	if len(terminal) == 0 || len(reachedRelations) != len(relationIDs) {
		return nil, invalid("invalid_project_rollup_path", "后代路径的全部关系须能从前一跳在 10 层深度内到达")
	}
	return terminal, nil
}
