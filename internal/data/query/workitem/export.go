package workitem

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/csv"
	"encoding/json"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/xuri/excelize/v2"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	workitemquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/workitem"
	"github.com/AsterLabsHQ/aster-server/internal/data/authzsql"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
)

var exportColumnTitles = map[string]string{
	workitemquery.ColID:        "工作项 ID",
	workitemquery.ColCode:      "展示编号",
	workitemquery.ColTitle:     "名称",
	workitemquery.ColType:      "工作项类型 ID",
	workitemquery.ColStatus:    "状态 ID",
	workitemquery.ColParent:    "父工作项",
	workitemquery.ColAssignees: "执行成员 ID",
	workitemquery.ColSchedule:  "排期",
}

func isExportSpecialColumn(id string) bool {
	if _, builtin := exportColumnTitles[id]; builtin {
		return true
	}
	return strings.HasPrefix(id, workitemquery.RelationColPrefix) ||
		strings.HasPrefix(id, workitemquery.RelationReversePrefix) ||
		strings.HasPrefix(id, workitemquery.CrossSpaceColPrefix)
}

func normalizeExportFormat(format string) (string, error) {
	format = strings.ToLower(strings.TrimSpace(format))
	if format == "" {
		return workitemquery.FormatCSV, nil
	}
	if format != workitemquery.FormatCSV && format != workitemquery.FormatXLSX {
		return "", errs.Invalid("invalid_import_format", "文件格式仅支持 xlsx 或 csv")
	}
	return format, nil
}

func normalizeRecordExport(input *workitemquery.RecordExportInput) (workitemquery.RecordQueryInput, string, error) {
	format, err := normalizeExportFormat(input.Format)
	if err != nil {
		return workitemquery.RecordQueryInput{}, "", err
	}
	input.Format = format
	if input.RecordIDs != nil {
		if input.Query != nil || len(input.RecordIDs) == 0 || !validRecordIDs(input.RecordIDs, workitemquery.MaxRecordExportRows) {
			return workitemquery.RecordQueryInput{}, "", errs.Invalid("invalid_record_export", "请选择至多 5000 个不同的工作项，或按查询条件导出")
		}
	} else if input.OmitUnavailable {
		return workitemquery.RecordQueryInput{}, "", errs.Invalid("invalid_record_export", "仅按工作项标识导出时可忽略不可用的记录")
	}
	if input.Columns == nil {
		if input.Importable {
			input.Columns = []string{workitemquery.ColID, workitemquery.ColCode, workitemquery.ColTitle}
		} else {
			input.Columns = []string{workitemquery.ColTitle}
		}
	}
	if len(input.Columns) == 0 || !validDefinitionIDs(input.Columns, 84) {
		return workitemquery.RecordQueryInput{}, "", errs.Invalid("invalid_record_export", "请选择 1 至 84 个不同的导出列")
	}
	var query workitemquery.RecordQueryInput
	if input.Query != nil {
		query = *input.Query
		if query.Cursor != "" || query.Limit != 0 || query.FieldIDs != nil || query.IncludeTotal {
			return workitemquery.RecordQueryInput{}, "", errs.Invalid("invalid_record_export", "导出查询不能指定分页、总数或字段投影")
		}
	}
	query.Limit = workitemquery.RecordExportPageSize
	if err := normalizeRecordQuery(&query); err != nil {
		return workitemquery.RecordQueryInput{}, "", err
	}
	fields := make([]string, 0, len(input.Columns))
	for _, id := range input.Columns {
		if !isExportSpecialColumn(id) {
			fields = append(fields, id)
		}
	}
	query.FieldIDs = &fields
	return query, format, nil
}

// recordExportLimits bounds one file. A direct export answers a request; a
// background export may take longer.
type recordExportLimits struct {
	rows, bytes, page int
	background        bool
	// progress receives the rows written so far and the rows of the file.
	progress workitemquery.ExportProgress
}

var directExportLimits = recordExportLimits{
	rows: workitemquery.MaxRecordExportRows, bytes: workitemquery.MaxRecordExportBytes, page: workitemquery.RecordExportPageSize,
}

func (limits recordExportLimits) tooManyRows() error {
	if limits.background {
		return errs.Invalid("record_export_limit", "查询命中的可导出工作项超过 50000 条，请缩小范围后重试")
	}
	return errs.Invalid("record_export_limit", "查询命中的可导出工作项超过 5000 条，请缩小范围后重试")
}

func (limits recordExportLimits) tooManyBytes() error {
	if limits.background {
		return errs.Invalid("record_export_limit", "导出文件超过 50 MiB，请减少工作项或导出列后重试")
	}
	return errs.Invalid("record_export_limit", "导出文件超过 10 MiB，请减少工作项或导出列后重试")
}

// ExportRecords reuses the work-item row and field projection and reads export
// grants and cell values inside a single REPEATABLE READ snapshot.
func (s *Service) ExportRecords(ctx context.Context, caller workitemquery.Caller, projectID string, input workitemquery.RecordExportInput) (workitemquery.RecordExportResult, error) {
	if s == nil || s.tx == nil {
		return workitemquery.RecordExportResult{}, platformdb.ErrNilDB
	}
	query, format, err := normalizeRecordExport(&input)
	if err != nil {
		return workitemquery.RecordExportResult{}, err
	}
	var result workitemquery.RecordExportResult
	err = s.tx.ReadOnly(ctx, func(tx *sql.Tx) error {
		access, revision, err := authorizeProjectRead(ctx, tx, caller, projectID)
		if err != nil {
			return err
		}
		content, export, err := access.writeRecordExport(ctx, revision, query, input, directExportLimits)
		if err != nil {
			return err
		}
		result = workitemquery.RecordExportResult{
			Content: content,
			Count:   export.count,
		}
		if format == workitemquery.FormatXLSX {
			result.ContentType = workitemquery.ContentTypeXLSX
			result.Filename = "work-items.xlsx"
		} else {
			result.CSV = content
			result.ContentType = workitemquery.ContentTypeCSV
			result.Filename = "work-items.csv"
		}
		return nil
	})
	if err != nil {
		return workitemquery.RecordExportResult{}, err
	}
	return result, nil
}

