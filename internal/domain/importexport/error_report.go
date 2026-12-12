package importexport

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/xuri/excelize/v2"

	platformdb "ones.local/backend/internal/platform/db"
)

const (
	csvReportMarker     = "__ones_import_error_report_v1"
	csvReport1904Marker = "__ones_import_error_report_v1_1904"
)

func (s *Service) RecordImportErrors(ctx context.Context, actor Actor, projectID, importID, format string) (RecordImportTemplateResult, error) {
	if err := s.collaborators.RejectAutomationExecution(ctx, actor); err != nil {
		return RecordImportTemplateResult{}, err
	}
	if !configIdentifier.MatchString(projectID) {
		return RecordImportTemplateResult{}, missing("project_not_found", "项目不存在或无法访问")
	}
	var workbook *excelize.File
	defer func() {
		if workbook != nil {
			_ = workbook.Close()
		}
	}()
	result, err := inTransaction(ctx, s.tx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead}, func(tx *sql.Tx) (RecordImportTemplateResult, error) {
		revision, err := s.collaborators.AuthorizeRecordForm(ctx, tx, actor, projectID)
		if err != nil {
			return RecordImportTemplateResult{}, err
		}
		access, err := s.collaborators.LoadAccess(ctx, tx, actor, projectID)
		if err != nil {
			return RecordImportTemplateResult{}, err
		}
		row, err := loadRecordImportSessionRow(ctx, tx, actor.TenantID(), projectID, importID, false)
		if err != nil {
			return RecordImportTemplateResult{}, err
		}
		if !access.Admin && !sessionActorMatches(actor, row.actorMemberID, row.actorInstallationID) {
			return RecordImportTemplateResult{}, recordImportNotFound()
		}

		fallback := row.session.FileFormat
		if row.session.SourceFormat == RecordImportSourceMedia {
			fallback = RecordImportFormatCSV
		}
		normalizedFormat, err := normalizeRecordImportFormat(format, fallback)
		if err != nil {
			return RecordImportTemplateResult{}, err
		}

		session, visibility, err := s.projectRecordImportSession(ctx, actor, access, revision, row.session)
		if err != nil {
			return RecordImportTemplateResult{}, err
		}
		headerRow1, headerRow2, errorColIdx := buildImportErrorReportHeaders(session)
		if session.SourceFormat == RecordImportSourceMedia {
			headerRow1, headerRow2, errorColIdx = []string{"rowNumber", importColError}, nil, 1
		}
		useExecutionErrors := session.QueuedAt != nil || session.Status != RecordImportStatusPending

		type errorReportRow struct {
			rowIndex      int
			rawCells      []string
			previewErrors []RecordImportRowError
			execStatus    string
			errorCode     string
			errorColumn   string
			errorMessage  string
		}

		fetchBatch := func(afterRowIndex int) ([]errorReportRow, error) {
			rows, err := tx.QueryContext(ctx, `SELECT row_index, raw_cells, preview_errors, execution_status,
				COALESCE(error_code, ''), COALESCE(error_column, ''), COALESCE(error_message, '')
			FROM record_import_rows
			WHERE tenant_id = $1 AND project_id = $2 AND import_id = $3::uuid
				AND row_index > $4 AND (($6::boolean AND execution_status IN ('failed', 'skipped'))
					OR (NOT $6::boolean AND preview_valid = false))
			ORDER BY row_index ASC
			LIMIT $5`, actor.TenantID(), projectID, importID, afterRowIndex, recordImportReadBatchSize, useExecutionErrors)
			if err != nil {
				return nil, err
			}
			return platformdb.ScanRows(rows, func(sc scanner) (errorReportRow, error) {
				var item errorReportRow
				var rawCellsJSON, previewErrsJSON []byte
				if err := sc.Scan(&item.rowIndex, &rawCellsJSON, &previewErrsJSON,
					&item.execStatus, &item.errorCode, &item.errorColumn, &item.errorMessage); err != nil {
					return errorReportRow{}, err
				}
				if session.SourceFormat == RecordImportSourceMedia {
					// Never echo filenames, directory values, descriptions or links into reports.
					item.rawCells = []string{fmt.Sprint(item.rowIndex)}
					item.errorMessage = unavailableImportRowDescription
					item.previewErrors = []RecordImportRowError{{Message: unavailableImportRowDescription}}
					return item, nil
				}
				if err := json.Unmarshal(rawCellsJSON, &item.rawCells); err != nil {
					return errorReportRow{}, err
				}
				if len(previewErrsJSON) > 0 {
					if err := json.Unmarshal(previewErrsJSON, &item.previewErrors); err != nil {
						return errorReportRow{}, err
					}
				}
				return item, nil
			})
		}

		filename := "import-errors-" + row.session.ID + "." + normalizedFormat
		switch normalizedFormat {
		case RecordImportFormatCSV:
			var buf bytes.Buffer
			writer := csv.NewWriter(&buf)
			marker := csvReportMarker
			if session.date1904 {
				marker = csvReport1904Marker
			}
			header := csvSafeHeaderRow(headerRow1)
			header[errorColIdx] = marker + ":" + header[errorColIdx]
			if err := writer.Write(header); err != nil {
				return RecordImportTemplateResult{}, err
			}
			if len(headerRow2) > 0 {
				if err := writer.Write(csvSafeHeaderRow(headerRow2)); err != nil {
					return RecordImportTemplateResult{}, err
				}
			}
			lastIdx := 0
			for {
				batch, err := fetchBatch(lastIdx)
				if err != nil {
					return RecordImportTemplateResult{}, err
				}
				if len(batch) == 0 {
					break
				}
				for _, item := range batch {
					lastIdx = item.rowIndex
					errText := visibility.formatImportErrorDescription(useExecutionErrors, item.previewErrors, item.errorColumn, item.errorMessage, item.errorCode)
					outCells := buildImportErrorReportRow(item.rawCells, len(headerRow1), errorColIdx, errText, true)
					if err := writer.Write(outCells); err != nil {
						return RecordImportTemplateResult{}, err
					}
				}
				if len(batch) < recordImportReadBatchSize {
					break
				}
			}
			writer.Flush()
			if err := writer.Error(); err != nil {
				return RecordImportTemplateResult{}, err
			}
			return RecordImportTemplateResult{
				Content:     buf.Bytes(),
				ContentType: RecordImportContentTypeCSV,
				Filename:    filename,
			}, nil

		default:
			workbook = excelize.NewFile()
			if err := workbook.SetWorkbookProps(&excelize.WorkbookPropsOptions{Date1904: &session.date1904}); err != nil {
				return RecordImportTemplateResult{}, err
			}
			if err := workbook.SetSheetName("Sheet1", recordImportSheetName); err != nil {
				return RecordImportTemplateResult{}, err
			}
			sw, err := workbook.NewStreamWriter(recordImportSheetName)
			if err != nil {
				return RecordImportTemplateResult{}, err
			}
			rowNum := 1
			writeXLSXRow := func(cells []string) error {
				vals := make([]any, len(cells))
				for i, v := range cells {
					vals[i] = v
				}
				cellRef, err := excelize.CoordinatesToCellName(1, rowNum)
				if err != nil {
					return err
				}
				rowNum++
				return sw.SetRow(cellRef, vals)
			}
			if err := writeXLSXRow(headerRow1); err != nil {
				return RecordImportTemplateResult{}, err
			}
			if len(headerRow2) > 0 {
				if err := writeXLSXRow(headerRow2); err != nil {
					return RecordImportTemplateResult{}, err
				}
			}
			lastIdx := 0
			for {
				batch, err := fetchBatch(lastIdx)
				if err != nil {
					return RecordImportTemplateResult{}, err
				}
				if len(batch) == 0 {
					break
				}
				for _, item := range batch {
					lastIdx = item.rowIndex
					errText := visibility.formatImportErrorDescription(useExecutionErrors, item.previewErrors, item.errorColumn, item.errorMessage, item.errorCode)
					outCells := buildImportErrorReportRow(item.rawCells, len(headerRow1), errorColIdx, errText, false)
					if err := writeXLSXRow(outCells); err != nil {
						return RecordImportTemplateResult{}, err
					}
				}
				if len(batch) < recordImportReadBatchSize {
					break
				}
			}
			if err := sw.Flush(); err != nil {
				return RecordImportTemplateResult{}, err
			}
			return RecordImportTemplateResult{
				ContentType: RecordImportContentTypeXLSX,
				Filename:    filename,
			}, nil
		}
	})
	if err != nil {
		return RecordImportTemplateResult{}, err
	}
	if workbook != nil {
		buffer, err := workbook.WriteToBuffer()
		if err != nil {
			return RecordImportTemplateResult{}, err
		}
		result.Content = buffer.Bytes()
	}
	return result, nil
}

