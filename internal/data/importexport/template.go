package importexport

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/csv"
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/xuri/excelize/v2"

	importexportbiz "github.com/AsterLabsHQ/aster-server/internal/biz/importexport"
)

const (
	recordImportSheetName        = "工作项导入"
	recordImportOptionsSheetName = "_options"
)

func (s *Service) RecordImportTemplate(ctx context.Context, actor importexportbiz.Actor, projectID, typeID, format string) (importexportbiz.RecordImportTemplateResult, error) {
	if !configIdentifier.MatchString(typeID) {
		return importexportbiz.RecordImportTemplateResult{}, invalid("unknown_type", "请选择当前项目的工作项类型")
	}
	normalizedFormat, err := normalizeRecordImportFormat(format, importexportbiz.RecordImportFormatXLSX)
	if err != nil {
		return importexportbiz.RecordImportTemplateResult{}, err
	}

	schema, err := inTransaction(ctx, s.tx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead}, func(tx *sql.Tx) (recordImportSchemaContext, error) {
		revision, err := s.collaborators.AuthorizeRecordForm(ctx, tx, actor, projectID)
		if err != nil {
			return recordImportSchemaContext{}, err
		}
		access, err := s.collaborators.LoadAccess(ctx, tx, actor, projectID)
		if err != nil {
			return recordImportSchemaContext{}, err
		}
		if err := access.CheckCreatable(ctx, typeID); err != nil {
			return recordImportSchemaContext{}, err
		}
		return s.loadRecordImportSchemaContext(ctx, actor, access, revision, importexportbiz.RecordImportModeCreate, typeID)
	})
	if err != nil {
		return importexportbiz.RecordImportTemplateResult{}, err
	}
	writable := schema.writableTargets()
	columns := make([]importexportbiz.RecordImportTemplateColumn, 0, len(writable))
	for _, target := range writable {
		columns = append(columns, importexportbiz.RecordImportTemplateColumn{
			ID:       target.ID,
			Name:     target.Name,
			Kind:     target.FieldKind,
			Required: target.Required,
			Options:  target.Options,
		})
	}
	filename := "import-template-" + typeID + "." + normalizedFormat
	switch normalizedFormat {
	case importexportbiz.RecordImportFormatCSV:
		content, err := buildRecordImportCSVTemplate(writable)
		if err != nil {
			return importexportbiz.RecordImportTemplateResult{}, err
		}
		return importexportbiz.RecordImportTemplateResult{
			Content:     content,
			ContentType: importexportbiz.RecordImportContentTypeCSV,
			Filename:    filename,
			Columns:     columns,
		}, nil
	default:
		content, err := buildRecordImportXLSXTemplate(writable)
		if err != nil {
			return importexportbiz.RecordImportTemplateResult{}, err
		}
		return importexportbiz.RecordImportTemplateResult{
			Content:     content,
			ContentType: importexportbiz.RecordImportContentTypeXLSX,
			Filename:    filename,
			Columns:     columns,
		}, nil
	}
}

