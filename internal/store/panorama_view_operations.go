package store

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"strings"
)

type PanoramaViewOperations struct {
	Filter        *RecordQueryFilter `json:"filter,omitempty"`
	SortColumnID  string             `json:"sortColumnId,omitempty"`
	SortDirection string             `json:"sortDirection,omitempty"`
	GroupColumnID string             `json:"groupColumnId,omitempty"`
}

func (operations PanoramaViewOperations) active() bool {
	return operations.Filter != nil || operations.SortColumnID != "" || operations.GroupColumnID != ""
}

func normalizePanoramaOperations(input PanoramaViewOperations) (PanoramaViewOperations, error) {
	filter, err := normalizeRecordQueryFilter(input.Filter)
	if err != nil {
		return PanoramaViewOperations{}, err
	}
	if (input.GroupColumnID != "" && !configIdentifier.MatchString(input.GroupColumnID)) ||
		(input.SortColumnID != "" && !configIdentifier.MatchString(input.SortColumnID)) {
		return PanoramaViewOperations{}, invalidPanoramaOperationColumn()
	}
	direction := input.SortDirection
	if input.SortColumnID != "" && direction == "" {
		direction = "asc"
	}
	if (input.SortColumnID == "" && direction != "") || (direction != "" && direction != "asc" && direction != "desc") {
		return PanoramaViewOperations{}, invalid("invalid_panorama_view_sort", "请选择有效的排序列和排序方向")
	}
	return PanoramaViewOperations{Filter: filter, SortColumnID: input.SortColumnID, SortDirection: direction, GroupColumnID: input.GroupColumnID}, nil
}

func invalidPanoramaOperationColumn() error {
	return invalid("invalid_panorama_view_column", "聚合列不存在或当前不支持筛选、排序和分组")
}

// Only current public fields may drive selection and ordering, regardless of
// whether the reader could see a restricted value in a particular record.
func panoramaOperationKinds(view PanoramaView, sources []panoramaQuerySource) map[string]string {
	active := make(map[[2]string]panoramaQuerySource, len(sources))
	for _, source := range sources {
		active[[2]string{source.source.ProjectID, source.source.TypeID}] = source
	}
	result := make(map[string]string, len(view.Columns))
	for _, column := range view.Columns {
		kind := view.columnKinds[column.ID]
		switch kind {
		case "text", "number", "percentage", "date", "boolean", "select":
		default:
			continue
		}
		mapped := false
		for _, mapping := range column.Mappings {
			source, visible := active[[2]string{mapping.ProjectID, mapping.TypeID}]
			if !visible {
				continue
			}
			if source.operationsDisallowed || !slices.ContainsFunc(source.mappings, func(entry panoramaQueryColumn) bool {
				return entry.id == column.ID && !entry.field.hasReadRestrictions()
			}) {
				mapped = false
				break
			}
			mapped = true
		}
		if mapped {
			result[column.ID] = kind
		}
	}
	return result
}

func panoramaOperationColumnIDs(operations PanoramaViewOperations) []string {
	var ids []string
	if operations.Filter != nil {
		ids = collectRecordFilterFields(*operations.Filter, nil)
	}
	for _, id := range []string{operations.GroupColumnID, operations.SortColumnID} {
		if id != "" && !slices.Contains(ids, id) {
			ids = append(ids, id)
		}
	}
	return ids
}

func panoramaOperationColumns(ids []string, kinds map[string]string) (map[string]panoramaOperationColumn, error) {
	columns := make(map[string]panoramaOperationColumn, len(ids))
	for i, id := range ids {
		kind := kinds[id]
		if kind == "" {
			return nil, invalidPanoramaOperationColumn()
		}
		columns[id] = panoramaOperationColumn{alias: "column_" + strconv.Itoa(i), kind: kind}
	}
	return columns, nil
}

