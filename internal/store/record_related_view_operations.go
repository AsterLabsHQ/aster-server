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

type RecordRelatedViewQuery struct {
	RecordPageQuery
	ParentID         string             `json:"parentId,omitempty"`
	ParentLevel      int                `json:"parentLevel,omitempty"`
	ExpandDepth      int                `json:"expandDepth,omitempty"`
	Search           string             `json:"search,omitempty"`
	Filter           *RecordQueryFilter `json:"filter,omitempty"`
	SortColumnID     string             `json:"sortColumnId,omitempty"`
	SortDirection    string             `json:"sortDirection,omitempty"`
	GroupColumnID    string             `json:"groupColumnId,omitempty"`
	SkipViewDefaults bool               `json:"skipViewDefaults,omitempty"`
}

func (input RecordRelatedViewQuery) treeQuery() RecordTreeQuery {
	return RecordTreeQuery{Limit: input.Limit, Cursor: input.Cursor, ParentID: input.ParentID,
		ParentLevel: input.ParentLevel, ExpandDepth: input.ExpandDepth, Search: input.Search}
}

type RecordRelatedViewOperations struct {
	Filter        *RecordQueryFilter `json:"filter,omitempty"`
	SortColumnID  string             `json:"sortColumnId,omitempty"`
	SortDirection string             `json:"sortDirection,omitempty"`
	GroupColumnID string             `json:"groupColumnId,omitempty"`
}

func normalizeRecordRelatedViewOperations(input RecordRelatedViewQuery) (RecordRelatedViewOperations, error) {
	filter, err := normalizeRecordQueryFilter(input.Filter)
	if err != nil {
		return RecordRelatedViewOperations{}, err
	}
	if (input.GroupColumnID != "" && !configIdentifier.MatchString(input.GroupColumnID)) ||
		(input.SortColumnID != "" && !configIdentifier.MatchString(input.SortColumnID)) {
		return RecordRelatedViewOperations{}, invalidRelatedViewOperationColumn()
	}
	direction := input.SortDirection
	if input.SortColumnID != "" && direction == "" {
		direction = "asc"
	}
	if (input.SortColumnID == "" && direction != "") || (direction != "" && direction != "asc" && direction != "desc") {
		return RecordRelatedViewOperations{}, invalid("invalid_related_view_sort", "请选择有效的关联视图排序方向")
	}
	return RecordRelatedViewOperations{Filter: filter, SortColumnID: input.SortColumnID, SortDirection: direction, GroupColumnID: input.GroupColumnID}, nil
}

func invalidRelatedViewOperationColumn() error {
	return invalid("invalid_related_view_column", "关联视图中没有可用于当前操作的列")
}

func (operations RecordRelatedViewOperations) active() bool {
	return operations.Filter != nil || operations.SortColumnID != "" || operations.GroupColumnID != ""
}

func (operations RecordRelatedViewOperations) scope(base string) string {
	raw, _ := json.Marshal(operations)
	return recordQueryChecksum(append(append([]byte(base), 0), raw...))
}

type relatedViewOperationColumn struct {
	id, alias, kind string
	mapped          bool
}

func (column relatedViewOperationColumn) raw() string      { return column.alias + "_raw" }
func (column relatedViewOperationColumn) value() string    { return column.alias + "_value" }
func (column relatedViewOperationColumn) readable() string { return column.alias + "_readable" }

func (operations RecordRelatedViewOperations) columns(available []RecordRelatedViewColumn) ([]relatedViewOperationColumn, error) {
	var ids []string
	if operations.Filter != nil {
		ids = collectRecordFilterFields(*operations.Filter, nil)
	}
	for _, id := range []string{operations.SortColumnID, operations.GroupColumnID} {
		if id != "" && !slices.Contains(ids, id) {
			ids = append(ids, id)
		}
	}
	columns := make([]relatedViewOperationColumn, 0, len(ids))
	for i, id := range ids {
		index := slices.IndexFunc(available, func(column RecordRelatedViewColumn) bool { return column.ID == id })
		if index < 0 {
			return nil, invalidRelatedViewOperationColumn()
		}
		definition := available[index]
		kind := definition.FieldKind
		if definition.Kind != "field" {
			kind = "text"
		}
		columns = append(columns, relatedViewOperationColumn{id: id, alias: "mapped_" + strconv.Itoa(i), kind: kind, mapped: definition.Kind == "field"})
	}
	return columns, nil
}

