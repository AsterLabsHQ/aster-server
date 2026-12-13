package authzread

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"strconv"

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
	rollupReverse        = "reverse"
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

type rollupPair struct {
	originID  string
	currentID string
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

// CalculateRecordRollups evaluates a configured rollup path for recordIDs under scope's visibility rules.
func CalculateRecordRollups(ctx context.Context, tx *sql.Tx, scope RollupScope, recordIDs []string, definition configmodel.ProjectRollup, strictMeasure bool) ([]CalculatedRollup, error) {
	originQuery := `SELECT r.id FROM unnest($3::uuid[]) requested(id)
		JOIN records r ON (r.tenant_id, r.project_id, r.type_id, r.id) = ($1, $2, $4, requested.id)
		WHERE (($7::boolean AND ` + authzsql.PublicRowVisible(authzsql.Table("r"), authzsql.Active) + `)
		OR (NOT $7::boolean AND ` + authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(5), authzsql.Param(6), authzsql.Active) + `))`
	rows, err := tx.QueryContext(ctx, originQuery, scope.TenantID, scope.ProjectID, recordIDs, definition.SourceTypeID, scope.MemberID, scope.Admin, scope.Public)
	if err != nil {
		return nil, err
	}
	origins, err := platformdb.ScanRows(rows, func(row platformdb.RowScanner) (string, error) {
		var id string
		err := row.Scan(&id)
		return id, err
	})
	if err != nil || len(origins) == 0 {
		return nil, err
	}
	overflow := make(map[string]bool, len(origins))
	var traversal map[string]map[string]bool
	var traversalOverflow map[string]bool
	if scope.CaptureTraversal {
		traversal = make(map[string]map[string]bool, len(origins))
		traversalOverflow = make(map[string]bool)
	}
	pairs := make([]rollupPair, 0, len(origins))
	for _, id := range origins {
		pairs = append(pairs, rollupPair{originID: id, currentID: id})
		if scope.CaptureTraversal {
			traversal[id] = map[string]bool{id: true}
		}
	}
	for _, hop := range definition.Path {
		if len(pairs) == 0 {
			break
		}
		nextPairs, err := runRollupHop(ctx, tx, scope, pairs, hop)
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
			if scope.CaptureTraversal && !traversalOverflow[pair.originID] {
				visited := traversal[pair.originID]
				visited[pair.currentID] = true
				if len(visited) > maxRollupHopRecords {
					delete(traversal, pair.originID)
					traversalOverflow[pair.originID] = true
				}
			}
		}
		pairs = filtered
	}
	activeOrigins := make([]string, 0, len(origins))
	for _, id := range origins {
		if !overflow[id] {
			activeOrigins = append(activeOrigins, id)
		}
	}
	aggByOrigin, err := aggregateRollupTerminals(ctx, tx, scope, activeOrigins, pairs, definition, strictMeasure)
	if err != nil {
		return nil, err
	}
	results := make([]CalculatedRollup, 0, len(origins))
	for _, id := range origins {
		if overflow[id] {
			results = append(results, CalculatedRollup{ID: id, Overflow: true})
			continue
		}
		result := aggByOrigin[id]
		if scope.CaptureTraversal {
			result.TraversalOverflow = traversalOverflow[id]
			result.TraversedIDs = slices.Sorted(maps.Keys(traversal[id]))
		}
		results = append(results, result)
	}
	return results, nil
}

