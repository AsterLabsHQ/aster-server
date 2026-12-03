package store

import (
	"bytes"
	"context"
	"encoding/json"
	"maps"
	"slices"
	"strings"
)

const (
	maxFormulaQueryCandidates = 2000
	maxFormulaQueryBytes      = 16 << 20
	formulaQueryBatchSize     = 50
)

// Formula queries use an ordered membership set as the pagination key. Its
// digest and a work item ID fit the existing opaque cursor without storing a
// calculated value or selecting a position based on an unavailable value.
var formulaRecordCursorOrder = recordQueryOrder{title: true}

type recordFormulaQueryPlan struct {
	filter *RecordQueryFilter
	sort   *RecordFormulaSort
	fields map[string]recordFilterField
	ids    []string
	typeID string
}

func (query *recordQueryStatement) addFieldCriteria(ctx context.Context, access recordAccess, filter *RecordQueryFilter,
	sort *RecordFormulaSort, typeIDs []string) error {
	if filter == nil && sort == nil {
		return nil
	}
	var ids []string
	if filter != nil {
		ids = collectRecordFilterFields(*filter, nil)
	}
	if sort != nil {
		if len(typeIDs) != 1 {
			return invalid("record_formula_sort_requires_type", "按公式排序时必须选择一个工作项类型")
		}
		if !slices.Contains(ids, sort.FieldID) {
			ids = append(ids, sort.FieldID)
		}
	}
	fields, err := loadRecordFilterFields(ctx, access, typeIDs, ids)
	if err != nil {
		return err
	}
	if sort != nil && !fields[sort.FieldID].formula {
		return invalid("invalid_record_formula_sort", "排序字段须为当前工作项类型的公式字段")
	}
	mode := recordFilterNative
	ids = slices.DeleteFunc(ids, func(id string) bool { return !fields[id].formula })
	if len(ids) != 0 {
		query.formulaPlan = &recordFormulaQueryPlan{filter: filter, sort: sort, fields: fields, ids: ids, typeID: typeIDs[0]}
		mode = recordFilterCandidate
	}
	predicate, err := recordQueryFilterPredicate(filter, fields, query, mode)
	if predicate != "" {
		query.predicates = append(query.predicates, predicate)
	}
	return err
}

func formulaQueryLimit() error {
	return invalid("formula_query_limit", "公式查询范围过大，请先缩小工作项范围后重试")
}

func (query *recordQueryStatement) formulaRecordIDs(ctx context.Context, access recordAccess, order recordQueryOrder) ([]string, error) {
	plan := query.formulaPlan
	ids, err := queryRows(ctx, access.tx, scanFormulaQueryID, `SELECT r.id FROM records r WHERE `+
		strings.Join(query.predicates, " AND ")+` ORDER BY r.id LIMIT `+query.bind(maxFormulaQueryCandidates+1), query.args...)
	if err != nil || len(ids) == 0 {
		return ids, err
	}
	if len(ids) > maxFormulaQueryCandidates {
		return nil, formulaQueryLimit()
	}
	operands, err := plan.formulaOperands(ctx, access, ids)
	if err != nil {
		return nil, err
	}
	ranked := newRecordQueryStatement(access)
	data := ranked.bind(operands) + "::jsonb"
	filter, err := recordQueryFilterPredicate(plan.filter, plan.fields, ranked, recordFilterComputed)
	if err != nil {
		return nil, err
	}
	if filter != "" {
		ranked.predicates = append(ranked.predicates, filter)
	}
	orderBy := order.key + " " + order.direction + ", r.id " + order.direction
	if sort := plan.sort; sort != nil {
		key := "(computed.values->>" + ranked.bind(sort.FieldID) + "::text)"
		switch plan.fields[sort.FieldID].kind {
		case "number":
			key += "::numeric"
		case "boolean":
			key += "::boolean"
		default:
			key += ` COLLATE "C"`
		}
		direction := "ASC"
		if sort.Direction == "desc" {
			direction = "DESC"
		}
		orderBy = key + " " + direction + " NULLS LAST, r.id ASC"
	}
	return queryRows(ctx, access.tx, scanFormulaQueryID, `SELECT r.id FROM records r
		JOIN jsonb_to_recordset(`+data+`) AS computed(id uuid, "values" jsonb) ON r.id = computed.id
		WHERE `+strings.Join(ranked.predicates, " AND ")+` ORDER BY `+orderBy, ranked.args...)
}

func scanFormulaQueryID(row scanner) (string, error) {
	var id string
	err := row.Scan(&id)
	return id, err
}

