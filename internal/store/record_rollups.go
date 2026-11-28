package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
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
	revision, err := projectRevisionForScope(ctx, tx, actor, projectID, ApplicationScopeWorkItemsRead, false)
	if err != nil {
		return RecordRollups{}, err
	}
	access, err := loadRecordAccess(ctx, tx, actor, projectID)
	if err != nil {
		return RecordRollups{}, err
	}
	var sourceTypeID string
	err = tx.QueryRowContext(ctx, `SELECT r.type_id FROM records r WHERE r.tenant_id = $1 AND r.project_id = $2
		AND r.id = $3 AND r.archived_at IS NULL AND `+recordVisibilitySQL("r", "$4", "$5"),
		actor.TenantID, projectID, recordID, access.memberID(), access.admin).Scan(&sourceTypeID)
	if errors.Is(err, sql.ErrNoRows) {
		return RecordRollups{}, missing("record_not_found", "工作项不存在或无法访问")
	}
	if err != nil {
		return RecordRollups{}, err
	}
	result := RecordRollups{RecordID: recordID, ConfigRevision: revision, Items: []RecordRollupItem{}}
	release, err := loadAdoptedSpaceRelease(ctx, tx, actor.TenantID, projectID, revision)
	if err != nil {
		return RecordRollups{}, err
	}
	if release != nil && len(release.Configuration.Rollups) != 0 {
		// Fast indexed paths still receive large cost estimates when planner statistics are stale.
		// Skip per-statement JIT compilation on this request-oriented path.
		if _, err := tx.ExecContext(ctx, `SET LOCAL jit = off`); err != nil {
			return RecordRollups{}, err
		}
		for _, definition := range release.Configuration.Rollups {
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
	path     strings.Builder
	args     []any
	terminal string
	overflow []string
}

func (query *recordRollupQuery) bind(value any) string {
	query.args = append(query.args, value)
	return "$" + strconv.Itoa(len(query.args))
}

func buildRecordRollupPath(access recordAccess, recordIDs []string, hops []SpaceRollupHop) *recordRollupQuery {
	query := &recordRollupQuery{
		args:     []any{access.actor.TenantID, access.projectID, recordIDs, access.memberID(), access.admin},
		terminal: "rollup_origin",
		overflow: make([]string, 0, len(hops)),
	}
	query.path.WriteString(`WITH rollup_origin AS (SELECT origin.id)`)
	limit := query.bind(maxRollupHopRecords + 1)
	for i, hop := range hops {
		next := "rollup_hop_" + strconv.Itoa(i+1)
		fmt.Fprintf(&query.path, ", %s AS MATERIALIZED (SELECT r.id FROM (", next)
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
		// The lateral limit keeps a keyed record lookup for each distinct candidate even when
		// PostgreSQL has stale estimates for the number of edges beneath an owner.
		fmt.Fprintf(&query.path, `) reachable JOIN LATERAL (
			SELECT candidate.id, candidate.tenant_id, candidate.project_id, candidate.type_id,
				candidate.archived_at, candidate.deleted_at, candidate.created_by_member_id, candidate.attributes
			FROM records candidate WHERE (candidate.tenant_id, candidate.project_id, candidate.type_id, candidate.id) = ($1, $2, %s, reachable.id)
			LIMIT 1) r ON true
			WHERE r.archived_at IS NULL AND %s LIMIT %s)`,
			destinationType, recordVisibilitySQL("r", "$4", "$5"), limit)
		query.terminal = next
		query.overflow = append(query.overflow, fmt.Sprintf("(SELECT count(*) FROM %s) = %s", next, limit))
	}
	return query
}

func calculateRecordRollup(ctx context.Context, access recordAccess, recordID string, definition SpaceRollup) (json.RawMessage, error) {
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

func calculateRecordRollups(ctx context.Context, access recordAccess, recordIDs []string, definition SpaceRollup, strictMeasure bool) ([]calculatedRecordRollup, error) {
	query := buildRecordRollupPath(access, recordIDs, definition.Path)
	aggregate, err := query.aggregate(definition, strictMeasure)
	if err != nil {
		return nil, err
	}
	typeID := query.bind(definition.SourceTypeID)
	// Each root keeps its own distinct, authorized sets and traversal limits.
	// No capped or unauthorized aggregate is returned to the caller as a value.
	statement := `WITH origins AS MATERIALIZED (
		SELECT r.id FROM unnest($3::uuid[]) requested(id)
		JOIN records r ON (r.tenant_id, r.project_id, r.type_id, r.id) = ($1, $2, ` + typeID + `, requested.id)
		WHERE r.archived_at IS NULL AND ` + recordVisibilitySQL("r", "$4", "$5") + `
	)
	SELECT origin.id, calculation.overflow, COALESCE(calculation.withheld, false), calculation.value
	FROM origins origin CROSS JOIN LATERAL (` + query.path.String() + `
		SELECT bounds.overflow, aggregate.withheld,
			CASE WHEN NOT aggregate.withheld THEN aggregate.value::text END AS value
		FROM (SELECT (` + strings.Join(query.overflow, ` OR `) + `) AS overflow) bounds
		LEFT JOIN LATERAL (` + aggregate + `) aggregate ON NOT bounds.overflow
	) calculation`
	return queryRows(ctx, access.tx, func(row scanner) (calculatedRecordRollup, error) {
		var result calculatedRecordRollup
		var value sql.NullString
		if err := row.Scan(&result.id, &result.overflow, &result.withheld, &value); err != nil {
			return calculatedRecordRollup{}, err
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

func (query *recordRollupQuery) aggregate(definition SpaceRollup, strictMeasure bool) (string, error) {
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
		return `SELECT to_jsonb(sum(CASE WHEN grant_check.readable AND jsonb_typeof(r.attributes->` + field + `::text) = 'number'
			THEN (r.attributes->>` + field + `::text)::numeric END)) AS value, ` + withheld + ` AS withheld` + terminalRecords + `
			LEFT JOIN field_defs measure ON (measure.tenant_id, measure.project_id, measure.type_id, measure.id)
				= (r.tenant_id, r.project_id, r.type_id, ` + field + `::text) AND measure.kind = 'number'
			CROSS JOIN LATERAL (SELECT measure.id IS NOT NULL AND ` + recordFieldReadableSQL("r", "measure", "$4", "$5") + ` AS readable) grant_check`, nil
	case rollupStatusCount:
		legacyStatuses, err := json.Marshal(defaultWorkflow().Statuses)
		if err != nil {
			return "", err
		}
		defaults := query.bind(string(legacyStatuses))
		return `SELECT jsonb_build_object('todo', count(*) FILTER (WHERE pinned_status.category = 'todo'),
			'inProgress', count(*) FILTER (WHERE pinned_status.category = 'in_progress'),
			'done', count(*) FILTER (WHERE pinned_status.category = 'done')) AS value, false AS withheld` + terminalRecords + `
			JOIN project_config_revisions config ON (config.tenant_id, config.project_id, config.revision)
				= (r.tenant_id, r.project_id, r.config_revision)
			LEFT JOIN project_record_flows flow ON (flow.tenant_id, flow.project_id, flow.config_revision, flow.type_id, flow.flow_key)
				= (r.tenant_id, r.project_id, r.flow_config_revision, r.type_id, r.flow_key)
			LEFT JOIN LATERAL (
				SELECT candidates.definition->>'category' AS category
				FROM jsonb_array_elements(COALESCE(flow.snapshot->'statuses', (
					SELECT kinds.definition->'workflow'->'statuses' FROM jsonb_array_elements(config.snapshot->'types') AS kinds(definition)
					WHERE kinds.definition->>'id' = r.type_id), ` + defaults + `::jsonb)) AS candidates(definition)
				WHERE candidates.definition->>'id' = r.status LIMIT 1
			) pinned_status ON true`, nil
	default:
		return "", errors.New("unsupported record rollup operation")
	}
}
