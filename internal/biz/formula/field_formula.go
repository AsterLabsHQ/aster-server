package formula

import (
	"encoding/json"
	"math/big"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	"github.com/AsterLabsHQ/aster-server/internal/biz/validate"
)

const (
	FieldKind     = "formula"
	MaxDepth      = 12
	MaxNodes      = 64
	MaxDecimals   = 24
	MaxNumberBits = 4096
	MaxTextBytes  = 32768
	RollupCount   = "count"
	RollupSum     = "sum"
	RollupStatCnt = "status_counts"
)

// RollupRef identifies a rollup metric operand referenced by a formula expression.
type RollupRef struct {
	ID             string
	StatusCategory string
}

// FieldSpec is the minimal field metadata required for formula readability and evaluation.
type FieldSpec struct {
	ID      string
	Kind    string
	Formula *configmodel.FormulaDefinition
}

// Value represents a typed evaluated formula value.
type Value struct {
	Kind   string
	Number *big.Rat
	Text   string
	Flag   bool
}

// NumberPattern matches canonical JSON decimal/scientific numbers supported by formulas.
var NumberPattern = regexp.MustCompile(`^-?(?:0|[1-9][0-9]*)(?:\.[0-9]+)?(?:[eE][+-]?[0-9]+)?$`)

// SpecsFromFields projects canonical configuration fields into FieldSpecs.
func SpecsFromFields(fields []configmodel.Field) []FieldSpec {
	specs := make([]FieldSpec, len(fields))
	for i, field := range fields {
		specs[i] = FieldSpec{ID: field.ID, Kind: field.Kind, Formula: field.Formula}
	}
	return specs
}

// InvalidFormula returns the standard 400 error for invalid formula definitions.
func InvalidFormula(message string) error {
	return errs.Invalid("invalid_formula", message)
}

// ReadOnlyFormula returns the standard 400 error for illegal formula field configuration or writes.
func ReadOnlyFormula() error {
	return errs.Invalid("formula_field_read_only", "公式字段由系统计算，不能写入、设为必填或设置默认值和写权限")
}

// CloneWithReferences deep-clones a formula definition while optionally rewriting field and rollup references.
func CloneWithReferences(definition *configmodel.FormulaDefinition, rewriteField, rewriteRollup func(string) string) *configmodel.FormulaDefinition {
	if definition == nil {
		return nil
	}
	var clone func(configmodel.FormulaExpression) configmodel.FormulaExpression
	clone = func(node configmodel.FormulaExpression) configmodel.FormulaExpression {
		if node.FieldID != "" && rewriteField != nil {
			node.FieldID = rewriteField(node.FieldID)
		}
		if node.RollupID != "" && rewriteRollup != nil {
			node.RollupID = rewriteRollup(node.RollupID)
		}
		node.Value = append(json.RawMessage(nil), node.Value...)
		if len(node.Args) != 0 {
			args := make([]configmodel.FormulaExpression, len(node.Args))
			for i, child := range node.Args {
				args[i] = clone(child)
			}
			node.Args = args
		}
		return node
	}
	return &configmodel.FormulaDefinition{ResultKind: definition.ResultKind, Expression: clone(definition.Expression)}
}

// NormalizeField validates the syntactic structure of a field's formula definition.
func NormalizeField(field configmodel.Field) error {
	if field.Kind != FieldKind {
		if field.Formula != nil {
			return InvalidFormula("只有公式字段可以配置公式")
		}
		return nil
	}
	if field.Required || field.HasWriteRestrictions() {
		return ReadOnlyFormula()
	}
	if field.Formula == nil || !IsResultKind(field.Formula.ResultKind) {
		return InvalidFormula("公式字段需要表达式和有效的结果类型")
	}
	nodes := 0
	return ValidateExpression(field.Formula.Expression, 1, &nodes)
}

// IsResultKind reports whether kind is a supported formula value kind.
func IsResultKind(kind string) bool {
	return kind == "number" || kind == "date" || kind == "text" || kind == "boolean"
}