func (plan *recordFormulaQueryPlan) formulaOperands(ctx context.Context, access recordAccess, ids []string) (string, error) {
	catalog, err := access.formulaFields(ctx)
	if err != nil {
		return "", err
	}
	dependencies := make(map[string]bool)
	for _, field := range requestedFormulaFields(catalog[plan.typeID], &plan.ids) {
		if field.Formula != nil {
			walkFormulaFields(field.Formula.Expression, func(id string) bool { dependencies[id] = true; return true })
		}
	}
	dependencyIDs := slices.Sorted(maps.Keys(dependencies))
	var encoded bytes.Buffer
	encoded.WriteByte('[')
	for batch := range slices.Chunk(ids, formulaQueryBatchSize) {
		projection := newRecordQueryStatement(access)
		projection.formulaProjectionDependencies = &dependencyIDs
		projection.predicates = append(projection.predicates, "r.id = ANY("+projection.bind(batch)+"::uuid[])")
		fields, err := projection.prepareFormulaProjection(ctx, access, &plan.ids)
		if err != nil {
			return "", err
		}
		input := RecordQueryInput{FieldIDs: &plan.ids, Limit: len(batch)}
		statement := projection.statement(input, SavedView{}, recordQueryOrderFor(recordQueryCreatedDesc, SavedView{}), recordQueryPosition{})
		rows, err := queryRows(ctx, access.tx, scanRecordQueryRow, statement, projection.args...)
		if err != nil {
			return "", err
		}
		if err := access.projectRecordQueryFormulaOperands(ctx, rows, fields, &plan.ids); err != nil {
			return "", err
		}
		for _, row := range rows {
			entry, err := json.Marshal(struct {
				ID     string                     `json:"id"`
				Values map[string]json.RawMessage `json:"values"`
			}{row.ID, row.Values})
			if err != nil {
				return "", err
			}
			if encoded.Len()+len(entry)+2 > maxFormulaQueryBytes {
				return "", formulaQueryLimit()
			}
			if encoded.Len() > 1 {
				encoded.WriteByte(',')
			}
			encoded.Write(entry)
		}
	}
	encoded.WriteByte(']')
	return encoded.String(), nil
}

func (query *recordQueryStatement) formulaQueryPage(ctx context.Context, access recordAccess, input RecordQueryInput, view SavedView,
	viewRevision ProjectViewReadRevision, order recordQueryOrder, scope string, configRevision int64, canEdit bool) (RecordQueryPage, error) {
	position, err := decodeRecordQueryCursor(input.Cursor, scope, configRevision, viewRevision, query.businessLineDirectoryRevision, formulaRecordCursorOrder)
	if err != nil {
		return RecordQueryPage{}, err
	}
	ids, err := query.formulaRecordIDs(ctx, access, order)
	if err != nil {
		return RecordQueryPage{}, err
	}
	// IDs are validated and cannot contain newlines.
	snapshot := recordQueryChecksum([]byte(strings.Join(ids, "\n")))
	if position.Title != nil {
		index := slices.Index(ids, position.ID)
		if *position.Title != snapshot || index < 0 {
			return RecordQueryPage{}, conflict("stale_query_cursor", "公式筛选或排序结果已更新，从查询首屏重新加载")
		}
		ids = ids[index+1:]
	}
	rows, err := readFormulaQueryRows(ctx, access, ids[:min(len(ids), input.Limit)], recordQueryFields(input, view), true)
	if err != nil {
		return RecordQueryPage{}, err
	}
	page := RecordQueryPage{Items: make([]RecordQueryItem, 0, len(rows)), ConfigRevision: configRevision, ViewRevision: viewRevision}
	if len(ids) > input.Limit {
		last := rows[len(rows)-1]
		last.titleKey = snapshot
		page.NextCursor, err = encodeRecordQueryCursor(scope, configRevision, viewRevision, query.businessLineDirectoryRevision, formulaRecordCursorOrder, last)
		if err != nil {
			return RecordQueryPage{}, err
		}
	}
	for _, row := range rows {
		row.CanEdit = canEdit
		page.Items = append(page.Items, row.RecordQueryItem)
	}
	return page, nil
}

func readFormulaQueryRows(ctx context.Context, access recordAccess, ids []string, requested *[]string, includeProjectMetadata bool) ([]recordQueryRow, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	query := newRecordQueryStatement(access)
	query.includeProjectMetadata = includeProjectMetadata
	query.predicates = append(query.predicates, "r.id = ANY("+query.bind(ids)+"::uuid[])")
	formulas, err := query.prepareFormulaProjection(ctx, access, requested)
	if err != nil {
		return nil, err
	}
	input := RecordQueryInput{FieldIDs: requested, Limit: len(ids)}
	statement := query.statement(input, SavedView{}, recordQueryOrderFor(recordQueryCreatedDesc, SavedView{}), recordQueryPosition{})
	rows, err := queryRows(ctx, access.tx, func(row scanner) (recordQueryRow, error) {
		return scanRecordQueryProjection(row, includeProjectMetadata)
	}, statement, query.args...)
	if err != nil {
		return nil, err
	}
	if err := access.projectRecordQueryFormulas(ctx, rows, formulas, requested, !includeProjectMetadata); err != nil {
		return nil, err
	}
	byID := indexBy(rows, func(row recordQueryRow) string { return row.ID })
	for i, id := range ids {
		row, ok := byID[id]
		if !ok {
			return nil, invisibleRecord()
		}
		rows[i] = row
	}
	return rows, nil
}