func runRollupHop(ctx context.Context, tx *sql.Tx, scope RollupScope, pairs []rollupPair, hop configmodel.ProjectRollupHop) ([]rollupPair, error) {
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
			WHERE (($9::boolean AND ` + authzsql.PublicRowVisible(authzsql.Table("r"), authzsql.Active) + `)
			OR (NOT $9::boolean AND ` + authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(6), authzsql.Param(7), authzsql.Active) + `))
			LIMIT $8
		) reached`
		rows, err = tx.QueryContext(ctx, query, scope.TenantID, scope.ProjectID, originIDs, currentIDs, hop.TypeID, scope.MemberID, scope.Admin, limit, scope.Public)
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
							AND visited.id IS NULL AND (($9::boolean AND ` + authzsql.PublicRowVisible(authzsql.Table("r"), authzsql.Active) + `)
			OR (NOT $9::boolean AND ` + authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(6), authzsql.Param(7), authzsql.Active) + `))
						LIMIT ($8::integer - cardinality(walk.seen))
					) AS ids OFFSET 0
				) next
				WHERE walk.depth < 10 AND cardinality(walk.seen) < $8 AND cardinality(next.ids) > 0
			)
			SELECT unnest(deepest.seen) AS id FROM (SELECT seen FROM walk ORDER BY depth DESC LIMIT 1) deepest
		) reached`
		rows, err = tx.QueryContext(ctx, query, scope.TenantID, scope.ProjectID, originIDs, currentIDs, hop.RelationIDs, scope.MemberID, scope.Admin, limit, scope.Public)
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
				WHERE (($9::boolean AND ` + authzsql.PublicRowVisible(authzsql.Table("r"), authzsql.Active) + `)
			OR (NOT $9::boolean AND ` + authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(6), authzsql.Param(7), authzsql.Active) + `))
				LIMIT $8
			) reached`
			rows, err = tx.QueryContext(ctx, query, scope.TenantID, scope.ProjectID, originIDs, currentIDs, hop.RelationID, scope.MemberID, scope.Admin, limit, scope.Public)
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
				WHERE (($9::boolean AND ` + authzsql.PublicRowVisible(authzsql.Table("r"), authzsql.Active) + `)
			OR (NOT $9::boolean AND ` + authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(6), authzsql.Param(7), authzsql.Active) + `))
				LIMIT $8
			) reached`
			rows, err = tx.QueryContext(ctx, query, scope.TenantID, scope.ProjectID, originIDs, currentIDs, hop.RelationID, scope.MemberID, scope.Admin, limit, scope.Public)
		}
	}
	if err != nil {
		return nil, err
	}
	return platformdb.ScanRows(rows, func(row platformdb.RowScanner) (rollupPair, error) {
		var pair rollupPair
		err := row.Scan(&pair.originID, &pair.currentID)
		return pair, err
	})
}

func aggregateRollupTerminals(ctx context.Context, tx *sql.Tx, scope RollupScope, origins []string, pairs []rollupPair, definition configmodel.ProjectRollup, strictMeasure bool) (map[string]CalculatedRollup, error) {
	results := make(map[string]CalculatedRollup, len(origins))
	if len(origins) == 0 {
		return results, nil
	}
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
			results[id] = CalculatedRollup{ID: id, Value: json.RawMessage("0")}
		}
		counts := make(map[string]int64, len(origins))
		for _, pair := range pairs {
			counts[pair.originID]++
		}
		for id, count := range counts {
			results[id] = CalculatedRollup{ID: id, Value: json.RawMessage(strconv.FormatInt(count, 10))}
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
			SELECT (measure.id IS NOT NULL AND (($10::boolean AND project_public_field_allows(measure.read_role_ids, measure.read_group_ids))
				OR (NOT $10::boolean AND ` + authzsql.FieldReadable(authzsql.Table("r"), authzsql.Table("measure"), authzsql.Param(7), authzsql.Param(8)) + `))) AS readable
		) grant_check ON r.id IS NOT NULL
		GROUP BY origin.id`
		rows, err = tx.QueryContext(ctx, query, scope.TenantID, scope.ProjectID, origins, pairOrigins, pairTargets, definition.FieldID, scope.MemberID, scope.Admin, strictMeasure, scope.Public)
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
		rows, err = tx.QueryContext(ctx, query, scope.TenantID, scope.ProjectID, origins, pairOrigins, pairTargets)
	default:
		return nil, errors.New("unsupported record rollup operation")
	}
	if err != nil {
		return nil, err
	}
	scanned, err := platformdb.ScanRows(rows, func(row platformdb.RowScanner) (CalculatedRollup, error) {
		var item CalculatedRollup
		var value sql.NullString
		if err := row.Scan(&item.ID, &item.Withheld, &value); err != nil {
			return CalculatedRollup{}, err
		}
		if !item.Withheld {
			item.Value = json.RawMessage("null")
			if value.Valid {
				item.Value = json.RawMessage(value.String)
			}
		}
		return item, nil
	})
	if err != nil {
		return nil, err
	}
	for _, item := range scanned {
		results[item.ID] = item
	}
	return results, nil
}
