package workitem

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"maps"
	"slices"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configengine"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	formulaexpr "github.com/AsterLabsHQ/aster-server/internal/biz/formula"
	workitemquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/workitem"
	"github.com/AsterLabsHQ/aster-server/internal/data/authzread"
	"github.com/AsterLabsHQ/aster-server/internal/data/authzsql"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
)

type fieldDef struct {
	ID                    string               `json:"id"`
	Name                  string               `json:"name,omitempty"`
	Kind                  string               `json:"kind"`
	Formula               *formulaDefinition   `json:"formula,omitempty"`
	Options               []configmodel.Option `json:"options,omitempty"`
	OptionPaths           map[string]string    `json:"-"`
	ImportableOptionPaths map[string]string    `json:"-"`
	ReadRoleIDs           []string             `json:"readRoleIds,omitempty"`
	ReadGroupIDs          []string             `json:"readGroupIds,omitempty"`
}

type (
	formulaDefinition = configmodel.FormulaDefinition
	formulaExpression = configmodel.FormulaExpression
	formulaRollupRef  = formulaexpr.RollupRef
	formulaValue      = formulaexpr.Value
	projectRollup     = configmodel.ProjectRollup
)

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
	ID      string               `json:"id"`
	Name    string               `json:"name"`
	Kind    string               `json:"kind"`
	Options []configmodel.Option `json:"options,omitempty"`
	Formula *formulaDefinition   `json:"formula,omitempty"`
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

func fieldSpecs(fields []fieldDef) []formulaexpr.FieldSpec {
	specs := make([]formulaexpr.FieldSpec, len(fields))
	for i, field := range fields {
		specs[i] = formulaexpr.FieldSpec{ID: field.ID, Kind: field.Kind, Formula: field.Formula}
	}
	return specs
}

func isFormulaResultKind(kind string) bool { return formulaexpr.IsResultKind(kind) }

func walkFormulaFields(node formulaExpression, visit func(string) bool) bool {
	return formulaexpr.WalkFields(node, visit)
}

func evaluateFormulaFieldsWithRollups(fields []fieldDef, values map[string]json.RawMessage, canRead func(string) bool,
	rollups map[formulaRollupRef]formulaValue,
) map[string]json.RawMessage {
	return formulaexpr.EvaluateFieldsWithRollups(fieldSpecs(fields), values, canRead, rollups)
}

func evaluateFormulaFieldValues(fields []fieldDef, values map[string]json.RawMessage, canRead func(string) bool,
	rollups map[formulaRollupRef]formulaValue,
) map[string]formulaValue {
	return formulaexpr.EvaluateFieldValues(fieldSpecs(fields), values, canRead, rollups)
}

func encodeFormulaValue(value formulaValue, quoteNumber bool) json.RawMessage {
	return formulaexpr.EncodeValue(value, quoteNumber)
}

