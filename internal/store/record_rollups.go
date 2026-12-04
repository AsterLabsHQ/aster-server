package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"ones.local/backend/internal/authzsql"
)

type RecordRollups struct {
	RecordID       string             `json:"recordId"`
	ConfigRevision int64              `json:"configRevision"`
	Items          []RecordRollupItem `json:"items"`
}

type RecordRollupItem struct {
	ID         string          `json:"id"`
	Name       string          `json:"name"`
	Operation  string          `json:"operation"`
	Value      json.RawMessage `json:"value"`
	ExactValue string          `json:"exactValue,omitempty"`
}

const maxRollupHopRecords = 10000

func (s *Store) RecordRollups(ctx context.Context, actor Principal, projectID, recordID string) (RecordRollups, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return RecordRollups{}, err
	}
	defer tx.Rollback()
	access, revision, err := authorizeRecordResourceRead(ctx, tx, actor, projectID, "work_item.read")
	if err != nil {
		return RecordRollups{}, err
	}
	var sourceTypeID string
	err = tx.QueryRowContext(ctx, `SELECT r.type_id FROM records r WHERE r.tenant_id = $1 AND r.project_id = $2
		AND r.id = $3 AND r.archived_at IS NULL AND `+authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(4), authzsql.Param(5), authzsql.NotDeleted),
		actor.TenantID, projectID, recordID, access.memberID(), access.admin).Scan(&sourceTypeID)
	if errors.Is(err, sql.ErrNoRows) {
		return RecordRollups{}, missing("record_not_found", "工作项不存在或无法访问")
	}
	if err != nil {
		return RecordRollups{}, err
	}
	result := RecordRollups{RecordID: recordID, ConfigRevision: revision, Items: []RecordRollupItem{}}
	definition, err := loadProjectDefinition(ctx, tx, actor.TenantID, projectID, revision)
	if err != nil {
		return RecordRollups{}, err
	}
	if len(definition.Rollups) != 0 {
		// Fast indexed paths still receive large cost estimates when planner statistics are stale.
		// Skip per-statement JIT compilation on this request-oriented path.
		if _, err := tx.ExecContext(ctx, `SET LOCAL jit = off`); err != nil {
			return RecordRollups{}, err
		}
		for _, definition := range definition.Rollups {
			if definition.SourceTypeID != sourceTypeID {
				continue
			}
			value, err := calculateRecordRollup(ctx, access, recordID, definition)
			if err != nil {
				return RecordRollups{}, err
			}
			item := RecordRollupItem{
				ID: definition.ID, Name: definition.Name, Operation: definition.Operation, Value: value,
			}
			if definition.Operation == rollupSum && string(value) != "null" {
				// PostgreSQL supplies the decimal as JSON text without a binary float round trip.
				item.ExactValue = string(value)
			}
			result.Items = append(result.Items, item)
		}
	}
	return result, tx.Commit()
}

type recordRollupQuery struct {
	path            strings.Builder
	args            []any
	terminal        string
	hops            []string
	public          bool
	memberParameter string
	adminParameter  string
}

func (query *recordRollupQuery) bind(value any) string {
	query.args = append(query.args, value)
	return "$" + strconv.Itoa(len(query.args))
}

func buildRecordRollupPath(access recordAccess, recordIDs []string, hops []ProjectRollupHop) *recordRollupQuery {
	query := &recordRollupQuery{
		args:     []any{access.actor.TenantID, access.projectID, recordIDs},
		terminal: "rollup_origin",
		hops:     make([]string, 0, len(hops)),
		public:   access.publicMetricRead,
	}
	if !query.public {
		query.memberParameter, query.adminParameter = query.bind(access.memberID()), query.bind(access.admin)
	}
	query.path.WriteString(`WITH rollup_origin AS (SELECT origin.id)`)
	limit := query.bind(maxRollupHopRecords + 1)
	for i, hop := range hops {
		next := "rollup_hop_" + strconv.Itoa(i+1)
		fmt.Fprintf(&query.path, ", %s AS MATERIALIZED (", next)
		if hop.Kind == rollupDescendantsHop {
			query.writeDescendants(hop.RelationIDs, limit)
			query.terminal = next
			query.hops = append(query.hops, next)
			continue
		}
		query.path.WriteString("SELECT r.id FROM (")
		destinationType := "reachable.type_id"
		if hop.Kind == rollupChildrenHop {
			fmt.Fprintf(&query.path, `SELECT DISTINCT edge.id FROM %s previous
				JOIN tasks edge ON (edge.tenant_id, edge.project_id, edge.owner_id) = ($1, $2, previous.id)`, query.terminal)
			destinationType = query.bind(hop.TypeID)
		} else {
			from, to := "source", "target"
			if hop.Direction == rollupReverse {
				from, to = to, from
			}
			fmt.Fprintf(&query.path, `SELECT DISTINCT edge.%[1]s_id AS id, edge.%[1]s_type_id AS type_id FROM %[2]s previous
				JOIN record_links edge ON (edge.tenant_id, edge.project_id, edge.relation_id, edge.%[3]s_id) = ($1, $2, %[4]s, previous.id)`,
				to, query.terminal, from, query.bind(hop.RelationID))
		}
		fmt.Fprintf(&query.path, `) reachable %s WHERE %s LIMIT %s)`,
			rollupCandidateJoinSQL(destinationType, "reachable.id"), query.visible("r"), limit)
		query.terminal = next
		query.hops = append(query.hops, next)
	}
	return query
}