func buildImportErrorReportHeaders(session RecordImportSession) (row1 []string, row2 []string, errorColIdx int) {
	errorColIdx = -1
	row1 = make([]string, len(session.Columns))
	for i, col := range session.Columns {
		header := col.RawHeader
		if session.HeaderMode == "id" && !col.Ignored && col.Status == "matched" && col.Target != "" {
			header = col.Target
		}
		row1[i] = header
		if col.RawHeader == importColError || col.RawHeader == "错误说明" {
			errorColIdx = i
		}
	}
	if session.HeaderRows == 2 {
		row2 = make([]string, len(session.Columns))
		for i, col := range session.Columns {
			label := col.LabelHeader
			if label == "" && col.TargetName != "" {
				label = col.TargetName
			}
			row2[i] = label
		}
	}
	if errorColIdx < 0 {
		errorColIdx = len(row1)
		if session.HeaderMode == "id" {
			row1 = append(row1, importColError)
		} else {
			row1 = append(row1, "错误说明")
		}
		if len(row2) > 0 {
			row2 = append(row2, "错误说明")
		}
	}
	return row1, row2, errorColIdx
}

func csvSafeHeaderRow(row []string) []string {
	out := make([]string, len(row))
	for i, cell := range row {
		out[i] = escapeCSVReportCell(cell)
	}
	return out
}