// writeRecordExport renders the file of a normalized export in the snapshot of
// the caller's access.
func (access readAccess) writeRecordExport(ctx context.Context, revision int64, query workitemquery.RecordQueryInput, input workitemquery.RecordExportInput, limits recordExportLimits) ([]byte, *recordExportWriter, error) {
	plan, err := prepareProjectRecordQuery(ctx, access, query, false, true)
	if err != nil {
		return nil, nil, err
	}
	export := &recordExportWriter{
		columns:         input.Columns,
		format:          input.Format,
		importable:      input.Importable,
		includeCode:     slices.Contains(input.Columns, workitemquery.ColCode),
		includeSchedule: slices.Contains(input.Columns, workitemquery.ColSchedule),
		includeParent:   slices.Contains(input.Columns, workitemquery.ColParent),
		limits:          limits,
	}
	needsDefinition := input.Importable || input.Format == workitemquery.FormatXLSX || (query.FieldIDs != nil && len(*query.FieldIDs) > 0)
	for _, col := range input.Columns {
		if strings.HasPrefix(col, workitemquery.RelationColPrefix) || strings.HasPrefix(col, workitemquery.RelationReversePrefix) {
			needsDefinition = true
			break
		}
	}
	if needsDefinition {
		definition, err := loadProjectDefinition(ctx, access.tx, access.tenantID(), access.projectID, revision)
		if err != nil {
			return nil, nil, err
		}
		if err := export.loadSchemaMetadata(ctx, access, definition); err != nil {
			return nil, nil, err
		}
	}
	if err := export.initWriter(); err != nil {
		return nil, nil, err
	}
	defer export.close()
	if err := export.writeHeaders(); err != nil {
		return nil, nil, err
	}
	if err := export.run(ctx, plan, query, input); err != nil {
		return nil, nil, err
	}
	content, err := export.finish()
	return content, export, err
}

type exportRelationColumn struct {
	column    string
	relation  relationDef
	direction string
}

type exportSchedule struct {
	StartDate       string `json:"startDate,omitempty"`
	DueDate         string `json:"dueDate,omitempty"`
	EstimateMinutes *int   `json:"estimateMinutes,omitempty"`
}

type recordExportMetadata struct {
	id             string
	displayCode    string
	schedule       string
	scheduleStruct *exportSchedule
	parentID       string
	relations      map[string][]string
}

type recordExportWriter struct {
	columns         []string
	format          string
	importable      bool
	includeCode     bool
	includeSchedule bool
	includeParent   bool
	relationColumns []exportRelationColumn
	fieldsByType    map[string]map[string]fieldDef
	columnLabels    map[string]string
	buffer          bytes.Buffer
	writer          *csv.Writer
	xlsxFile        *excelize.File
	xlsxWriter      *excelize.StreamWriter
	xlsxRow         int
	xlsxHeaderID    int
	xlsxHeaderName  int
	count           int
	limits          recordExportLimits
	total           int
	recordIDs       []string // in the order of the file, for background exports
}

func projectTypeFieldMap(definition projectDefinition, kind projectWorkItemTypeDef) map[string]fieldDef {
	byID := indexBy(definition.Fields, func(field projectFieldDef) string { return field.ID })
	result := make(map[string]fieldDef, len(kind.FieldBindings))
	for _, binding := range kind.FieldBindings {
		def := byID[binding.FieldID]
		optionPaths := configmodel.OptionPaths(def.Options)
		result[binding.FieldID] = fieldDef{
			ID:                    def.ID,
			Name:                  def.Name,
			Kind:                  def.Kind,
			Formula:               def.Formula,
			Options:               def.Options,
			OptionPaths:           optionPaths,
			ImportableOptionPaths: importableOptionPaths(def.Options, optionPaths),
			ReadRoleIDs:           binding.ReadRoleIDs,
			ReadGroupIDs:          binding.ReadGroupIDs,
		}
	}
	return result
}

func canReadExportPeerType(ctx context.Context, access readAccess, peer projectWorkItemTypeDef) (bool, error) {
	if peer.ID == "" {
		return false, nil
	}
	if access.admin {
		return true, nil
	}
	if access.isApplication() && peer.Visibility == workitemquery.ParticipantsVisibility {
		return false, nil
	}
	return access.canReadTypeGroups(ctx, peer.ReadGroupIDs)
}

func canReadRelationFilterField(ctx context.Context, access readAccess, rel relationDef) (bool, error) {
	if access.admin || rel.TargetFieldID == "" {
		return true, nil
	}
	fields, err := access.fieldPolicies(ctx, rel.TargetTypeID)
	if err != nil {
		return false, err
	}
	policy, exists := fields[rel.TargetFieldID]
	if !exists {
		return false, nil
	}
	return access.allowsUnscopedFieldRead(ctx, policy.readRoles, policy.readGroups)
}

func (export *recordExportWriter) loadSchemaMetadata(ctx context.Context, access readAccess, definition projectDefinition) error {
	export.fieldsByType = make(map[string]map[string]fieldDef, len(definition.Types))
	export.columnLabels = make(map[string]string, len(export.columns))
	readableFieldNames := make(map[string]string)
	readableTypes := make(map[string]bool, len(definition.Types))
	for _, kind := range definition.Types {
		readable, err := canReadExportPeerType(ctx, access, kind)
		if err != nil {
			return err
		}
		if !readable {
			continue
		}
		readableTypes[kind.ID] = true
		typeFields := projectTypeFieldMap(definition, kind)
		export.fieldsByType[kind.ID] = typeFields
		for id, field := range typeFields {
			if _, ok := readableFieldNames[id]; ok {
				continue
			}
			allowed, err := access.allowsUnscopedFieldRead(ctx, field.ReadRoleIDs, field.ReadGroupIDs)
			if err != nil {
				return err
			}
			if allowed {
				readableFieldNames[id] = field.Name
			}
		}
	}
	relationsByID := indexBy(definition.Relations, func(rel relationDef) string { return rel.ID })
	for _, col := range export.columns {
		if title, builtin := exportColumnTitles[col]; builtin {
			export.columnLabels[col] = title
			continue
		}
		if relID, ok := strings.CutPrefix(col, workitemquery.RelationColPrefix); ok {
			if rel, exists := relationsByID[relID]; exists && !rel.Hierarchy && readableTypes[rel.SourceTypeID] && readableTypes[rel.TargetTypeID] {
				canFilter, err := canReadRelationFilterField(ctx, access, rel)
				if err != nil {
					return err
				}
				if canFilter {
					export.relationColumns = append(export.relationColumns, exportRelationColumn{
						column: col, relation: rel, direction: "forward",
					})
					if rel.Name != "" {
						export.columnLabels[col] = rel.Name
					}
				}
			}
			continue
		}
		if relID, ok := strings.CutPrefix(col, workitemquery.RelationReversePrefix); ok {
			if rel, exists := relationsByID[relID]; exists && !rel.Hierarchy && readableTypes[rel.SourceTypeID] && readableTypes[rel.TargetTypeID] {
				canFilter, err := canReadRelationFilterField(ctx, access, rel)
				if err != nil {
					return err
				}
				if canFilter {
					export.relationColumns = append(export.relationColumns, exportRelationColumn{
						column: col, relation: rel, direction: "reverse",
					})
					if rel.ReverseName != "" {
						export.columnLabels[col] = rel.ReverseName
					}
				}
			}
			continue
		}
		if name, ok := readableFieldNames[col]; ok && name != "" {
			export.columnLabels[col] = name
		}
	}
	return nil
}

