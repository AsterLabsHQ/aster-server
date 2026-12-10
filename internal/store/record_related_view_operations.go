package store

import (
	"slices"
	"strconv"
	"strings"

	"ones.local/backend/internal/definitionkit/configengine"
	"ones.local/backend/internal/viewskit"
	"ones.local/backend/internal/workitemkit"
)

type (
	RecordRelatedViewQuery      = workitemkit.RecordRelatedViewQuery
	RecordRelatedViewColumn     = workitemkit.RecordRelatedViewColumn
	RecordRelatedViewOperations = viewskit.RecordRelatedViewOperations
)

func relatedViewColumnDescriptor(column ProjectRelatedViewColumn, position int) RecordRelatedViewColumn {
	if column.Kind == "field" {
		return RecordRelatedViewColumn{ID: column.ID, Kind: column.Kind, Name: column.Name, Position: position, FieldKind: column.FieldKind}
	}
	name := map[string]string{"title": "工作项名称", "status": "状态", "type": "工作项类型", "project": "所属项目"}[column.Kind]
	return RecordRelatedViewColumn{ID: column.Kind, Kind: column.Kind, Name: name, Position: position}
}

func configuredRelatedViewColumns(definitions []ProjectRelatedViewColumn) []RecordRelatedViewColumn {
	columns := make([]RecordRelatedViewColumn, len(definitions))
	for i, column := range definitions {
		columns[i] = relatedViewColumnDescriptor(column, i)
	}
	return columns
}

func normalizeRecordRelatedViewOperations(input RecordRelatedViewQuery) (RecordRelatedViewOperations, error) {
	filter, err := configengine.NormalizeRecordQueryFilter(input.Filter)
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

type relatedViewOperationColumn struct {
	id, alias, kind string
	mapped          bool
}

func (column relatedViewOperationColumn) raw() string      { return column.alias + "_raw" }
func (column relatedViewOperationColumn) value() string    { return column.alias + "_value" }
func (column relatedViewOperationColumn) readable() string { return column.alias + "_readable" }

func recordRelatedViewOperationsColumns(operations RecordRelatedViewOperations, available []RecordRelatedViewColumn) ([]relatedViewOperationColumn, error) {
	var ids []string
	if operations.Filter != nil {
		ids = configengine.CollectRecordFilterFields(*operations.Filter, nil)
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
	test := configengine.RecordFilterValuePredicate(column.kind, filter.Operator, kind, value, "("+value+" #>> '{}')", operand, bind)
	return "(" + column.readable() + " AND (" + test + "))", nil
}