func validPanoramaDefaultOperations(operations PanoramaViewOperations, kinds map[string]string) bool {
	columns, err := panoramaOperationColumns(panoramaOperationColumnIDs(operations), kinds)
	if err == nil && operations.Filter != nil {
		_, err = panoramaOperationFilter(*operations.Filter, columns, func(any) string { return "$1" })
	}
	return err == nil
}

// disableWideUnionParallelism avoids serializing large multi-source UNION ALL
// plans into PostgreSQL dynamic shared memory segments on parallel gather.
func disableWideUnionParallelism(ctx context.Context, tx *sql.Tx, sourceCount int) error {
	if sourceCount <= 1 {
		return nil
	}
	_, err := tx.ExecContext(ctx, `SET LOCAL max_parallel_workers_per_gather = 0`)
	return err
}

func queryPanoramaOperationCandidates(ctx context.Context, tx *sql.Tx, sources []panoramaQuerySource, input RecordQueryInput,
	order recordQueryOrder, operations PanoramaViewOperations, kinds map[string]string, position panoramaViewCursor) ([]panoramaQueryRow, error) {
	ids := panoramaOperationColumnIDs(operations)
	columns, err := panoramaOperationColumns(ids, kinds)
	if err != nil {
		return nil, err
	}
	// The expression and operand validation is required even if no rows match.
	parts, args, err := panoramaCandidateParts(ctx, sources, input, order, operations, ids, columns)
	if err != nil {
		return nil, err
	}
	if len(parts) == 0 {
		return nil, nil
	}
	if err := disableWideUnionParallelism(ctx, tx, len(parts)); err != nil {
		return nil, err
	}
	candidates := "WITH candidates AS NOT MATERIALIZED (" + strings.Join(parts, " UNION ALL ") + ")"
	q := &recordQueryStatement{args: args}
	groupColumn, sortColumn := columns[operations.GroupColumnID], columns[operations.SortColumnID]
	groupKey := panoramaScalarText("group_key", groupColumn.kind)
	sortKey := panoramaScalarText("sort_key", sortColumn.kind)
	predicate := ""
	if position.ID != "" {
		anchor, err := lookupPanoramaOperationAnchor(ctx, tx, candidates, args, position, groupKey, sortKey)
		if err != nil {
			return nil, err
		}
		predicate = "WHERE " + panoramaAfterAnchor(q, order, operations, groupColumn, sortColumn, anchor, position.ProjectID)
	}
	orderBy := panoramaOperationOrder(order, operations)
	limit := q.bind(input.Limit + 1)
	statement := candidates + `, selected AS MATERIALIZED (
		SELECT * FROM candidates ` + predicate + ` ORDER BY ` + orderBy + ` LIMIT ` + limit + `
	)
	SELECT r.id, r.type_id, r.title, r.status, r.revision, r.created_at, r.title_key,
		'{}'::jsonb, '[]'::jsonb,
		COALESCE((SELECT jsonb_agg(assignee.member_id ORDER BY assignee.member_id) FROM record_assignees assignee
			WHERE (assignee.tenant_id, assignee.project_id, assignee.record_id) = (r.tenant_id, r.project_id, r.id)), '[]'::jsonb),
		COALESCE(r.business_line_id, ''), r.source_index, ` + groupKey + `, ` + sortKey + `
	FROM selected r ORDER BY ` + orderBy
	return queryRows(ctx, tx, scanPanoramaOperationRow, statement, q.args...)
}

type panoramaOperationColumn struct {
	alias string
	kind  string
}

func (column panoramaOperationColumn) sqlType() string {
	switch column.kind {
	case "number", "percentage":
		return "numeric"
	case "boolean":
		return "boolean"
	default:
		return "text"
	}
}

func (column panoramaOperationColumn) operand(bind func(any) string, value string) string {
	switch column.sqlType() {
	case "text":
		return bind(value) + `::text COLLATE "C"`
	default:
		return bind(value) + "::text::" + column.sqlType()
	}
}