func (export *recordExportWriter) initWriter() error {
	if export.format != workitemquery.FormatXLSX {
		export.writer = csv.NewWriter(&export.buffer)
		return nil
	}
	file := excelize.NewFile()
	sheetName := "工作项导出"
	if export.importable {
		sheetName = workitemquery.RecordImportSheet
	}
	if err := file.SetSheetName("Sheet1", sheetName); err != nil {
		_ = file.Close()
		return err
	}
	var err error
	export.xlsxHeaderID, err = file.NewStyle(&excelize.Style{
		Font: &excelize.Font{Bold: true, Color: "#4E5969"},
		Fill: excelize.Fill{Type: "pattern", Color: []string{"#F2F3F5"}, Pattern: 1},
	})
	if err != nil {
		_ = file.Close()
		return err
	}
	export.xlsxHeaderName, err = file.NewStyle(&excelize.Style{
		Font: &excelize.Font{Bold: true, Color: "#1D2129"},
		Fill: excelize.Fill{Type: "pattern", Color: []string{"#E8F3FF"}, Pattern: 1},
	})
	if err != nil {
		_ = file.Close()
		return err
	}
	sw, err := file.NewStreamWriter(sheetName)
	if err != nil {
		_ = file.Close()
		return err
	}
	if len(export.columns) > 0 {
		if err := sw.SetColWidth(1, len(export.columns), 20); err != nil {
			_ = file.Close()
			return err
		}
	}
	export.xlsxFile = file
	export.xlsxWriter = sw
	return nil
}

func (export *recordExportWriter) close() {
	if export.xlsxFile != nil {
		_ = export.xlsxFile.Close()
		export.xlsxFile = nil
		export.xlsxWriter = nil
	}
}

func (export *recordExportWriter) displayHeader(column string, forCSV bool) string {
	if export.importable {
		if label := export.columnLabels[column]; label != "" {
			if forCSV {
				return safeRecordCSVText(label)
			}
			return label
		}
		if forCSV {
			return safeRecordCSVText(column)
		}
		return column
	}
	if title := exportColumnTitles[column]; title != "" {
		return title
	}
	if export.format == workitemquery.FormatXLSX {
		if label := export.columnLabels[column]; label != "" {
			return label
		}
		return column
	}
	return safeRecordCSVText(column)
}

func (export *recordExportWriter) writeHeaders() error {
	if export.format == workitemquery.FormatXLSX {
		if export.importable {
			if err := export.xlsxWriter.SetPanes(&excelize.Panes{
				Freeze: true, YSplit: 2, TopLeftCell: "A3", ActivePane: "bottomLeft",
			}); err != nil {
				return err
			}
			if err := export.writeXLSXRowStyled(export.columns, export.xlsxHeaderID); err != nil {
				return err
			}
			names := make([]string, len(export.columns))
			for i, col := range export.columns {
				names[i] = export.displayHeader(col, false)
			}
			return export.writeXLSXRowStyled(names, export.xlsxHeaderName)
		}
		if err := export.xlsxWriter.SetPanes(&excelize.Panes{
			Freeze: true, YSplit: 1, TopLeftCell: "A2", ActivePane: "bottomLeft",
		}); err != nil {
			return err
		}
		headers := make([]string, len(export.columns))
		for i, col := range export.columns {
			headers[i] = export.displayHeader(col, false)
		}
		return export.writeXLSXRowStyled(headers, export.xlsxHeaderName)
	}
	if export.importable {
		if err := export.write(export.columns); err != nil {
			return err
		}
		names := make([]string, len(export.columns))
		for i, col := range export.columns {
			names[i] = export.displayHeader(col, true)
		}
		return export.write(names)
	}
	headers := make([]string, len(export.columns))
	for index, column := range export.columns {
		headers[index] = export.displayHeader(column, true)
	}
	return export.write(headers)
}

func (export *recordExportWriter) writeXLSXRowStyled(cells []string, styleID int) error {
	export.xlsxRow++
	values := make([]any, len(cells))
	for i, cell := range cells {
		if styleID != 0 {
			values[i] = excelize.Cell{StyleID: styleID, Value: cell}
		} else {
			values[i] = cell
		}
	}
	cellRef, err := excelize.CoordinatesToCellName(1, export.xlsxRow)
	if err != nil {
		return err
	}
	return export.xlsxWriter.SetRow(cellRef, values)
}

func (export *recordExportWriter) finish() ([]byte, error) {
	if export.format != workitemquery.FormatXLSX {
		return export.buffer.Bytes(), nil
	}
	if err := export.xlsxWriter.Flush(); err != nil {
		return nil, err
	}
	var out bytes.Buffer
	if err := export.xlsxFile.Write(&out); err != nil {
		return nil, err
	}
	if out.Len() > export.limits.bytes {
		return nil, export.limits.tooManyBytes()
	}
	return out.Bytes(), nil
}

func recordExportUnavailable() error {
	return errs.Concealed("record_export_unavailable", "所选工作项不存在或无法导出")
}