func relatedViewMappedFilter(filter RecordQueryFilter, columns map[string]relatedViewOperationColumn, bind func(any) string) (string, error) {
	if filter.All != nil || filter.Any != nil {
		children, join := filter.All, " AND "
		if filter.Any != nil {
			children, join = filter.Any, " OR "
		}
		predicates := make([]string, 0, len(children))
		for _, child := range children {
			predicate, err := relatedViewMappedFilter(child, columns, bind)
			if err != nil {
				return "", err
			}
			predicates = append(predicates, predicate)
		}
		return "(" + strings.Join(predicates, join) + ")", nil
	}
	column := columns[filter.FieldID]
	kind, operand, err := crossSpaceRelatedFilterOperand(CrossSpaceRelatedViewFilter{FieldKind: column.kind, Operator: filter.Operator, Value: filter.Value})
	if err != nil {
		return "", err
	}
	value := column.value()
	if filter.Operator == "is_empty" || filter.Operator == "is_set" {
		value = column.raw()
	}
	test := recordFilterValuePredicate(column.kind, filter.Operator, kind, value, "("+value+" #>> '{}')", operand, bind)
	return "(" + column.readable() + " AND (" + test + "))", nil
}

func (column relatedViewOperationColumn) orderKey() string {
	if column.id == "" {
		return "NULL::text"
	}
	value := column.value()
	text := "(" + value + " #>> '{}')"
	switch column.kind {
	case "number", "percentage":
		return "CASE WHEN jsonb_typeof(" + value + ") = 'number' THEN " + text + "::numeric END"
	case "boolean":
		return "CASE WHEN jsonb_typeof(" + value + ") = 'boolean' THEN " + text + "::boolean END"
	case "multi_select", "tags":
		return `(CASE WHEN jsonb_typeof(` + value + `) = 'array' AND ` + value + ` <> '[]'::jsonb THEN ` + value + `::text END) COLLATE "C"`
	case "date_range":
		return `(CASE WHEN jsonb_typeof(` + value + `) = 'object' THEN (` + value + `->>'startDate') || '/' || (` + value + `->>'endDate') END) COLLATE "C"`
	default:
		return `(CASE WHEN jsonb_typeof(` + value + `) = 'string' THEN NULLIF(` + text + `, '') END) COLLATE "C"`
	}
}

func (column relatedViewOperationColumn) groupLabel() string {
	if column.id == "" {
		return "''::text"
	}
	value := column.value()
	switch column.kind {
	case "multi_select", "tags":
		return `COALESCE((SELECT string_agg(value, '、' ORDER BY ordinality)
			FROM jsonb_array_elements_text(CASE WHEN jsonb_typeof(` + value + `) = 'array' THEN ` + value +
			` ELSE '[]'::jsonb END) WITH ORDINALITY), '')`
	case "date_range":
		return `COALESCE((` + value + `->>'startDate') || ' – ' || (` + value + `->>'endDate'), '')`
	default:
		return "COALESCE(" + panoramaScalarText(column.orderKey(), column.kind) + ", '')"
	}
}

type relatedViewOperationCursor struct {
	Version int    `json:"v"`
	Scope   string `json:"scope"`
	Graph   string `json:"revision"`
	Digest  string `json:"anchor"`
	detailRelatedRecordKey
}

func decodeRelatedViewOperationCursor(value, scope, graph string) (relatedViewOperationCursor, error) {
	if value == "" {
		return relatedViewOperationCursor{}, nil
	}
	invalidCursor := invalid("invalid_cursor", "关联视图分页标识无效或不属于此查询")
	if len(value) > 2048 {
		return relatedViewOperationCursor{}, invalidCursor
	}
	raw, err := base64.RawURLEncoding.Strict().DecodeString(value)
	if err != nil {
		return relatedViewOperationCursor{}, invalidCursor
	}
	var cursor relatedViewOperationCursor
	if err := json.Unmarshal(raw, &cursor); err != nil || cursor.Version != 2 || cursor.Scope != scope ||
		len(cursor.Digest) != len(recordQueryChecksum(nil)) || !configIdentifier.MatchString(cursor.ProjectID) || !ValidWorkItemID(cursor.RecordID) {
		return relatedViewOperationCursor{}, invalidCursor
	}
	if cursor.Graph != graph {
		return relatedViewOperationCursor{}, conflict("stale_query_cursor", "关联视图的配置、关系或项目授权已更改，请重新加载")
	}
	return cursor, nil
}