func panoramaCandidateParts(ctx context.Context, sources []panoramaQuerySource, input RecordQueryInput, order recordQueryOrder,
	operations PanoramaViewOperations, ids []string, columns map[string]panoramaOperationColumn) ([]string, []any, error) {
	parts := make([]string, 0, len(sources))
	var args []any
	titleKey := "''::text"
	if order.title {
		titleKey = order.key
	}
	groupKey, sortKey := "NULL::text", "NULL::text"
	if operations.GroupColumnID != "" {
		groupKey = "mapped." + columns[operations.GroupColumnID].alias
	}
	if operations.SortColumnID != "" {
		sortKey = "mapped." + columns[operations.SortColumnID].alias
	}
	for index, source := range sources {
		relation, params, err := panoramaMappedCandidates(ctx, source, input, operations.Filter, ids, columns, len(args))
		if err != nil {
			return nil, nil, err
		}
		parts = append(parts, `SELECT r.tenant_id, r.project_id, r.id, r.type_id, r.title, r.status, r.revision, r.created_at, r.business_line_id,
			`+titleKey+` AS title_key, `+order.key+` AS base_key, `+strconv.Itoa(index)+` AS source_index,
			`+groupKey+` AS group_key, `+sortKey+` AS sort_key `+relation)
		args = append(args, params...)
	}
	return parts, args, nil
}

func panoramaMappedCandidates(ctx context.Context, source panoramaQuerySource, input RecordQueryInput, filter *RecordQueryFilter,
	ids []string, columns map[string]panoramaOperationColumn, argOffset int,
) (string, []any, error) {
	query := newPanoramaCandidateQuery(source, argOffset)
	if err := source.addRecordCriteria(ctx, query, input); err != nil {
		return "", nil, err
	}
	relation := "FROM records r"
	if len(ids) > 0 {
		relation += " CROSS JOIN LATERAL (" + panoramaMappedRecordColumns(source, ids, columns, query.bind) + ") AS mapped"
	}
	if filter != nil {
		predicate, err := panoramaOperationFilter(*filter, columns, query.bind)
		if err != nil {
			return "", nil, err
		}
		query.predicates = append(query.predicates, predicate)
	}
	return relation + " WHERE " + strings.Join(query.predicates, " AND "), query.args, nil
}

func panoramaMappedRecordColumns(source panoramaQuerySource, ids []string, columns map[string]panoramaOperationColumn,
	bind func(any) string,
) string {
	fields := indexBy(source.mappings, func(mapping panoramaQueryColumn) string { return mapping.id })
	values := make([]string, 0, len(ids))
	for _, id := range ids {
		column, field := columns[id], fields[id].field
		values = append(values, panoramaColumnValue(column, field, bind)+" AS "+column.alias)
	}
	return "SELECT " + strings.Join(values, ", ")
}

func panoramaColumnValue(column panoramaOperationColumn, field Field, bind func(any) string) string {
	if field.ID == "" {
		expression := "NULL::" + column.sqlType()
		if column.sqlType() == "text" {
			expression += ` COLLATE "C"`
		}
		return expression
	}
	fieldID := bind(field.ID) + "::text"
	value := "(r.attributes->>" + fieldID + ")"
	jsonKind := column.sqlType()
	if jsonKind == "text" {
		jsonKind = "string"
		value = "NULLIF(" + value + ", '')"
	} else {
		if jsonKind == "numeric" {
			jsonKind = "number"
		}
		value += "::" + column.sqlType()
	}
	if column.kind == "select" {
		if len(field.Options) == 0 {
			return `NULL::text COLLATE "C"`
		}
		optionMap := make(map[string]string, len(field.Options))
		for _, option := range field.Options {
			optionMap[option.ID] = option.Label
		}
		encoded, err := json.Marshal(optionMap)
		if err != nil {
			return `NULL::text COLLATE "C"`
		}
		value = "(" + bind(string(encoded)) + "::jsonb->>" + value + ")"
	}
	expression := "CASE WHEN jsonb_typeof(r.attributes->" + fieldID + ") = '" + jsonKind + "' THEN " + value + " END"
	if column.sqlType() == "text" {
		expression = "(" + expression + `) COLLATE "C"`
	}
	return expression
}