func (export *recordExportWriter) run(ctx context.Context, plan projectRecordQuery, input workitemquery.RecordQueryInput, request workitemquery.RecordExportInput) error {
	requested := recordQueryFields(input, plan.view)
	formulas, formulaTypeIDs, err := plan.access.prepareFormulaProjection(ctx, requested)
	if err != nil {
		return err
	}
	input.Limit = export.limits.page
	if request.RecordIDs != nil {
		export.total = len(request.RecordIDs)
		for ids := range slices.Chunk(request.RecordIDs, input.Limit) {
			rows, err := plan.queryExportPage(ctx, requested, formulaTypeIDs, recordQueryPosition{}, input.Limit+1, ids)
			if err != nil {
				return err
			}
			if err := plan.access.projectQueryFormulas(ctx, rows[:min(len(rows), input.Limit)], formulas, requested, true); err != nil {
				return err
			}
			byID := indexBy(rows, func(row recordQueryRow) string { return row.ID })
			ordered := make([]recordQueryRow, 0, len(ids))
			for _, id := range ids {
				if row, found := byID[id]; found {
					ordered = append(ordered, row)
				}
			}
			if len(ordered) != len(ids) && !request.OmitUnavailable {
				return recordExportUnavailable()
			}
			if err := export.writePage(ctx, plan.access, ordered); err != nil {
				return err
			}
		}
		return nil
	}
	if plan.formulaPlan != nil || len(plan.sortKeys) != 0 {
		ids, err := plan.exportRecordIDs(ctx, export.limits)
		if err != nil {
			return err
		}
		export.total = len(ids)
		for batch := range slices.Chunk(ids, input.Limit) {
			rows, err := readFormulaQueryRows(ctx, plan.access, batch, requested, false)
			if err != nil {
				return err
			}
			if err := export.writePage(ctx, plan.access, rows); err != nil {
				return err
			}
		}
		return nil
	}
	if export.limits.background && !plan.spec.AlwaysFalse {
		ids, err := plan.queryCandidateIDs(ctx, export.limits.rows+1)
		if err != nil {
			return err
		}
		export.total = len(ids)
	}
	if export.total > export.limits.rows {
		return export.limits.tooManyRows()
	}
	var position recordQueryPosition
	for {
		rows, err := plan.queryExportPage(ctx, requested, formulaTypeIDs, position, input.Limit+1, nil)
		if err != nil {
			return err
		}
		if export.count+len(rows) > export.limits.rows {
			return export.limits.tooManyRows()
		}
		page := rows[:min(len(rows), input.Limit)]
		if err := plan.access.projectQueryFormulas(ctx, page, formulas, requested, true); err != nil {
			return err
		}
		if err := export.writePage(ctx, plan.access, page); err != nil {
			return err
		}
		if len(rows) <= input.Limit {
			return nil
		}
		last := page[len(page)-1]
		position = recordQueryPosition{ID: last.ID, At: &last.CreatedAt, Title: &last.titleKey}
	}
}

// exportRecordIDs lists the ordered records of a query that uses formulas or
// field sorting.
func (plan projectRecordQuery) exportRecordIDs(ctx context.Context, limits recordExportLimits) ([]string, error) {
	var ids []string
	var err error
	switch {
	case plan.formulaPlan != nil:
		ids, err = plan.formulaRecordIDs(ctx)
	case !plan.spec.AlwaysFalse:
		ids, err = plan.queryCandidateIDs(ctx, limits.rows+1)
	}
	if err != nil {
		return nil, err
	}
	if len(ids) > limits.rows {
		return nil, limits.tooManyRows()
	}
	if plan.formulaPlan != nil {
		return ids, nil
	}
	return plan.sortRecordIDs(ctx, ids)
}

