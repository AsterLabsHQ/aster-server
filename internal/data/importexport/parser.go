package importexport

import (
	"bufio"
	"bytes"
	"context"
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/xuri/excelize/v2"

	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	importexportbiz "github.com/AsterLabsHQ/aster-server/internal/biz/importexport"
)

const (
	recordImportUnzipSizeLimit    = 128 << 20
	recordImportUnzipXMLSizeLimit = 4 << 20
)

func importFileTooLargeError() error {
	return errs.New(http.StatusRequestEntityTooLarge, "import_file_too_large", "导入文件超过 10 MB 上限，请拆分后重试")
}

func importColumnLimitError() error {
	return invalid("import_column_limit_exceeded", fmt.Sprintf("导入文件列数超过 %d 列上限", importexportbiz.MaxRecordImportColumns))
}

func importRowLimitError() error {
	return invalid("import_row_limit_exceeded", fmt.Sprintf("单次导入最多支持 %d 行数据，请分批导入", importexportbiz.MaxRecordImportRows))
}

// StreamRecordImportFile streams rows from a UTF-8 CSV (optional BOM) or XLSX
// file without materializing all rows in memory. Enforces the 10 MB file size
// limit and 200 column limit strictly without truncation.
func StreamRecordImportFile(format string, reader io.Reader, onRow func(rowNumber int, cells []string) error) error {
	return StreamRecordImportFileContext(context.Background(), format, reader, onRow)
}

// StreamRecordImportFileContext streams rows from a UTF-8 CSV or XLSX file
// while honoring context cancellation and strict expansion bounds.
func StreamRecordImportFileContext(ctx context.Context, format string, reader io.Reader, onRow func(rowNumber int, cells []string) error) error {
	return streamRecordImportFile(ctx, format, reader, nil, onRow)
}

func streamRecordImportFile(ctx context.Context, format string, reader io.Reader, date1904 *bool, onRow func(int, []string) error) error {
	normalized, err := normalizeRecordImportFormat(format, "")
	if err != nil {
		return err
	}
	input := importContextReader{ctx: ctx, reader: reader}
	emit := func(rowNumber int, cells []string) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		return onRow(rowNumber, cells)
	}
	switch normalized {
	case importexportbiz.RecordImportFormatCSV:
		err = streamRecordImportCSV(ctx, input, date1904, emit)
	case importexportbiz.RecordImportFormatXLSX:
		err = streamRecordImportXLSX(ctx, input, date1904, emit)
	default:
		return invalid("invalid_import_format", "文件格式仅支持 xlsx 或 csv")
	}
	// Format parsers translate read and decode failures into input errors.
	if ctxErr := ctx.Err(); ctxErr != nil {
		return ctxErr
	}
	return err
}

// importContextReader honors cancellation at each read boundary.
type importContextReader struct {
	ctx    context.Context
	reader io.Reader
}

func (r importContextReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	n, err := r.reader.Read(p)
	if ctxErr := r.ctx.Err(); ctxErr != nil {
		return n, ctxErr
	}
	return n, err
}

type byteLimitReader struct {
	reader   io.Reader
	limit    int64
	read     int64
	exceeded bool
	newlines int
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
	r.newlines += bytes.Count(p[:n], []byte{'\n'})
	if r.read > r.limit {
		r.exceeded = true
		return 0, importFileTooLargeError()
	}
	return n, err
}