func panoramaOperationFilter(filter RecordQueryFilter, columns map[string]panoramaOperationColumn, bind func(any) string) (string, error) {
	if filter.All != nil || filter.Any != nil {
		children, join := filter.All, " AND "
		if filter.Any != nil {
			children, join = filter.Any, " OR "
		}
		predicates := make([]string, 0, len(children))
		for _, child := range children {
			predicate, err := panoramaOperationFilter(child, columns, bind)
			if err != nil {
				return "", err
			}
			predicates = append(predicates, predicate)
		}
		return "(" + strings.Join(predicates, join) + ")", nil
	}
	column := columns[filter.FieldID]
	value := "mapped." + column.alias
	switch filter.Operator {
	case "is_empty":
		return value + " IS NULL", nil
	case "is_set":
		return value + " IS NOT NULL", nil
	}
	kind := column.kind
	if kind == "select" {
		if filter.Operator != "eq" && filter.Operator != "ne" {
			return "", invalidRecordFilter("单选聚合列按选项名称比较，支持等于和不等于")
		}
		kind = "text"
	}
	_, operand, err := recordFilterOperand(filter, recordFilterField{kind: kind})
	if err != nil {
		return "", err
	}
	if filter.Operator == "contains" {
		return "strpos(lower(" + value + ` COLLATE "default"), lower(` + bind(operand) + "::text)) > 0", nil
	}
	operator := map[string]string{"eq": "=", "ne": "<>", "lt": "<", "lte": "<=", "gt": ">", "gte": ">="}[filter.Operator]
	if column.sqlType() == "text" && (filter.Operator == "eq" || filter.Operator == "ne") {
		if err := json.Unmarshal(filter.Value, &operand); err != nil {
			return "", invalidRecordFilter("筛选比较值须为文本")
		}
	}
	return value + " " + operator + " (" + column.operand(bind, operand) + ")", nil
}

func panoramaScalarText(key, kind string) string {
	if kind == "number" || kind == "percentage" {
		return "trim_scale(" + key + ")::text"
	}
	return key + "::text"
}

func panoramaOperationOrder(order recordQueryOrder, operations PanoramaViewOperations) string {
	var keys []string
	if operations.GroupColumnID != "" {
		keys = append(keys, "group_key ASC NULLS LAST")
	}
	if operations.SortColumnID != "" {
		direction := "ASC"
		if operations.SortDirection == "desc" {
			direction = "DESC"
		}
		keys = append(keys, "sort_key "+direction+" NULLS LAST")
	}
	keys = append(keys, "base_key "+order.direction,
		`project_id COLLATE "C" `+order.direction, `id `+order.direction)
	return strings.Join(keys, ", ")
}

func panoramaAfterAnchor(query *recordQueryStatement, order recordQueryOrder, operations PanoramaViewOperations,
	groupColumn, sortColumn panoramaOperationColumn, anchor panoramaQueryRow, projectID string) string {
	base := query.bindPositionKey(panoramaAnchorPosition(anchor, order), order)
	project := query.bind(projectID) + `::text COLLATE "C"`
	id := query.bind(anchor.ID) + `::uuid`
	tie := `(project_id COLLATE "C", id) ` + order.comparison + " (" + project + ", " + id + ")"
	predicate := "(base_key " + order.comparison + " " + base + " OR (base_key = " + base + " AND " + tie + "))"
	if operations.SortColumnID != "" {
		comparison := ">"
		if operations.SortDirection == "desc" {
			comparison = "<"
		}
		predicate = panoramaAfterNullable(query.bind, "sort_key", sortColumn, anchor.sortValue, comparison, predicate)
	}
	if operations.GroupColumnID != "" {
		predicate = panoramaAfterNullable(query.bind, "group_key", groupColumn, anchor.groupValue, ">", predicate)
	}
	return predicate
}

