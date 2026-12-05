package store

import (
	"encoding/json"
	"slices"
	"strconv"
	"strings"

	"ones.local/backend/internal/authzsql"
)

type CrossSpaceRelatedViewFilter struct {
	All           []CrossSpaceRelatedViewFilter `json:"all,omitempty"`
	Any           []CrossSpaceRelatedViewFilter `json:"any,omitempty"`
	FieldKey      string                        `json:"fieldKey,omitempty"`
	FieldKind     string                        `json:"fieldKind,omitempty"`
	Operator      string                        `json:"operator,omitempty"`
	Value         json.RawMessage               `json:"value,omitempty"`
	AnchorFieldID string                        `json:"anchorFieldId,omitempty"`
}

func normalizeCrossSpaceRelatedViewFilter(filter *CrossSpaceRelatedViewFilter) (*CrossSpaceRelatedViewFilter, error) {
	return normalizeCrossSpaceRelatedViewFilterWithAnchor(filter, false)
}

func normalizeCrossSpaceRelatedViewFilterWithAnchor(filter *CrossSpaceRelatedViewFilter, allowAnchor bool) (*CrossSpaceRelatedViewFilter, error) {
	if filter == nil {
		return nil, nil
	}
	nodes := 0
	normalized, err := normalizeCrossSpaceRelatedFilterNode(*filter, 1, &nodes, allowAnchor)
	if err != nil {
		return nil, err
	}
	return &normalized, nil
}

func normalizeCrossSpaceRelatedFilterNode(node CrossSpaceRelatedViewFilter, depth int, nodes *int, allowAnchor bool) (CrossSpaceRelatedViewFilter, error) {
	(*nodes)++
	if depth > 4 || *nodes > 32 {
		return CrossSpaceRelatedViewFilter{}, invalidRecordFilter("跨空间筛选条件最多 4 层、32 个节点")
	}
	if node.All != nil || node.Any != nil {
		if (node.All != nil && node.Any != nil) || node.FieldKey != "" || node.FieldKind != "" || node.Operator != "" || node.Value != nil || node.AnchorFieldID != "" {
			return CrossSpaceRelatedViewFilter{}, invalidRecordFilter("每个跨空间筛选节点只能是一个条件组或字段条件")
		}
		children, target := node.All, &node.All
		if node.Any != nil {
			children, target = node.Any, &node.Any
		}
		if len(children) == 0 || len(children) > 32-*nodes {
			return CrossSpaceRelatedViewFilter{}, invalidRecordFilter("跨空间筛选条件组不能为空或超出节点数量上限")
		}
		group := make([]CrossSpaceRelatedViewFilter, len(children))
		for i, child := range children {
			var err error
			group[i], err = normalizeCrossSpaceRelatedFilterNode(child, depth+1, nodes, allowAnchor)
			if err != nil {
				return CrossSpaceRelatedViewFilter{}, err
			}
		}
		*target = group
		return node, nil
	}
	if !configIdentifier.MatchString(node.FieldKey) || !supportsRelatedViewField(node.FieldKind) {
		return CrossSpaceRelatedViewFilter{}, invalidRecordFilter("跨空间筛选条件须使用有效字段标识符和摘要字段类型")
	}
	if node.AnchorFieldID != "" {
		if !allowAnchor || !validRelatedViewAnchorOperand(node.AnchorFieldID, node.Operator, node.Value) || !supportsRelatedViewAnchorKind(node.FieldKind) {
			return CrossSpaceRelatedViewFilter{}, invalidRelatedViewAnchorOperand()
		}
		return node, nil
	}
	switch node.Operator {
	case "is_empty", "is_set":
		if node.Value != nil {
			return CrossSpaceRelatedViewFilter{}, invalidRecordFilter("为空和有值条件无需提供比较值")
		}
	case "eq", "ne", "lt", "lte", "gt", "gte", "contains":
		var err error
		node.Value, err = normalizeRecordFilterValue(node.Value)
		if err != nil {
			return CrossSpaceRelatedViewFilter{}, err
		}
	default:
		return CrossSpaceRelatedViewFilter{}, invalidRecordFilter("筛选运算符不受支持")
	}
	if _, _, err := crossSpaceRelatedFilterOperand(node); err != nil {
		return CrossSpaceRelatedViewFilter{}, err
	}
	return node, nil
}

