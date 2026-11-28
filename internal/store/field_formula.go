package store

import (
	"encoding/json"
	"math/big"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const (
	formulaFieldKind     = "formula"
	maxFormulaDepth      = 12
	maxFormulaNodes      = 64
	maxFormulaDecimals   = 24
	maxFormulaNumberBits = 4096
	maxFormulaTextBytes  = 32768
)

type FormulaDefinition struct {
	ResultKind string            `json:"resultKind"`
	Expression FormulaExpression `json:"expression"`
}

type FormulaExpression struct {
	Op             string              `json:"op"`
	FieldID        string              `json:"fieldId,omitempty"`
	RollupID       string              `json:"rollupId,omitempty"`
	StatusCategory string              `json:"statusCategory,omitempty"`
	Kind           string              `json:"kind,omitempty"`
	Value          json.RawMessage     `json:"value,omitempty"`
	Args           []FormulaExpression `json:"args,omitempty"`
}

type formulaRollupRef struct {
	ID             string
	StatusCategory string
}

func cloneFieldFormula(definition *FormulaDefinition, rewriteField func(string) string) *FormulaDefinition {
	return cloneFieldFormulaWithReferences(definition, rewriteField, nil)
}

func cloneFieldFormulaWithReferences(definition *FormulaDefinition, rewriteField, rewriteRollup func(string) string) *FormulaDefinition {
	if definition == nil {
		return nil
	}
	var clone func(FormulaExpression) FormulaExpression
	clone = func(node FormulaExpression) FormulaExpression {
		if node.FieldID != "" && rewriteField != nil {
			node.FieldID = rewriteField(node.FieldID)
		}
		if node.RollupID != "" && rewriteRollup != nil {
			node.RollupID = rewriteRollup(node.RollupID)
		}
		node.Value = append(json.RawMessage(nil), node.Value...)
		if len(node.Args) != 0 {
			args := make([]FormulaExpression, len(node.Args))
			for i, child := range node.Args {
				args[i] = clone(child)
			}
			node.Args = args
		}
		return node
	}
	return &FormulaDefinition{ResultKind: definition.ResultKind, Expression: clone(definition.Expression)}
}

func invalidFormula(message string) error { return invalid("invalid_formula", message) }

func readOnlyFormula() error {
	return invalid("formula_field_read_only", "公式字段由系统计算，不能写入、设为必填或设置默认值和写权限")
}

func normalizeFieldFormula(field Field) error {
	if field.Kind != formulaFieldKind {
		if field.Formula != nil {
			return invalidFormula("只有公式字段可以配置公式")
		}
		return nil
	}
	if field.Required || field.hasWriteRestrictions() {
		return readOnlyFormula()
	}
	if field.Formula == nil || !isFormulaResultKind(field.Formula.ResultKind) {
		return invalidFormula("公式字段需要表达式和有效的结果类型")
	}
	nodes := 0
	return validateFormulaExpression(field.Formula.Expression, 1, &nodes)
}

func isFormulaResultKind(kind string) bool {
	return kind == "number" || kind == "date" || kind == "text" || kind == "boolean"
}

func validateFormulaExpression(node FormulaExpression, depth int, nodes *int) error {
	(*nodes)++
	if depth > maxFormulaDepth || *nodes > maxFormulaNodes {
		return invalidFormula("公式最多包含 64 个节点及 12 层嵌套")
	}
	if node.Op != "rollup" && (node.RollupID != "" || node.StatusCategory != "") {
		return invalidFormula("汇总标识和状态分类只能用于汇总引用")
	}
	switch node.Op {
	case "field":
		if configIdentifier.MatchString(node.FieldID) && node.Kind == "" && node.Value == nil && len(node.Args) == 0 {
			return nil
		}
	case "rollup":
		if configIdentifier.MatchString(node.RollupID) && node.FieldID == "" && node.Kind == "" && node.Value == nil && len(node.Args) == 0 {
			switch node.StatusCategory {
			case "", "todo", "in_progress", "done":
				return nil
			}
		}
	case "literal":
		if node.FieldID == "" && len(node.Args) == 0 && isFormulaResultKind(node.Kind) && decodeFormulaValue(node.Kind, node.Value).kind != "" {
			return nil
		}
	default:
		if n := formulaOperatorArity(node.Op); n != 0 && len(node.Args) == n && node.FieldID == "" && node.Kind == "" && node.Value == nil {
			for _, arg := range node.Args {
				if err := validateFormulaExpression(arg, depth+1, nodes); err != nil {
					return err
				}
			}
			return nil
		}
	}
	return invalidFormula("公式包含不支持的操作、参数数量或字面值")
}

func formulaOperatorArity(op string) int {
	switch op {
	case "not":
		return 1
	case "if":
		return 3
	case "add", "subtract", "multiply", "divide", "min", "max", "round", "eq", "gt", "gte", "lt", "lte", "and", "or", "concat", "coalesce", "daysBetween", "addDays":
		return 2
	}
	return 0
}

func fieldFormulaKind(field Field) string {
	switch field.Kind {
	case formulaFieldKind:
		if field.Formula != nil {
			return field.Formula.ResultKind
		}
	case "percentage":
		return "number"
	case "rich_text":
		return "text"
	default:
		if isFormulaResultKind(field.Kind) {
			return field.Kind
		}
	}
	return ""
}

func walkFormulaFields(node FormulaExpression, visit func(string) bool) bool {
	if node.Op == "field" {
		return visit(node.FieldID)
	}
	for _, arg := range node.Args {
		if !walkFormulaFields(arg, visit) {
			return false
		}
	}
	return true
}

func walkFormulaRollups(node FormulaExpression, visit func(formulaRollupRef) bool) bool {
	if node.Op == "rollup" {
		return visit(formulaRollupRef{ID: node.RollupID, StatusCategory: node.StatusCategory})
	}
	for _, arg := range node.Args {
		if !walkFormulaRollups(arg, visit) {
			return false
		}
	}
	return true
}

func typeFormulaExpression(node FormulaExpression, fields map[string]Field, rollups map[string]SpaceRollup, typeID string) (string, error) {
	switch node.Op {
	case "field":
		if field, ok := fields[node.FieldID]; ok {
			if kind := fieldFormulaKind(field); kind != "" {
				return kind, nil
			}
			return "", invalidFormula("公式引用的字段类型不支持计算")
		}
		return "", invalid("invalid_formula_reference", "公式引用了未定义或未绑定到此工作项类型的字段")
	case "rollup":
		rollup, exists := rollups[node.RollupID]
		if !exists || (typeID != "" && rollup.SourceTypeID != typeID) {
			return "", invalid("invalid_formula_reference", "公式须引用已定义且从此工作项类型出发的关联汇总")
		}
		switch rollup.Operation {
		case rollupCount, rollupSum:
			if node.StatusCategory == "" {
				return "number", nil
			}
		case rollupStatusCount:
			if node.StatusCategory == "todo" || node.StatusCategory == "in_progress" || node.StatusCategory == "done" {
				return "number", nil
			}
		}
		return "", invalidFormula("状态分类计数须指定状态分类，记录计数和数字求和不能指定状态分类")
	case "literal":
		return node.Kind, nil
	}
	if len(node.Args) != formulaOperatorArity(node.Op) || len(node.Args) == 0 {
		return "", invalidFormula("公式包含不支持的操作或参数数量")
	}
	var args [3]string
	for i, arg := range node.Args {
		kind, err := typeFormulaExpression(arg, fields, rollups, typeID)
		if err != nil {
			return "", err
		}
		args[i] = kind
	}
	a, b, c := args[0], args[1], args[2]
	switch node.Op {
	case "add", "subtract", "multiply", "divide", "min", "max", "round":
		if a == "number" && b == a {
			return a, nil
		}
	case "eq":
		if a == b {
			return "boolean", nil
		}
	case "gt", "gte", "lt", "lte":
		if a == b && (a == "number" || a == "date") {
			return "boolean", nil
		}
	case "and", "or":
		if a == "boolean" && b == a {
			return a, nil
		}
	case "not":
		if a == "boolean" {
			return a, nil
		}
	case "if":
		if a == "boolean" && b == c {
			return b, nil
		}
	case "concat":
		if a == "text" && b == a {
			return a, nil
		}
	case "coalesce":
		if a == b {
			return a, nil
		}
	case "daysBetween":
		if a == "date" && b == a {
			return "number", nil
		}
	case "addDays":
		if a == "date" && b == "number" {
			return a, nil
		}
	}
	return "", invalidFormula("公式参数的类型与所选操作不兼容")
}

func validateFormulaFields(fields []Field, visit func(Field, error) bool) {
	validateFormulaFieldsWithRollups(fields, nil, "", visit)
}

func validateFormulaFieldsWithRollups(fields []Field, rollups map[string]SpaceRollup, typeID string, visit func(Field, error) bool) {
	byID := indexBy(fields, func(field Field) string { return field.ID })
	depths := make(map[string]int)
	active := make(map[string]bool)
	var depth func(Field) (int, error)
	depth = func(field Field) (int, error) {
		if field.Formula == nil {
			return 0, nil
		}
		if active[field.ID] {
			return 0, invalid("formula_cycle", "公式字段不能循环引用")
		}
		if len(active) >= maxFormulaDepth {
			return 0, invalidFormula("公式最多可依赖 12 层公式字段")
		}
		if seen := depths[field.ID]; seen != 0 {
			return seen, nil
		}
		active[field.ID] = true
		defer delete(active, field.ID)
		var walkErr error
		longest := 1
		walkFormulaFields(field.Formula.Expression, func(id string) bool {
			n, err := depth(byID[id])
			walkErr = err
			longest = max(longest, n+1)
			return err == nil
		})
		if walkErr != nil {
			return 0, walkErr
		}
		if longest > maxFormulaDepth {
			return 0, invalidFormula("公式最多可依赖 12 层公式字段")
		}
		depths[field.ID] = longest
		return longest, nil
	}
	for _, field := range fields {
		if field.Formula == nil {
			continue
		}
		kind, err := typeFormulaExpression(field.Formula.Expression, byID, rollups, typeID)
		if err == nil && kind != field.Formula.ResultKind {
			err = invalidFormula("公式表达式与已选的结果类型不一致")
		}
		if err == nil {
			_, err = depth(field)
		}
		if err != nil && visit(field, err) {
			return
		}
	}
}

func formulaReadability(fields map[string]Field, canRead func(string) bool) func(string) bool {
	return formulaReadabilityWithRollups(fields, canRead, nil)
}

func formulaReadabilityWithRollups(fields map[string]Field, canRead func(string) bool, canReadRollup func(formulaRollupRef) bool) func(string) bool {
	checked := make(map[string]bool)
	var readable func(string) bool
	readable = func(id string) bool {
		if allowed, exists := checked[id]; exists {
			return allowed
		}
		checked[id] = false
		field, defined := fields[id]
		if !defined || !canRead(id) {
			return false
		}
		allowed := field.Kind != formulaFieldKind || field.Formula != nil && walkFormulaFields(field.Formula.Expression, readable) &&
			(canReadRollup == nil || walkFormulaRollups(field.Formula.Expression, canReadRollup))
		checked[id] = allowed
		return allowed
	}
	return readable
}

func readableFormulaField(id string, fields map[string]Field, canRead func(string) bool) bool {
	return formulaReadability(fields, canRead)(id)
}

type formulaValue struct {
	kind   string
	number *big.Rat
	text   string
	flag   bool
}

var formulaNumberPattern = regexp.MustCompile(`^-?(?:0|[1-9][0-9]*)(?:\.[0-9]+)?(?:[eE][+-]?[0-9]+)?$`)

func decodeFormulaValue(kind string, raw json.RawMessage) formulaValue {
	value := strings.TrimSpace(string(raw))
	if value == "" || value == "null" || !validFieldJSON(raw) {
		return formulaValue{}
	}
	switch kind {
	case "number":
		if value[0] == '"' && json.Unmarshal(raw, &value) != nil {
			return formulaValue{}
		}
		if len(value) > 256 || !formulaNumberPattern.MatchString(value) {
			return formulaValue{}
		}
		if exponent := strings.IndexAny(value, "eE"); exponent >= 0 {
			power, err := strconv.Atoi(value[exponent+1:])
			if err != nil || power < -256 || power > 256 {
				return formulaValue{}
			}
		}
		if number, ok := new(big.Rat).SetString(value); ok {
			return makeFormulaNumber(number)
		}
	case "date", "text":
		var decoded string
		if json.Unmarshal(raw, &decoded) == nil && len(decoded) <= maxFormulaTextBytes && !strings.ContainsRune(decoded, 0) && (kind != "date" || decoded != "" && validScheduleDate(decoded)) {
			return formulaValue{kind: kind, text: decoded}
		}
	case "boolean":
		if value == "true" || value == "false" {
			return formulaBool(value == "true")
		}
	}
	return formulaValue{}
}

func makeFormulaNumber(n *big.Rat) formulaValue {
	if n.Num().BitLen() > maxFormulaNumberBits || n.Denom().BitLen() > maxFormulaNumberBits {
		return formulaValue{}
	}
	return formulaValue{kind: "number", number: n}
}

func formulaBool(v bool) formulaValue { return formulaValue{kind: "boolean", flag: v} }

func evaluateFormulaFields(fields []Field, authorizedValues map[string]json.RawMessage, canRead func(string) bool) map[string]json.RawMessage {
	return evaluateFormulaFieldsWithRollups(fields, authorizedValues, canRead, nil)
}

func evaluateFormulaFieldsWithRollups(fields []Field, values map[string]json.RawMessage, canRead func(string) bool,
	rollups map[formulaRollupRef]formulaValue,
) map[string]json.RawMessage {
	outputs := make(map[string]json.RawMessage)
	for id, value := range evaluateFormulaFieldValues(fields, values, canRead, rollups) {
		if value.kind != "" {
			outputs[id] = encodeFormulaValue(value, true)
		}
	}
	return outputs
}

// Only authorized formulas are included. An included empty value can be
// offered to a filter as null, while presentation has always omitted it.
func evaluateFormulaFieldValues(fields []Field, values map[string]json.RawMessage, canRead func(string) bool,
	rollups map[formulaRollupRef]formulaValue,
) map[string]formulaValue {
	byID := indexBy(fields, func(field Field) string { return field.ID })
	// A present empty value is an authorized null. An absent rollup leaves the
	// entire formula unreadable, even when a branch or coalesce could bypass it.
	readable := formulaReadabilityWithRollups(byID, canRead, func(ref formulaRollupRef) bool {
		value, available := rollups[ref]
		return available && (value.kind == "" || (value.kind == "number" && value.number != nil))
	})
	memo := make(map[string]formulaValue)
	var lookup func(string) formulaValue
	lookup = func(id string) formulaValue {
		if result, ok := memo[id]; ok {
			return result
		}
		if !readable(id) {
			return formulaValue{}
		}
		field := byID[id]
		var result formulaValue
		if field.Formula != nil {
			result = evaluateFormulaExpression(field.Formula.Expression, lookup, rollups)
		} else {
			result = decodeFormulaValue(fieldFormulaKind(field), values[id])
		}
		memo[id] = result
		return result
	}
	outputs := make(map[string]formulaValue)
	for _, field := range fields {
		if field.Formula == nil || !readable(field.ID) {
			continue
		}
		result := lookup(field.ID)
		if result.kind != field.Formula.ResultKind {
			result = formulaValue{}
		}
		outputs[field.ID] = result
	}
	return outputs
}

func encodeFormulaValue(value formulaValue, quoteNumber bool) json.RawMessage {
	switch value.kind {
	case "":
		return json.RawMessage("null")
	case "number":
		number := strings.TrimRight(strings.TrimRight(value.number.FloatString(maxFormulaDecimals), "0"), ".")
		if number == "-0" {
			number = "0"
		}
		if !quoteNumber {
			return json.RawMessage(number)
		}
		raw, _ := json.Marshal(number)
		return raw
	case "boolean":
		raw, _ := json.Marshal(value.flag)
		return raw
	default:
		raw, _ := json.Marshal(value.text)
		return raw
	}
}

func evaluateFormulaExpression(node FormulaExpression, lookup func(string) formulaValue, rollups map[formulaRollupRef]formulaValue) formulaValue {
	switch node.Op {
	case "field":
		return lookup(node.FieldID)
	case "rollup":
		return rollups[formulaRollupRef{ID: node.RollupID, StatusCategory: node.StatusCategory}]
	case "literal":
		return decodeFormulaValue(node.Kind, node.Value)
	}
	if len(node.Args) != formulaOperatorArity(node.Op) || len(node.Args) == 0 {
		return formulaValue{}
	}
	a := evaluateFormulaExpression(node.Args[0], lookup, rollups)
	if node.Op == "coalesce" {
		if a.kind != "" {
			return a
		}
		return evaluateFormulaExpression(node.Args[1], lookup, rollups)
	}
	if a.kind == "" {
		return formulaValue{}
	}
	switch node.Op {
	case "if":
		index := 2
		if a.flag {
			index = 1
		}
		return evaluateFormulaExpression(node.Args[index], lookup, rollups)
	case "not":
		return formulaBool(!a.flag)
	case "and":
		if !a.flag {
			return a
		}
	case "or":
		if a.flag {
			return a
		}
	}
	b := evaluateFormulaExpression(node.Args[1], lookup, rollups)
	if b.kind == "" {
		return formulaValue{}
	}
	switch node.Op {
	case "and", "or":
		return b
	case "eq", "gt", "gte", "lt", "lte":
		return compareFormulaValues(node.Op, a, b)
	case "concat":
		if len(a.text)+len(b.text) <= maxFormulaTextBytes {
			return formulaValue{kind: "text", text: a.text + b.text}
		}
	case "daysBetween":
		start, err1 := time.Parse(time.DateOnly, a.text)
		end, err2 := time.Parse(time.DateOnly, b.text)
		if err1 == nil && err2 == nil {
			return makeFormulaNumber(new(big.Rat).SetInt64((end.Unix() - start.Unix()) / 86400))
		}
	case "addDays":
		date, err := time.Parse(time.DateOnly, a.text)
		if err == nil && b.number != nil && b.number.IsInt() && b.number.Num().IsInt64() {
			if days := b.number.Num().Int64(); days >= -3652058 && days <= 3652058 {
				next := date.AddDate(0, 0, int(days)).Format(time.DateOnly)
				if validScheduleDate(next) {
					return formulaValue{kind: "date", text: next}
				}
			}
		}
	default:
		return evaluateFormulaNumbers(node.Op, a.number, b.number)
	}
	return formulaValue{}
}

func compareFormulaValues(op string, a, b formulaValue) formulaValue {
	cmp := 0
	switch a.kind {
	case "number":
		if b.number == nil {
			return formulaValue{}
		}
		cmp = a.number.Cmp(b.number)
	case "boolean":
		return formulaBool(a.flag == b.flag)
	default:
		cmp = strings.Compare(a.text, b.text)
	}
	return formulaBool(op == "eq" && cmp == 0 || op == "gt" && cmp > 0 || op == "gte" && cmp >= 0 || op == "lt" && cmp < 0 || op == "lte" && cmp <= 0)
}

func evaluateFormulaNumbers(op string, a, b *big.Rat) formulaValue {
	if a == nil || b == nil {
		return formulaValue{}
	}
	var n big.Rat
	switch op {
	case "add":
		n.Add(a, b)
	case "subtract":
		n.Sub(a, b)
	case "multiply":
		n.Mul(a, b)
	case "divide":
		if b.Sign() == 0 {
			return formulaValue{}
		}
		n.Quo(a, b)
	case "min", "max":
		if op == "min" && a.Cmp(b) <= 0 || op == "max" && a.Cmp(b) >= 0 {
			return makeFormulaNumber(a)
		}
		return makeFormulaNumber(b)
	case "round":
		if !b.IsInt() || !b.Num().IsInt64() {
			return formulaValue{}
		}
		if digits := b.Num().Int64(); digits >= 0 && digits <= maxFormulaDecimals {
			n.SetString(a.FloatString(int(digits)))
			return makeFormulaNumber(&n)
		}
		return formulaValue{}
	default:
		return formulaValue{}
	}
	return makeFormulaNumber(&n)
}
