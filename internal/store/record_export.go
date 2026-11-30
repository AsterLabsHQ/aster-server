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
}

type RecordExportResult struct {
	CSV   []byte
	Count int
}

var recordExportColumnTitles = map[string]string{
	"__id": "工作项 ID", "__title": "名称", "__type": "工作项类型 ID", "__status": "状态 ID",
	"__assignees": "执行成员 ID", "__schedule": "排期",
}

func normalizeRecordExport(input *RecordExportInput) (RecordQueryInput, error) {
	if input.RecordIDs != nil {
		if input.Query != nil || len(input.RecordIDs) == 0 || !validRecordIDs(input.RecordIDs, maxRecordExportRows) {
			return RecordQueryInput{}, invalid("invalid_record_export", "请选择至多 500 个不同的工作项，或按查询条件导出")
		}
	} else if input.OmitUnavailable {
		return RecordQueryInput{}, invalid("invalid_record_export", "仅按工作项标识导出时可忽略不可用的记录")
	}
	if input.Columns == nil {
		input.Columns = []string{"__title"}
	}
	if len(input.Columns) == 0 || !validDefinitionIDs(input.Columns, 84) {
		return RecordQueryInput{}, invalid("invalid_record_export", "请选择 1 至 84 个不同的导出列")
	}
	var query RecordQueryInput
	if input.Query != nil {
		query = *input.Query
		if query.Cursor != "" || query.Limit != 0 || query.FieldIDs != nil {
			return RecordQueryInput{}, invalid("invalid_record_export", "导出查询不能指定分页或字段投影")
		}
	}
	query.Limit = recordExportPageSize
	if err := normalizeRecordQuery(&query); err != nil {
		return RecordQueryInput{}, err
	}
	fields := make([]string, 0, len(input.Columns))
	for _, id := range input.Columns {
		if _, builtin := recordExportColumnTitles[id]; !builtin {
			fields = append(fields, id)
		}
	}
	query.FieldIDs = &fields
	return query, nil
}

// ExportRecords reuses the list's row and field projection and reads the export
// grants and cell values from the same authorized snapshot.
func (s *Store) ExportRecords(ctx context.Context, actor Principal, projectID string, input RecordExportInput) (RecordExportResult, error) {
	query, err := normalizeRecordExport(&input)
	if err != nil {
		return RecordExportResult{}, err
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return RecordExportResult{}, err
	}
	defer tx.Rollback()
	if _, _, err := authorizeRecordForm(ctx, tx, actor, projectID, false); err != nil {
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
	export := recordCSVExport{columns: input.Columns, includeSchedule: slices.Contains(input.Columns, "__schedule")}
	export.writer = csv.NewWriter(&export.buffer)
	headers := make([]string, len(input.Columns))
	for index, column := range input.Columns {
		headers[index] = recordExportColumnTitles[column]
		if headers[index] == "" {
			headers[index] = safeRecordCSVText(column)
		}
	}
	if err := export.write(headers); err != nil {
		return RecordExportResult{}, err
	}
	if err := export.run(ctx, access, query, view, input); err != nil {
		return RecordExportResult{}, err
	}
	if err := tx.Commit(); err != nil {
		return RecordExportResult{}, err
	}
	return RecordExportResult{CSV: export.buffer.Bytes(), Count: export.count}, nil
}

type recordCSVExport struct {
	columns         []string
	includeSchedule bool
	buffer          bytes.Buffer
	writer          *csv.Writer
	count           int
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
			if err := export.writePage(ctx, access, ordered, !request.OmitUnavailable); err != nil {
				return err
			}
		}
		return nil
	}
	if input.Filter != nil || view.Filter != nil || effectiveRecordFormulaSort(input, view) != nil {
		query := newRecordQueryStatement(access)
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
				return invalid("record_export_limit", "查询命中的可见工作项超过 500 条，请缩小范围后重试")
			}
			requested := recordQueryFields(input, view)
			for batch := range slices.Chunk(ids, input.Limit) {
				rows, err := readFormulaQueryRows(ctx, access, batch, requested, false)
				if err != nil {
					return err
				}
				if err := export.writePage(ctx, access, rows, false); err != nil {
					return err
				}
			}
			return nil
		}
	}
	var position recordQueryPosition
	var visited int
	for {
		rows, err := readRecordExportPage(ctx, access, input, view, order, position, nil)
		if err != nil {
			return err
		}
		if visited+len(rows) > maxRecordExportRows {
			return invalid("record_export_limit", "查询命中的可见工作项超过 500 条，请缩小范围后重试")
		}
		page := rows[:min(len(rows), input.Limit)]
		if err := export.writePage(ctx, access, page, false); err != nil {
			return err
		}
		if len(rows) <= input.Limit {
			return nil
		}
		last := page[len(page)-1]
		position = recordQueryPosition{ID: last.ID, At: &last.CreatedAt, Title: &last.titleKey}
		visited += len(page)
	}
}