func streamRecordImportCSV(ctx context.Context, reader io.Reader, date1904 *bool, onRow func(rowNumber int, cells []string) error) error {
	limited := &byteLimitReader{reader: reader, limit: importexportbiz.MaxRecordImportBytes}
	buffered := bufio.NewReaderSize(limited, 32*1024)
	if bom, err := buffered.Peek(3); err == nil && len(bom) == 3 && bom[0] == 0xEF && bom[1] == 0xBB && bom[2] == 0xBF {
		_, _ = buffered.Discard(3)
	}
	csvReader := csv.NewReader(buffered)
	csvReader.FieldsPerRecord = -1
	csvReader.LazyQuotes = false

	lastLine := 0
	consecutiveEmpty := 0
	var errorReport bool
	columnLimit := importexportbiz.MaxRecordImportColumns
	var totalExpandedBytes int64
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		cells, err := csvReader.Read()
		if errors.Is(err, io.EOF) {
			if limited.newlines > recordImportMaxPhysicalRows || consecutiveEmpty+max(0, limited.newlines-lastLine) > recordImportMaxConsecutiveEmptyRows {
				return importEmptyRowGapError()
			}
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
		rowNumber, _ := csvReader.FieldPos(0)
		consecutiveEmpty += rowNumber - lastLine - 1
		lastLine = rowNumber
		for _, cell := range cells {
			lastLine += strings.Count(cell, "\n")
		}
		if lastLine > recordImportMaxPhysicalRows || consecutiveEmpty > recordImportMaxConsecutiveEmptyRows {
			return importEmptyRowGapError()
		}
		if rowNumber == 1 {
			for i, cell := range cells {
				marker, header, _ := strings.Cut(cell, ":")
				if (marker == csvReportMarker || marker == csvReport1904Marker) &&
					(header == importexportbiz.ImportColError || header == "错误说明") {
					if i == importexportbiz.MaxRecordImportColumns {
						columnLimit++
					}
					cells[i] = header
					errorReport = true
					if date1904 != nil {
						*date1904 = marker == csvReport1904Marker
					}
					break
				}
			}
		}
		if len(cells) > columnLimit {
			return importColumnLimitError()
		}
		if errorReport {
			for i, cell := range cells {
				cells[i] = strings.TrimPrefix(cell, "'")
			}
		}
		var rowBytes int64
		for _, cell := range cells {
			if err := validateImportCellContent(cell); err != nil {
				return err
			}
			rowBytes += int64(len(cell))
			if rowBytes > recordImportMaxRowExpandedBytes {
				return importExpandedSizeLimitError()
			}
		}
		totalExpandedBytes += rowBytes
		if totalExpandedBytes > recordImportMaxTotalExpandedBytes {
			return importExpandedSizeLimitError()
		}
		if isImportRowEmpty(cells) {
			consecutiveEmpty++
			if consecutiveEmpty > recordImportMaxConsecutiveEmptyRows {
				return importEmptyRowGapError()
			}
		} else {
			consecutiveEmpty = 0
		}
		if err := onRow(rowNumber, cells); err != nil {
			return err
		}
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
) (headerMode string, headerRows int, columns []importexportbiz.RecordImportColumn, totalRows int, err error) {
	return parseRecordImportStreamWithSource(context.Background(), onesRecordImportSource{}, schema, format, reader, nil, onDataRow)
}

// parseRecordImportStreamWithSource streams a CSV or XLSX file, matches headers
// via the selected source adapter against the work item type schema, enforces
// the 5000 data row and 200 column limits without truncation, and invokes
// onDataRow for each non-empty data row.
func parseRecordImportStreamWithSource(ctx context.Context, source recordImportSource, schema recordImportSchemaContext, format string, reader io.Reader, date1904 *bool,
	onDataRow func(rowNumber int, cells []string) error,
) (headerMode string, headerRows int, columns []importexportbiz.RecordImportColumn, totalRows int, err error) {
	var row1, row2 []string
	var row1Set, row2Checked bool
	var row2Num int

	emitDataRow := func(rowNum int, cells []string) error {
		trimmed := trimTrailingEmptyCells(cells, len(columns))
		if isImportRowEmpty(trimmed) {
			return nil
		}
		totalRows++
		if totalRows > importexportbiz.MaxRecordImportRows {
			return importRowLimitError()
		}
		if onDataRow != nil {
			return onDataRow(rowNum, trimmed)
		}
		return nil
	}

	err = streamRecordImportFile(ctx, format, reader, date1904, func(rowNum int, cells []string) error {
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
func ParseImportDate(raw string) (string, error) { return parseImportDate(raw, false) }

func parseImportDate(raw string, date1904 bool) (string, error) {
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
	if serial, err := strconv.ParseFloat(trimmed, 64); err == nil && serial >= 0 && serial < 2958466 {
		// The 1904 calendar has no fictitious leap day. Use the integral
		// day so fractional serials near midnight cannot roll over.
		if date1904 {
			parsed := time.Date(1904, 1, 1, 0, 0, 0, 0, time.UTC).AddDate(0, 0, int(math.Floor(serial)))
			if parsed.Year() <= 9999 {
				return parsed.Format(time.DateOnly), nil
			}
		} else if parsed, err := excelize.ExcelDateToTime(serial, false); serial >= 1 && err == nil && parsed.Year() >= 1900 && parsed.Year() <= 9999 {
			return parsed.UTC().Format(time.DateOnly), nil
		}
	}
	return "", invalid("invalid_date", "日期格式无效，支持 YYYY-MM-DD、YYYY/MM/DD、日期时间或 Excel 日期单元格")
}
