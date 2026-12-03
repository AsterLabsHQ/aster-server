package store

import (
	"cmp"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"math/big"
	"slices"
	"strings"
)

type crossProjectRecordSortCandidate struct {
	crossProjectRecordCandidate
	fieldID    string
	generation int64
	value      *string
	number     *big.Rat
}

type crossProjectRecordSortSource struct {
	source crossProjectRecordSource
	query  recordQueryStatement
	from   string
	cast   string
}

func crossProjectRecordSortedPage(ctx context.Context, input CrossProjectRecordQueryInput, page CrossProjectRecordQueryPage,
	position crossProjectRecordCursor, sources []crossProjectRecordSource, scope, config, directory string,
) (CrossProjectRecordQueryPage, error) {
	plans := make([]crossProjectRecordSortSource, 0, len(sources))
	for _, source := range sources {
		plan, err := prepareCrossProjectRecordSortSource(ctx, source, *input.Sort)
		if err != nil {
			return CrossProjectRecordQueryPage{}, err
		}
		plans = append(plans, plan)
	}
	var anchor crossProjectRecordSortCandidate
	if position.RecordID != "" {
		var err error
		anchor, err = readCrossProjectRecordSortAnchor(ctx, plans, position)
		if err != nil {
			return CrossProjectRecordQueryPage{}, err
		}
	}

	descending := input.Sort.Direction == "desc"
	candidates := make([]crossProjectRecordSortCandidate, 0, input.Limit)
	for i, plan := range plans {
		rows, err := plan.candidates(ctx, i, position, anchor, descending, input.Limit+1)
		if err != nil {
			return CrossProjectRecordQueryPage{}, err
		}
		candidates = append(candidates, rows...)
	}
	slices.SortFunc(candidates, func(a, b crossProjectRecordSortCandidate) int {
		if order := compareCrossProjectSortValues(a, b, descending); order != 0 {
			return order
		}
		return compareCrossProjectRecordCandidates(a.crossProjectRecordCandidate, b.crossProjectRecordCandidate, sources)
	})
	more := len(candidates) > input.Limit
	candidates = candidates[:min(len(candidates), input.Limit)]

	keys := make([]crossProjectRecordCandidate, len(candidates))
	for i, candidate := range candidates {
		keys[i] = candidate.crossProjectRecordCandidate
	}
	items, err := hydrateCrossProjectRecordCandidates(ctx, sources, keys)
	if err != nil {
		return CrossProjectRecordQueryPage{}, err
	}
	page.Items = items
	if more {
		last := candidates[len(candidates)-1]
		projectID := sources[last.sourceIndex].project.ProjectID
		sortRevision, err := last.visibleSortRevision(scope, projectID)
		if err != nil {
			return CrossProjectRecordQueryPage{}, err
		}
		cursor, err := encodeCrossProjectRecordCursor(crossProjectRecordCursor{
			Version: 2, Scope: scope, Config: config, Directory: directory,
			ProjectID: projectID, RecordID: last.id, CreatedAt: last.createdAt, SortRevision: sortRevision,
		})
		if err != nil {
			return CrossProjectRecordQueryPage{}, err
		}
		page.NextCursor = cursor
	}
	return page, nil
}

func prepareCrossProjectRecordSortSource(ctx context.Context, source crossProjectRecordSource, sort CrossProjectRecordSort,
) (crossProjectRecordSortSource, error) {
	query, err := source.candidateQuery(ctx, crossProjectRecordCursor{})
	if err != nil {
		return crossProjectRecordSortSource{}, err
	}
	fieldKeySQL, _ := query.crossProjectSharedFieldResolvers(source.project.FieldMappings)
	var key string
	if fieldKeySQL == nil {
		key = query.bind(sort.FieldKey) + "::text"
	} else {
		key = fieldKeySQL(sort.FieldKey)
	}
	kind := query.bind(sort.FieldKind) + "::text"
	cast, jsonKind := "text", "string"
	switch sort.FieldKind {
	case "number", "percentage":
		cast, jsonKind = "numeric", "number"
	case "boolean":
		cast, jsonKind = "boolean", "boolean"
	}
	raw := "(r.attributes->sort_field.id)"
	text := "(r.attributes->>sort_field.id)"
	value := "CASE WHEN jsonb_typeof(" + raw + ") = '" + jsonKind + "' THEN "
	if cast == "text" {
		value += "NULLIF(" + text + ", '') END COLLATE \"C\""
	} else {
		value += text + "::" + cast + " END"
	}
	from := ` FROM records r LEFT JOIN LATERAL (
		SELECT ` + value + ` AS value, sort_field.id AS field_id, COALESCE(clock.generation,0) AS generation
		FROM field_defs sort_field
		LEFT JOIN record_field_clocks clock ON (clock.tenant_id,clock.project_id,clock.record_id,clock.field_id)
			=(sort_field.tenant_id,sort_field.project_id,r.id,sort_field.id)
		WHERE (sort_field.tenant_id, sort_field.project_id, sort_field.type_id) = (r.tenant_id, r.project_id, r.type_id)
		AND sort_field.key = ` + key + ` AND sort_field.kind = ` + kind + ` AND ` + query.fieldReadableSQL("sort_field") + `
	) sort_cell ON true`
	return crossProjectRecordSortSource{source: source, query: query, from: from, cast: cast}, nil
}

