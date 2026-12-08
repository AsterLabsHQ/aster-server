package workitem

import (
	"context"
	"encoding/json"
	"maps"
	"math/big"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"ones.local/backend/internal/definitionkit/configmodel"
)

const (
	maxFormulaDecimals              = 24
	maxFormulaNumberBits            = 4096
	maxFormulaTextBytes             = 32768
	formulaRollupProjectionPageSize = 100
)

type formulaRollupRef struct {
	ID             string
	StatusCategory string
}

type recordFormulaAccess struct {
	byType  map[string][]configmodel.Field
	rollups map[string]configmodel.ProjectRollup
}

func (access recordAccess) formulaFields(ctx context.Context) (map[string][]configmodel.Field, error) {
	cache := access.formulaAccess
	if cache != nil && cache.byType != nil {
		return cache.byType, nil
	}
	type formulaField struct {
		typeID string
		field  configmodel.Field
	}
	rows, err := access.tx.QueryContext(ctx, `SELECT f.type_id, f.id, f.kind, f.formula FROM field_defs f
		WHERE f.tenant_id = $1 AND f.project_id = $2 AND EXISTS (
			SELECT 1 FROM field_defs computed WHERE (computed.tenant_id, computed.project_id, computed.type_id)
				= (f.tenant_id, f.project_id, f.type_id) AND computed.kind = 'formula') ORDER BY f.type_id, f.position`,
		access.actor.TenantID(), access.projectID)
	fields, err := scanRows(rows, err, func(row scanner) (formulaField, error) {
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
	byType := make(map[string][]configmodel.Field)
	for _, item := range fields {
		byType[item.typeID] = append(byType[item.typeID], item.field)
	}
	if cache != nil {
		cache.byType = byType
	}
	return byType, nil
}

type recordFormulaProjectionRow struct {
	id       string
	typeID   string
	values   map[string]json.RawMessage
	readable map[string]bool
	archived bool
}

func (row recordFormulaProjectionRow) canRead(id string) bool {
	return fieldReadableByID(row.readable, id)
}

func (access recordAccess) projectRecordsFormulaValues(ctx context.Context, records []Record) error {
	if len(records) == 0 {
		return nil
	}
	kinds, err := access.formulaFields(ctx)
	if err != nil {
		return err
	}
	rows := make([]recordFormulaProjectionRow, 0, len(records))
	for i := range records {
		record := &records[i]
		if len(kinds[record.TypeID]) == 0 {
			record.Values, err = access.projectRecordFieldValues(ctx, *record, record.Values)
			if err != nil {
				return err
			}
			continue
		}
		readable, err := access.readableRecordFieldIDs(ctx, *record)
		if err != nil {
			return err
		}
		values := make(map[string]json.RawMessage, len(record.Values))
		for id, value := range record.Values {
			if fieldReadableByID(readable, id) {
				values[id] = value
			}
		}
		record.Values = values
		rows = append(rows, recordFormulaProjectionRow{
			id: record.ID, typeID: record.TypeID, values: values,
			readable: readable, archived: record.ArchivedAt != nil,
		})
	}
	return access.projectFormulaRows(ctx, rows, kinds)
}

func (access recordAccess) projectFormulaRows(ctx context.Context, rows []recordFormulaProjectionRow, kinds map[string][]configmodel.Field) error {
	if len(rows) == 0 {
		return nil
	}
	fieldsByType := make(map[string][]configmodel.Field)
	for _, row := range rows {
		if _, ok := fieldsByType[row.typeID]; !ok {
			fieldsByType[row.typeID] = kinds[row.typeID]
		}
	}
	rollups, err := access.projectedFormulaRollups(ctx, rows, fieldsByType)
	if err != nil {
		return err
	}
	for _, row := range rows {
		projectFormulaFields(fieldsByType[row.typeID], row.values, row.canRead, rollups[row.id])
	}
	return nil
}

func projectFormulaFields(fields []configmodel.Field, values map[string]json.RawMessage, canRead func(string) bool,
	rollups map[formulaRollupRef]formulaValue) {
	for _, field := range fields {
		if field.Kind == formulaFieldKind {
			delete(values, field.ID)
		}
	}
	computed := evaluateFormulaFieldsWithRollups(fields, values, canRead, rollups)
	maps.Copy(values, computed)
}

func readableFormulaRollupRefs(fields []configmodel.Field, canRead func(string) bool) map[formulaRollupRef]bool {
	byID := indexBy(fields, func(field configmodel.Field) string { return field.ID })
	readable := formulaReadability(byID, canRead)
	visited := make(map[string]bool)
	refs := make(map[formulaRollupRef]bool)
	var collect func(string) bool
	collect = func(id string) bool {
		field := byID[id]
		if field.Formula == nil || visited[id] {
			return true
		}
		visited[id] = true
		walkFormulaRollups(field.Formula.Expression, func(ref formulaRollupRef) bool {
			refs[ref] = true
			return true
		})
		walkFormulaFields(field.Formula.Expression, collect)
		return true
	}
	for _, field := range fields {
		if field.Formula != nil && readable(field.ID) {
			collect(field.ID)
		}
	}
	return refs
}

func (access recordAccess) formulaRollupDefinitions(ctx context.Context) (map[string]configmodel.ProjectRollup, error) {
	cache := access.formulaAccess
	if cache != nil && cache.rollups != nil {
		return cache.rollups, nil
	}
	var revision int64
	if err := access.tx.QueryRowContext(ctx, `SELECT COALESCE(current_config_revision, 0) FROM projects WHERE (tenant_id,id) = ($1,$2)`,
		access.actor.TenantID(), access.projectID).Scan(&revision); err != nil {
		return nil, err
	}
	definition, err := loadProjectDefinition(ctx, access.tx, access.actor.TenantID(), access.projectID, revision)
	if err != nil {
		return nil, err
	}
	definitions := indexBy(definition.Rollups, func(rollup configmodel.ProjectRollup) string { return rollup.ID })
	if cache != nil {
		cache.rollups = definitions
	}
	return definitions, nil
}

func (access recordAccess) projectedFormulaRollups(ctx context.Context, rows []recordFormulaProjectionRow, kinds map[string][]configmodel.Field) (map[string]map[formulaRollupRef]formulaValue, error) {
	targets := make(map[string]map[string][]formulaRollupRef)
	for _, row := range rows {
		if row.archived {
			continue
		}
		for ref := range readableFormulaRollupRefs(kinds[row.typeID], row.canRead) {
			if targets[ref.ID] == nil {
				targets[ref.ID] = make(map[string][]formulaRollupRef)
			}
			targets[ref.ID][row.id] = append(targets[ref.ID][row.id], ref)
		}
	}
	if len(targets) == 0 {
		return nil, nil
	}
	definitions, err := access.formulaRollupDefinitions(ctx)
	if err != nil || len(definitions) == 0 {
		return nil, err
	}
	if _, err := access.tx.ExecContext(ctx, `SET LOCAL jit = off`); err != nil {
		return nil, err
	}
	values := make(map[string]map[formulaRollupRef]formulaValue)
	for _, id := range slices.Sorted(maps.Keys(targets)) {
		definition, exists := definitions[id]
		if !exists {
			continue
		}
		byRecord := targets[id]
		for ids := range slices.Chunk(slices.Sorted(maps.Keys(byRecord)), formulaRollupProjectionPageSize) {
			results, err := calculateRecordRollups(ctx, access, ids, definition, true)
			if err != nil {
				return nil, err
			}
			for _, result := range results {
				if result.overflow || result.withheld {
					continue
				}
				for _, ref := range byRecord[result.id] {
					value, available := decodeProjectedRollupValue(definition.Operation, ref, result.value)
					if available {
						if values[result.id] == nil {
							values[result.id] = make(map[formulaRollupRef]formulaValue)
						}
						values[result.id][ref] = value
					}
				}
			}
		}
	}
	return values, nil
}

func decodeProjectedRollupValue(operation string, ref formulaRollupRef, raw json.RawMessage) (formulaValue, bool) {
	if operation == rollupStatusCount {
		var counts map[string]json.RawMessage
		if err := json.Unmarshal(raw, &counts); err != nil {
			return formulaValue{}, false
		}
		category := ref.StatusCategory
		if category == "in_progress" {
			category = "inProgress"
		}
		raw = counts[category]
	} else if ref.StatusCategory != "" {
		return formulaValue{}, false
	}
	if operation == rollupSum && string(raw) == "null" {
		return formulaValue{}, true
	}
	value := decodeFormulaValue("number", raw)
	return value, value.kind == "number"
}

func isFormulaResultKind(kind string) bool {
	return kind == "number" || kind == "date" || kind == "text" || kind == "boolean"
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

func fieldFormulaKind(field configmodel.Field) string {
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

func walkFormulaFields(node configmodel.FormulaExpression, visit func(string) bool) bool {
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

func walkFormulaRollups(node configmodel.FormulaExpression, visit func(formulaRollupRef) bool) bool {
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

func formulaReadability(fields map[string]configmodel.Field, canRead func(string) bool) func(string) bool {
	return formulaReadabilityWithRollups(fields, canRead, nil)
}

func formulaReadabilityWithRollups(fields map[string]configmodel.Field, canRead func(string) bool, canReadRollup func(formulaRollupRef) bool) func(string) bool {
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

type formulaValue struct {
	kind   string
	number *big.Rat
	text   string
	flag   bool
}

var formulaNumberPattern = regexp.MustCompile(`^-?(?:0|[1-9][0-9]*)(?:\.[0-9]+)?(?:[eE][+-]?[0-9]+)?$`)

func validFormulaDate(value string) bool {
	if value == "" {
		return false
	}
	date, err := time.Parse(time.DateOnly, value)
	return err == nil && date.Year() > 0 && date.Format(time.DateOnly) == value
}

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
		if json.Unmarshal(raw, &decoded) == nil && len(decoded) <= maxFormulaTextBytes && !strings.ContainsRune(decoded, 0) && (kind != "date" || validFormulaDate(decoded)) {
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

func evaluateFormulaFieldsWithRollups(fields []configmodel.Field, values map[string]json.RawMessage, canRead func(string) bool,
	rollups map[formulaRollupRef]formulaValue,
) map[string]json.RawMessage {
	outputs := make(map[string]json.RawMessage)
	for id, value := range evaluateFormulaFieldValues(fields, values, canRead, rollups) {
		if value.kind != "" {
			outputs[id] = encodeFormulaValue(value)
		}
	}
	return outputs
}

func evaluateFormulaFieldValues(fields []configmodel.Field, values map[string]json.RawMessage, canRead func(string) bool,
	rollups map[formulaRollupRef]formulaValue,
) map[string]formulaValue {
	byID := indexBy(fields, func(field configmodel.Field) string { return field.ID })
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

func encodeFormulaValue(value formulaValue) json.RawMessage {
	switch value.kind {
	case "":
		return json.RawMessage("null")
	case "number":
		number := strings.TrimRight(strings.TrimRight(value.number.FloatString(maxFormulaDecimals), "0"), ".")
		if number == "-0" {
			number = "0"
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

func evaluateFormulaExpression(node configmodel.FormulaExpression, lookup func(string) formulaValue, rollups map[formulaRollupRef]formulaValue) formulaValue {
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
				if validFormulaDate(next) {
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