// Static SQL export queries enforcing export action policy.
func (plan projectRecordQuery) queryExportPage(
	ctx context.Context,
	requested *[]string,
	formulaTypeIDs []string,
	position recordQueryPosition,
	limit int,
	restrictIDs []string,
) ([]recordQueryRow, error) {
	if plan.spec.AlwaysFalse {
		return nil, nil
	}
	specJSON, err := json.Marshal(plan.spec)
	if err != nil {
		return nil, err
	}
	filterJSON := []byte("[]")
	switch {
	case plan.hasFlatAnd:
		filterJSON, err = json.Marshal(plan.flatAndLeaves)
	case plan.hasTreeFilter:
		filterJSON, err = json.Marshal(plan.filterNodes)
	}
	if err != nil {
		return nil, err
	}

	tenantID, projectID := plan.access.tenantID(), plan.access.projectID
	memberID, admin := plan.access.memberID(), plan.access.admin
	allFields, fieldIDs, formulaTypes := projectionParams(requested, formulaTypeIDs)
	typeIDs := sliceOrEmpty(plan.typeIDs)
	statusIDs := sliceOrEmpty(plan.statusIDs)
	hasRestrictIDs := restrictIDs != nil
	if restrictIDs == nil {
		restrictIDs = []string{}
	}
	hasFilter := plan.hasFlatAnd || plan.hasTreeFilter
	isFlat := plan.hasFlatAnd

	visible := authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(3), authzsql.Param(4), authzsql.Active)
	searchRead := authzsql.FieldReadable(authzsql.Table("r"), authzsql.Table("search_field"), authzsql.Param(3), authzsql.Param(4))
	filterRead := authzsql.FieldReadable(authzsql.Table("r"), authzsql.Table("filter_field"), authzsql.Param(3), authzsql.Param(4))
	fieldRead := authzsql.FieldReadable(authzsql.Table("r"), authzsql.Table("field"), authzsql.Param(3), authzsql.Param(4))

	exportGrant := authzsql.ExportAllowed(authzsql.Table("r"), authzsql.Param(3), authzsql.Param(4), authzsql.Param(15), authzsql.Param(16))

	valuesExpr := `CASE WHEN (NOT $9::boolean AND cardinality($10::text[]) = 0) THEN '{}'::jsonb ELSE COALESCE((
		SELECT jsonb_object_agg(field.id, r.attributes->field.id)
		FROM field_defs field
		WHERE (field.tenant_id, field.project_id, field.type_id) = (r.tenant_id, r.project_id, r.type_id)
		  AND field.kind <> 'formula' AND r.attributes ? field.id AND ` + fieldRead + `
		  AND ($9::boolean OR field.id = ANY($10::text[]) OR (cardinality($11::text[]) > 0 AND r.type_id = ANY($11::text[])))
	), '{}'::jsonb) END`
	readableExpr := `CASE WHEN cardinality($11::text[]) > 0 AND r.type_id = ANY($11::text[]) THEN COALESCE((
		SELECT jsonb_agg(field.id)
		FROM field_defs field
		WHERE (field.tenant_id, field.project_id, field.type_id) = (r.tenant_id, r.project_id, r.type_id)
		  AND ` + fieldRead + `
	), '[]'::jsonb) ELSE '[]'::jsonb END`

	selectProjection := `
		SELECT r.id, r.type_id, r.title, r.status, r.revision, r.created_at, lower(r.title), ` + valuesExpr + `, ` + readableExpr + `,
			` + sqlRecordAssigneesAgg + `, COALESCE(r.business_line_id, '')
		FROM selected r`

	filterPred := ` AND (NOT $17::boolean OR CASE WHEN $18::boolean THEN NOT EXISTS (
		SELECT 1 FROM filter_nodes n WHERE NOT ((` + sqlFilterValueMatchR + `) AND ($4::boolean OR n.part = 'property' OR EXISTS (
			SELECT 1 FROM field_defs filter_field
			WHERE (filter_field.tenant_id, filter_field.project_id, filter_field.type_id, filter_field.id) = (r.tenant_id, r.project_id, r.type_id, n.field_id)
			  AND (` + filterRead + `))))
	) ELSE (` + sqlFilterNodesCTERef + sqlFilterLeafFieldPrefix + filterRead + sqlFilterLeafFieldSuffix + sqlFilterNodesRollupSuffix + `) END)`

	prefix := `WITH ` + sqlFilterNodesCTE + `$8::jsonb) AS el), selected AS MATERIALIZED (
		SELECT ` + sqlSelectedColumnsNoMeta + `
		FROM records r
		WHERE r.tenant_id = $1 AND r.project_id = $2 AND ` + visible + ` AND ` + exportGrant +
		` AND (cardinality($6::text[]) = 0 OR r.type_id = ANY($6::text[]))` +
		` AND (cardinality($7::text[]) = 0 OR r.status = ANY($7::text[]))` +
		` AND (NOT $12::boolean OR r.id = ANY($13::uuid[]))` +
		` AND (` + sqlCriteriaSpecPrefix + searchRead + sqlCriteriaSpecSuffix + `)` + filterPred

	var rows *sql.Rows
	if position.ID == "" {
		switch plan.order.sort {
		case workitemquery.RecordQueryCreatedAsc:
			rows, err = plan.access.tx.QueryContext(ctx, prefix+` ORDER BY r.created_at ASC, r.id ASC LIMIT $14)`+selectProjection+` ORDER BY r.created_at ASC, r.id ASC`,
				tenantID, projectID, memberID, admin, string(specJSON), typeIDs, statusIDs, string(filterJSON),
				allFields, fieldIDs, formulaTypes, hasRestrictIDs, restrictIDs, limit, plan.access.isApplication(), plan.access.projectEditor, hasFilter, isFlat)
		case workitemquery.RecordQueryTitleAsc:
			rows, err = plan.access.tx.QueryContext(ctx, prefix+` ORDER BY lower(r.title) COLLATE "C" ASC, r.id ASC LIMIT $14)`+selectProjection+` ORDER BY lower(r.title) COLLATE "C" ASC, r.id ASC`,
				tenantID, projectID, memberID, admin, string(specJSON), typeIDs, statusIDs, string(filterJSON),
				allFields, fieldIDs, formulaTypes, hasRestrictIDs, restrictIDs, limit, plan.access.isApplication(), plan.access.projectEditor, hasFilter, isFlat)
		case workitemquery.RecordQueryTitleDesc:
			rows, err = plan.access.tx.QueryContext(ctx, prefix+` ORDER BY lower(r.title) COLLATE "C" DESC, r.id DESC LIMIT $14)`+selectProjection+` ORDER BY lower(r.title) COLLATE "C" DESC, r.id DESC`,
				tenantID, projectID, memberID, admin, string(specJSON), typeIDs, statusIDs, string(filterJSON),
				allFields, fieldIDs, formulaTypes, hasRestrictIDs, restrictIDs, limit, plan.access.isApplication(), plan.access.projectEditor, hasFilter, isFlat)
		default:
			rows, err = plan.access.tx.QueryContext(ctx, prefix+` ORDER BY r.created_at DESC, r.id DESC LIMIT $14)`+selectProjection+` ORDER BY r.created_at DESC, r.id DESC`,
				tenantID, projectID, memberID, admin, string(specJSON), typeIDs, statusIDs, string(filterJSON),
				allFields, fieldIDs, formulaTypes, hasRestrictIDs, restrictIDs, limit, plan.access.isApplication(), plan.access.projectEditor, hasFilter, isFlat)
		}
	} else {
		switch plan.order.sort {
		case workitemquery.RecordQueryCreatedAsc:
			rows, err = plan.access.tx.QueryContext(ctx, prefix+` AND (r.created_at, r.id) > ($19::timestamptz, $20::uuid) ORDER BY r.created_at ASC, r.id ASC LIMIT $14)`+selectProjection+` ORDER BY r.created_at ASC, r.id ASC`,
				tenantID, projectID, memberID, admin, string(specJSON), typeIDs, statusIDs, string(filterJSON),
				allFields, fieldIDs, formulaTypes, hasRestrictIDs, restrictIDs, limit, plan.access.isApplication(), plan.access.projectEditor, hasFilter, isFlat, *position.At, position.ID)
		case workitemquery.RecordQueryTitleAsc:
			rows, err = plan.access.tx.QueryContext(ctx, prefix+` AND (lower(r.title) COLLATE "C", r.id) > ($19::text COLLATE "C", $20::uuid) ORDER BY lower(r.title) COLLATE "C" ASC, r.id ASC LIMIT $14)`+selectProjection+` ORDER BY lower(r.title) COLLATE "C" ASC, r.id ASC`,
				tenantID, projectID, memberID, admin, string(specJSON), typeIDs, statusIDs, string(filterJSON),
				allFields, fieldIDs, formulaTypes, hasRestrictIDs, restrictIDs, limit, plan.access.isApplication(), plan.access.projectEditor, hasFilter, isFlat, *position.Title, position.ID)
		case workitemquery.RecordQueryTitleDesc:
			rows, err = plan.access.tx.QueryContext(ctx, prefix+` AND (lower(r.title) COLLATE "C", r.id) < ($19::text COLLATE "C", $20::uuid) ORDER BY lower(r.title) COLLATE "C" DESC, r.id DESC LIMIT $14)`+selectProjection+` ORDER BY lower(r.title) COLLATE "C" DESC, r.id DESC`,
				tenantID, projectID, memberID, admin, string(specJSON), typeIDs, statusIDs, string(filterJSON),
				allFields, fieldIDs, formulaTypes, hasRestrictIDs, restrictIDs, limit, plan.access.isApplication(), plan.access.projectEditor, hasFilter, isFlat, *position.Title, position.ID)
		default:
			rows, err = plan.access.tx.QueryContext(ctx, prefix+` AND (r.created_at, r.id) < ($19::timestamptz, $20::uuid) ORDER BY r.created_at DESC, r.id DESC LIMIT $14)`+selectProjection+` ORDER BY r.created_at DESC, r.id DESC`,
				tenantID, projectID, memberID, admin, string(specJSON), typeIDs, statusIDs, string(filterJSON),
				allFields, fieldIDs, formulaTypes, hasRestrictIDs, restrictIDs, limit, plan.access.isApplication(), plan.access.projectEditor, hasFilter, isFlat, *position.At, position.ID)
		}
	}
	if err != nil {
		return nil, err
	}
	return platformdb.ScanRows(rows, func(row platformdb.RowScanner) (recordQueryRow, error) {
		return scanRecordQueryProjection(row, false)
	})
}

