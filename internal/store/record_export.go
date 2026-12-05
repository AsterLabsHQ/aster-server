package store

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

	"ones.local/backend/internal/authzsql"
)

const (
	maxRecordExportRows  = 500
	maxRecordExportBytes = 10 << 20
	recordExportPageSize = 50
)

type RecordExportInput struct {
	Query           *RecordQueryInput `json:"query,omitempty"`
	RecordIDs       []string          `json:"recordIds,omitempty"`
	Columns         []string          `json:"columns,omitempty"`
	OmitUnavailable bool              `json:"omitUnavailable,omitempty"`
	Format          string            `json:"format,omitempty"`
	Importable      bool              `json:"importable,omitempty"`
}

type RecordExportResult struct {
	CSV         []byte
	Content     []byte
	ContentType string
	Filename    string
	Count       int
}

var recordExportColumnTitles = map[string]string{
	"__id": "工作项 ID", "__title": "名称", "__type": "工作项类型 ID", "__status": "状态 ID",
	"__parent": "父工作项", "__assignees": "执行成员 ID", "__schedule": "排期",
}

func isRecordExportSpecialColumn(id string) bool {
	if _, builtin := recordExportColumnTitles[id]; builtin {
		return true
	}
	return strings.HasPrefix(id, importRelationPrefix) ||
		strings.HasPrefix(id, importRelationReversePrefix) ||
		strings.HasPrefix(id, importCrossSpacePrefix)
}

func normalizeRecordExport(input *RecordExportInput) (RecordQueryInput, string, error) {
	format, err := normalizeRecordImportFormat(input.Format, RecordImportFormatCSV)
	if err != nil {
		return RecordQueryInput{}, "", err
	}
	input.Format = format
	if input.RecordIDs != nil {
		if input.Query != nil || len(input.RecordIDs) == 0 || !validRecordIDs(input.RecordIDs, maxRecordExportRows) {
			return RecordQueryInput{}, "", invalid("invalid_record_export", "请选择至多 500 个不同的工作项，或按查询条件导出")
		}
	} else if input.OmitUnavailable {
		return RecordQueryInput{}, "", invalid("invalid_record_export", "仅按工作项标识导出时可忽略不可用的记录")
	}
	if input.Columns == nil {
		input.Columns = []string{"__title"}
	}
	if len(input.Columns) == 0 || !validDefinitionIDs(input.Columns, 84) {
		return RecordQueryInput{}, "", invalid("invalid_record_export", "请选择 1 至 84 个不同的导出列")
	}
	var query RecordQueryInput
	if input.Query != nil {
		query = *input.Query
		if query.Cursor != "" || query.Limit != 0 || query.FieldIDs != nil {
			return RecordQueryInput{}, "", invalid("invalid_record_export", "导出查询不能指定分页或字段投影")
		}
	}
	query.Limit = recordExportPageSize
	if err := normalizeRecordQuery(&query); err != nil {
		return RecordQueryInput{}, "", err
	}
	fields := make([]string, 0, len(input.Columns))
	for _, id := range input.Columns {
		if !isRecordExportSpecialColumn(id) {
			fields = append(fields, id)
		}
	}
	query.FieldIDs = &fields
	return query, format, nil
}

// ExportRecords reuses the list's row and field projection and reads the export
// grants and cell values from the same authorized snapshot.
func (s *Store) ExportRecords(ctx context.Context, actor Principal, projectID string, input RecordExportInput) (RecordExportResult, error) {
	query, format, err := normalizeRecordExport(&input)
	if err != nil {
		return RecordExportResult{}, err
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return RecordExportResult{}, err
	}
	defer tx.Rollback()
	revision, _, err := authorizeRecordForm(ctx, tx, actor, projectID, false)
	if err != nil {
		return RecordExportResult{}, err
	}
	access, err := loadRecordAccess(ctx, tx, actor, projectID)
	if err != nil {
		return RecordExportResult{}, err
	}
	view, err := loadRecordQueryView(ctx, access, query.ViewID)
	if err != nil {
		return RecordExportResult{}, err
	}
	export := recordCSVExport{
		columns:         input.Columns,
		format:          format,
		importable:      input.Importable,
		includeSchedule: slices.Contains(input.Columns, importColSchedule),
		includeParent:   slices.Contains(input.Columns, importColParent),
	}
	needsDefinition := input.Importable || format == RecordImportFormatXLSX
	for _, col := range input.Columns {
		if strings.HasPrefix(col, importRelationPrefix) || strings.HasPrefix(col, importRelationReversePrefix) {
			needsDefinition = true
			break
		}
	}
	if needsDefinition {
		definition, err := loadProjectDefinition(ctx, tx, actor.TenantID, projectID, revision)
		if err != nil {
			return RecordExportResult{}, err
		}
		if err := export.loadSchemaMetadata(ctx, access, definition); err != nil {
			return RecordExportResult{}, err
		}
	}
	if err := export.initWriter(); err != nil {
		return RecordExportResult{}, err
	}
	defer export.close()
	if err := export.writeHeaders(); err != nil {
		return RecordExportResult{}, err
	}
	if err := export.run(ctx, access, query, view, input); err != nil {
		return RecordExportResult{}, err
	}
	content, err := export.finish()
	if err != nil {
		return RecordExportResult{}, err
	}
	if err := tx.Commit(); err != nil {
		return RecordExportResult{}, err
	}
	result := RecordExportResult{
		Content: content,
		Count:   export.count,
	}
	if format == RecordImportFormatXLSX {
		result.ContentType = RecordImportContentTypeXLSX
		result.Filename = "work-items.xlsx"
	} else {
		result.CSV = content
		result.ContentType = RecordImportContentTypeCSV
		result.Filename = "work-items.csv"
	}
	return result, nil
}

