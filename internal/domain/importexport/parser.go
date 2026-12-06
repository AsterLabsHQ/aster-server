package importexport

import (
	"bufio"
	"bytes"
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/xuri/excelize/v2"

	"ones.local/backend/internal/platform/errs"
)

const (
	recordImportUnzipSizeLimit    = 128 << 20
	recordImportUnzipXMLSizeLimit = 4 << 20
)

func importFileTooLargeError() error {
	return errs.New(http.StatusRequestEntityTooLarge, "import_file_too_large", "导入文件超过 10 MB 上限，请拆分后重试")
}

func importColumnLimitError() error {
	return invalid("import_column_limit_exceeded", fmt.Sprintf("导入文件列数超过 %d 列上限", MaxRecordImportColumns))
}

func importRowLimitError() error {
	return invalid("import_row_limit_exceeded", fmt.Sprintf("单次导入最多支持 %d 行数据，请分批导入", MaxRecordImportRows))
}

// StreamRecordImportFile streams rows from a UTF-8 CSV (optional BOM) or XLSX
// file without materializing all rows in memory. Enforces the 10 MB file size
// limit and 200 column limit strictly without truncation.
func StreamRecordImportFile(format string, reader io.Reader, onRow func(rowNumber int, cells []string) error) error {
	normalized, err := normalizeRecordImportFormat(format, "")
	if err != nil {
		return err
	}
	switch normalized {
	case RecordImportFormatCSV:
		return streamRecordImportCSV(reader, onRow)
	case RecordImportFormatXLSX:
		return streamRecordImportXLSX(reader, onRow)
	default:
		return invalid("invalid_import_format", "文件格式仅支持 xlsx 或 csv")
	}
}

type byteLimitReader struct {
	reader   io.Reader
	limit    int64
	read     int64
	exceeded bool
}

func (r *byteLimitReader) Read(p []byte) (int, error) {
	if r.exceeded {
		return 0, importFileTooLargeError()
	}
	remaining := r.limit + 1 - r.read
	if int64(len(p)) > remaining {
		p = p[:remaining]
	}
	n, err := r.reader.Read(p)
	r.read += int64(n)
	if r.read > r.limit {
		r.exceeded = true
		return 0, importFileTooLargeError()
	}
	return n, err
}

func streamRecordImportCSV(reader io.Reader, onRow func(rowNumber int, cells []string) error) error {
	limited := &byteLimitReader{reader: reader, limit: MaxRecordImportBytes}
	buffered := bufio.NewReaderSize(limited, 32*1024)
	if bom, err := buffered.Peek(3); err == nil && len(bom) == 3 && bom[0] == 0xEF && bom[1] == 0xBB && bom[2] == 0xBF {
		_, _ = buffered.Discard(3)
	}
	csvReader := csv.NewReader(buffered)
	csvReader.FieldsPerRecord = -1
	csvReader.LazyQuotes = false

	rowNumber := 0
	for {
		cells, err := csvReader.Read()
		if errors.Is(err, io.EOF) {
			break
		}
		if limited.exceeded {
			return importFileTooLargeError()
		}
		if err != nil {
			var domain *errs.Error
			if errors.As(err, &domain) {
				return err
			}
			return invalid("invalid_import_file", "CSV 文件格式无效，请确认编码为 UTF-8 且引号匹配")
		}
		rowNumber++
		if len(cells) > MaxRecordImportColumns {
			return importColumnLimitError()
		}
		for _, cell := range cells {
			if !utf8.ValidString(cell) || strings.ContainsRune(cell, 0) {
				return invalid("invalid_import_file", "CSV 文件包含无效的 UTF-8 字符或空字节")
			}
		}
		if err := onRow(rowNumber, cells); err != nil {
			return err
		}
	}
	return nil
}

func streamRecordImportXLSX(reader io.Reader, onRow func(rowNumber int, cells []string) error) error {
	raw, err := io.ReadAll(io.LimitReader(reader, MaxRecordImportBytes+1))
	if err != nil {
		return invalid("invalid_import_file", "无法读取上传的 Excel 文件")
	}
	if int64(len(raw)) > MaxRecordImportBytes {
		return importFileTooLargeError()
	}
	if len(raw) == 0 {
		return invalid("empty_import_file", "导入文件为空")
	}
	file, err := excelize.OpenReader(bytes.NewReader(raw), excelize.Options{
		RawCellValue:      true,
		UnzipSizeLimit:    recordImportUnzipSizeLimit,
		UnzipXMLSizeLimit: recordImportUnzipXMLSizeLimit,
	})
	if err != nil {
		return invalid("invalid_import_file", "无法解析 Excel 文件，请上传有效的 .xlsx 文件")
	}
	defer func() { _ = file.Close() }()

	sheetName := firstVisibleImportSheet(file)
	if sheetName == "" {
		return invalid("empty_import_file", "Excel 文件不包含可用的工作表")
	}
	rows, err := file.Rows(sheetName)
	if err != nil {
		return invalid("invalid_import_file", "无法读取 Excel 工作表内容")
	}
	defer func() { _ = rows.Close() }()

	rowNumber := 0
	for rows.Next() {
		rowNumber++
		cells, err := rows.Columns()
		if err != nil {
			return invalid("invalid_import_file", "读取 Excel 行数据失败")
		}
		if len(cells) > MaxRecordImportColumns {
			return importColumnLimitError()
		}
		for _, cell := range cells {
			if !utf8.ValidString(cell) || strings.ContainsRune(cell, 0) {
				return invalid("invalid_import_file", "Excel 单元格包含无效字符")
			}
		}
		if err := onRow(rowNumber, cells); err != nil {
			return err
		}
	}
	if err := rows.Error(); err != nil {
		return invalid("invalid_import_file", "流式读取 Excel 失败")
	}
	return nil
}

