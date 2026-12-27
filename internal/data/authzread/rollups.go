package authzread

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	formulaexpr "github.com/AsterLabsHQ/aster-server/internal/biz/formula"
	"github.com/AsterLabsHQ/aster-server/internal/biz/validate"
	"github.com/AsterLabsHQ/aster-server/internal/data/authzsql"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
)

const (
	rollupCount          = "count"
	rollupSum            = "sum"
	rollupStatusCount    = "status_counts"
	rollupChildrenHop    = "children"
	rollupDescendantsHop = "descendants"
	maxRollupHopRecords  = 10000

	rollupCandidateColumns = `candidate.id, candidate.tenant_id, candidate.project_id, candidate.type_id,
		candidate.archived_at, candidate.deleted_at, candidate.created_by_member_id, candidate.attributes`
)

// RollupScope captures the tenant, project, and caller authorization parameters
// for read-only formula and rollup queries.
type RollupScope struct {
	TenantID         string
	ProjectID        string
	MemberID         string
	Admin            bool
	Public           bool
	CaptureTraversal bool
}

// CalculatedRollup holds one origin record's evaluated rollup output.
type CalculatedRollup struct {
	ID                string
	Value             json.RawMessage
	Overflow          bool
	Withheld          bool
	TraversedIDs      []string
	TraversalOverflow bool
}

// RollupRequest groups the origins that need one configured calculation.
type RollupRequest struct {
	Definition configmodel.ProjectRollup `json:"definition"`
	IDs        []string                  `json:"ids,omitempty"`
}

// LoadProjectFormulaFields loads field specs for all types in a project that contain at least one formula field.
func LoadProjectFormulaFields(ctx context.Context, tx *sql.Tx, tenantID, projectID string) (map[string][]formulaexpr.FieldSpec, error) {
	type formulaField struct {
		typeID string
		field  formulaexpr.FieldSpec
	}
	rows, err := tx.QueryContext(ctx, `SELECT f.type_id, f.id, f.kind, f.formula FROM field_defs f
		WHERE f.tenant_id = $1 AND f.project_id = $2 AND EXISTS (
			SELECT 1 FROM field_defs computed WHERE (computed.tenant_id, computed.project_id, computed.type_id)
				= (f.tenant_id, f.project_id, f.type_id) AND computed.kind = 'formula') ORDER BY f.type_id, f.position`,
		tenantID, projectID)
	if err != nil {
		return nil, err
	}
	items, err := platformdb.ScanRows(rows, func(row platformdb.RowScanner) (formulaField, error) {
		var item formulaField
		var definition []byte
		if err := row.Scan(&item.typeID, &item.field.ID, &item.field.Kind, &definition); err != nil {
			return item, err
		}
		if len(definition) != 0 {
			return item, json.Unmarshal(definition, &item.field.Formula)
		}
		return item, nil
	})
	if err != nil {
		return nil, err
	}
	byType := make(map[string][]formulaexpr.FieldSpec)
	for _, item := range items {
		byType[item.typeID] = append(byType[item.typeID], item.field)
	}
	return byType, nil
}