func cloneCrossSpaceRelatedViewFilter(input *CrossSpaceRelatedViewFilter) *CrossSpaceRelatedViewFilter {
	if input == nil {
		return nil
	}
	filter := *input
	filter.Value = slices.Clone(filter.Value)
	filter.All = slices.Clone(filter.All)
	for i := range filter.All {
		filter.All[i] = *cloneCrossSpaceRelatedViewFilter(&filter.All[i])
	}
	filter.Any = slices.Clone(filter.Any)
	for i := range filter.Any {
		filter.Any[i] = *cloneCrossSpaceRelatedViewFilter(&filter.Any[i])
	}
	return &filter
}

func crossSpaceRelatedFilterOperand(filter CrossSpaceRelatedViewFilter) (string, string, error) {
	field := recordFilterField{kind: filter.FieldKind}
	input := RecordQueryFilter{Operator: filter.Operator, Value: filter.Value}
	if (field.kind != "select" && field.kind != "multi_select") || filter.Operator == "is_empty" || filter.Operator == "is_set" {
		return recordFilterOperand(input, field)
	}
	const optionLabelMax = 120
	if field.kind == "select" && (filter.Operator == "eq" || filter.Operator == "ne") {
		var label string
		if json.Unmarshal(filter.Value, &label) == nil && configText(label, optionLabelMax) && strings.TrimSpace(label) == label {
			return "string", string(filter.Value), nil
		}
	}
	if field.kind == "multi_select" {
		switch filter.Operator {
		case "eq", "ne":
			var labels []string
			if json.Unmarshal(filter.Value, &labels) == nil && labels != nil && !slices.ContainsFunc(labels, func(label string) bool {
				return !configText(label, optionLabelMax) || strings.TrimSpace(label) != label
			}) {
				return "array", string(filter.Value), nil
			}
		case "contains":
			var label string
			if json.Unmarshal(filter.Value, &label) == nil && configText(label, optionLabelMax) && strings.TrimSpace(label) == label {
				return "array", label, nil
			}
		}
	}
	return "", "", invalidRecordFilter("跨空间单选须比较选项名称，多选须比较选项名称列表或检查是否包含一个名称")
}

// The caller supplies the peer project grant and record visibility checks. Each
// leaf resolves a current peer field and authorizes it separately before it can
// match, including when only one branch of OR needs to be true.
func crossSpaceRelatedViewFilterPredicate(filter *CrossSpaceRelatedViewFilter, bind func(any) string,
	memberExpression, adminExpression string) (string, error) {
	return crossSpaceRelatedViewFilterPredicateWithFieldKey(filter, bind, memberExpression, adminExpression, nil, nil)
}

func crossSpaceRelatedViewFilterPredicateWithFieldKey(filter *CrossSpaceRelatedViewFilter, bind func(any) string,
	memberExpression, adminExpression string, fieldKeySQL func(string) string,
	choiceOperandSQL func(CrossSpaceRelatedViewFilter, string) string) (string, error) {
	if filter == nil {
		return "", nil
	}
	if filter.All != nil || filter.Any != nil {
		children, operator := filter.All, " AND "
		if filter.Any != nil {
			children, operator = filter.Any, " OR "
		}
		predicates := make([]string, 0, len(children))
		for i := range children {
			predicate, err := crossSpaceRelatedViewFilterPredicateWithFieldKey(&children[i], bind, memberExpression, adminExpression, fieldKeySQL, choiceOperandSQL)
			if err != nil {
				return "", err
			}
			predicates = append(predicates, predicate)
		}
		return "(" + strings.Join(predicates, operator) + ")", nil
	}
	if filter.AnchorFieldID != "" {
		return "FALSE", nil
	}
	jsonKind, operand, err := crossSpaceRelatedFilterOperand(*filter)
	if err != nil {
		return "", err
	}
	var key string
	if fieldKeySQL == nil {
		key = bind(filter.FieldKey) + "::text"
	} else {
		key = fieldKeySQL(filter.FieldKey)
	}
	kind := bind(filter.FieldKind) + "::text"
	const stored = "(r.attributes->portable_field.id)"
	joins, dataCheck, value := "", "", stored
	bindOperand := bind
	if filter.Operator != "is_empty" && filter.Operator != "is_set" {
		joins, dataCheck, value = crossSpaceRelatedChoiceSQL(filter.FieldKind, stored)
		if choiceOperandSQL != nil && (filter.FieldKind == "select" || filter.FieldKind == "multi_select") {
			bindOperand = func(any) string { return choiceOperandSQL(*filter, operand) }
		}
	}
	test := recordFilterValuePredicate(filter.FieldKind, filter.Operator, jsonKind, value,
		"(r.attributes->>portable_field.id)", operand, bindOperand)
	return `EXISTS (SELECT 1 FROM field_defs portable_field` + joins + `
		WHERE (portable_field.tenant_id, portable_field.project_id, portable_field.type_id) = (r.tenant_id, r.project_id, r.type_id)
		AND portable_field.key = ` + key + ` AND portable_field.kind = ` + kind + `
		AND ` + authzsql.FieldReadable(authzsql.Table("r"), authzsql.Table("portable_field"), authzsql.Ref(memberExpression), authzsql.Ref(adminExpression)) + dataCheck + `
		AND (` + test + `))`, nil
}