// Formula field catalog & projection.
func (access readAccess) formulaFields(ctx context.Context) (map[string][]fieldDef, error) {
	cache := access.formulaAccess
	if cache != nil && cache.byType != nil {
		return cache.byType, nil
	}
	specsByType, err := authzread.LoadProjectFormulaFields(ctx, access.tx, access.tenantID(), access.projectID)
	if err != nil {
		return nil, err
	}
	byType := make(map[string][]fieldDef, len(specsByType))
	for typeID, specs := range specsByType {
		defs := make([]fieldDef, len(specs))
		for i, spec := range specs {
			defs[i] = fieldDef{ID: spec.ID, Kind: spec.Kind, Formula: spec.Formula}
		}
		byType[typeID] = defs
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
			return field.Kind == workitemquery.FormulaFieldKind && slices.Contains(*requested, field.ID)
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
	definitions, err := authzread.LoadProjectRollups(ctx, access.tx, access.tenantID(), access.projectID)
	if err != nil {
		return nil, err
	}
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
	selected := formulaexpr.RequestedFields(fieldSpecs(fields), requested)
	keep := make(map[string]bool, len(selected))
	for _, spec := range selected {
		keep[spec.ID] = true
	}
	out := make([]fieldDef, 0, len(selected))
	for _, field := range fields {
		if keep[field.ID] {
			out = append(out, field)
		}
	}
	return out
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
			if field.Kind == workitemquery.FormulaFieldKind {
				delete(row.values, field.ID)
			}
		}
		computed := evaluateFormulaFieldsWithRollups(typeFields, row.values, row.canRead, rollups[row.id])
		if csv {
			for _, field := range typeFields {
				if field.Formula != nil && field.Formula.ResultKind == "number" {
					var exact string
					if value := computed[field.ID]; len(value) != 0 && json.Unmarshal(value, &exact) == nil && formulaexpr.NumberPattern.MatchString(exact) {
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
		for ref := range formulaexpr.ReadableRollupRefs(fieldSpecs(kinds[row.typeID]), row.canRead, requested) {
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
	scope := authzread.RollupScope{
		TenantID:  access.tenantID(),
		ProjectID: access.projectID,
		MemberID:  access.memberID(),
		Admin:     access.admin,
	}
	requests := make([]authzread.RollupRequest, 0, len(targets))
	for _, id := range slices.Sorted(maps.Keys(targets)) {
		if definition, exists := definitions[id]; exists {
			requests = append(requests, authzread.RollupRequest{Definition: definition, IDs: slices.Sorted(maps.Keys(targets[id]))})
		}
	}
	batch, err := authzread.CalculateRollups(ctx, access.tx, scope, requests, true)
	if err != nil {
		return nil, err
	}
	values := make(map[string]map[formulaRollupRef]formulaValue)
	for i, results := range batch {
		definition := requests[i].Definition
		byRecord := targets[definition.ID]
		for _, result := range results {
			if result.Overflow || result.Withheld {
				continue
			}
			for _, ref := range byRecord[result.ID] {
				value, available := formulaexpr.DecodeProjectedRollupJSON(definition.Operation, ref, result.Value)
				if available {
					if values[result.ID] == nil {
						values[result.ID] = make(map[formulaRollupRef]formulaValue)
					}
					values[result.ID][ref] = value
				}
			}
		}
	}
	return values, nil
}

// Formula query planning, operand evaluation, and SQL ranking.
type formulaQueryPlan struct {
	filter      *workitemquery.RecordQueryFilter
	sort        *workitemquery.RecordFormulaSort
	fields      map[string]configengine.RecordFilterField
	ids         []string
	typeID      string
	computed    []configengine.CompiledRecordFilterNode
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
	rows, err := readProjectedRowsByIDs(ctx, access, ids, &dependencyIDs, formulaTypeIDs, operandProjection)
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
		if encoded.Len()+len(entry)+2 > workitemquery.MaxFormulaQueryBytes {
			return "", formulaQueryLimit()
		}
		if encoded.Len() > 1 {
			encoded.WriteByte(',')
		}
		encoded.Write(entry)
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
			kind := fplan.fields[sortFieldID].Kind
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
			case workitemquery.RecordQueryCreatedAsc:
				rows, err = access.tx.QueryContext(ctx, base+` ORDER BY r.created_at ASC, r.id ASC`,
					tenantID, projectID, memberID, admin, operands)
			case workitemquery.RecordQueryTitleAsc:
				rows, err = access.tx.QueryContext(ctx, base+` ORDER BY lower(r.title) COLLATE "C" ASC, r.id ASC`,
					tenantID, projectID, memberID, admin, operands)
			case workitemquery.RecordQueryTitleDesc:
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
			COALESCE(el->>'valueText', '') AS val_text,
			COALESCE(el->>'part', '') AS part,
			COALESCE(el->>'zone', '') AS zone
		FROM jsonb_array_elements($6::jsonb) AS el
	)
	SELECT r.id FROM records r
		JOIN jsonb_to_recordset($5::jsonb) AS computed(id uuid, "values" jsonb) ON r.id = computed.id
		WHERE r.tenant_id = $1 AND r.project_id = $2 AND ` + visibleR + ` AND ` + filterExpr

	if fplan.sort != nil {
		sortFieldID := fplan.sort.FieldID
		kind := fplan.fields[sortFieldID].Kind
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
		case workitemquery.RecordQueryCreatedAsc:
			rows, err = access.tx.QueryContext(ctx, base+` ORDER BY r.created_at ASC, r.id ASC`,
				tenantID, projectID, memberID, admin, operands, string(computedJSON))
		case workitemquery.RecordQueryTitleAsc:
			rows, err = access.tx.QueryContext(ctx, base+` ORDER BY lower(r.title) COLLATE "C" ASC, r.id ASC`,
				tenantID, projectID, memberID, admin, operands, string(computedJSON))
		case workitemquery.RecordQueryTitleDesc:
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