func (query *recordRollupQuery) visible(alias string) string {
	if query.public {
		return authzsql.PublicRowVisible(authzsql.Table(alias), authzsql.Active)
	}
	return authzsql.RowVisible(authzsql.Table(alias), authzsql.Ref(query.memberParameter), authzsql.Ref(query.adminParameter), authzsql.Active)
}

const rollupCandidateColumns = `candidate.id, candidate.tenant_id, candidate.project_id, candidate.type_id,
		candidate.archived_at, candidate.deleted_at, candidate.created_by_member_id, candidate.attributes`

func rollupCandidateJoinSQL(typeID, recordID string) string {
	// Keep a keyed record lookup even when PostgreSQL has stale edge estimates.
	return fmt.Sprintf(`JOIN LATERAL (
		SELECT %s
		FROM records candidate WHERE (candidate.tenant_id, candidate.project_id, candidate.type_id, candidate.id) = ($1, $2, %s, %s)
		LIMIT 1) r ON true`, rollupCandidateColumns, typeID, recordID)
}

func (query *recordRollupQuery) writeDescendants(relationIDs []string, limit string) {
	// A hierarchy target has one parent across all relations. The frontier is
	// unique within a level, and a target may repeat across levels when one
	// starting record descends from another. Only reached records enter seen.
	// Match the whole frontier together to avoid one scoped edge scan per
	// parent under stale statistics. Materialize the new array once per level.
	fmt.Fprintf(&query.path, `WITH RECURSIVE walk(frontier, seen, depth) AS (
		SELECT ARRAY(SELECT id FROM %[1]s), ARRAY[]::uuid[], 0
		UNION ALL
		SELECT next.ids, walk.seen || next.ids, walk.depth + 1
		FROM walk CROSS JOIN LATERAL (
			SELECT ARRAY(
				SELECT r.id FROM record_links edge
				JOIN LATERAL (
					SELECT %[3]s FROM records candidate
					WHERE (candidate.tenant_id, candidate.project_id) = ($1, $2)
						-- Seek in primary-key order. An equality estimate of one row
						-- allowed PostgreSQL to filter IDs after a wide scope scan.
						AND candidate.id >= edge.target_id
					ORDER BY candidate.id
					LIMIT 1
				) r ON (r.id, r.type_id) = (edge.target_id, edge.target_type_id)
				LEFT JOIN unnest(walk.seen) visited(id) ON visited.id = r.id
				WHERE (edge.tenant_id, edge.project_id) = ($1, $2)
					AND edge.hierarchy AND edge.source_id = ANY(walk.frontier)
					AND edge.relation_id COLLATE "C" = ANY(%[2]s::text[])
					AND visited.id IS NULL AND %[4]s
				LIMIT (%[5]s::integer - cardinality(walk.seen))
			) AS ids OFFSET 0
		) next
		WHERE walk.depth < %[6]d AND cardinality(walk.seen) < %[5]s AND cardinality(next.ids) > 0
	)
	SELECT unnest(deepest.seen) AS id FROM (SELECT seen FROM walk ORDER BY depth DESC LIMIT 1) deepest)`,
		query.terminal, query.bind(relationIDs), rollupCandidateColumns,
		query.visible("r"), limit, maxRecordHierarchyDepth)
}

func (query *recordRollupQuery) bounds() string {
	checks := make([]string, 0, len(query.hops))
	for _, hop := range query.hops {
		checks = append(checks, fmt.Sprintf("(SELECT count(*) FROM %s) = %d", hop, maxRollupHopRecords+1))
	}
	return strings.Join(checks, ` OR `)
}

func (query *recordRollupQuery) proof() string {
	hops := make([]string, 0, len(query.hops))
	for _, hop := range query.hops {
		hops = append(hops, `SELECT id FROM `+hop)
	}
	return `, CASE WHEN NOT bounds.overflow AND NOT COALESCE(aggregate.withheld, false) THEN to_jsonb(ARRAY(
		SELECT DISTINCT reached.id FROM (` + strings.Join(hops, ` UNION ALL `) + `) reached
		WHERE reached.id <> origin.id LIMIT ` + strconv.Itoa(maxMetricSnapshotRecords+1) + `)) END AS evidence`
}

func calculateRecordRollup(ctx context.Context, access recordAccess, recordID string, definition ProjectRollup) (json.RawMessage, error) {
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
	id               string
	value            json.RawMessage
	overflow         bool
	withheld         bool
	traversedIDs     []string
	evidenceOverflow bool
}