// OperatorArity returns the expected argument count for a formula operator, or 0 if unsupported.
func OperatorArity(op string) int {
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

// FieldResultKind returns the formula operand kind produced by a field, or "" if unsupported.
func FieldResultKind(kind string, formula *configmodel.FormulaDefinition) string {
	switch kind {
	case FieldKind:
		if formula != nil {
			return formula.ResultKind
		}
	case "percentage":
		return "number"
	case "rich_text":
		return "text"
	default:
		if IsResultKind(kind) {
			return kind
		}
	}
	return ""
}

// ValidateExpression checks syntax, depth, node budget, and literal well-formedness.
func ValidateExpression(node configmodel.FormulaExpression, depth int, nodes *int) error {
	(*nodes)++
	if depth > MaxDepth || *nodes > MaxNodes {
		return InvalidFormula("公式最多包含 64 个节点及 12 层嵌套")
	}
	if node.Op != "rollup" && (node.RollupID != "" || node.StatusCategory != "") {
		return InvalidFormula("汇总标识和状态分类只能用于汇总引用")
	}
	switch node.Op {
	case "field":
		if validate.ConfigIdentifier(node.FieldID) && node.Kind == "" && node.Value == nil && len(node.Args) == 0 {
			return nil
		}
	case "rollup":
		if validate.ConfigIdentifier(node.RollupID) && node.FieldID == "" && node.Kind == "" && node.Value == nil && len(node.Args) == 0 {
			switch node.StatusCategory {
			case "", "todo", "in_progress", "done":
				return nil
			}
		}
	case "literal":
		if node.FieldID == "" && len(node.Args) == 0 && IsResultKind(node.Kind) && DecodeValue(node.Kind, node.Value).Kind != "" {
			return nil
		}
	default:
		if n := OperatorArity(node.Op); n != 0 && len(node.Args) == n && node.FieldID == "" && node.Kind == "" && node.Value == nil {
			for _, arg := range node.Args {
				if err := ValidateExpression(arg, depth+1, nodes); err != nil {
					return err
				}
			}
			return nil
		}
	}
	return InvalidFormula("公式包含不支持的操作、参数数量或字面值")
}

// WalkFields visits every field reference in node until visit returns false.
func WalkFields(node configmodel.FormulaExpression, visit func(string) bool) bool {
	if node.Op == "field" {
		return visit(node.FieldID)
	}
	for _, arg := range node.Args {
		if !WalkFields(arg, visit) {
			return false
		}
	}
	return true
}

// WalkRollups visits every rollup reference in node until visit returns false.
func WalkRollups(node configmodel.FormulaExpression, visit func(RollupRef) bool) bool {
	if node.Op == "rollup" {
		return visit(RollupRef{ID: node.RollupID, StatusCategory: node.StatusCategory})
	}
	for _, arg := range node.Args {
		if !WalkRollups(arg, visit) {
			return false
		}
	}
	return true
}

// TypeExpression infers and validates the result kind of node against fields and rollups.
func TypeExpression(node configmodel.FormulaExpression, fields map[string]configmodel.Field, rollups map[string]configmodel.ProjectRollup, typeID string) (string, error) {
	switch node.Op {
	case "field":
		if field, ok := fields[node.FieldID]; ok {
			if kind := FieldResultKind(field.Kind, field.Formula); kind != "" {
				return kind, nil
			}
			return "", InvalidFormula("公式引用的字段类型不支持计算")
		}
		return "", errs.Invalid("invalid_formula_reference", "公式引用了未定义或未绑定到此工作项类型的字段")
	case "rollup":
		rollup, exists := rollups[node.RollupID]
		if !exists || (typeID != "" && rollup.SourceTypeID != typeID) {
			return "", errs.Invalid("invalid_formula_reference", "公式须引用已定义且从此工作项类型出发的关联汇总")
		}
		switch rollup.Operation {
		case RollupCount, RollupSum:
			if node.StatusCategory == "" {
				return "number", nil
			}
		case RollupStatCnt:
			if node.StatusCategory == "todo" || node.StatusCategory == "in_progress" || node.StatusCategory == "done" {
				return "number", nil
			}
		}
		return "", InvalidFormula("状态分类计数须指定状态分类，记录计数和数字求和不能指定状态分类")
	case "literal":
		return node.Kind, nil
	}
	if len(node.Args) != OperatorArity(node.Op) || len(node.Args) == 0 {
		return "", InvalidFormula("公式包含不支持的操作或参数数量")
	}
	var args [3]string
	for i, arg := range node.Args {
		kind, err := TypeExpression(arg, fields, rollups, typeID)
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
	return "", InvalidFormula("公式参数的类型与所选操作不兼容")
}

// ValidateFields type-checks and cycle-checks formula fields without rollups.
func ValidateFields(fields []configmodel.Field, visit func(configmodel.Field, error) bool) {
	ValidateFieldsWithRollups(fields, nil, "", visit)
}

// ValidateFieldsWithRollups type-checks and cycle-checks formula fields against rollups.
func ValidateFieldsWithRollups(fields []configmodel.Field, rollups map[string]configmodel.ProjectRollup, typeID string, visit func(configmodel.Field, error) bool) {
	byID := validate.IndexBy(fields, func(field configmodel.Field) string { return field.ID })
	depths := make(map[string]int)
	active := make(map[string]bool)
	var depth func(configmodel.Field) (int, error)
	depth = func(field configmodel.Field) (int, error) {
		if field.Formula == nil {
			return 0, nil
		}
		if active[field.ID] {
			return 0, errs.Invalid("formula_cycle", "公式字段不能循环引用")
		}
		if len(active) >= MaxDepth {
			return 0, InvalidFormula("公式最多可依赖 12 层公式字段")
		}
		if seen := depths[field.ID]; seen != 0 {
			return seen, nil
		}
		active[field.ID] = true
		defer delete(active, field.ID)
		var walkErr error
		longest := 1
		WalkFields(field.Formula.Expression, func(id string) bool {
			n, err := depth(byID[id])
			walkErr = err
			longest = max(longest, n+1)
			return err == nil
		})
		if walkErr != nil {
			return 0, walkErr
		}
		if longest > MaxDepth {
			return 0, InvalidFormula("公式最多可依赖 12 层公式字段")
		}
		depths[field.ID] = longest
		return longest, nil
	}
	for _, field := range fields {
		if field.Formula == nil {
			continue
		}
		kind, err := TypeExpression(field.Formula.Expression, byID, rollups, typeID)
		if err == nil && kind != field.Formula.ResultKind {
			err = InvalidFormula("公式表达式与已选的结果类型不一致")
		}
		if err == nil {
			_, err = depth(field)
		}
		if err != nil && visit(field, err) {
			return
		}
	}
}

// Readability returns a memoized predicate checking field readability through formula dependencies.
func Readability(fields map[string]FieldSpec, canRead func(string) bool) func(string) bool {
	return ReadabilityWithRollups(fields, canRead, nil)
}

// ReadabilityWithRollups returns a memoized predicate checking field and rollup readability.
func ReadabilityWithRollups(fields map[string]FieldSpec, canRead func(string) bool, canReadRollup func(RollupRef) bool) func(string) bool {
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
		allowed := field.Kind != FieldKind || field.Formula != nil && WalkFields(field.Formula.Expression, readable) &&
			(canReadRollup == nil || WalkRollups(field.Formula.Expression, canReadRollup))
		checked[id] = allowed
		return allowed
	}
	return readable
}

// RequestedFields returns the subset of fields required to evaluate the requested formula fields.
func RequestedFields(fields []FieldSpec, requested *[]string) []FieldSpec {
	if requested == nil {
		return fields
	}
	byID := validate.IndexBy(fields, func(field FieldSpec) string { return field.ID })
	needed := make(map[string]bool)
	var include func(string)
	include = func(id string) {
		if needed[id] {
			return
		}
		field, exists := byID[id]
		if !exists {
			return
		}
		needed[id] = true
		if field.Formula != nil {
			WalkFields(field.Formula.Expression, func(dep string) bool { include(dep); return true })
		}
	}
	for _, id := range *requested {
		if field, exists := byID[id]; exists && field.Formula != nil {
			include(id)
		}
	}
	selected := make([]FieldSpec, 0, len(fields))
	for _, field := range fields {
		if field.Kind != FieldKind || needed[field.ID] {
			selected = append(selected, field)
		}
	}
	return selected
}

// DependencyIDs returns all non-formula leaf field IDs needed by the requested formula fields.
func DependencyIDs(fields []FieldSpec, requested *[]string) []string {
	if len(fields) == 0 {
		return nil
	}
	byID := validate.IndexBy(fields, func(field FieldSpec) string { return field.ID })
	visited := make(map[string]bool)
	leaves := make(map[string]bool)
	var collect func(string)
	collect = func(id string) {
		if visited[id] {
			return
		}
		visited[id] = true
		field, exists := byID[id]
		if !exists {
			return
		}
		if field.Formula != nil {
			WalkFields(field.Formula.Expression, func(dep string) bool { collect(dep); return true })
			return
		}
		leaves[id] = true
	}
	if requested == nil {
		for _, field := range fields {
			if field.Formula != nil {
				collect(field.ID)
			}
		}
	} else {
		for _, id := range *requested {
			if field, exists := byID[id]; exists && field.Formula != nil {
				collect(id)
			}
		}
	}
	if len(leaves) == 0 {
		return nil
	}
	result := make([]string, 0, len(leaves))
	for _, field := range fields {
		if leaves[field.ID] {
			result = append(result, field.ID)
		}
	}
	return result
}

// ReadableRollupRefs collects every rollup reference reachable from readable formula fields.
func ReadableRollupRefs(fields []FieldSpec, canRead func(string) bool, requested *[]string) map[RollupRef]bool {
	selected := RequestedFields(fields, requested)
	if len(selected) == 0 {
		return nil
	}
	byID := validate.IndexBy(selected, func(field FieldSpec) string { return field.ID })
	readable := Readability(byID, canRead)
	refs := make(map[RollupRef]bool)
	for _, field := range selected {
		if field.Formula == nil || !readable(field.ID) {
			continue
		}
		WalkRollups(field.Formula.Expression, func(ref RollupRef) bool {
			refs[ref] = true
			return true
		})
	}
	return refs
}

// DecodeValue parses a raw JSON operand into a typed Value.
func DecodeValue(kind string, raw json.RawMessage) Value {
	value := strings.TrimSpace(string(raw))
	if value == "" || value == "null" || !validate.ValidFieldJSON(raw) {
		return Value{}
	}
	switch kind {
	case "number":
		if value[0] == '"' && json.Unmarshal(raw, &value) != nil {
			return Value{}
		}
		if len(value) > 256 || !NumberPattern.MatchString(value) {
			return Value{}
		}
		if exponent := strings.IndexAny(value, "eE"); exponent >= 0 {
			power, err := strconv.Atoi(value[exponent+1:])
			if err != nil || power < -256 || power > 256 {
				return Value{}
			}
		}
		if number, ok := new(big.Rat).SetString(value); ok {
			return MakeNumber(number)
		}
	case "date", "text":
		var decoded string
		if json.Unmarshal(raw, &decoded) == nil && len(decoded) <= MaxTextBytes && !strings.ContainsRune(decoded, 0) &&
			(kind != "date" || validate.ValidRequiredDate(decoded)) {
			return Value{Kind: kind, Text: decoded}
		}
	case "boolean":
		if value == "true" || value == "false" {
			return BoolValue(value == "true")
		}
	}
	return Value{}
}

// DecodeProjectedRollupValue decodes a projected rollup decimal string into a numeric Value.
func DecodeProjectedRollupValue(raw *string) Value {
	if raw == nil {
		return Value{}
	}
	number, ok := new(big.Rat).SetString(*raw)
	if !ok {
		return Value{}
	}
	return MakeNumber(number)
}

// DecodeProjectedRollupJSON decodes a projected rollup JSON result (count, sum, or status_counts object) into a Value.
func DecodeProjectedRollupJSON(operation string, ref RollupRef, raw json.RawMessage) (Value, bool) {
	if operation == RollupStatCnt {
		var counts map[string]json.RawMessage
		if err := json.Unmarshal(raw, &counts); err != nil {
			return Value{}, false
		}
		category := ref.StatusCategory
		if category == "in_progress" {
			category = "inProgress"
		}
		raw = counts[category]
	} else if ref.StatusCategory != "" {
		return Value{}, false
	}
	if operation == RollupSum && string(raw) == "null" {
		return Value{}, true
	}
	value := DecodeValue("number", raw)
	return value, value.Kind == "number"
}

// MakeNumber constructs a bounded numeric Value, returning empty Value when exceeding MaxNumberBits.
func MakeNumber(n *big.Rat) Value {
	if n.Num().BitLen() > MaxNumberBits || n.Denom().BitLen() > MaxNumberBits {
		return Value{}
	}
	return Value{Kind: "number", Number: n}
}

// BoolValue constructs a boolean Value.
func BoolValue(v bool) Value {
	return Value{Kind: "boolean", Flag: v}
}

// EvaluateFields evaluates authorized formula fields without rollups.
func EvaluateFields(fields []FieldSpec, authorizedValues map[string]json.RawMessage, canRead func(string) bool) map[string]json.RawMessage {
	return EvaluateFieldsWithRollups(fields, authorizedValues, canRead, nil)
}

// EvaluateFieldsWithRollups evaluates authorized formula fields and encodes non-empty results.
func EvaluateFieldsWithRollups(fields []FieldSpec, values map[string]json.RawMessage, canRead func(string) bool,
	rollups map[RollupRef]Value,
) map[string]json.RawMessage {
	outputs := make(map[string]json.RawMessage)
	for id, value := range EvaluateFieldValues(fields, values, canRead, rollups) {
		if value.Kind != "" {
			outputs[id] = EncodeValue(value, true)
		}
	}
	return outputs
}

// EvaluateFieldValues evaluates all readable formula fields, returning typed Values (including empty Values for nulls).
func EvaluateFieldValues(fields []FieldSpec, values map[string]json.RawMessage, canRead func(string) bool,
	rollups map[RollupRef]Value,
) map[string]Value {
	byID := validate.IndexBy(fields, func(field FieldSpec) string { return field.ID })
	// A present empty value is an authorized null. An absent rollup leaves the
	// entire formula unreadable, even when a branch or coalesce could bypass it.
	readable := ReadabilityWithRollups(byID, canRead, func(ref RollupRef) bool {
		value, available := rollups[ref]
		return available && (value.Kind == "" || (value.Kind == "number" && value.Number != nil))
	})
	memo := make(map[string]Value)
	var lookup func(string) Value
	lookup = func(id string) Value {
		if result, ok := memo[id]; ok {
			return result
		}
		if !readable(id) {
			return Value{}
		}
		field := byID[id]
		var result Value
		if field.Formula != nil {
			result = EvaluateExpression(field.Formula.Expression, lookup, rollups)
		} else {
			result = DecodeValue(FieldResultKind(field.Kind, field.Formula), values[id])
		}
		memo[id] = result
		return result
	}
	outputs := make(map[string]Value)
	for _, field := range fields {
		if field.Formula == nil || !readable(field.ID) {
			continue
		}
		result := lookup(field.ID)
		if result.Kind != field.Formula.ResultKind {
			result = Value{}
		}
		outputs[field.ID] = result
	}
	return outputs
}

// EncodeValue marshals a typed Value to JSON. When quoteNumber is true, numbers are encoded as JSON strings.
func EncodeValue(value Value, quoteNumber bool) json.RawMessage {
	switch value.Kind {
	case "":
		return json.RawMessage("null")
	case "number":
		number := strings.TrimRight(strings.TrimRight(value.Number.FloatString(MaxDecimals), "0"), ".")
		if number == "-0" {
			number = "0"
		}
		if !quoteNumber {
			return json.RawMessage(number)
		}
		raw, _ := json.Marshal(number)
		return raw
	case "boolean":
		raw, _ := json.Marshal(value.Flag)
		return raw
	default:
		raw, _ := json.Marshal(value.Text)
		return raw
	}
}

// EvaluateExpression evaluates one formula AST node.
func EvaluateExpression(node configmodel.FormulaExpression, lookup func(string) Value, rollups map[RollupRef]Value) Value {
	switch node.Op {
	case "field":
		return lookup(node.FieldID)
	case "rollup":
		return rollups[RollupRef{ID: node.RollupID, StatusCategory: node.StatusCategory}]
	case "literal":
		return DecodeValue(node.Kind, node.Value)
	}
	if len(node.Args) != OperatorArity(node.Op) || len(node.Args) == 0 {
		return Value{}
	}
	a := EvaluateExpression(node.Args[0], lookup, rollups)
	if node.Op == "coalesce" {
		if a.Kind != "" {
			return a
		}
		return EvaluateExpression(node.Args[1], lookup, rollups)
	}
	if a.Kind == "" {
		return Value{}
	}
	switch node.Op {
	case "if":
		index := 2
		if a.Flag {
			index = 1
		}
		return EvaluateExpression(node.Args[index], lookup, rollups)
	case "not":
		return BoolValue(!a.Flag)
	case "and":
		if !a.Flag {
			return a
		}
	case "or":
		if a.Flag {
			return a
		}
	}
	b := EvaluateExpression(node.Args[1], lookup, rollups)
	if b.Kind == "" {
		return Value{}
	}
	switch node.Op {
	case "and", "or":
		return b
	case "eq", "gt", "gte", "lt", "lte":
		return CompareValues(node.Op, a, b)
	case "concat":
		if len(a.Text)+len(b.Text) <= MaxTextBytes {
			return Value{Kind: "text", Text: a.Text + b.Text}
		}
	case "daysBetween":
		start, err1 := time.Parse(time.DateOnly, a.Text)
		end, err2 := time.Parse(time.DateOnly, b.Text)
		if err1 == nil && err2 == nil {
			return MakeNumber(new(big.Rat).SetInt64((end.Unix() - start.Unix()) / 86400))
		}
	case "addDays":
		date, err := time.Parse(time.DateOnly, a.Text)
		if err == nil && b.Number != nil && b.Number.IsInt() && b.Number.Num().IsInt64() {
			if days := b.Number.Num().Int64(); days >= -3652058 && days <= 3652058 {
				next := date.AddDate(0, 0, int(days)).Format(time.DateOnly)
				if validate.ValidRequiredDate(next) {
					return Value{Kind: "date", Text: next}
				}
			}
		}
	default:
		return EvaluateNumbers(node.Op, a.Number, b.Number)
	}
	return Value{}
}

// CompareValues compares two values of matching kind for eq/gt/gte/lt/lte.
func CompareValues(op string, a, b Value) Value {
	order := 0
	switch a.Kind {
	case "number":
		if b.Number == nil {
			return Value{}
		}
		order = a.Number.Cmp(b.Number)
	case "boolean":
		return BoolValue(a.Flag == b.Flag)
	default:
		order = strings.Compare(a.Text, b.Text)
	}
	return BoolValue(op == "eq" && order == 0 || op == "gt" && order > 0 || op == "gte" && order >= 0 || op == "lt" && order < 0 || op == "lte" && order <= 0)
}

// EvaluateNumbers applies binary numeric arithmetic/rounding to rational operands.
func EvaluateNumbers(op string, a, b *big.Rat) Value {
	if a == nil || b == nil {
		return Value{}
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
			return Value{}
		}
		n.Quo(a, b)
	case "min", "max":
		if op == "min" && a.Cmp(b) <= 0 || op == "max" && a.Cmp(b) >= 0 {
			return MakeNumber(a)
		}
		return MakeNumber(b)
	case "round":
		if !b.IsInt() || !b.Num().IsInt64() {
			return Value{}
		}
		if digits := b.Num().Int64(); digits >= 0 && digits <= MaxDecimals {
			n.SetString(a.FloatString(int(digits)))
			return MakeNumber(&n)
		}
		return Value{}
	default:
		return Value{}
	}
	return MakeNumber(&n)
}