func readRecordExportPage(ctx context.Context, access recordAccess, input RecordQueryInput, view SavedView, order recordQueryOrder, position recordQueryPosition, ids []string) ([]recordQueryRow, error) {
	query := newRecordQueryStatement(access)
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
	id       string
	action   recordActionAccess
	roles    []string
	schedule string
}

func loadRecordExportMetadata(ctx context.Context, access recordAccess, rows []recordQueryRow, includeSchedule bool) (map[string]recordExportMetadata, error) {
	if len(rows) == 0 || access.admin && !includeSchedule {
		return nil, nil
	}
	ids := make([]string, 0, len(rows))
	for _, row := range rows {
		ids = append(ids, row.ID)
	}
	items, err := queryRows(ctx, access.tx, func(row scanner) (recordExportMetadata, error) {
		var item recordExportMetadata
		var policy, roles []byte
		if err := row.Scan(&item.id, &item.action.creatorMemberID, &policy, &roles, &item.schedule); err != nil {
			return item, err
		}
		if len(policy) != 0 {
			if err := json.Unmarshal(policy, &item.action.policy); err != nil {
				return item, err
			}
		}
		return item, json.Unmarshal(roles, &item.roles)
	}, `SELECT r.id, COALESCE(r.created_by_member_id, ''), kind.action_policy, `+actorRecordActionRolesSQL+`,
		CASE WHEN $5::boolean AND (r.planned_start_date IS NOT NULL OR r.planned_due_date IS NOT NULL OR r.estimate_minutes IS NOT NULL)
		THEN jsonb_strip_nulls(jsonb_build_object('startDate', r.planned_start_date, 'dueDate', r.planned_due_date, 'estimateMinutes', r.estimate_minutes))::text
		ELSE '' END
		FROM records r JOIN entity_types kind ON (kind.tenant_id, kind.project_id, kind.id) = (r.tenant_id, r.project_id, r.type_id)
		WHERE r.tenant_id = $1 AND r.project_id = $2 AND r.id = ANY($3::uuid[])`,
		access.actor.TenantID, access.projectID, ids, access.memberID(), includeSchedule)
	return indexBy(items, func(item recordExportMetadata) string { return item.id }), err
}

func (export *recordCSVExport) writePage(ctx context.Context, access recordAccess, rows []recordQueryRow, requireAll bool) error {
	metadata, err := loadRecordExportMetadata(ctx, access, rows, export.includeSchedule)
	if err != nil {
		return err
	}
	for _, row := range rows {
		meta, hasMetadata := metadata[row.ID]
		if !access.admin {
			if !hasMetadata {
				return recordExportUnavailable()
			}
			record := Record{AssigneeIDs: row.AssigneeIDs, RoleAssignments: make(map[string][]string, len(meta.roles))}
			for _, role := range meta.roles {
				record.RoleAssignments[role] = []string{access.memberID()}
			}
			allowed, err := meta.action.allowsExport(ctx, access, record)
			if err != nil {
				return err
			}
			if !allowed {
				if requireAll {
					return recordExportUnavailable()
				}
				continue
			}
		}
		cells := make([]string, len(export.columns))
		for index, column := range export.columns {
			cells[index] = recordExportCell(row, meta, column)
		}
		if err := export.write(cells); err != nil {
			return err
		}
		export.count++
	}
	return nil
}

func (export *recordCSVExport) write(cells []string) error {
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

func recordExportCell(row recordQueryRow, meta recordExportMetadata, column string) string {
	switch column {
	case "__id":
		return safeRecordCSVText(row.ID)
	case "__title":
		return safeRecordCSVText(row.Title)
	case "__type":
		return safeRecordCSVText(row.TypeID)
	case "__status":
		return safeRecordCSVText(row.Status)
	case "__assignees":
		return safeRecordCSVText(strings.Join(row.AssigneeIDs, " | "))
	case "__schedule":
		return meta.schedule
	default:
		value := row.Values[column]
		if len(value) == 0 || string(value) == "null" {
			return ""
		}
		if value[0] == '"' {
			var text string
			if err := json.Unmarshal(value, &text); err == nil {
				return safeRecordCSVText(text)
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