func calculateRecordRollups(ctx context.Context, access recordAccess, recordIDs []string, definition ProjectRollup, strictMeasure bool) ([]calculatedRecordRollup, error) {
	query := buildRecordRollupPath(access, recordIDs, definition.Path)
	aggregate, err := query.aggregate(definition, strictMeasure)
	if err != nil {
		return nil, err
	}
	typeID := query.bind(definition.SourceTypeID)
	withProof := access.publicMetricRead && access.rollupProof != nil
	var proofColumn, proofCalculation string
	if withProof {
		proofColumn, proofCalculation = `, calculation.evidence`, query.proof()
	}
	// Each root keeps its own distinct, authorized sets and traversal limits.
	// No capped or unauthorized aggregate is returned to the caller as a value.
	statement := `WITH origins AS MATERIALIZED (
		SELECT r.id FROM unnest($3::uuid[]) requested(id)
		JOIN records r ON (r.tenant_id, r.project_id, r.type_id, r.id) = ($1, $2, ` + typeID + `, requested.id)
		WHERE ` + query.visible("r") + `
	)
	SELECT origin.id, calculation.overflow, COALESCE(calculation.withheld, false), calculation.value` + proofColumn + `
	FROM origins origin CROSS JOIN LATERAL (` + query.path.String() + `
		SELECT bounds.overflow, aggregate.withheld,
			CASE WHEN NOT aggregate.withheld THEN aggregate.value::text END AS value` + proofCalculation + `
		FROM (SELECT (` + query.bounds() + `) AS overflow) bounds
		LEFT JOIN LATERAL (` + aggregate + `) aggregate ON NOT bounds.overflow
	) calculation`
	return queryRows(ctx, access.tx, func(row scanner) (calculatedRecordRollup, error) {
		var result calculatedRecordRollup
		var value sql.NullString
		var evidence []byte
		destinations := []any{&result.id, &result.overflow, &result.withheld, &value}
		if withProof {
			destinations = append(destinations, &evidence)
		}
		if err := row.Scan(destinations...); err != nil {
			return calculatedRecordRollup{}, err
		}
		if len(evidence) != 0 {
			if err := json.Unmarshal(evidence, &result.traversedIDs); err != nil {
				return calculatedRecordRollup{}, err
			}
			result.evidenceOverflow = len(result.traversedIDs) > maxMetricSnapshotRecords
		}
		if !result.overflow && !result.withheld {
			result.value = json.RawMessage("null")
			if value.Valid {
				result.value = json.RawMessage(value.String)
			}
		}
		return result, nil
	}, statement, query.args...)
}

func (query *recordRollupQuery) aggregate(definition ProjectRollup, strictMeasure bool) (string, error) {
	terminalRecords := ` FROM ` + query.terminal + ` terminal
		JOIN records r ON (r.tenant_id, r.project_id, r.id) = ($1, $2, terminal.id)`
	switch definition.Operation {
	case rollupCount:
		return `SELECT to_jsonb(count(*)) AS value, false AS withheld FROM ` + query.terminal, nil
	case rollupSum:
		field := query.bind(definition.FieldID)
		withheld := "false"
		if strictMeasure {
			withheld = `COALESCE(bool_or(NOT grant_check.readable), false)`
		}
		readable := "project_public_field_allows(measure.read_role_ids, measure.read_group_ids)"
		if !query.public {
			readable = authzsql.FieldReadable(authzsql.Table("r"), authzsql.Table("measure"), authzsql.Ref(query.memberParameter), authzsql.Ref(query.adminParameter))
		}
		return `SELECT to_jsonb(sum(CASE WHEN grant_check.readable AND jsonb_typeof(r.attributes->` + field + `::text) = 'number'
			THEN (r.attributes->>` + field + `::text)::numeric END)) AS value, ` + withheld + ` AS withheld` + terminalRecords + `
			LEFT JOIN field_defs measure ON (measure.tenant_id, measure.project_id, measure.type_id, measure.id)
				= (r.tenant_id, r.project_id, r.type_id, ` + field + `::text) AND measure.kind = 'number'
			CROSS JOIN LATERAL (SELECT measure.id IS NOT NULL AND ` + readable + ` AS readable) grant_check`, nil
	case rollupStatusCount:
		return `SELECT jsonb_build_object('todo', count(*) FILTER (WHERE pinned_status.category = 'todo'),
			'inProgress', count(*) FILTER (WHERE pinned_status.category = 'in_progress'),
			'done', count(*) FILTER (WHERE pinned_status.category = 'done')) AS value, false AS withheld` + terminalRecords + `
			JOIN project_record_flows flow ON (flow.tenant_id, flow.project_id, flow.config_revision, flow.type_id, flow.flow_key)
				= (r.tenant_id, r.project_id, r.flow_config_revision, r.type_id, r.flow_key)
			LEFT JOIN LATERAL (
				SELECT candidates.definition->>'category' AS category
				FROM jsonb_array_elements(flow.snapshot->'statuses') AS candidates(definition)
				WHERE candidates.definition->>'id' = r.status LIMIT 1
			) pinned_status ON true`, nil
	default:
		return "", errors.New("unsupported record rollup operation")
	}
}