func (plan projectRecordQuery) queryExportCandidateIDs(ctx context.Context, limit int) ([]string, error) {
	specJSON, err := json.Marshal(plan.spec)
	if err != nil {
		return nil, err
	}
	filterJSON := []byte("[]")
	switch {
	case plan.hasFlatAnd:
		filterJSON, err = json.Marshal(plan.flatAndLeaves)
	case plan.hasTreeFilter:
		filterJSON, err = json.Marshal(plan.filterNodes)
	}
	if err != nil {
		return nil, err
	}

	tenantID, projectID := plan.access.tenantID(), plan.access.projectID
	memberID, admin := plan.access.memberID(), plan.access.admin
	typeIDs := sliceOrEmpty(plan.typeIDs)
	statusIDs := sliceOrEmpty(plan.statusIDs)
	hasFilter := plan.hasFlatAnd || plan.hasTreeFilter
	isFlat := plan.hasFlatAnd

	visible := authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(3), authzsql.Param(4), authzsql.Active)
	searchRead := authzsql.FieldReadable(authzsql.Table("r"), authzsql.Table("search_field"), authzsql.Param(3), authzsql.Param(4))
	filterRead := authzsql.FieldReadable(authzsql.Table("r"), authzsql.Table("filter_field"), authzsql.Param(3), authzsql.Param(4))
	exportGrant := authzsql.ExportAllowed(authzsql.Table("r"), authzsql.Param(3), authzsql.Param(4), authzsql.Param(10), authzsql.Param(11))

	filterPred := ` AND (NOT $12::boolean OR CASE WHEN $13::boolean THEN NOT EXISTS (
		SELECT 1 FROM filter_nodes n WHERE NOT ((` + sqlFilterValueMatchR + `) AND ($4::boolean OR n.part = 'property' OR EXISTS (
			SELECT 1 FROM field_defs filter_field
			WHERE (filter_field.tenant_id, filter_field.project_id, filter_field.type_id, filter_field.id) = (r.tenant_id, r.project_id, r.type_id, n.field_id)
			  AND (` + filterRead + `))))
	) ELSE (` + sqlFilterNodesCTERef + sqlFilterLeafFieldPrefix + filterRead + sqlFilterLeafFieldSuffix + sqlFilterNodesRollupSuffix + `) END)`

	stmt := `WITH ` + sqlFilterNodesCTE + `$8::jsonb) AS el)
		SELECT r.id FROM records r
		WHERE r.tenant_id = $1 AND r.project_id = $2 AND ` + visible + ` AND ` + exportGrant +
		` AND (cardinality($6::text[]) = 0 OR r.type_id = ANY($6::text[]))` +
		` AND (cardinality($7::text[]) = 0 OR r.status = ANY($7::text[]))` +
		` AND (` + sqlCriteriaSpecPrefix + searchRead + sqlCriteriaSpecSuffix + `)` + filterPred +
		` ORDER BY r.id LIMIT $9`

	rows, err := plan.access.tx.QueryContext(ctx, stmt,
		tenantID, projectID, memberID, admin, string(specJSON), typeIDs, statusIDs, string(filterJSON),
		limit, plan.access.isApplication(), plan.access.projectEditor, hasFilter, isFlat)
	if err != nil {
		return nil, err
	}
	return platformdb.ScanRows(rows, scanString)
}

