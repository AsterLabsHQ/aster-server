package workitem

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"maps"
	"math/big"
	"slices"
	"strconv"
	"strings"
	"time"

	"ones.local/backend/internal/authzsql"
	platformdb "ones.local/backend/internal/platform/db"
	"ones.local/backend/internal/platform/errs"
)

type fieldDef struct {
	ID           string             `json:"id"`
	Name         string             `json:"name,omitempty"`
	Kind         string             `json:"kind"`
	Formula      *formulaDefinition `json:"formula,omitempty"`
	ReadRoleIDs  []string           `json:"readRoleIds,omitempty"`
	ReadGroupIDs []string           `json:"readGroupIds,omitempty"`
}

type formulaDefinition struct {
	ResultKind string            `json:"resultKind"`
	Expression formulaExpression `json:"expression"`
}

type formulaExpression struct {
	Op             string              `json:"op"`
	FieldID        string              `json:"fieldId,omitempty"`
	RollupID       string              `json:"rollupId,omitempty"`
	StatusCategory string              `json:"statusCategory,omitempty"`
	Kind           string              `json:"kind,omitempty"`
	Value          json.RawMessage     `json:"value,omitempty"`
	Args           []formulaExpression `json:"args,omitempty"`
}

type formulaRollupRef struct {
	ID             string
	StatusCategory string
}

type projectRollup struct {
	ID           string             `json:"id"`
	SourceTypeID string             `json:"sourceTypeId"`
	Path         []projectRollupHop `json:"path"`
	Operation    string             `json:"operation"`
	FieldID      string             `json:"fieldId,omitempty"`
}

type projectRollupHop struct {
	Kind        string   `json:"kind"`
	RelationID  string   `json:"relationId,omitempty"`
	RelationIDs []string `json:"relationIds,omitempty"`
	Direction   string   `json:"direction,omitempty"`
	TypeID      string   `json:"typeId,omitempty"`
}

type projectDefinition struct {
	Revision  int64                    `json:"revision"`
	Types     []projectWorkItemTypeDef `json:"types"`
	Fields    []projectFieldDef        `json:"fields"`
	Relations []relationDef            `json:"relations"`
	Rollups   []projectRollup          `json:"rollups,omitempty"`
}

type projectWorkItemTypeDef struct {
	ID            string                   `json:"id"`
	Visibility    string                   `json:"visibility,omitempty"`
	ReadGroupIDs  []string                 `json:"readGroupIds,omitempty"`
	FieldBindings []projectFieldBindingDef `json:"fieldBindings,omitempty"`
}

type projectFieldDef struct {
	ID      string             `json:"id"`
	Name    string             `json:"name"`
	Kind    string             `json:"kind"`
	Formula *formulaDefinition `json:"formula,omitempty"`
}

type projectFieldBindingDef struct {
	FieldID      string   `json:"fieldId"`
	ReadRoleIDs  []string `json:"readRoleIds,omitempty"`
	ReadGroupIDs []string `json:"readGroupIds,omitempty"`
}

type relationDef struct {
	ID            string `json:"id"`
	Name          string `json:"name"`
	ReverseName   string `json:"reverseName,omitempty"`
	SourceTypeID  string `json:"sourceTypeId"`
	TargetTypeID  string `json:"targetTypeId"`
	TargetFieldID string `json:"targetFieldId,omitempty"`
	Hierarchy     bool   `json:"hierarchy,omitempty"`
}