func relatedViewOperationDigest(row detailRelatedRow) string {
	raw, _ := json.Marshal([]any{row.at.UTC(), row.groupKey, row.sortKey})
	return recordQueryChecksum(raw)
}

func queryRecordRelatedViewOperations(ctx context.Context, query relatedViewSQL, candidates string, definitions []ProjectRelatedViewColumn,
	available []RecordRelatedViewColumn, operations RecordRelatedViewOperations, position relatedViewOperationCursor, limit int) ([]detailRelatedRow, error) {
	columns, err := operations.columns(available)
	if err != nil {
		if position.RecordID != "" {
			return nil, conflict("stale_query_cursor", "关联视图的可查询列已更改，请重新加载")
		}
		return nil, err
	}
	statement := query.mappedCandidates(candidates, columns, definitions)
	byID := indexBy(columns, func(column relatedViewOperationColumn) string { return column.id })
	var where string
	if operations.Filter != nil {
		filter, err := relatedViewMappedFilter(*operations.Filter, byID, query.bind)
		if err != nil {
			return nil, err
		}
		where = " WHERE " + filter
	}
	group, sort := byID[operations.GroupColumnID], byID[operations.SortColumnID]
	statement += ", filtered_rows AS (SELECT project_id,id,created_at,source_ids," + group.orderKey() + " AS group_key," +
		group.groupLabel() + " AS group_label," + sort.orderKey() + " AS sort_key FROM mapped_values" + where + ")"
	selectKeys := "SELECT project_id,id,created_at,to_jsonb(source_ids)," + panoramaScalarText("group_key", group.kind) + "," +
		"group_label," + panoramaScalarText("sort_key", sort.kind) + " FROM filtered_rows"
	after := ""
	if position.RecordID != "" {
		lookup := relatedViewSQL{args: slices.Clone(query.args)}
		keys := " WHERE project_id = " + lookup.bind(position.ProjectID) + " AND id = " + lookup.bind(position.RecordID)
		row, err := scanRelatedViewOperationRow(query.anchor.access.tx.QueryRowContext(ctx, statement+" "+selectKeys+keys, lookup.args...))
		if errors.Is(err, sql.ErrNoRows) || err == nil && relatedViewOperationDigest(row) != position.Digest {
			return nil, conflict("stale_query_cursor", "关联视图分页位置已更改，请重新加载")
		}
		if err != nil {
			return nil, err
		}
		after = " WHERE " + relatedViewOperationAfter(query.bind, row, group, sort, operations.SortDirection)
	}
	order := make([]string, 0, 5)
	if group.id != "" {
		order = append(order, "filtered_rows.group_key ASC NULLS LAST")
	}
	if sort.id != "" {
		order = append(order, "filtered_rows.sort_key "+strings.ToUpper(operations.SortDirection)+" NULLS LAST")
	}
	order = append(order, `created_at DESC`, `project_id COLLATE "C" DESC`, "id DESC")
	limitParam := query.bind(limit)
	return queryRows(ctx, query.anchor.access.tx, scanRelatedViewOperationRow,
		statement+" "+selectKeys+after+" ORDER BY "+strings.Join(order, ",")+" LIMIT "+limitParam, query.args...)
}

func relatedViewOperationAfter(bind func(any) string, row detailRelatedRow, group, sort relatedViewOperationColumn, direction string) string {
	predicate := `(created_at,project_id COLLATE "C",id) < (` + bind(row.at) + "::timestamptz," +
		bind(row.ProjectID) + `::text COLLATE "C",` + bind(row.RecordID) + "::uuid)"
	if sort.id != "" {
		comparison := ">"
		if direction == "desc" {
			comparison = "<"
		}
		predicate = panoramaAfterNullable(bind, "sort_key", panoramaOperationColumn{kind: sort.kind}, row.sortKey, comparison, predicate)
	}
	if group.id != "" {
		predicate = panoramaAfterNullable(bind, "group_key", panoramaOperationColumn{kind: group.kind}, row.groupKey, ">", predicate)
	}
	return predicate
}

func scanRelatedViewOperationRow(row scanner) (detailRelatedRow, error) {
	var result detailRelatedRow
	var sources []byte
	if err := row.Scan(&result.ProjectID, &result.RecordID, &result.at, &sources, &result.groupKey, &result.groupLabel, &result.sortKey); err != nil {
		return detailRelatedRow{}, err
	}
	return result, json.Unmarshal(sources, &result.sourceIDs)
}