func firstVisibleImportSheet(file *excelize.File) string {
	sheets := file.GetSheetList()
	for _, name := range sheets {
		if name == recordImportOptionsSheetName {
			continue
		}
		if visible, err := file.GetSheetVisible(name); err == nil && visible {
			return name
		}
	}
	if len(sheets) > 0 {
		return sheets[0]
	}
	return ""
}

func isImportRowEmpty(cells []string) bool {
	for _, cell := range cells {
		if strings.TrimSpace(cell) != "" {
			return false
		}
	}
	return true
}

func trimTrailingEmptyCells(cells []string, minLen int) []string {
	end := len(cells)
	for end > minLen && strings.TrimSpace(cells[end-1]) == "" {
		end--
	}
	return cells[:end]
}

// parseRecordImportStream streams a CSV or XLSX file using the default ONES
// source adapter.
func parseRecordImportStream(schema recordImportSchemaContext, format string, reader io.Reader,
	onDataRow func(rowNumber int, cells []string) error,
) (headerMode string, headerRows int, columns []RecordImportColumn, totalRows int, err error) {
	return parseRecordImportStreamWithSource(onesRecordImportSource{}, schema, format, reader, onDataRow)
}

// parseRecordImportStreamWithSource streams a CSV or XLSX file, matches headers
// via the selected source adapter against the work item type schema, enforces
// the 5000 data row and 200 column limits without truncation, and invokes
// onDataRow for each non-empty data row.
func parseRecordImportStreamWithSource(source recordImportSource, schema recordImportSchemaContext, format string, reader io.Reader,
	onDataRow func(rowNumber int, cells []string) error,
) (headerMode string, headerRows int, columns []RecordImportColumn, totalRows int, err error) {
	var row1, row2 []string
	var row1Set, row2Checked bool
	var row2Num int

	emitDataRow := func(rowNum int, cells []string) error {
		trimmed := trimTrailingEmptyCells(cells, len(columns))
		if isImportRowEmpty(trimmed) {
			return nil
		}
		if len(trimmed) > MaxRecordImportColumns {
			return importColumnLimitError()
		}
		totalRows++
		if totalRows > MaxRecordImportRows {
			return importRowLimitError()
		}
		if onDataRow != nil {
			return onDataRow(rowNum, trimmed)
		}
		return nil
	}

	err = StreamRecordImportFile(format, reader, func(rowNum int, cells []string) error {
		if !row1Set {
			trimmed := trimTrailingEmptyCells(cells, 0)
			if isImportRowEmpty(trimmed) {
				return invalid("empty_import_file", "导入文件第 1 行表头为空")
			}
			row1 = trimmed
			row1Set = true
			return nil
		}
		if !row2Checked {
			row2Checked = true
			row2 = trimTrailingEmptyCells(cells, len(row1))
			row2Num = rowNum
			headerMode, headerRows, columns = source.MatchHeaders(schema, row1, row2)
			if headerRows == 1 {
				return emitDataRow(row2Num, row2)
			}
			return nil
		}
		return emitDataRow(rowNum, cells)
	})
	if err != nil {
		return "", 0, nil, 0, err
	}
	if !row1Set {
		return "", 0, nil, 0, invalid("empty_import_file", "导入文件为空或缺少表头")
	}
	if !row2Checked {
		headerMode, headerRows, columns = source.MatchHeaders(schema, row1, nil)
	}
	return headerMode, headerRows, columns, totalRows, nil
}

// ParseImportDate parses ISO dates, slash dates, datetime strings, and Excel
// date cell renderings into canonical YYYY-MM-DD format.
func ParseImportDate(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", invalid("invalid_date", "日期不能为空")
	}
	layouts := []string{
		"2006-01-02",
		"2006/01/02",
		"2006-1-2",
		"2006/1/2",
		"2006-01-02 15:04:05.999999999",
		"2006-01-02 15:04:05",
		"2006-01-02 15:04",
		"2006/01/02 15:04:05.999999999",
		"2006/01/02 15:04:05",
		"2006/01/02 15:04",
		"2006-1-2 15:04:05",
		"2006-1-2 15:04",
		"2006/1/2 15:04:05",
		"2006/1/2 15:04",
		time.RFC3339,
		time.RFC3339Nano,
		"2006-01-02T15:04:05",
		"2006-01-02T15:04",
		"01-02-06",
		"01-02-06 15:04",
		"1/2/06",
		"1/2/06 15:04",
		"1/2/2006",
		"1/2/2006 15:04",
		"01/02/2006",
	}
	for _, layout := range layouts {
		if parsed, err := time.Parse(layout, trimmed); err == nil && parsed.Year() >= 1900 && parsed.Year() <= 9999 {
			return parsed.Format(time.DateOnly), nil
		}
	}
	if serial, err := strconv.ParseFloat(trimmed, 64); err == nil && serial >= 1 && serial < 2958466 {
		if parsed, err := excelize.ExcelDateToTime(serial, false); err == nil && parsed.Year() >= 1900 && parsed.Year() <= 9999 {
			return parsed.UTC().Format(time.DateOnly), nil
		}
	}
	return "", invalid("invalid_date", "日期格式无效，支持 YYYY-MM-DD、YYYY/MM/DD、日期时间或 Excel 日期单元格")
}