// LoadProjectRollups loads the current project configuration's rollup definitions indexed by ID.
func LoadProjectRollups(ctx context.Context, tx *sql.Tx, tenantID, projectID string) (map[string]configmodel.ProjectRollup, error) {
	var revision int64
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE(current_config_revision, 0) FROM projects WHERE (tenant_id,id) = ($1,$2)`,
		tenantID, projectID).Scan(&revision); err != nil {
		return nil, err
	}
	var snapshot []byte
	err := tx.QueryRowContext(ctx, `SELECT definition FROM project_config_revisions
		WHERE (tenant_id, project_id, revision) = ($1, $2, $3)`, tenantID, projectID, revision).Scan(&snapshot)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, errs.Concealed("project_config_not_found", "项目配置版本不存在或无法访问")
	}
	if err != nil {
		return nil, err
	}
	var def struct {
		Rollups []configmodel.ProjectRollup `json:"rollups"`
	}
	if err := json.Unmarshal(snapshot, &def); err != nil {
		return nil, err
	}
	return validate.IndexBy(def.Rollups, func(rollup configmodel.ProjectRollup) string { return rollup.ID }), nil
}

// CalculateRecordRollups evaluates one rollup under scope's visibility rules.
func CalculateRecordRollups(ctx context.Context, tx *sql.Tx, scope RollupScope, recordIDs []string, definition configmodel.ProjectRollup, strictMeasure bool) ([]CalculatedRollup, error) {
	results, err := CalculateRollups(ctx, tx, scope, []RollupRequest{{Definition: definition, IDs: recordIDs}}, strictMeasure)
	if err != nil {
		return nil, err
	}
	return results[0], nil
}

// CalculateRollups evaluates all requested paths in one statement. Each visible
// origin has an independent frontier and overflow budget, even when several
// calculations follow the same path. Intermediate records stay in PostgreSQL.
func CalculateRollups(ctx context.Context, tx *sql.Tx, scope RollupScope, requests []RollupRequest, strictMeasure bool) ([][]CalculatedRollup, error) {
	results := make([][]CalculatedRollup, len(requests))
	if len(requests) == 0 {
		return results, nil
	}
	for _, request := range requests {
		switch request.Definition.Operation {
		case rollupCount, rollupSum, rollupStatusCount:
		default:
			return nil, errors.New("unsupported record rollup operation")
		}
	}
	raw, err := json.Marshal(requests)
	if err != nil {
		return nil, err
	}
	visible := `(($6::boolean AND ` + authzsql.PublicRowVisible(authzsql.Table("r"), authzsql.Active) + `)
		OR (NOT $6::boolean AND ` + authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(4), authzsql.Param(5), authzsql.Active) + `))`
	query := `SELECT request.idx, r.id, terminal.overflow, measure_sum.withheld,
		CASE spec.op
			WHEN 'count' THEN cardinality(terminal.ids)::text
			WHEN 'sum' THEN measure_sum.value
			WHEN 'status_counts' THEN categories.value
		END, terminal.visited
	FROM jsonb_array_elements($3::jsonb) WITH ORDINALITY request(item,idx)
	CROSS JOIN LATERAL (SELECT request.item#>'{definition,path}' AS path,
		request.item#>>'{definition,operation}' AS op,request.item#>>'{definition,fieldId}' AS field_id) spec
	CROSS JOIN LATERAL jsonb_array_elements_text(request.item->'ids') WITH ORDINALITY wanted(id,pos)
	JOIN records r ON (r.tenant_id,r.project_id,r.type_id,r.id)=($1,$2,request.item#>>'{definition,sourceTypeId}',wanted.id::uuid)
	CROSS JOIN LATERAL (
		WITH RECURSIVE path_step(depth,ids) AS (
			SELECT 0, ARRAY[r.id]
			UNION ALL
			SELECT path_step.depth+1, reached.ids
			FROM path_step
			CROSS JOIN LATERAL (SELECT spec.path->path_step.depth AS hop, path_step.ids AS frontier) current_step
			CROSS JOIN LATERAL (` + rollupDescendants + visible + rollupNeighbours + visible + rollupHopEnd + `) reached
			WHERE current_step.hop IS NOT NULL AND cardinality(path_step.ids) BETWEEN 1 AND $7::integer
		)
		SELECT last_step.ids,cardinality(last_step.ids)>$7 AS overflow,
			CASE WHEN $9::boolean AND cardinality(last_step.ids)<=$7 THEN (
				SELECT jsonb_agg(visited.id ORDER BY visited.id)
				FROM (SELECT DISTINCT unnest(ids) AS id FROM path_step LIMIT ($7+1)) visited
			) END AS visited
		FROM path_step last_step ORDER BY last_step.depth DESC LIMIT 1
	) terminal ` + rollupMeasure + authzsql.FieldReadable(authzsql.Table("r"), authzsql.Table("measure"), authzsql.Param(4), authzsql.Param(5)) + rollupCategories + `
	WHERE ` + visible + ` ORDER BY request.idx,wanted.pos`
	rows, err := tx.QueryContext(ctx, query, scope.TenantID, scope.ProjectID, string(raw), scope.MemberID, scope.Admin, scope.Public,
		maxRollupHopRecords, strictMeasure, scope.CaptureTraversal)
	if err != nil {
		return nil, err
	}
	_, err = platformdb.ScanRows(rows, func(row platformdb.RowScanner) (struct{}, error) {
		var idx int
		var value sql.NullString
		var withheld sql.NullBool
		var item CalculatedRollup
		var visited []byte
		if err := row.Scan(&idx, &item.ID, &item.Overflow, &withheld, &value, &visited); err != nil {
			return struct{}{}, err
		}
		item.Withheld = withheld.Bool
		if !item.Overflow && !item.Withheld {
			item.Value = json.RawMessage("null")
			if value.Valid {
				item.Value = json.RawMessage(value.String)
			}
		}
		if visited != nil {
			if err := json.Unmarshal(visited, &item.TraversedIDs); err != nil {
				return struct{}{}, err
			}
			if len(item.TraversedIDs) > maxRollupHopRecords {
				item.TraversedIDs = nil
				item.TraversalOverflow = true
			}
		}
		results[idx-1] = append(results[idx-1], item)
		return struct{}{}, nil
	})
	return results, err
}

// Follow only visible records at every step. Keep one excess identifier to
// distinguish an overflowing path from an exact match at the limit.
// One hop of a rollup path. The visibility condition of the actor follows
// rollupDescendants and rollupNeighbours.
const (
	rollupDescendants = `SELECT CASE WHEN current_step.hop->>'kind'='descendants' THEN ARRAY(
		WITH RECURSIVE walk(frontier,seen,depth) AS (
			SELECT current_step.frontier,ARRAY[]::uuid[],0
			UNION ALL
			SELECT next.ids,walk.seen||next.ids,walk.depth+1
			FROM walk CROSS JOIN LATERAL (
				SELECT ARRAY(
					SELECT r.id FROM record_links edge
					JOIN LATERAL (
						SELECT ` + rollupCandidateColumns + ` FROM records candidate
						WHERE (candidate.tenant_id,candidate.project_id)=($1,$2) AND candidate.id>=edge.target_id
						ORDER BY candidate.id LIMIT 1
					) r ON (r.id,r.type_id)=(edge.target_id,edge.target_type_id)
					LEFT JOIN unnest(walk.seen) visited(id) ON visited.id=r.id
					WHERE (edge.tenant_id,edge.project_id)=($1,$2) AND edge.hierarchy
						AND edge.source_id=ANY(walk.frontier)
						AND (current_step.hop->'relationIds') ? edge.relation_id
						AND visited.id IS NULL AND `
	rollupNeighbours = `
					LIMIT ($7+1-cardinality(walk.seen))
				) AS ids OFFSET 0
			) next
			WHERE walk.depth<10 AND cardinality(walk.seen)<=$7 AND cardinality(next.ids)>0
		)
		SELECT unnest(deepest.seen) FROM (SELECT seen FROM walk ORDER BY depth DESC LIMIT 1) deepest
	) ELSE ARRAY(
		SELECT r.id FROM (
			SELECT edge.id, current_step.hop->>'typeId' AS type_id
			FROM tasks edge
			WHERE current_step.hop->>'kind'='children'
				AND (edge.tenant_id,edge.project_id)=($1,$2) AND edge.owner_id=ANY(current_step.frontier)
			UNION
			SELECT edge.source_id,edge.source_type_id FROM record_links edge
			WHERE current_step.hop->>'direction'='reverse'
				AND (edge.tenant_id,edge.project_id,edge.relation_id)=($1,$2,current_step.hop->>'relationId')
				AND edge.target_id=ANY(current_step.frontier)
			UNION
			SELECT edge.target_id,edge.target_type_id FROM record_links edge
			WHERE current_step.hop->>'direction' IS DISTINCT FROM 'reverse'
				AND (edge.tenant_id,edge.project_id,edge.relation_id)=($1,$2,current_step.hop->>'relationId')
				AND edge.source_id=ANY(current_step.frontier)
		) reachable
		JOIN LATERAL (
			SELECT ` + rollupCandidateColumns + ` FROM records candidate
			WHERE (candidate.tenant_id,candidate.project_id,candidate.type_id,candidate.id)=($1,$2,reachable.type_id,reachable.id)
			LIMIT 1
		) r ON true
		WHERE `
	rollupHopEnd = ` LIMIT ($7+1)
	) END AS ids OFFSET 0`
)

// The result of the terminal records. The field condition of the actor follows
// rollupMeasure.
const (
	rollupMeasure = `LEFT JOIN LATERAL (
		SELECT $8::boolean AND COALESCE(bool_or(NOT grant_check.readable),false) AS withheld,
			to_jsonb(sum(CASE WHEN grant_check.readable AND jsonb_typeof(r.attributes->spec.field_id)='number'
				THEN (r.attributes->>spec.field_id)::numeric END))::text AS value
		FROM unnest(terminal.ids) target(id)
		JOIN records r ON (r.tenant_id,r.project_id,r.id)=($1,$2,target.id)
		LEFT JOIN field_defs measure ON (measure.tenant_id,measure.project_id,measure.type_id,measure.id)
			=(r.tenant_id,r.project_id,r.type_id,spec.field_id) AND measure.kind='number'
		CROSS JOIN LATERAL (
			SELECT (measure.id IS NOT NULL AND (($6::boolean AND project_public_field_allows(measure.read_role_ids,measure.read_group_ids))
				OR (NOT $6::boolean AND `
	rollupCategories = `))) AS readable
		) grant_check
		WHERE spec.op='sum' AND NOT terminal.overflow
	) measure_sum ON true
	LEFT JOIN LATERAL (
		SELECT jsonb_build_object(
			'todo', count(*) FILTER (WHERE pinned_status.category='todo'),
			'inProgress', count(*) FILTER (WHERE pinned_status.category='in_progress'),
			'done', count(*) FILTER (WHERE pinned_status.category='done')
		)::text AS value
		FROM unnest(terminal.ids) target(id)
		JOIN records r ON (r.tenant_id,r.project_id,r.id)=($1,$2,target.id)
		JOIN project_record_flows flow ON (flow.tenant_id,flow.project_id,flow.config_revision,flow.type_id,flow.flow_key)
			=(r.tenant_id,r.project_id,r.flow_config_revision,r.type_id,r.flow_key)
		JOIN LATERAL (
			SELECT candidates.definition->>'category' AS category
			FROM jsonb_array_elements(flow.snapshot->'statuses') candidates(definition)
			WHERE candidates.definition->>'id'=r.status LIMIT 1
		) pinned_status ON true
		WHERE spec.op='status_counts' AND NOT terminal.overflow
	) categories ON true`
)