func buildRecordImportCSVTemplate(targets []recordImportTarget) ([]byte, error) {
	var buf bytes.Buffer
	writer := csv.NewWriter(&buf)
	ids := make([]string, len(targets))
	names := make([]string, len(targets))
	for i, target := range targets {
		ids[i] = target.ID
		names[i] = safeRecordCSVText(target.Name)
	}
	if err := writer.Write(ids); err != nil {
		return nil, err
	}
	if err := writer.Write(names); err != nil {
		return nil, err
	}
	writer.Flush()
	if err := writer.Error(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func buildRecordImportXLSXTemplate(targets []recordImportTarget) ([]byte, error) {
	file := excelize.NewFile()
	defer func() { _ = file.Close() }()

	if err := file.SetSheetName("Sheet1", recordImportSheetName); err != nil {
		return nil, err
	}
	unlockedStyle, err := file.NewStyle(&excelize.Style{
		Protection: &excelize.Protection{Locked: false},
	})
	if err != nil {
		return nil, err
	}
	percentageColStyle, err := file.NewStyle(&excelize.Style{
		NumFmt:     49, // '@' text format prevents spreadsheet auto-scaling of typed percentages
		Protection: &excelize.Protection{Locked: false},
	})
	if err != nil {
		return nil, err
	}
	headerIDStyle, err := file.NewStyle(&excelize.Style{
		Font:       &excelize.Font{Bold: true, Color: "#4E5969"},
		Fill:       excelize.Fill{Type: "pattern", Color: []string{"#F2F3F5"}, Pattern: 1},
		Protection: &excelize.Protection{Locked: true},
	})
	if err != nil {
		return nil, err
	}
	headerNameStyle, err := file.NewStyle(&excelize.Style{
		Font:       &excelize.Font{Bold: true, Color: "#1D2129"},
		Fill:       excelize.Fill{Type: "pattern", Color: []string{"#E8F3FF"}, Pattern: 1},
		Protection: &excelize.Protection{Locked: true},
	})
	if err != nil {
		return nil, err
	}

	type choiceColumn struct {
		mainColIndex int
		target       recordImportTarget
		values       []string
	}
	var choiceColumns []choiceColumn
	for i, target := range targets {
		if (target.FieldKind == "select" || target.FieldKind == "multi_select") && len(target.Options) > 0 {
			if vals := templateOptionDropdownValues(target.Options); len(vals) > 0 {
				choiceColumns = append(choiceColumns, choiceColumn{
					mainColIndex: i + 1,
					target:       target,
					values:       vals,
				})
			}
		}
	}
	if len(choiceColumns) > 0 {
		if _, err := file.NewSheet(recordImportOptionsSheetName); err != nil {
			return nil, err
		}
		optSW, err := file.NewStreamWriter(recordImportOptionsSheetName)
		if err != nil {
			return nil, err
		}
		maxOpts := 0
		for _, cc := range choiceColumns {
			if len(cc.values) > maxOpts {
				maxOpts = len(cc.values)
			}
		}
		for r := 0; r < maxOpts; r++ {
			optRow := make([]any, len(choiceColumns))
			for c, cc := range choiceColumns {
				if r < len(cc.values) {
					optRow[c] = cc.values[r]
				}
			}
			cell, err := excelize.CoordinatesToCellName(1, r+1)
			if err != nil {
				return nil, err
			}
			if err := optSW.SetRow(cell, optRow); err != nil {
				return nil, err
			}
		}
		if err := optSW.Flush(); err != nil {
			return nil, err
		}
		if err := file.SetSheetVisible(recordImportOptionsSheetName, false); err != nil {
			return nil, err
		}
		for optIdx, cc := range choiceColumns {
			mainColName, err := excelize.ColumnNumberToName(cc.mainColIndex)
			if err != nil {
				return nil, err
			}
			optColName, err := excelize.ColumnNumberToName(optIdx + 1)
			if err != nil {
				return nil, err
			}
			dv := excelize.NewDataValidation(true)
			dv.SetSqref(fmt.Sprintf("%s3:%s%d", mainColName, mainColName, importexportbiz.MaxRecordImportRows+2))
			dv.SetSqrefDropList(fmt.Sprintf("'%s'!$%s$1:$%s$%d", recordImportOptionsSheetName, optColName, optColName, len(cc.values)))
			if cc.target.FieldKind == "select" {
				dv.SetInput("单选字段", "请从下拉列表选择选项名称，或直接填写选项 ID")
				dv.SetError(excelize.DataValidationErrorStyleWarning, "选项提示", "建议从下拉列表选择有效选项名称或填写对应选项 ID")
			} else {
				dv.SetInput("多选字段", "多个选项请使用 | 分隔，例如：选项A|选项B（可填写选项名称或 ID）")
				dv.ShowErrorMessage = false
			}
			if err := file.AddDataValidation(recordImportSheetName, dv); err != nil {
				return nil, err
			}
		}
	}

	// Configure worksheet-level metadata (validations, comments, sheet protection)
	// before streaming rows so StreamWriter.Flush serializes them into the final XML.
	if err := file.AddComment(recordImportSheetName, excelize.Comment{
		Cell:   "A1",
		Author: "Ones",
		Text:   "第 1 行为系统字段 ID（已锁定，请勿修改）；第 2 行为字段名称；请从第 3 行开始填写待导入数据，单次最多 5000 行。",
	}); err != nil {
		return nil, err
	}
	if err := file.ProtectSheet(recordImportSheetName, &excelize.SheetProtectionOptions{
		SelectLockedCells:   true,
		SelectUnlockedCells: true,
		FormatCells:         true,
		FormatColumns:       true,
		FormatRows:          true,
		InsertRows:          true,
		DeleteRows:          true,
		AutoFilter:          true,
		Sort:                true,
	}); err != nil {
		return nil, err
	}

	sw, err := file.NewStreamWriter(recordImportSheetName)
	if err != nil {
		return nil, err
	}
	if err := sw.SetPanes(&excelize.Panes{
		Freeze:      true,
		YSplit:      2,
		TopLeftCell: "A3",
		ActivePane:  "bottomLeft",
	}); err != nil {
		return nil, err
	}
	if len(targets) > 0 {
		if err := sw.SetColStyle(1, len(targets), unlockedStyle); err != nil {
			return nil, err
		}
		for i, target := range targets {
			if target.FieldKind == "percentage" {
				if err := sw.SetColStyle(i+1, i+1, percentageColStyle); err != nil {
					return nil, err
				}
			}
		}
		if err := sw.SetColWidth(1, len(targets), 20); err != nil {
			return nil, err
		}
	}
	row1 := make([]any, len(targets))
	row2 := make([]any, len(targets))
	for i, target := range targets {
		row1[i] = excelize.Cell{StyleID: headerIDStyle, Value: target.ID}
		row2[i] = excelize.Cell{StyleID: headerNameStyle, Value: target.Name}
	}
	if err := sw.SetRow("A1", row1); err != nil {
		return nil, err
	}
	if err := sw.SetRow("A2", row2); err != nil {
		return nil, err
	}
	if err := sw.Flush(); err != nil {
		return nil, err
	}

	var buf bytes.Buffer
	if err := file.Write(&buf); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func templateOptionDropdownValues(options []importexportbiz.Option) []string {
	disabled := importOptionDisabled(options)
	hasChildren := make(map[string]bool)
	idSet := make(map[string]bool, len(options))
	paths := importOptionPaths(options)
	tokenCounts := make(map[string]int, len(options))
	for _, opt := range options {
		idSet[opt.ID] = true
		if opt.ParentID != "" {
			hasChildren[opt.ParentID] = true
		}
		label := strings.TrimSpace(opt.Label)
		if label != "" {
			tokenCounts[label]++
		}
		if path := paths[opt.ID]; path != "" && path != label {
			tokenCounts[path]++
		}
	}
	result := make([]string, 0, len(options))
	for _, opt := range options {
		if disabled[opt.ID] || hasChildren[opt.ID] {
			continue
		}
		preferred := strings.TrimSpace(opt.Label)
		if path := paths[opt.ID]; path != "" {
			preferred = path
		}
		if preferred == "" || tokenCounts[preferred] > 1 || (idSet[preferred] && preferred != opt.ID) {
			result = append(result, opt.ID)
		} else {
			result = append(result, preferred)
		}
	}
	return result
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