const crossProjectSortedRecordColumns = "SELECT r.id, r.created_at, sort_cell.value::text, COALESCE(sort_cell.field_id,''), COALESCE(sort_cell.generation,0)"

func readCrossProjectRecordSortAnchor(ctx context.Context, plans []crossProjectRecordSortSource, position crossProjectRecordCursor,
) (crossProjectRecordSortCandidate, error) {
	for _, plan := range plans {
		if plan.source.project.ProjectID != position.ProjectID {
			continue
		}
		query := plan.query
		query.args = slices.Clone(query.args)
		statement := crossProjectSortedRecordColumns + plan.from + " WHERE " + strings.Join(query.predicates, " AND ") +
			" AND r.id = " + query.bind(position.RecordID) + "::uuid"
		row := plan.source.plan.access.tx.QueryRowContext(ctx, statement, query.args...)
		anchor, err := scanCrossProjectRecordSortCandidate(row, plan.cast, 0)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return crossProjectRecordSortCandidate{}, err
		}
		revision, err := anchor.visibleSortRevision(position.Scope, position.ProjectID)
		if err != nil {
			return crossProjectRecordSortCandidate{}, err
		}
		if revision == position.SortRevision && anchor.createdAt.Equal(position.CreatedAt) {
			return anchor, nil
		}
		break
	}
	return crossProjectRecordSortCandidate{}, conflict("stale_query_cursor", "排序位置的工作项或字段已更新，从查询首屏重新加载")
}

func (plan crossProjectRecordSortSource) candidates(ctx context.Context, index int, position crossProjectRecordCursor,
	anchor crossProjectRecordSortCandidate, descending bool, limit int,
) ([]crossProjectRecordSortCandidate, error) {
	query := plan.query
	query.args, query.predicates = slices.Clone(query.args), slices.Clone(query.predicates)
	direction, comparison := "ASC", ">"
	if descending {
		direction, comparison = "DESC", "<"
	}
	if position.RecordID != "" {
		tie := query.crossProjectRecordPositionPredicate(plan.source.project.ProjectID, position)
		if anchor.value == nil {
			query.predicates = append(query.predicates, "sort_cell.value IS NULL AND "+tie)
		} else {
			value := query.bind(*anchor.value) + "::" + plan.cast
			query.predicates = append(query.predicates, "(sort_cell.value IS NULL OR sort_cell.value "+comparison+" "+value+
				" OR (sort_cell.value = "+value+" AND "+tie+"))")
		}
	}
	statement := crossProjectSortedRecordColumns + plan.from + " WHERE " + strings.Join(query.predicates, " AND ") +
		" ORDER BY sort_cell.value " + direction + " NULLS LAST, r.created_at DESC, r.id DESC LIMIT " + query.bind(limit)
	return queryRows(ctx, plan.source.plan.access.tx, func(row scanner) (crossProjectRecordSortCandidate, error) {
		return scanCrossProjectRecordSortCandidate(row, plan.cast, index)
	}, statement, query.args...)
}

func scanCrossProjectRecordSortCandidate(row scanner, cast string, sourceIndex int) (crossProjectRecordSortCandidate, error) {
	candidate := crossProjectRecordSortCandidate{crossProjectRecordCandidate: crossProjectRecordCandidate{sourceIndex: sourceIndex}}
	if err := row.Scan(&candidate.id, &candidate.createdAt, &candidate.value, &candidate.fieldID, &candidate.generation); err != nil {
		return candidate, err
	}
	if candidate.value != nil && cast == "numeric" {
		number, valid := new(big.Rat).SetString(*candidate.value)
		if !valid {
			return candidate, errors.New("invalid cross-project sort number")
		}
		candidate.number = number
	}
	return candidate, nil
}

func (candidate crossProjectRecordSortCandidate) visibleSortRevision(scope, projectID string) (string, error) {
	wire, err := json.Marshal(struct {
		Scope, ProjectID, RecordID, FieldID string
		Generation                          int64
		Value                               *string
	}{scope, projectID, candidate.id, candidate.fieldID, candidate.generation, candidate.value})
	if err != nil {
		return "", err
	}
	hash := sha256.Sum256(wire)
	return hex.EncodeToString(hash[:]), nil
}

func compareCrossProjectSortValues(a, b crossProjectRecordSortCandidate, descending bool) int {
	if a.value == nil {
		if b.value == nil {
			return 0
		}
		return 1
	}
	if b.value == nil {
		return -1
	}
	var order int
	if a.number != nil {
		order = a.number.Cmp(b.number)
	} else {
		order = cmp.Compare(*a.value, *b.value)
	}
	if descending {
		return -order
	}
	return order
}