func crossSpaceRelatedChoiceSQL(kind, stored string) (join, check, value string) {
	switch kind {
	case "select":
		return ` JOIN field_options portable_option ON ` + relatedOptionScope("portable_field") + ` AND portable_option.id = (r.attributes->>portable_field.id)`,
			" AND jsonb_typeof(" + stored + ") = 'string'", "to_jsonb(portable_option.label)"
	case "multi_select":
		return ` CROSS JOIN LATERAL (` + relatedMultiSelectLabelsQuery("portable_field", stored) + `) portable_selection`,
			" AND jsonb_typeof(" + stored + ") = 'array'", "portable_selection.labels"
	default:
		return "", "", stored
	}
}

func relatedOptionScope(field string) string {
	return `(portable_option.tenant_id,portable_option.project_id,portable_option.type_id,portable_option.field_id) = (` +
		field + ".tenant_id," + field + ".project_id," + field + ".type_id," + field + ".id)"
}

func relatedSelectLabelSQL(field, stored string) string {
	return `(SELECT to_jsonb(portable_option.label) FROM field_options portable_option
		WHERE ` + relatedOptionScope(field) + ` AND jsonb_typeof(` + stored + `) = 'string'
		AND portable_option.id = (` + stored + ` #>> '{}'))`
}

func relatedMultiSelectLabelsSQL(field, stored string) string {
	return `CASE WHEN jsonb_typeof(` + stored + `) = 'array' THEN (` + relatedMultiSelectLabelsQuery(field, stored) + `) END`
}

func relatedMultiSelectLabelsQuery(field, stored string) string {
	// Keep the recorded order. An unresolved option is not an empty list or
	// a successful inequality comparison.
	return `SELECT CASE WHEN count(portable_option.id) = count(*) THEN
		COALESCE(jsonb_agg(portable_option.label ORDER BY selected.ordinality), '[]'::jsonb) END AS labels
		FROM jsonb_array_elements(CASE WHEN jsonb_typeof(` + stored + `) = 'array' THEN ` + stored + ` ELSE '[]'::jsonb END)
			WITH ORDINALITY selected(value,ordinality)
		LEFT JOIN field_options portable_option ON ` + relatedOptionScope(field) + `
			AND jsonb_typeof(selected.value) = 'string' AND portable_option.id = (selected.value #>> '{}')`
}

func crossSpaceRelatedViewFilterClause(filter *CrossSpaceRelatedViewFilter, member string, args *[]any) (string, error) {
	predicate, err := crossSpaceRelatedViewFilterPredicate(filter, func(value any) string {
		*args = append(*args, value)
		return "$" + strconv.Itoa(len(*args))
	}, member, "project.admin")
	if err != nil || predicate == "" {
		return "", err
	}
	return " AND " + predicate, nil
}

func crossSpaceRelatedViewReadScope(source ProjectDetailRelatedViewSource, member string, bind func(any) string) (string, error) {
	filter, err := crossSpaceRelatedViewFilterPredicate(source.CrossSpaceFilter, bind, member, "project.admin")
	if err != nil {
		return "", err
	}
	clause := relatedViewSourceWorkflowSQL(source.WorkflowIDs, "r", bind)
	if filter != "" {
		clause += " AND " + filter
	}
	return clause, nil
}

func crossSpaceRelatedViewReadClause(source ProjectDetailRelatedViewSource, member string, args *[]any) (string, error) {
	return crossSpaceRelatedViewReadScope(source, member, func(value any) string {
		*args = append(*args, value)
		return "$" + strconv.Itoa(len(*args))
	})
}