func panoramaAnchorPosition(anchor panoramaQueryRow, order recordQueryOrder) recordQueryPosition {
	if order.title {
		return recordQueryPosition{Title: &anchor.titleKey}
	}
	return recordQueryPosition{At: &anchor.CreatedAt}
}

func panoramaAfterNullable(bind func(any) string, key string, column panoramaOperationColumn, value *string, comparison, next string) string {
	if value == nil {
		return "(" + key + " IS NULL AND " + next + ")"
	}
	operand := "(" + column.operand(bind, *value) + ")"
	return "(" + key + " IS NULL OR " + key + " " + comparison + " " + operand + " OR (" + key + " = " + operand + " AND " + next + "))"
}

type panoramaOperationRowScanner struct {
	scanner
	result *panoramaQueryRow
}

func (row panoramaOperationRowScanner) Scan(dest ...any) error {
	return row.scanner.Scan(append(dest, &row.result.source, &row.result.groupValue, &row.result.sortValue)...)
}

func scanPanoramaOperationRow(row scanner) (panoramaQueryRow, error) {
	var result panoramaQueryRow
	record, err := scanRecordQueryRow(panoramaOperationRowScanner{scanner: row, result: &result})
	result.recordQueryRow = record
	return result, err
}

func lookupPanoramaOperationAnchor(ctx context.Context, tx *sql.Tx, candidates string, args []any, cursor panoramaViewCursor,
	groupKey, sortKey string) (panoramaQueryRow, error) {
	query := &recordQueryStatement{args: args}
	project, id := query.bind(cursor.ProjectID), query.bind(cursor.ID)
	var anchor panoramaQueryRow
	err := tx.QueryRowContext(ctx, candidates+" SELECT id, created_at, title_key, "+groupKey+", "+sortKey+
		" FROM candidates WHERE project_id = "+project+" AND id = "+id, query.args...).
		Scan(&anchor.ID, &anchor.CreatedAt, &anchor.titleKey, &anchor.groupValue, &anchor.sortValue)
	if errors.Is(err, sql.ErrNoRows) || err == nil && panoramaAnchorChecksum(anchor) != cursor.Anchor {
		return panoramaQueryRow{}, conflict("stale_query_cursor", "分页位置已变更，请从首屏重新加载")
	}
	return anchor, err
}

func panoramaAnchorChecksum(row panoramaQueryRow) string {
	// Bind only a digest to the cursor. Text keys can be too long for a cursor,
	// and each continued query must reauthorize the anchor before reading them.
	raw, _ := json.Marshal([]any{row.CreatedAt.UTC(), row.titleKey, row.groupValue, row.sortValue})
	return recordQueryChecksum(raw)
}

func encodePanoramaOperationCursor(scope, state string, revision int64, row panoramaQueryRow, projectID string) (string, error) {
	cursor := panoramaViewCursor{
		recordQueryPosition: recordQueryPosition{Version: 2, Scope: scope, ViewRevision: revision, ID: row.ID},
		ProjectID:           projectID, State: state, Anchor: panoramaAnchorChecksum(row),
	}
	raw, err := json.Marshal(cursor)
	return base64.RawURLEncoding.EncodeToString(raw), err
}

func decodePanoramaOperationCursor(raw, scope, state string, revision int64, recordAnchor bool) (panoramaViewCursor, error) {
	cursor, err := readPanoramaViewCursor(raw, scope, state, revision, 2)
	if err != nil || raw == "" {
		return cursor, err
	}
	if (recordAnchor && !ValidWorkItemID(cursor.ID)) || cursor.At != nil || cursor.Title != nil || len(cursor.Anchor) != len(recordQueryChecksum(nil)) {
		return panoramaViewCursor{}, invalid("invalid_cursor", "全景视图分页标识无效或不属于此查询")
	}
	return cursor, nil
}
