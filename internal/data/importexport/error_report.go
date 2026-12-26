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

	importexportbiz "github.com/AsterLabsHQ/aster-server/internal/biz/importexport"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
)

const (
	csvReportMarker     = "__ones_import_error_report_v1"
	csvReport1904Marker = "__ones_import_error_report_v1_1904"
)

func (s *Service) RecordImportErrors(ctx context.Context, actor importexportbiz.Actor, projectID, importID, format string) (importexportbiz.RecordImportTemplateResult, error) {
	if err := s.collaborators.RejectAutomationExecution(ctx, actor); err != nil {
		return importexportbiz.RecordImportTemplateResult{}, err
	}
	if !configIdentifier.MatchString(projectID) {
		return importexportbiz.RecordImportTemplateResult{}, missing("project_not_found", "项目不存在或无法访问")
	}
	var workbook *excelize.File
	defer func() {
		if workbook != nil {
			_ = workbook.Close()
		}
	}()
	result, err := inTransaction(ctx, s.tx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead}, func(tx *sql.Tx) (importexportbiz.RecordImportTemplateResult, error) {
		revision, err := s.collaborators.AuthorizeRecordForm(ctx, tx, actor, projectID)
		if err != nil {
			return importexportbiz.RecordImportTemplateResult{}, err
		}
		access, err := s.collaborators.LoadAccess(ctx, tx, actor, projectID)
		if err != nil {
			return importexportbiz.RecordImportTemplateResult{}, err
		}
		row, err := loadRecordImportSessionRow(ctx, tx, actor.TenantID(), projectID, importID, false)
		if err != nil {
			return importexportbiz.RecordImportTemplateResult{}, err
		}
		if !access.Admin && !sessionActorMatches(actor, row.actorMemberID, row.actorInstallationID) {
			return importexportbiz.RecordImportTemplateResult{}, recordImportNotFound()
		}

		normalizedFormat, err := normalizeRecordImportFormat(format, row.session.FileFormat)
		if err != nil {
			return importexportbiz.RecordImportTemplateResult{}, err
		}

		session, visibility, err := s.projectRecordImportSession(ctx, actor, access, revision, row.session)
		if err != nil {
			return importexportbiz.RecordImportTemplateResult{}, err
		}
		headerRow1, headerRow2, errorColIdx := buildImportErrorReportHeaders(session)
		useExecutionErrors := session.QueuedAt != nil || session.Status != RecordImportStatusPending

		type errorReportRow struct {
			rowIndex      int
			rawCells      []string
			previewErrors []importexportbiz.RecordImportRowError
			targetID      string
			inputErrors   []importexportbiz.RecordImportRowError
			errorCode     string
			errorColumn   string
			errorMessage  string
		}

		fetchBatch := func(afterRowIndex int) ([]errorReportRow, error) {
			rows, err := tx.QueryContext(ctx, `SELECT row_index, raw_cells, preview_errors, COALESCE(preview_target_id::text, ''),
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
			batch, err := platformdb.ScanRows(rows, func(sc scanner) (errorReportRow, error) {
				var item errorReportRow
				var rawCellsJSON, previewErrsJSON []byte
				if err := sc.Scan(&item.rowIndex, &rawCellsJSON, &previewErrsJSON,
					&item.targetID, &item.errorCode, &item.errorColumn, &item.errorMessage); err != nil {
					return errorReportRow{}, err
				}
				if err := json.Unmarshal(rawCellsJSON, &item.rawCells); err != nil {
					return errorReportRow{}, err
				}
				if len(previewErrsJSON) > 0 {
					var issues []storedPreviewError
					if err := json.Unmarshal(previewErrsJSON, &issues); err != nil {
						return errorReportRow{}, err
					}
					for _, issue := range issues {
						if issue.InputOnly {
							item.inputErrors = append(item.inputErrors, issue.RecordImportRowError)
						}
						item.previewErrors = append(item.previewErrors, issue.RecordImportRowError)
					}
				}
				return item, nil
			})
			if err != nil || session.Mode != importexportbiz.RecordImportModeUpdate {
				return batch, err
			}

			// Reauthorize the original targets even if display codes have changed hands.
			var targets []UpdateRecordInput
			for _, item := range batch {
				if item.targetID != "" && item.errorCode != "import_canceled" {
					targets = append(targets, UpdateRecordInput{RecordID: item.targetID})
				}
			}
			if len(targets) == 0 {
				return batch, nil
			}
			visible, err := access.LoadUpdateBatch(ctx, targets, nil)
			if err != nil {
				return nil, err
			}
			idCol, _ := findUpdateIdentifierColumn(row.session.Columns)
			for i := range batch {
				item := &batch[i]
				if item.targetID == "" || item.errorCode == "import_canceled" {
					continue
				}
				if _, ok := visible.Records[item.targetID]; ok {
					continue
				}
				unknown := invisibleRecord()
				if useExecutionErrors {
					// Execution reports only the first failure, with parsing errors first.
					if len(item.inputErrors) == 0 {
						item.errorColumn, item.errorCode, item.errorMessage = idCol.Target, unknown.Code, unknown.Message
					}
					continue
				}
				item.previewErrors = append(item.inputErrors, importexportbiz.RecordImportRowError{
					Column: idCol.Target, Code: unknown.Code, Message: unknown.Message,
				})
			}
			return batch, nil
		}

		filename := "import-errors-" + row.session.ID + "." + normalizedFormat
		switch normalizedFormat {
		case importexportbiz.RecordImportFormatCSV:
			var buf bytes.Buffer
			writer := csv.NewWriter(&buf)
			marker := csvReportMarker
			if session.Date1904 {
				marker = csvReport1904Marker
			}
			header := csvSafeHeaderRow(headerRow1)
			header[errorColIdx] = marker + ":" + header[errorColIdx]
			if err := writer.Write(header); err != nil {
				return importexportbiz.RecordImportTemplateResult{}, err
			}
			if len(headerRow2) > 0 {
				if err := writer.Write(csvSafeHeaderRow(headerRow2)); err != nil {
					return importexportbiz.RecordImportTemplateResult{}, err
				}
			}
			lastIdx := 0
			for {
				batch, err := fetchBatch(lastIdx)
				if err != nil {
					return importexportbiz.RecordImportTemplateResult{}, err
				}
				if len(batch) == 0 {
					break
				}
				for _, item := range batch {
					lastIdx = item.rowIndex
					errText := visibility.formatImportErrorDescription(useExecutionErrors, item.previewErrors, item.errorColumn, item.errorMessage, item.errorCode)
					outCells := buildImportErrorReportRow(item.rawCells, len(headerRow1), errorColIdx, errText, true)
					if err := writer.Write(outCells); err != nil {
						return importexportbiz.RecordImportTemplateResult{}, err
					}
				}
				if len(batch) < recordImportReadBatchSize {
					break
				}
			}
			writer.Flush()
			if err := writer.Error(); err != nil {
				return importexportbiz.RecordImportTemplateResult{}, err
			}
			return importexportbiz.RecordImportTemplateResult{
				Content:     buf.Bytes(),
				ContentType: importexportbiz.RecordImportContentTypeCSV,
				Filename:    filename,
			}, nil

		default:
			workbook = excelize.NewFile()
			if err := workbook.SetWorkbookProps(&excelize.WorkbookPropsOptions{Date1904: &session.Date1904}); err != nil {
				return importexportbiz.RecordImportTemplateResult{}, err
			}
			if err := workbook.SetSheetName("Sheet1", recordImportSheetName); err != nil {
				return importexportbiz.RecordImportTemplateResult{}, err
			}
			sw, err := workbook.NewStreamWriter(recordImportSheetName)
			if err != nil {
				return importexportbiz.RecordImportTemplateResult{}, err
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
				return importexportbiz.RecordImportTemplateResult{}, err
			}
			if len(headerRow2) > 0 {
				if err := writeXLSXRow(headerRow2); err != nil {
					return importexportbiz.RecordImportTemplateResult{}, err
				}
			}
			lastIdx := 0
			for {
				batch, err := fetchBatch(lastIdx)
				if err != nil {
					return importexportbiz.RecordImportTemplateResult{}, err
				}
				if len(batch) == 0 {
					break
				}
				for _, item := range batch {
					lastIdx = item.rowIndex
					errText := visibility.formatImportErrorDescription(useExecutionErrors, item.previewErrors, item.errorColumn, item.errorMessage, item.errorCode)
					outCells := buildImportErrorReportRow(item.rawCells, len(headerRow1), errorColIdx, errText, false)
					if err := writeXLSXRow(outCells); err != nil {
						return importexportbiz.RecordImportTemplateResult{}, err
					}
				}
				if len(batch) < recordImportReadBatchSize {
					break
				}
			}
			if err := sw.Flush(); err != nil {
				return importexportbiz.RecordImportTemplateResult{}, err
			}
			return importexportbiz.RecordImportTemplateResult{
				ContentType: importexportbiz.RecordImportContentTypeXLSX,
				Filename:    filename,
			}, nil
		}
	})
	if err != nil {
		return importexportbiz.RecordImportTemplateResult{}, err
	}
	if workbook != nil {
		buffer, err := workbook.WriteToBuffer()
		if err != nil {
			return importexportbiz.RecordImportTemplateResult{}, err
		}
		result.Content = buffer.Bytes()
	}
	return result, nil
}

func buildImportErrorReportHeaders(session importexportbiz.RecordImportSession) (row1 []string, row2 []string, errorColIdx int) {
	errorColIdx = -1
	row1 = make([]string, len(session.Columns))
	for i, col := range session.Columns {
		header := col.RawHeader
		if session.HeaderMode == "id" && !col.Ignored && col.Status == "matched" && col.Target != "" {
			header = col.Target
		}
		row1[i] = header
		if col.RawHeader == importexportbiz.ImportColError || col.RawHeader == "错误说明" {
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
			row1 = append(row1, importexportbiz.ImportColError)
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

func formatImportErrorDescription(useExecutionErrors bool, previewErrors []importexportbiz.RecordImportRowError, errCol, errMsg, errCode string) string {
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