func escapeCSVReportCell(value string) string {
	if strings.HasPrefix(value, "'") {
		return "'" + value
	}
	return safeRecordCSVText(value)
}

func buildImportErrorReportRow(rawCells []string, width, errorColIdx int, errText string, forCSV bool) []string {
	out := make([]string, width)
	for i := 0; i < len(rawCells) && i < width; i++ {
		if i == errorColIdx {
			continue
		}
		val := rawCells[i]
		if forCSV {
			if _, isNum := canonicalizeImportDecimal(val); !isNum {
				val = escapeCSVReportCell(val)
			}
		}
		out[i] = val
	}
	if forCSV {
		out[errorColIdx] = escapeCSVReportCell(errText)
	} else {
		out[errorColIdx] = errText
	}
	return out
}

func formatImportErrorDescription(useExecutionErrors bool, previewErrors []RecordImportRowError, errCol, errMsg, errCode string) string {
	if !useExecutionErrors && len(previewErrors) > 0 {
		parts := make([]string, 0, len(previewErrors))
		for _, e := range previewErrors {
			if e.Column != "" {
				parts = append(parts, fmt.Sprintf("[%s] %s", e.Column, e.Message))
			} else {
				parts = append(parts, e.Message)
			}
		}
		return strings.Join(parts, "; ")
	}
	if errMsg != "" {
		if errCol != "" {
			return fmt.Sprintf("[%s] %s", errCol, errMsg)
		}
		return errMsg
	}
	if len(previewErrors) > 0 {
		parts := make([]string, 0, len(previewErrors))
		for _, e := range previewErrors {
			if e.Column != "" {
				parts = append(parts, fmt.Sprintf("[%s] %s", e.Column, e.Message))
			} else {
				parts = append(parts, e.Message)
			}
		}
		return strings.Join(parts, "; ")
	}
	return errCode
}
