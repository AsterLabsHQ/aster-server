package workitem

import (
	"strings"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configengine"
)

// recordFilterPredicate is the reference SQL renderer for filter binding tests.
// The production query uses the compiled nodes and its static SQL evaluator.
func recordFilterPredicate(filter configengine.RecordQueryFilter, fields map[string]configengine.RecordFilterField, bind func(any) string, readableSQL string,
	mode configengine.RecordFormulaQueryPredicateMode,
) (string, error) {
	if filter.All != nil || filter.Any != nil {
		children, operator := filter.All, " AND "
		if filter.Any != nil {
			children, operator = filter.Any, " OR "
		}
		predicates := make([]string, 0, len(children))
		for _, child := range children {
			predicate, err := recordFilterPredicate(child, fields, bind, readableSQL, mode)
			if err != nil {
				return "", err
			}
			predicates = append(predicates, predicate)
		}
		return "(" + strings.Join(predicates, operator) + ")", nil
	}
	field, ok := fields[filter.FieldID]
	if !ok {
		return "", invalidRecordFilter("字段不属于当前工作项类型")
	}
	if filter.AnchorFieldID != "" {
		return "FALSE", nil
	}
	if field.Formula && mode == configengine.RecordFilterNative {
		return "", invalidRecordFilter("此筛选范围不支持公式字段")
	}
	jsonKind, value, err := configengine.RecordFilterOperand(filter, field)
	if err != nil {
		return "", err
	}
	if field.Formula && mode == configengine.RecordFilterCandidate {
		return "true", nil
	}
	fieldParam := bind(filter.FieldID) + "::text"
	data := "r.attributes"
	if field.Formula {
		data = "computed.values"
	}
	raw := "(" + data + "->" + fieldParam + ")"
	text := "(" + data + "->>" + fieldParam + ")"
	test := recordFilterValuePredicate(field.Kind, filter.Operator, jsonKind, raw, text, value, bind)
	if field.Formula {
		return `((computed.values ? ` + fieldParam + `) AND (` + test + `))`, nil
	}
	return `(EXISTS (SELECT 1 FROM field_defs filter_field
		WHERE (filter_field.tenant_id, filter_field.project_id, filter_field.type_id, filter_field.id)
			= (r.tenant_id, r.project_id, r.type_id, ` + fieldParam + `)
		AND (` + readableSQL + `))
		AND (` + test + `))`, nil
}

func recordFilterValuePredicate(fieldKind, operator, jsonKind, raw, text, value string, bind func(any) string) string {
	typed := "jsonb_typeof(" + raw + ") = '" + jsonKind + "'"
	set := typed
	empty := ""
	if fieldKind == "text" || fieldKind == "rich_text" {
		empty = `'""'::jsonb`
	} else if jsonKind == "array" {
		empty = `'[]'::jsonb`
	}
	if empty != "" {
		set += " AND " + raw + " <> " + empty
	}
	var test string
	switch operator {
	case "is_empty":
		test = raw + " IS NULL OR " + raw + " = 'null'::jsonb"
		if empty != "" {
			test += " OR " + raw + " = " + empty
		}
	case "is_set":
		test = set
	case "eq":
		test = typed + " AND " + raw + " = " + bind(value) + "::jsonb"
	case "ne":
		test = set + " AND " + raw + " <> " + bind(value) + "::jsonb"
	case "contains":
		if jsonKind == "array" {
			test = typed + " AND " + raw + " ? " + bind(value) + "::text"
		} else {
			test = typed + " AND strpos(lower(" + text + "), lower(" + bind(value) + "::text)) > 0"
		}
	default:
		comparison := map[string]string{"lt": "<", "lte": "<=", "gt": ">", "gte": ">="}[operator]
		if fieldKind == "date" {
			test = typed + " AND " + text + ` COLLATE "C" ` + comparison + ` (` + bind(value) + `::text COLLATE "C")`
		} else {
			test = typed + " AND " + raw + " " + comparison + " " + bind(value) + "::jsonb"
		}
	}
	return test
}