func loadProjectDefinition(ctx context.Context, tx *sql.Tx, tenantID, projectID string, revision int64) (projectDefinition, error) {
	var definition projectDefinition
	var snapshot []byte
	err := tx.QueryRowContext(ctx, `SELECT definition FROM project_config_revisions
		WHERE (tenant_id, project_id, revision) = ($1, $2, $3)`, tenantID, projectID, revision).Scan(&snapshot)
	if errors.Is(err, sql.ErrNoRows) {
		return definition, errs.Concealed("project_config_not_found", "项目配置版本不存在或无法访问")
	}
	if err != nil {
		return definition, err
	}
	if err := json.Unmarshal(snapshot, &definition); err != nil {
		return definition, err
	}
	definition.Revision = revision
	return definition, nil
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

func fieldFormulaKind(field fieldDef) string {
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

func walkFormulaFields(node formulaExpression, visit func(string) bool) bool {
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

func walkFormulaRollups(node formulaExpression, visit func(formulaRollupRef) bool) bool {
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

func formulaReadability(fields map[string]fieldDef, canRead func(string) bool) func(string) bool {
	return formulaReadabilityWithRollups(fields, canRead, nil)
}

func formulaReadabilityWithRollups(fields map[string]fieldDef, canRead func(string) bool, canReadRollup func(formulaRollupRef) bool) func(string) bool {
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

func evaluateFormulaFieldsWithRollups(fields []fieldDef, values map[string]json.RawMessage, canRead func(string) bool,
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

func evaluateFormulaFieldValues(fields []fieldDef, values map[string]json.RawMessage, canRead func(string) bool,
	rollups map[formulaRollupRef]formulaValue,
) map[string]formulaValue {
	byID := indexBy(fields, func(field fieldDef) string { return field.ID })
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

func evaluateFormulaExpression(node formulaExpression, lookup func(string) formulaValue, rollups map[formulaRollupRef]formulaValue) formulaValue {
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
	order := 0
	switch a.kind {
	case "number":
		if b.number == nil {
			return formulaValue{}
		}
		order = a.number.Cmp(b.number)
	case "boolean":
		return formulaBool(a.flag == b.flag)
	default:
		order = strings.Compare(a.text, b.text)
	}
	return formulaBool(op == "eq" && order == 0 || op == "gt" && order > 0 || op == "gte" && order >= 0 || op == "lt" && order < 0 || op == "lte" && order <= 0)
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

// Formula field catalog & projection.

func (access readAccess) formulaFields(ctx context.Context) (map[string][]fieldDef, error) {
	cache := access.formulaAccess
	if cache != nil && cache.byType != nil {
		return cache.byType, nil
	}
	type formulaField struct {
		typeID string
		field  fieldDef
	}
	rows, err := access.tx.QueryContext(ctx, `SELECT f.type_id, f.id, f.kind, f.formula FROM field_defs f
		WHERE f.tenant_id = $1 AND f.project_id = $2 AND EXISTS (
			SELECT 1 FROM field_defs computed WHERE (computed.tenant_id, computed.project_id, computed.type_id)
				= (f.tenant_id, f.project_id, f.type_id) AND computed.kind = 'formula') ORDER BY f.type_id, f.position`,
		access.tenantID(), access.projectID)
	if err != nil {
		return nil, err
	}
	items, err := platformdb.ScanRows(rows, func(row platformdb.RowScanner) (formulaField, error) {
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
	byType := make(map[string][]fieldDef)
	for _, item := range items {
		byType[item.typeID] = append(byType[item.typeID], item.field)
	}
	if cache != nil {
		cache.byType = byType
	}
	return byType, nil
}

func (access readAccess) prepareFormulaProjection(ctx context.Context, requested *[]string) (map[string][]fieldDef, []string, error) {
	if requested != nil && len(*requested) == 0 {
		return nil, nil, nil
	}
	kinds, err := access.formulaFields(ctx)
	if err != nil {
		return nil, nil, err
	}
	eligible := make(map[string][]fieldDef)
	var typeIDs []string
	for id, fields := range kinds {
		if requested == nil || slices.ContainsFunc(fields, func(field fieldDef) bool {
			return field.Kind == formulaFieldKind && slices.Contains(*requested, field.ID)
		}) {
			eligible[id] = fields
			typeIDs = append(typeIDs, id)
		}
	}
	slices.Sort(typeIDs)
	return eligible, typeIDs, nil
}

func (access readAccess) formulaRollupDefinitions(ctx context.Context) (map[string]projectRollup, error) {
	cache := access.formulaAccess
	if cache != nil && cache.rollups != nil {
		return cache.rollups, nil
	}
	var revision int64
	if err := access.tx.QueryRowContext(ctx, `SELECT COALESCE(current_config_revision, 0) FROM projects WHERE (tenant_id,id) = ($1,$2)`,
		access.tenantID(), access.projectID).Scan(&revision); err != nil {
		return nil, err
	}
	definition, err := loadProjectDefinition(ctx, access.tx, access.tenantID(), access.projectID, revision)
	if err != nil {
		return nil, err
	}
	definitions := indexBy(definition.Rollups, func(rollup projectRollup) string { return rollup.ID })
	if cache != nil {
		cache.rollups = definitions
	}
	return definitions, nil
}

type formulaProjectionRow struct {
	id       string
	typeID   string
	values   map[string]json.RawMessage
	readable map[string]bool
}

func (row formulaProjectionRow) canRead(id string) bool {
	return row.readable == nil || row.readable[id]
}

func requestedFormulaFields(fields []fieldDef, requested *[]string) []fieldDef {
	if requested == nil {
		return fields
	}
	byID := indexBy(fields, func(field fieldDef) string { return field.ID })
	needed := make(map[string]bool)
	var include func(string) bool
	include = func(id string) bool {
		field := byID[id]
		if field.Formula != nil && !needed[id] {
			needed[id] = true
			walkFormulaFields(field.Formula.Expression, include)
		}
		return true
	}
	for _, id := range *requested {
		include(id)
	}
	return slices.DeleteFunc(slices.Clone(fields), func(field fieldDef) bool { return field.Kind == formulaFieldKind && !needed[field.ID] })
}

func readableFormulaRollupRefs(fields []fieldDef, requested *[]string, canRead func(string) bool) map[formulaRollupRef]bool {
	byID := indexBy(fields, func(field fieldDef) string { return field.ID })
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
		if field.Formula != nil && (requested == nil || slices.Contains(*requested, field.ID)) && readable(field.ID) {
			collect(field.ID)
		}
	}
	return refs
}

func (access readAccess) projectQueryFormulas(ctx context.Context, rows []recordQueryRow, fields map[string][]fieldDef, requested *[]string, csv bool) error {
	if len(fields) == 0 || len(rows) == 0 {
		return nil
	}
	projection := make([]formulaProjectionRow, 0, len(rows))
	for _, row := range rows {
		if len(fields[row.TypeID]) == 0 {
			continue
		}
		projection = append(projection, queryFormulaProjectionRow(row))
	}
	if len(projection) == 0 {
		return nil
	}
	fieldsByType, rollups, err := access.prepareFormulaRows(ctx, projection, fields, requested)
	if err != nil {
		return err
	}
	for _, row := range projection {
		typeFields := fieldsByType[row.typeID]
		for _, field := range typeFields {
			if field.Kind == formulaFieldKind {
				delete(row.values, field.ID)
			}
		}
		computed := evaluateFormulaFieldsWithRollups(typeFields, row.values, row.canRead, rollups[row.id])
		if csv {
			for _, field := range typeFields {
				if field.Formula != nil && field.Formula.ResultKind == "number" {
					var exact string
					if value := computed[field.ID]; len(value) != 0 && json.Unmarshal(value, &exact) == nil && formulaNumberPattern.MatchString(exact) {
						computed[field.ID] = json.RawMessage(exact)
					}
				}
			}
		}
		maps.Copy(row.values, computed)
		if requested != nil {
			maps.DeleteFunc(row.values, func(id string, _ json.RawMessage) bool { return !slices.Contains(*requested, id) })
		}
	}
	return nil
}

func (access readAccess) projectQueryFormulaOperands(ctx context.Context, rows []recordQueryRow, fields map[string][]fieldDef, requested *[]string) error {
	projection := make([]formulaProjectionRow, len(rows))
	for i, row := range rows {
		projection[i] = queryFormulaProjectionRow(row)
	}
	fieldsByType, rollups, err := access.prepareFormulaRows(ctx, projection, fields, requested)
	if err != nil {
		return err
	}
	for i, row := range projection {
		operands := make(map[string]json.RawMessage)
		for id, value := range evaluateFormulaFieldValues(fieldsByType[row.typeID], row.values, row.canRead, rollups[row.id]) {
			if requested == nil || slices.Contains(*requested, id) {
				operands[id] = encodeFormulaValue(value, false)
			}
		}
		rows[i].Values = operands
	}
	return nil
}

func queryFormulaProjectionRow(row recordQueryRow) formulaProjectionRow {
	readable := make(map[string]bool, len(row.formulaReadable))
	for _, id := range row.formulaReadable {
		readable[id] = true
	}
	return formulaProjectionRow{id: row.ID, typeID: row.TypeID, values: row.Values, readable: readable}
}

func (access readAccess) prepareFormulaRows(ctx context.Context, rows []formulaProjectionRow, kinds map[string][]fieldDef,
	requested *[]string,
) (map[string][]fieldDef, map[string]map[formulaRollupRef]formulaValue, error) {
	fieldsByType := make(map[string][]fieldDef)
	for _, row := range rows {
		if _, ok := fieldsByType[row.typeID]; !ok {
			fieldsByType[row.typeID] = requestedFormulaFields(kinds[row.typeID], requested)
		}
	}
	rollups, err := access.projectedFormulaRollups(ctx, rows, fieldsByType, requested)
	return fieldsByType, rollups, err
}

func (access readAccess) projectedFormulaRollups(ctx context.Context, rows []formulaProjectionRow, kinds map[string][]fieldDef,
	requested *[]string,
) (map[string]map[formulaRollupRef]formulaValue, error) {
	targets := make(map[string]map[string][]formulaRollupRef)
	for _, row := range rows {
		for ref := range readableFormulaRollupRefs(kinds[row.typeID], requested, row.canRead) {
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
			results, err := calculateRecordRollups(ctx, access, ids, definition)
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

type calculatedRecordRollup struct {
	id       string
	value    json.RawMessage
	overflow bool
	withheld bool
}

type rollupPair struct {
	originID  string
	currentID string
}

const rollupCandidateColumns = `candidate.id, candidate.tenant_id, candidate.project_id, candidate.type_id,
	candidate.archived_at, candidate.deleted_at, candidate.created_by_member_id, candidate.attributes`

func calculateRecordRollups(ctx context.Context, access readAccess, recordIDs []string, definition projectRollup) ([]calculatedRecordRollup, error) {
	tenantID := access.tenantID()
	memberID := access.memberID()
	originQuery := `SELECT r.id FROM unnest($3::uuid[]) requested(id)
		JOIN records r ON (r.tenant_id, r.project_id, r.type_id, r.id) = ($1, $2, $4, requested.id)
		WHERE ` + authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(5), authzsql.Param(6), authzsql.Active)
	rows, err := access.tx.QueryContext(ctx, originQuery, tenantID, access.projectID, recordIDs, definition.SourceTypeID, memberID, access.admin)
	if err != nil {
		return nil, err
	}
	origins, err := platformdb.ScanRows(rows, scanString)
	if err != nil || len(origins) == 0 {
		return nil, err
	}
	overflow := make(map[string]bool, len(origins))
	pairs := make([]rollupPair, 0, len(origins))
	for _, id := range origins {
		pairs = append(pairs, rollupPair{originID: id, currentID: id})
	}
	for _, hop := range definition.Path {
		if len(pairs) == 0 {
			break
		}
		nextPairs, err := runRollupHop(ctx, access, pairs, hop)
		if err != nil {
			return nil, err
		}
		counts := make(map[string]int, len(origins))
		for _, pair := range nextPairs {
			counts[pair.originID]++
		}
		filtered := nextPairs[:0]
		for _, pair := range nextPairs {
			if counts[pair.originID] > maxRollupHopRecords {
				overflow[pair.originID] = true
				continue
			}
			filtered = append(filtered, pair)
		}
		pairs = filtered
	}
	activeOrigins := make([]string, 0, len(origins))
	for _, id := range origins {
		if !overflow[id] {
			activeOrigins = append(activeOrigins, id)
		}
	}
	aggByOrigin, err := aggregateRollupTerminals(ctx, access, activeOrigins, pairs, definition)
	if err != nil {
		return nil, err
	}
	results := make([]calculatedRecordRollup, 0, len(origins))
	for _, id := range origins {
		if overflow[id] {
			results = append(results, calculatedRecordRollup{id: id, overflow: true})
			continue
		}
		results = append(results, aggByOrigin[id])
	}
	return results, nil
}

func runRollupHop(ctx context.Context, access readAccess, pairs []rollupPair, hop projectRollupHop) ([]rollupPair, error) {
	tenantID := access.tenantID()
	memberID := access.memberID()
	originIDs := make([]string, len(pairs))
	currentIDs := make([]string, len(pairs))
	for i, pair := range pairs {
		originIDs[i] = pair.originID
		currentIDs[i] = pair.currentID
	}
	limit := maxRollupHopRecords + 1
	var rows *sql.Rows
	var err error
	switch hop.Kind {
	case rollupChildrenHop:
		query := `WITH inputs AS (
			SELECT origin_id, current_id FROM unnest($3::uuid[], $4::uuid[]) AS t(origin_id, current_id)
		)
		SELECT origin.origin_id, reached.id
		FROM (SELECT DISTINCT origin_id FROM inputs) origin
		CROSS JOIN LATERAL (
			SELECT r.id FROM (
				SELECT DISTINCT edge.id
				FROM inputs previous
				JOIN tasks edge ON (edge.tenant_id, edge.project_id, edge.owner_id) = ($1, $2, previous.current_id)
				WHERE previous.origin_id = origin.origin_id
			) reachable
			JOIN LATERAL (
				SELECT ` + rollupCandidateColumns + `
				FROM records candidate
				WHERE (candidate.tenant_id, candidate.project_id, candidate.type_id, candidate.id) = ($1, $2, $5, reachable.id)
				LIMIT 1
			) r ON true
			WHERE ` + authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(6), authzsql.Param(7), authzsql.Active) + `
			LIMIT $8
		) reached`
		rows, err = access.tx.QueryContext(ctx, query, tenantID, access.projectID, originIDs, currentIDs, hop.TypeID, memberID, access.admin, limit)
	case rollupDescendantsHop:
		query := `WITH inputs AS (
			SELECT origin_id, current_id FROM unnest($3::uuid[], $4::uuid[]) AS t(origin_id, current_id)
		)
		SELECT origin.origin_id, reached.id
		FROM (SELECT DISTINCT origin_id FROM inputs) origin
		CROSS JOIN LATERAL (
			WITH RECURSIVE walk(frontier, seen, depth) AS (
				SELECT ARRAY(SELECT current_id FROM inputs WHERE origin_id = origin.origin_id), ARRAY[]::uuid[], 0
				UNION ALL
				SELECT next.ids, walk.seen || next.ids, walk.depth + 1
				FROM walk CROSS JOIN LATERAL (
					SELECT ARRAY(
						SELECT r.id FROM record_links edge
						JOIN LATERAL (
							SELECT ` + rollupCandidateColumns + ` FROM records candidate
							WHERE (candidate.tenant_id, candidate.project_id) = ($1, $2)
								AND candidate.id >= edge.target_id
							ORDER BY candidate.id
							LIMIT 1
						) r ON (r.id, r.type_id) = (edge.target_id, edge.target_type_id)
						LEFT JOIN unnest(walk.seen) visited(id) ON visited.id = r.id
						WHERE (edge.tenant_id, edge.project_id) = ($1, $2)
							AND edge.hierarchy AND edge.source_id = ANY(walk.frontier)
							AND edge.relation_id COLLATE "C" = ANY($5::text[])
							AND visited.id IS NULL AND ` + authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(6), authzsql.Param(7), authzsql.Active) + `
						LIMIT ($8::integer - cardinality(walk.seen))
					) AS ids OFFSET 0
				) next
				WHERE walk.depth < 10 AND cardinality(walk.seen) < $8 AND cardinality(next.ids) > 0
			)
			SELECT unnest(deepest.seen) AS id FROM (SELECT seen FROM walk ORDER BY depth DESC LIMIT 1) deepest
		) reached`
		rows, err = access.tx.QueryContext(ctx, query, tenantID, access.projectID, originIDs, currentIDs, hop.RelationIDs, memberID, access.admin, limit)
	default:
		if hop.Direction == rollupReverse {
			query := `WITH inputs AS (
				SELECT origin_id, current_id FROM unnest($3::uuid[], $4::uuid[]) AS t(origin_id, current_id)
			)
			SELECT origin.origin_id, reached.id
			FROM (SELECT DISTINCT origin_id FROM inputs) origin
			CROSS JOIN LATERAL (
				SELECT r.id FROM (
					SELECT DISTINCT edge.source_id AS id, edge.source_type_id AS type_id
					FROM inputs previous
					JOIN record_links edge ON (edge.tenant_id, edge.project_id, edge.relation_id, edge.target_id) = ($1, $2, $5, previous.current_id)
					WHERE previous.origin_id = origin.origin_id
				) reachable
				JOIN LATERAL (
					SELECT ` + rollupCandidateColumns + `
					FROM records candidate
					WHERE (candidate.tenant_id, candidate.project_id, candidate.type_id, candidate.id) = ($1, $2, reachable.type_id, reachable.id)
					LIMIT 1
				) r ON true
				WHERE ` + authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(6), authzsql.Param(7), authzsql.Active) + `
				LIMIT $8
			) reached`
			rows, err = access.tx.QueryContext(ctx, query, tenantID, access.projectID, originIDs, currentIDs, hop.RelationID, memberID, access.admin, limit)
		} else {
			query := `WITH inputs AS (
				SELECT origin_id, current_id FROM unnest($3::uuid[], $4::uuid[]) AS t(origin_id, current_id)
			)
			SELECT origin.origin_id, reached.id
			FROM (SELECT DISTINCT origin_id FROM inputs) origin
			CROSS JOIN LATERAL (
				SELECT r.id FROM (
					SELECT DISTINCT edge.target_id AS id, edge.target_type_id AS type_id
					FROM inputs previous
					JOIN record_links edge ON (edge.tenant_id, edge.project_id, edge.relation_id, edge.source_id) = ($1, $2, $5, previous.current_id)
					WHERE previous.origin_id = origin.origin_id
				) reachable
				JOIN LATERAL (
					SELECT ` + rollupCandidateColumns + `
					FROM records candidate
					WHERE (candidate.tenant_id, candidate.project_id, candidate.type_id, candidate.id) = ($1, $2, reachable.type_id, reachable.id)
					LIMIT 1
				) r ON true
				WHERE ` + authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(6), authzsql.Param(7), authzsql.Active) + `
				LIMIT $8
			) reached`
			rows, err = access.tx.QueryContext(ctx, query, tenantID, access.projectID, originIDs, currentIDs, hop.RelationID, memberID, access.admin, limit)
		}
	}
	if err != nil {
		return nil, err
	}
	return platformdb.ScanRows(rows, func(row platformdb.RowScanner) (rollupPair, error) {
		var pair rollupPair
		err := row.Scan(&pair.originID, &pair.currentID)
		return pair, err
	})
}

func aggregateRollupTerminals(ctx context.Context, access readAccess, origins []string, pairs []rollupPair, definition projectRollup) (map[string]calculatedRecordRollup, error) {
	results := make(map[string]calculatedRecordRollup, len(origins))
	if len(origins) == 0 {
		return results, nil
	}
	tenantID := access.tenantID()
	memberID := access.memberID()
	pairOrigins := make([]string, len(pairs))
	pairTargets := make([]string, len(pairs))
	for i, pair := range pairs {
		pairOrigins[i] = pair.originID
		pairTargets[i] = pair.currentID
	}
	var rows *sql.Rows
	var err error
	switch definition.Operation {
	case rollupCount:
		for _, id := range origins {
			results[id] = calculatedRecordRollup{id: id, value: json.RawMessage("0")}
		}
		counts := make(map[string]int64, len(origins))
		for _, pair := range pairs {
			counts[pair.originID]++
		}
		for id, count := range counts {
			results[id] = calculatedRecordRollup{id: id, value: json.RawMessage(strconv.FormatInt(count, 10))}
		}
		return results, nil
	case rollupSum:
		query := `WITH terminal AS (
			SELECT origin_id, target_id FROM unnest($4::uuid[], $5::uuid[]) AS t(origin_id, target_id)
		)
		SELECT origin.id,
			COALESCE(bool_or(NOT grant_check.readable), false) AS withheld,
			CASE WHEN NOT COALESCE(bool_or(NOT grant_check.readable), false) THEN
				to_jsonb(sum(CASE WHEN grant_check.readable AND jsonb_typeof(r.attributes->$6::text) = 'number'
					THEN (r.attributes->>$6::text)::numeric END))::text
			END AS value
		FROM unnest($3::uuid[]) AS origin(id)
		LEFT JOIN terminal ON terminal.origin_id = origin.id
		LEFT JOIN records r ON (r.tenant_id, r.project_id, r.id) = ($1, $2, terminal.target_id)
		LEFT JOIN field_defs measure ON (measure.tenant_id, measure.project_id, measure.type_id, measure.id)
			= (r.tenant_id, r.project_id, r.type_id, $6::text) AND measure.kind = 'number'
		LEFT JOIN LATERAL (
			SELECT (measure.id IS NOT NULL AND ` + authzsql.FieldReadable(authzsql.Table("r"), authzsql.Table("measure"), authzsql.Param(7), authzsql.Param(8)) + `) AS readable
		) grant_check ON r.id IS NOT NULL
		GROUP BY origin.id`
		rows, err = access.tx.QueryContext(ctx, query, tenantID, access.projectID, origins, pairOrigins, pairTargets, definition.FieldID, memberID, access.admin)
	case rollupStatusCount:
		query := `WITH terminal AS (
			SELECT origin_id, target_id FROM unnest($4::uuid[], $5::uuid[]) AS t(origin_id, target_id)
		)
		SELECT origin.id, false AS withheld,
			jsonb_build_object(
				'todo', count(*) FILTER (WHERE pinned_status.category = 'todo'),
				'inProgress', count(*) FILTER (WHERE pinned_status.category = 'in_progress'),
				'done', count(*) FILTER (WHERE pinned_status.category = 'done')
			)::text AS value
		FROM unnest($3::uuid[]) AS origin(id)
		LEFT JOIN terminal ON terminal.origin_id = origin.id
		LEFT JOIN records r ON (r.tenant_id, r.project_id, r.id) = ($1, $2, terminal.target_id)
		LEFT JOIN project_record_flows flow ON (flow.tenant_id, flow.project_id, flow.config_revision, flow.type_id, flow.flow_key)
			= (r.tenant_id, r.project_id, r.flow_config_revision, r.type_id, r.flow_key)
		LEFT JOIN LATERAL (
			SELECT candidates.definition->>'category' AS category
			FROM jsonb_array_elements(flow.snapshot->'statuses') AS candidates(definition)
			WHERE candidates.definition->>'id' = r.status LIMIT 1
		) pinned_status ON flow.tenant_id IS NOT NULL
		GROUP BY origin.id`
		rows, err = access.tx.QueryContext(ctx, query, tenantID, access.projectID, origins, pairOrigins, pairTargets)
	default:
		return nil, errs.Invalid("invalid_project_rollup", "不支持的汇总计算方式")
	}
	if err != nil {
		return nil, err
	}
	scanned, err := platformdb.ScanRows(rows, func(row platformdb.RowScanner) (calculatedRecordRollup, error) {
		var item calculatedRecordRollup
		var value *string
		if err := row.Scan(&item.id, &item.withheld, &value); err != nil {
			return calculatedRecordRollup{}, err
		}
		if !item.withheld {
			item.value = json.RawMessage("null")
			if value != nil {
				item.value = json.RawMessage(*value)
			}
		}
		return item, nil
	})
	if err != nil {
		return nil, err
	}
	for _, item := range scanned {
		results[item.id] = item
	}
	return results, nil
}

// Formula query planning, operand evaluation, and SQL ranking.

type formulaQueryPlan struct {
	filter      *RecordQueryFilter
	sort        *RecordFormulaSort
	fields      map[string]recordFilterField
	ids         []string
	typeID      string
	computed    []compiledFilterNode
	hasComputed bool
}

func formulaQueryLimit() error {
	return errs.Invalid("formula_query_limit", "公式查询范围过大，请先缩小工作项范围后重试")
}

func (plan *formulaQueryPlan) formulaOperands(ctx context.Context, access readAccess, ids []string) (string, error) {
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
	eligible, formulaTypeIDs, err := access.prepareFormulaProjection(ctx, &plan.ids)
	if err != nil {
		return "", err
	}
	var encoded bytes.Buffer
	encoded.WriteByte('[')
	for batch := range slices.Chunk(ids, formulaQueryBatchSize) {
		rows, err := readProjectedRowsByIDs(ctx, access, batch, &dependencyIDs, formulaTypeIDs, false)
		if err != nil {
			return "", err
		}
		if err := access.projectQueryFormulaOperands(ctx, rows, eligible, &plan.ids); err != nil {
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

func formulaRankedRecordIDsSQL(ctx context.Context, access readAccess, fplan *formulaQueryPlan, operands string, order recordQueryOrder) ([]string, error) {
	tenantID, projectID, memberID, admin := access.tenantID(), access.projectID, access.memberID(), access.admin
	visibleR := authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(3), authzsql.Param(4), authzsql.Active)

	var (
		rows *sql.Rows
		err  error
	)
	if !fplan.hasComputed {
		// All native filter criteria were already enforced in queryCandidateIDs inside the same read-only transaction.
		base := `SELECT r.id FROM records r
			JOIN jsonb_to_recordset($5::jsonb) AS computed(id uuid, "values" jsonb) ON r.id = computed.id
			WHERE r.tenant_id = $1 AND r.project_id = $2 AND ` + visibleR
		if fplan.sort != nil {
			sortFieldID := fplan.sort.FieldID
			kind := fplan.fields[sortFieldID].kind
			desc := fplan.sort.Direction == "desc"
			switch {
			case kind == "number" && desc:
				rows, err = access.tx.QueryContext(ctx, base+` ORDER BY (computed.values->>$6::text)::numeric DESC NULLS LAST, r.id ASC`,
					tenantID, projectID, memberID, admin, operands, sortFieldID)
			case kind == "number":
				rows, err = access.tx.QueryContext(ctx, base+` ORDER BY (computed.values->>$6::text)::numeric ASC NULLS LAST, r.id ASC`,
					tenantID, projectID, memberID, admin, operands, sortFieldID)
			case kind == "boolean" && desc:
				rows, err = access.tx.QueryContext(ctx, base+` ORDER BY (computed.values->>$6::text)::boolean DESC NULLS LAST, r.id ASC`,
					tenantID, projectID, memberID, admin, operands, sortFieldID)
			case kind == "boolean":
				rows, err = access.tx.QueryContext(ctx, base+` ORDER BY (computed.values->>$6::text)::boolean ASC NULLS LAST, r.id ASC`,
					tenantID, projectID, memberID, admin, operands, sortFieldID)
			case desc:
				rows, err = access.tx.QueryContext(ctx, base+` ORDER BY (computed.values->>$6::text) COLLATE "C" DESC NULLS LAST, r.id ASC`,
					tenantID, projectID, memberID, admin, operands, sortFieldID)
			default:
				rows, err = access.tx.QueryContext(ctx, base+` ORDER BY (computed.values->>$6::text) COLLATE "C" ASC NULLS LAST, r.id ASC`,
					tenantID, projectID, memberID, admin, operands, sortFieldID)
			}
		} else {
			switch order.sort {
			case recordQueryCreatedAsc:
				rows, err = access.tx.QueryContext(ctx, base+` ORDER BY r.created_at ASC, r.id ASC`,
					tenantID, projectID, memberID, admin, operands)
			case recordQueryTitleAsc:
				rows, err = access.tx.QueryContext(ctx, base+` ORDER BY lower(r.title) COLLATE "C" ASC, r.id ASC`,
					tenantID, projectID, memberID, admin, operands)
			case recordQueryTitleDesc:
				rows, err = access.tx.QueryContext(ctx, base+` ORDER BY lower(r.title) COLLATE "C" DESC, r.id DESC`,
					tenantID, projectID, memberID, admin, operands)
			default:
				rows, err = access.tx.QueryContext(ctx, base+` ORDER BY r.created_at DESC, r.id DESC`,
					tenantID, projectID, memberID, admin, operands)
			}
		}
		if err != nil {
			return nil, err
		}
		return platformdb.ScanRows(rows, scanString)
	}

	computedJSON, err := json.Marshal(fplan.computed)
	if err != nil {
		return nil, err
	}
	filterReadR := authzsql.FieldReadable(authzsql.Table("r"), authzsql.Table("filter_field"), authzsql.Param(3), authzsql.Param(4))
	filterExpr := `(` +
		sqlFilterNodesCTERef +
		sqlFilterLeafComputedBodyPrefix + filterReadR + sqlFilterLeafComputedBody + sqlFilterNodesRollupSuffix + `)`

	base := `WITH filter_nodes AS MATERIALIZED (
		SELECT
			(el->>'idx')::int AS idx,
			(el->>'parent')::int AS parent,
			(el->>'depth')::int AS depth,
			el->>'op' AS op,
			COALESCE((el->>'formula')::boolean, false) AS formula,
			el->>'fieldId' AS field_id,
			el->>'fieldKind' AS field_kind,
			el->>'jsonKind' AS json_kind,
			el->>'operator' AS operator,
			el->'value' AS val,
			COALESCE(el->>'valueText', '') AS val_text
		FROM jsonb_array_elements($6::jsonb) AS el
	)
	SELECT r.id FROM records r
		JOIN jsonb_to_recordset($5::jsonb) AS computed(id uuid, "values" jsonb) ON r.id = computed.id
		WHERE r.tenant_id = $1 AND r.project_id = $2 AND ` + visibleR + ` AND ` + filterExpr

	if fplan.sort != nil {
		sortFieldID := fplan.sort.FieldID
		kind := fplan.fields[sortFieldID].kind
		desc := fplan.sort.Direction == "desc"
		switch {
		case kind == "number" && desc:
			rows, err = access.tx.QueryContext(ctx, base+` ORDER BY (computed.values->>$7::text)::numeric DESC NULLS LAST, r.id ASC`,
				tenantID, projectID, memberID, admin, operands, string(computedJSON), sortFieldID)
		case kind == "number":
			rows, err = access.tx.QueryContext(ctx, base+` ORDER BY (computed.values->>$7::text)::numeric ASC NULLS LAST, r.id ASC`,
				tenantID, projectID, memberID, admin, operands, string(computedJSON), sortFieldID)
		case kind == "boolean" && desc:
			rows, err = access.tx.QueryContext(ctx, base+` ORDER BY (computed.values->>$7::text)::boolean DESC NULLS LAST, r.id ASC`,
				tenantID, projectID, memberID, admin, operands, string(computedJSON), sortFieldID)
		case kind == "boolean":
			rows, err = access.tx.QueryContext(ctx, base+` ORDER BY (computed.values->>$7::text)::boolean ASC NULLS LAST, r.id ASC`,
				tenantID, projectID, memberID, admin, operands, string(computedJSON), sortFieldID)
		case desc:
			rows, err = access.tx.QueryContext(ctx, base+` ORDER BY (computed.values->>$7::text) COLLATE "C" DESC NULLS LAST, r.id ASC`,
				tenantID, projectID, memberID, admin, operands, string(computedJSON), sortFieldID)
		default:
			rows, err = access.tx.QueryContext(ctx, base+` ORDER BY (computed.values->>$7::text) COLLATE "C" ASC NULLS LAST, r.id ASC`,
				tenantID, projectID, memberID, admin, operands, string(computedJSON), sortFieldID)
		}
	} else {
		switch order.sort {
		case recordQueryCreatedAsc:
			rows, err = access.tx.QueryContext(ctx, base+` ORDER BY r.created_at ASC, r.id ASC`,
				tenantID, projectID, memberID, admin, operands, string(computedJSON))
		case recordQueryTitleAsc:
			rows, err = access.tx.QueryContext(ctx, base+` ORDER BY lower(r.title) COLLATE "C" ASC, r.id ASC`,
				tenantID, projectID, memberID, admin, operands, string(computedJSON))
		case recordQueryTitleDesc:
			rows, err = access.tx.QueryContext(ctx, base+` ORDER BY lower(r.title) COLLATE "C" DESC, r.id DESC`,
				tenantID, projectID, memberID, admin, operands, string(computedJSON))
		default:
			rows, err = access.tx.QueryContext(ctx, base+` ORDER BY r.created_at DESC, r.id DESC`,
				tenantID, projectID, memberID, admin, operands, string(computedJSON))
		}
	}
	if err != nil {
		return nil, err
	}
	return platformdb.ScanRows(rows, scanString)
}