func loadRecordExportMetadata(ctx context.Context, access readAccess, rows []recordQueryRow, includeCode, includeSchedule, includeParent bool, relationColumns []exportRelationColumn) (map[string]recordExportMetadata, error) {
	if len(rows) == 0 || (!includeCode && !includeSchedule && !includeParent && len(relationColumns) == 0) {
		return nil, nil
	}
	ids := make([]string, 0, len(rows))
	for _, row := range rows {
		ids = append(ids, row.ID)
	}
	byID := make(map[string]recordExportMetadata, len(rows))
	if includeCode {
		type codePair struct {
			id   string
			code string
		}
		codeRows, err := access.tx.QueryContext(ctx, `SELECT r.id::text, `+sqlRecordDisplayCode+`
			FROM records r
			WHERE (r.tenant_id, r.project_id) = ($1, $2) AND r.id = ANY($3::uuid[])`,
			access.tenantID(), access.projectID, ids)
		if err != nil {
			return nil, err
		}
		codes, err := platformdb.ScanRows(codeRows, func(row platformdb.RowScanner) (codePair, error) {
			var p codePair
			err := row.Scan(&p.id, &p.code)
			return p, err
		})
		if err != nil {
			return nil, err
		}
		for _, pair := range codes {
			if pair.code == "" {
				continue
			}
			meta := byID[pair.id]
			meta.id = pair.id
			meta.displayCode = pair.code
			byID[pair.id] = meta
		}
	}
	if includeSchedule {
		schedRows, err := access.tx.QueryContext(ctx, `SELECT id,jsonb_strip_nulls(jsonb_build_object(
			'startDate',planned_start_date,'dueDate',planned_due_date,'estimateMinutes',estimate_minutes))::text
			FROM records WHERE (tenant_id,project_id)=($1,$2) AND id=ANY($3::uuid[])
			AND (planned_start_date IS NOT NULL OR planned_due_date IS NOT NULL OR estimate_minutes IS NOT NULL)`,
			access.tenantID(), access.projectID, ids)
		if err != nil {
			return nil, err
		}
		items, err := platformdb.ScanRows(schedRows, func(row platformdb.RowScanner) (recordExportMetadata, error) {
			var item recordExportMetadata
			if err := row.Scan(&item.id, &item.schedule); err != nil {
				return item, err
			}
			var sched exportSchedule
			if err := json.Unmarshal([]byte(item.schedule), &sched); err == nil {
				item.scheduleStruct = &sched
			}
			return item, nil
		})
		if err != nil {
			return nil, err
		}
		for _, item := range items {
			meta := byID[item.id]
			meta.id = item.id
			meta.schedule = item.schedule
			meta.scheduleStruct = item.scheduleStruct
			byID[item.id] = meta
		}
	}
	if includeParent {
		type parentPair struct {
			id       string
			parentID string
		}
		parentRows, err := access.tx.QueryContext(ctx, `SELECT req.id::text, COALESCE(task_parent.id::text, link_parent.id::text, '')
			FROM unnest($3::uuid[]) AS req(id)
			LEFT JOIN tasks t ON (t.tenant_id, t.project_id, t.id) = ($1, $2, req.id)
			LEFT JOIN records task_parent ON (task_parent.tenant_id, task_parent.project_id, task_parent.id) = ($1, $2, t.owner_id)
				AND task_parent.archived_at IS NULL AND (`+authzsql.RowVisible(authzsql.Table("task_parent"), authzsql.Param(4), authzsql.Param(5), authzsql.NotDeleted)+`)
			LEFT JOIN LATERAL (
				SELECT p.id FROM record_links l
				JOIN records p ON (p.tenant_id, p.project_id, p.id) = (l.tenant_id, l.project_id, l.source_id)
				WHERE (l.tenant_id, l.project_id, l.target_id) = ($1, $2, req.id)
					AND l.hierarchy AND p.archived_at IS NULL AND `+authzsql.RowVisible(authzsql.Table("p"), authzsql.Param(4), authzsql.Param(5), authzsql.NotDeleted)+`
				LIMIT 1
			) link_parent ON task_parent.id IS NULL`,
			access.tenantID(), access.projectID, ids, access.memberID(), access.admin)
		if err != nil {
			return nil, err
		}
		parents, err := platformdb.ScanRows(parentRows, func(row platformdb.RowScanner) (parentPair, error) {
			var p parentPair
			err := row.Scan(&p.id, &p.parentID)
			return p, err
		})
		if err != nil {
			return nil, err
		}
		for _, pair := range parents {
			if pair.parentID == "" {
				continue
			}
			meta := byID[pair.id]
			meta.parentID = pair.parentID
			byID[pair.id] = meta
		}
	}
	for _, relCol := range relationColumns {
		type edge struct {
			anchorID string
			peerID   string
		}
		var (
			edgeRows *sql.Rows
			err      error
		)
		if relCol.direction == "forward" {
			stmt := `SELECT l.source_id::text, peer.id::text
				FROM record_links l
				JOIN records peer ON (peer.tenant_id, peer.project_id, peer.id) = (l.tenant_id, l.project_id, l.target_id)
				WHERE (l.tenant_id, l.project_id, l.relation_id) = ($1, $2, $3)
					AND l.source_id = ANY($4::uuid[])
					AND peer.archived_at IS NULL AND ` + authzsql.RowVisible(authzsql.Table("peer"), authzsql.Param(5), authzsql.Param(6), authzsql.NotDeleted) + `
				ORDER BY l.source_id, peer.id`
			edgeRows, err = access.tx.QueryContext(ctx, stmt, access.tenantID(), access.projectID, relCol.relation.ID, ids, access.memberID(), access.admin)
		} else {
			stmt := `SELECT l.target_id::text, peer.id::text
				FROM record_links l
				JOIN records peer ON (peer.tenant_id, peer.project_id, peer.id) = (l.tenant_id, l.project_id, l.source_id)
				WHERE (l.tenant_id, l.project_id, l.relation_id) = ($1, $2, $3)
					AND l.target_id = ANY($4::uuid[])
					AND peer.archived_at IS NULL AND ` + authzsql.RowVisible(authzsql.Table("peer"), authzsql.Param(5), authzsql.Param(6), authzsql.NotDeleted) + `
				ORDER BY l.target_id, peer.id`
			edgeRows, err = access.tx.QueryContext(ctx, stmt, access.tenantID(), access.projectID, relCol.relation.ID, ids, access.memberID(), access.admin)
		}
		if err != nil {
			return nil, err
		}
		edges, err := platformdb.ScanRows(edgeRows, func(row platformdb.RowScanner) (edge, error) {
			var e edge
			err := row.Scan(&e.anchorID, &e.peerID)
			return e, err
		})
		if err != nil {
			return nil, err
		}
		for _, e := range edges {
			meta := byID[e.anchorID]
			if meta.relations == nil {
				meta.relations = make(map[string][]string)
			}
			meta.relations[relCol.column] = append(meta.relations[relCol.column], e.peerID)
			byID[e.anchorID] = meta
		}
	}
	return byID, nil
}

func (export *recordExportWriter) writePage(ctx context.Context, access readAccess, rows []recordQueryRow) error {
	metadata, err := loadRecordExportMetadata(ctx, access, rows, export.includeCode, export.includeSchedule, export.includeParent, export.relationColumns)
	if err != nil {
		return err
	}
	forCSV := export.format == workitemquery.FormatCSV
	for _, row := range rows {
		meta := metadata[row.ID]
		typeFields := export.fieldsByType[row.TypeID]
		cells := make([]string, len(export.columns))
		for index, column := range export.columns {
			field, hasField := typeFields[column]
			if export.importable {
				cells[index] = formatImportableExportCell(row, meta, field, hasField, column, forCSV)
			} else {
				cells[index] = recordExportCell(row, meta, field, hasField, column, forCSV)
			}
		}
		if err := export.write(cells); err != nil {
			return err
		}
		export.count++
		if export.limits.background {
			export.recordIDs = append(export.recordIDs, row.ID)
		}
	}
	if export.limits.progress != nil {
		return export.limits.progress(ctx, export.count, export.total)
	}
	return nil
}

func (export *recordExportWriter) write(cells []string) error {
	if export.format == workitemquery.FormatXLSX {
		return export.writeXLSXRowStyled(cells, 0)
	}
	if len(cells) == 1 && cells[0] == "" {
		export.buffer.WriteString("\"\"\n")
	} else if err := export.writer.Write(cells); err != nil {
		return err
	}
	export.writer.Flush()
	if export.buffer.Len() > export.limits.bytes {
		return export.limits.tooManyBytes()
	}
	return export.writer.Error()
}