type recordExportRelationColumn struct {
	column    string
	relation  Relation
	direction string
}

type recordCSVExport struct {
	columns         []string
	format          string
	importable      bool
	includeSchedule bool
	includeParent   bool
	relationColumns []recordExportRelationColumn
	fieldsByType    map[string]map[string]Field
	columnLabels    map[string]string
	buffer          bytes.Buffer
	writer          *csv.Writer
	xlsxFile        *excelize.File
	xlsxWriter      *excelize.StreamWriter
	xlsxRow         int
	xlsxHeaderID    int
	xlsxHeaderName  int
	count           int
}

func (export *recordCSVExport) loadSchemaMetadata(ctx context.Context, access recordAccess, definition ProjectDefinition) error {
	export.fieldsByType = make(map[string]map[string]Field, len(definition.Types))
	export.columnLabels = make(map[string]string, len(export.columns))
	readableFieldNames := make(map[string]string)
	readableTypes := make(map[string]bool, len(definition.Types))
	for _, kind := range definition.Types {
		readable, err := canReadImportPeerType(ctx, access, kind)
		if err != nil {
			return err
		}
		if !readable {
			continue
		}
		readableTypes[kind.ID] = true
		typeFields := projectTypeFields(definition, kind)
		export.fieldsByType[kind.ID] = typeFields
		probe := Record{TypeID: kind.ID}
		for id, field := range typeFields {
			if _, ok := readableFieldNames[id]; ok {
				continue
			}
			allowed, err := access.allowsField(ctx, probe, fieldDefinitionAccess(field).read, false)
			if err != nil {
				return err
			}
			if allowed {
				readableFieldNames[id] = field.Name
			}
		}
	}
	relationsByID := indexBy(definition.Relations, func(rel Relation) string { return rel.ID })
	for _, col := range export.columns {
		if title, builtin := recordExportColumnTitles[col]; builtin {
			export.columnLabels[col] = title
			continue
		}
		if relID, ok := strings.CutPrefix(col, importRelationPrefix); ok {
			if rel, exists := relationsByID[relID]; exists && !rel.Hierarchy && readableTypes[rel.SourceTypeID] && readableTypes[rel.TargetTypeID] {
				canFilter, err := canReadRelationFilterField(ctx, access, rel)
				if err != nil {
					return err
				}
				if canFilter {
					export.relationColumns = append(export.relationColumns, recordExportRelationColumn{
						column: col, relation: rel, direction: "forward",
					})
					if rel.Name != "" {
						export.columnLabels[col] = rel.Name
					}
				}
			}
			continue
		}
		if relID, ok := strings.CutPrefix(col, importRelationReversePrefix); ok {
			if rel, exists := relationsByID[relID]; exists && !rel.Hierarchy && readableTypes[rel.SourceTypeID] && readableTypes[rel.TargetTypeID] {
				canFilter, err := canReadRelationFilterField(ctx, access, rel)
				if err != nil {
					return err
				}
				if canFilter {
					export.relationColumns = append(export.relationColumns, recordExportRelationColumn{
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

func (export *recordCSVExport) initWriter() error {
	if export.format != RecordImportFormatXLSX {
		export.writer = csv.NewWriter(&export.buffer)
		return nil
	}
	file := excelize.NewFile()
	sheetName := "工作项导出"
	if export.importable {
		sheetName = recordImportSheetName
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

func (export *recordCSVExport) close() {
	if export.xlsxFile != nil {
		_ = export.xlsxFile.Close()
		export.xlsxFile = nil
		export.xlsxWriter = nil
	}
}

func (export *recordCSVExport) displayHeader(column string, forCSV bool) string {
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
	if title := recordExportColumnTitles[column]; title != "" {
		return title
	}
	if export.format == RecordImportFormatXLSX {
		if label := export.columnLabels[column]; label != "" {
			return label
		}
		return column
	}
	return safeRecordCSVText(column)
}

func (export *recordCSVExport) writeHeaders() error {
	if export.format == RecordImportFormatXLSX {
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

func (export *recordCSVExport) writeXLSXRowStyled(cells []string, styleID int) error {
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

func (export *recordCSVExport) finish() ([]byte, error) {
	if export.format != RecordImportFormatXLSX {
		return export.buffer.Bytes(), nil
	}
	if err := export.xlsxWriter.Flush(); err != nil {
		return nil, err
	}
	var out bytes.Buffer
	if err := export.xlsxFile.Write(&out); err != nil {
		return nil, err
	}
	if out.Len() > maxRecordExportBytes {
		return nil, invalid("record_export_limit", "导出文件超过 10 MiB，请减少工作项或导出列后重试")
	}
	return out.Bytes(), nil
}

func (export *recordCSVExport) run(ctx context.Context, access recordAccess, input RecordQueryInput, view SavedView, request RecordExportInput) error {
	order := recordQueryOrderFor(input.Sort, view)
	if request.RecordIDs != nil {
		for ids := range slices.Chunk(request.RecordIDs, recordExportPageSize) {
			rows, err := readRecordExportPage(ctx, access, input, view, order, recordQueryPosition{}, ids)
			if err != nil {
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
			if err := export.writePage(ctx, access, ordered); err != nil {
				return err
			}
		}
		return nil
	}
	if input.Filter != nil || view.Filter != nil || effectiveRecordFormulaSort(input, view) != nil {
		query := newRecordExportQuery(access)
		query.allowFormulaCriteria = true
		if err := query.addCriteria(ctx, access, input, view); err != nil {
			return err
		}
		if query.formulaPlan != nil {
			ids, err := query.formulaRecordIDs(ctx, access, order)
			if err != nil {
				return err
			}
			if len(ids) > maxRecordExportRows {
				return recordExportRowLimit()
			}
			requested := recordQueryFields(input, view)
			for batch := range slices.Chunk(ids, input.Limit) {
				rows, err := readFormulaQueryRows(ctx, access, batch, requested, false)
				if err != nil {
					return err
				}
				if err := export.writePage(ctx, access, rows); err != nil {
					return err
				}
			}
			return nil
		}
	}
	var position recordQueryPosition
	for {
		rows, err := readRecordExportPage(ctx, access, input, view, order, position, nil)
		if err != nil {
			return err
		}
		if export.count+len(rows) > maxRecordExportRows {
			return recordExportRowLimit()
		}
		page := rows[:min(len(rows), input.Limit)]
		if err := export.writePage(ctx, access, page); err != nil {
			return err
		}
		if len(rows) <= input.Limit {
			return nil
		}
		last := page[len(page)-1]
		position = recordQueryPosition{ID: last.ID, At: &last.CreatedAt, Title: &last.titleKey}
	}
}

func recordExportRowLimit() error {
	return invalid("record_export_limit", "查询命中的可导出工作项超过 500 条，请缩小范围后重试")
}

// Authorization is a candidate predicate for both SQL and formula queries, so
// denied rows never consume either the formula budget or an export row slot.
func newRecordExportQuery(access recordAccess) *recordQueryStatement {
	query := newRecordQueryStatement(access)
	if access.admin {
		return query
	}
	rule := authzsql.ActionPolicy(authzsql.Table("export_type"), authzsql.Export).Parenthesized()
	ruleSQL := rule.SQL()
	grant := ruleSQL + `->'applications'='true'::jsonb`
	if !access.actor.IsApplication() {
		grant = recordMemberActionGrantSQL("r", rule, query.memberExpr(), query.bind(access.projectEditor))
	}
	query.predicates = append(query.predicates, `EXISTS (
		SELECT 1 FROM entity_types export_type
		WHERE (export_type.tenant_id,export_type.project_id,export_type.id)=(r.tenant_id,r.project_id,r.type_id)
		AND (NULLIF(`+ruleSQL+`,'null'::jsonb) IS NULL OR `+grant+`))`)
	return query
}

func readRecordExportPage(ctx context.Context, access recordAccess, input RecordQueryInput, view SavedView, order recordQueryOrder, position recordQueryPosition, ids []string) ([]recordQueryRow, error) {
	query := newRecordExportQuery(access)
	if err := query.addCriteria(ctx, access, input, view); err != nil {
		return nil, err
	}
	if ids != nil {
		query.predicates = append(query.predicates, "r.id = ANY("+query.bind(ids)+"::uuid[])")
	}
	requested := recordQueryFields(input, view)
	formulas, err := query.prepareFormulaProjection(ctx, access, requested)
	if err != nil {
		return nil, err
	}
	statement := query.statement(input, view, order, position)
	rows, err := queryRows(ctx, access.tx, scanRecordQueryRow, statement, query.args...)
	if err != nil {
		return nil, err
	}
	if err := access.projectRecordQueryFormulas(ctx, rows[:min(len(rows), input.Limit)], formulas, requested, true); err != nil {
		return nil, err
	}
	return rows, nil
}

type recordExportMetadata struct {
	id             string
	schedule       string
	scheduleStruct *Schedule
	parentID       string
	relations      map[string][]string
}

func loadRecordExportMetadata(ctx context.Context, access recordAccess, rows []recordQueryRow, includeSchedule, includeParent bool, relationColumns []recordExportRelationColumn) (map[string]recordExportMetadata, error) {
	if len(rows) == 0 || (!includeSchedule && !includeParent && len(relationColumns) == 0) {
		return nil, nil
	}
	ids := make([]string, 0, len(rows))
	for _, row := range rows {
		ids = append(ids, row.ID)
	}
	byID := make(map[string]recordExportMetadata, len(rows))
	if includeSchedule {
		items, err := queryRows(ctx, access.tx, func(row scanner) (recordExportMetadata, error) {
			var item recordExportMetadata
			if err := row.Scan(&item.id, &item.schedule); err != nil {
				return item, err
			}
			var schedule Schedule
			if err := json.Unmarshal([]byte(item.schedule), &schedule); err == nil {
				item.scheduleStruct = &schedule
			}
			return item, nil
		}, `SELECT id,jsonb_strip_nulls(jsonb_build_object(
			'startDate',planned_start_date,'dueDate',planned_due_date,'estimateMinutes',estimate_minutes))::text
			FROM records WHERE (tenant_id,project_id)=($1,$2) AND id=ANY($3::uuid[])
			AND (planned_start_date IS NOT NULL OR planned_due_date IS NOT NULL OR estimate_minutes IS NOT NULL)`,
			access.actor.TenantID, access.projectID, ids)
		if err != nil {
			return nil, err
		}
		byID = indexBy(items, func(item recordExportMetadata) string { return item.id })
	}
	if includeParent {
		type parentPair struct {
			id       string
			parentID string
		}
		parents, err := queryRows(ctx, access.tx, func(row scanner) (parentPair, error) {
			var p parentPair
			err := row.Scan(&p.id, &p.parentID)
			return p, err
		}, `SELECT req.id::text, COALESCE(task_parent.id::text, link_parent.id::text, '')
			FROM unnest($3::uuid[]) AS req(id)
			LEFT JOIN tasks t ON (t.tenant_id, t.project_id, t.id) = ($1, $2, req.id)
			LEFT JOIN records task_parent ON (task_parent.tenant_id, task_parent.project_id, task_parent.id) = ($1, $2, t.owner_id)
				AND task_parent.archived_at IS NULL AND `+authzsql.RowVisible(authzsql.Table("task_parent"), authzsql.Param(4), authzsql.Param(5), authzsql.NotDeleted)+`
			LEFT JOIN LATERAL (
				SELECT p.id FROM record_links l
				JOIN records p ON (p.tenant_id, p.project_id, p.id) = (l.tenant_id, l.project_id, l.source_id)
				WHERE (l.tenant_id, l.project_id, l.target_id) = ($1, $2, req.id)
					AND l.hierarchy AND p.archived_at IS NULL AND `+authzsql.RowVisible(authzsql.Table("p"), authzsql.Param(4), authzsql.Param(5), authzsql.NotDeleted)+`
				LIMIT 1
			) link_parent ON task_parent.id IS NULL`,
			access.actor.TenantID, access.projectID, ids, access.memberID(), access.admin)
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
		var query string
		if relCol.direction == "forward" {
			query = `SELECT l.source_id::text, peer.id::text
				FROM record_links l
				JOIN records peer ON (peer.tenant_id, peer.project_id, peer.id) = (l.tenant_id, l.project_id, l.target_id)
				WHERE (l.tenant_id, l.project_id, l.relation_id) = ($1, $2, $3)
					AND l.source_id = ANY($4::uuid[])
					AND peer.archived_at IS NULL AND ` + authzsql.RowVisible(authzsql.Table("peer"), authzsql.Param(5), authzsql.Param(6), authzsql.NotDeleted) + `
				ORDER BY l.source_id, peer.id`
		} else {
			query = `SELECT l.target_id::text, peer.id::text
				FROM record_links l
				JOIN records peer ON (peer.tenant_id, peer.project_id, peer.id) = (l.tenant_id, l.project_id, l.source_id)
				WHERE (l.tenant_id, l.project_id, l.relation_id) = ($1, $2, $3)
					AND l.target_id = ANY($4::uuid[])
					AND peer.archived_at IS NULL AND ` + authzsql.RowVisible(authzsql.Table("peer"), authzsql.Param(5), authzsql.Param(6), authzsql.NotDeleted) + `
				ORDER BY l.target_id, peer.id`
		}
		edges, err := queryRows(ctx, access.tx, func(row scanner) (edge, error) {
			var e edge
			err := row.Scan(&e.anchorID, &e.peerID)
			return e, err
		}, query, access.actor.TenantID, access.projectID, relCol.relation.ID, ids, access.memberID(), access.admin)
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

func (export *recordCSVExport) writePage(ctx context.Context, access recordAccess, rows []recordQueryRow) error {
	metadata, err := loadRecordExportMetadata(ctx, access, rows, export.includeSchedule, export.includeParent, export.relationColumns)
	if err != nil {
		return err
	}
	forCSV := export.format == RecordImportFormatCSV
	for _, row := range rows {
		meta := metadata[row.ID]
		typeFields := export.fieldsByType[row.TypeID]
		cells := make([]string, len(export.columns))
		for index, column := range export.columns {
			if export.importable {
				field, hasField := typeFields[column]
				cells[index] = formatImportableExportCell(row, meta, field, hasField, column, forCSV)
			} else {
				cells[index] = recordExportCell(row, meta, column, forCSV)
			}
		}
		if err := export.write(cells); err != nil {
			return err
		}
		export.count++
	}
	return nil
}

func (export *recordCSVExport) write(cells []string) error {
	if export.format == RecordImportFormatXLSX {
		return export.writeXLSXRowStyled(cells, 0)
	}
	if len(cells) == 1 && cells[0] == "" {
		// A blank line is skipped by CSV readers. Preserve the redacted row as one empty cell.
		export.buffer.WriteString("\"\"\n")
	} else if err := export.writer.Write(cells); err != nil {
		return err
	}
	export.writer.Flush()
	if export.buffer.Len() > maxRecordExportBytes {
		return invalid("record_export_limit", "导出文件超过 10 MiB，请减少工作项或导出列后重试")
	}
	return export.writer.Error()
}

func recordExportCell(row recordQueryRow, meta recordExportMetadata, column string, forCSV bool) string {
	safe := func(text string) string {
		if forCSV {
			return safeRecordCSVText(text)
		}
		return text
	}
	switch column {
	case "__id":
		return safe(row.ID)
	case "__title":
		return safe(row.Title)
	case "__type":
		return safe(row.TypeID)
	case "__status":
		return safe(row.Status)
	case "__parent":
		return safe(meta.parentID)
	case "__assignees":
		return safe(strings.Join(row.AssigneeIDs, " | "))
	case "__schedule":
		return meta.schedule
	default:
		if strings.HasPrefix(column, importRelationPrefix) || strings.HasPrefix(column, importRelationReversePrefix) {
			return safe(strings.Join(meta.relations[column], " | "))
		}
		value := row.Values[column]
		if len(value) == 0 || string(value) == "null" {
			return ""
		}
		if value[0] == '"' {
			var text string
			if err := json.Unmarshal(value, &text); err == nil {
				return safe(text)
			}
		}
		// PostgreSQL supplies actual JSON values here. Keep numeric literals exact,
		// including negative numbers, while user-supplied text takes the safe path above.
		return string(value)
	}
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

func recordExportUnavailable() error {
	return missing("record_export_unavailable", "所选工作项不存在或无法导出")
}