func recordExportCell(row recordQueryRow, meta recordExportMetadata, field fieldDef, hasField bool, column string, forCSV bool) string {
	safe := func(text string) string {
		if forCSV {
			return safeRecordCSVText(text)
		}
		return text
	}
	switch column {
	case workitemquery.ColID:
		return safe(row.ID)
	case workitemquery.ColCode:
		if meta.displayCode != "" {
			return safe(meta.displayCode)
		}
		return safe(row.DisplayCode)
	case workitemquery.ColTitle:
		return safe(row.Title)
	case workitemquery.ColType:
		return safe(row.TypeID)
	case workitemquery.ColStatus:
		return safe(row.Status)
	case workitemquery.ColParent:
		return safe(meta.parentID)
	case workitemquery.ColAssignees:
		return safe(strings.Join(row.AssigneeIDs, " | "))
	case workitemquery.ColSchedule:
		return meta.schedule
	default:
		if strings.HasPrefix(column, workitemquery.RelationColPrefix) || strings.HasPrefix(column, workitemquery.RelationReversePrefix) {
			return safe(strings.Join(meta.relations[column], " | "))
		}
		value := row.Values[column]
		if len(value) == 0 || string(value) == "null" {
			return ""
		}
		if hasField && len(field.OptionPaths) > 0 {
			switch field.Kind {
			case "select":
				var id string
				if json.Unmarshal(value, &id) == nil {
					if path := field.OptionPaths[id]; path != "" {
						return safe(path)
					}
					return safe(id)
				}
			case "multi_select":
				var items []string
				if json.Unmarshal(value, &items) == nil {
					replaced := false
					for i, id := range items {
						if path := field.OptionPaths[id]; path != "" {
							items[i] = path
							replaced = true
						}
					}
					if replaced {
						if encoded, err := json.Marshal(items); err == nil {
							return string(encoded)
						}
					}
				}
			}
		}
		if value[0] == '"' {
			var text string
			if err := json.Unmarshal(value, &text); err == nil {
				return safe(text)
			}
		}
		return string(value)
	}
}

// importableOptionPaths keeps only cascading paths that resolve uniquely back to
// their option ID on import, avoiding collisions with labels containing " / " or duplicate paths.
func importableOptionPaths(options []configmodel.Option, paths map[string]string) map[string]string {
	if len(paths) == 0 {
		return nil
	}
	idSet := make(map[string]bool, len(options))
	tokenCounts := make(map[string]int, len(options))
	for _, opt := range options {
		idSet[opt.ID] = true
		if opt.Label != "" {
			tokenCounts[opt.Label]++
		}
		if path := paths[opt.ID]; path != "" && path != opt.Label {
			tokenCounts[path]++
		}
	}
	out := make(map[string]string, len(paths))
	for id, path := range paths {
		if tokenCounts[path] == 1 && (!idSet[path] || path == id) {
			out[id] = path
		}
	}
	return out
}

func formatImportableExportCell(row recordQueryRow, meta recordExportMetadata, field fieldDef, hasField bool, column string, forCSV bool) string {
	safe := func(text string) string {
		if forCSV {
			return safeRecordCSVText(text)
		}
		return text
	}
	switch column {
	case workitemquery.ColID:
		return safe(row.ID)
	case workitemquery.ColCode:
		if meta.displayCode != "" {
			return safe(meta.displayCode)
		}
		return safe(row.DisplayCode)
	case workitemquery.ColTitle:
		return safe(row.Title)
	case workitemquery.ColType:
		return safe(row.TypeID)
	case workitemquery.ColStatus:
		return safe(row.Status)
	case workitemquery.ColParent:
		return safe(meta.parentID)
	case workitemquery.ColAssignees:
		return safe(strings.Join(row.AssigneeIDs, "|"))
	case workitemquery.ColSchedule:
		return formatImportableSchedule(meta.scheduleStruct)
	default:
		if strings.HasPrefix(column, workitemquery.RelationColPrefix) || strings.HasPrefix(column, workitemquery.RelationReversePrefix) {
			return safe(strings.Join(meta.relations[column], "|"))
		}
		raw := row.Values[column]
		if len(raw) == 0 || string(raw) == "null" {
			return ""
		}
		if hasField {
			switch field.Kind {
			case "multi_select":
				var items []string
				if json.Unmarshal(raw, &items) == nil {
					for i, id := range items {
						if path := field.ImportableOptionPaths[id]; path != "" && !strings.ContainsRune(path, '|') {
							items[i] = path
						}
					}
					return safe(strings.Join(items, "|"))
				}
			case "multi_member", "tags":
				var items []string
				if json.Unmarshal(raw, &items) == nil {
					return safe(strings.Join(items, "|"))
				}
			case "date_range":
				var dr fieldDateRange
				if json.Unmarshal(raw, &dr) == nil && dr.StartDate != "" && dr.EndDate != "" {
					return dr.StartDate + " ~ " + dr.EndDate
				}
			case "boolean":
				var b bool
				if json.Unmarshal(raw, &b) == nil {
					if b {
						return "true"
					}
					return "false"
				}
			case "select":
				var text string
				if json.Unmarshal(raw, &text) == nil {
					if path := field.ImportableOptionPaths[text]; path != "" {
						return safe(path)
					}
					return safe(text)
				}
			case "text", "rich_text", "url", "date", "member":
				var text string
				if json.Unmarshal(raw, &text) == nil {
					return safe(text)
				}
			case "number", "percentage":
				return string(raw)
			}
		}
		if raw[0] == '"' {
			var text string
			if json.Unmarshal(raw, &text) == nil {
				return safe(text)
			}
		}
		return string(raw)
	}
}

func formatImportableSchedule(schedule *exportSchedule) string {
	if schedule == nil || (schedule.StartDate == "" && schedule.DueDate == "") {
		return ""
	}
	if schedule.StartDate != "" && schedule.DueDate != "" {
		return schedule.StartDate + " ~ " + schedule.DueDate
	}
	if schedule.StartDate != "" {
		return schedule.StartDate + " ~"
	}
	return "~ " + schedule.DueDate
}

func safeRecordCSVText(value string) string {
	trimmed := strings.TrimLeftFunc(value, func(char rune) bool {
		return unicode.Is(unicode.Cf, char) || unicode.IsSpace(char) && char != '\t' && char != '\r' && char != '\n'
	})
	first, _ := utf8.DecodeRuneInString(trimmed)
	switch first {
	case '=', '+', '-', '@', '＝', '＋', '－', '＠', '\t', '\r', '\n':
		return "'" + value
	default:
		return value
	}
}
