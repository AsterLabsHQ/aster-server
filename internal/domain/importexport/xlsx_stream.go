package importexport

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/xml"
	"errors"
	"io"
	"math/big"
	"os"
	"path"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/xuri/excelize/v2"
)

const (
	recordImportMaxZipEntries           = 512
	recordImportMaxZipEntryUnzipBytes   = 32 << 20
	recordImportMaxPhysicalRows         = 1048576
	recordImportMaxConsecutiveEmptyRows = 1000
	recordImportMaxCellRunes            = 32767
	recordImportMaxCellBytes            = 128 * 1024
	recordImportMaxRowExpandedBytes     = 512 * 1024
	recordImportMaxTotalExpandedBytes   = 32 << 20
	recordImportMaxSharedStringsBytes   = 32 << 20
)

// xlsxTempBaseDir allows tests to verify temporary directory cleanup in isolation.
var xlsxTempBaseDir string

func importCellTooLargeError() error {
	return invalid("invalid_import_file", "导入单元格内容超过最大长度限制")
}

func importExpandedSizeLimitError() error {
	return invalid("invalid_import_file", "导入文件展开后的数据量超过安全上限")
}

func importEmptyRowGapError() error {
	return invalid("invalid_import_file", "导入文件包含过多连续空行或非法行号，请清理空白行后重试")
}

func validateImportCellContent(cell string) error {
	if len(cell) > recordImportMaxCellBytes || utf8.RuneCountInString(cell) > recordImportMaxCellRunes {
		return importCellTooLargeError()
	}
	if !utf8.ValidString(cell) || strings.ContainsRune(cell, 0) {
		return invalid("invalid_import_file", "导入单元格包含无效字符")
	}
	return nil
}

func preflightXLSXZip(raw []byte) (*zip.Reader, map[string]*zip.File, error) {
	zr, err := zip.NewReader(bytes.NewReader(raw), int64(len(raw)))
	if err != nil {
		return nil, nil, invalid("invalid_import_file", "无法解析 Excel 文件，请上传有效的 .xlsx 文件")
	}
	if len(zr.File) == 0 || len(zr.File) > recordImportMaxZipEntries {
		return nil, nil, invalid("invalid_import_file", "Excel 压缩包条目数超出限制")
	}
	entries := make(map[string]*zip.File, len(zr.File))
	var totalUncompressed uint64
	for _, f := range zr.File {
		if f.UncompressedSize64 > uint64(recordImportMaxZipEntryUnzipBytes) {
			return nil, nil, invalid("invalid_import_file", "Excel 内部文件解压体积超过限制")
		}
		if f.UncompressedSize64 > uint64(recordImportUnzipSizeLimit)-totalUncompressed {
			return nil, nil, invalid("invalid_import_file", "Excel 总解压体积超过限制")
		}
		totalUncompressed += f.UncompressedSize64
		normalized := strings.TrimPrefix(path.Clean("/"+strings.ReplaceAll(f.Name, "\\", "/")), "/")
		entries[normalized] = f
	}
	return zr, entries, nil
}

func readBoundedZipEntry(f *zip.File, maxBytes int64) ([]byte, error) {
	rc, err := f.Open()
	if err != nil {
		return nil, invalid("invalid_import_file", "无法读取 Excel 内部文件")
	}
	defer func() { _ = rc.Close() }()
	data, err := io.ReadAll(io.LimitReader(rc, maxBytes+1))
	if err != nil {
		return nil, invalid("invalid_import_file", "无法读取 Excel 内部文件")
	}
	if int64(len(data)) > maxBytes {
		return nil, invalid("invalid_import_file", "Excel 内部文件解压体积超过限制")
	}
	return data, nil
}

func loadValidatedSharedStrings(ctx context.Context, entries map[string]*zip.File) ([]string, error) {
	entry, ok := entries["xl/sharedStrings.xml"]
	if !ok {
		return nil, nil
	}
	rc, err := entry.Open()
	if err != nil {
		return nil, invalid("invalid_import_file", "无法读取 Excel 共享字符串表")
	}
	defer func() { _ = rc.Close() }()

	lr := &io.LimitedReader{R: rc, N: recordImportMaxZipEntryUnzipBytes + 1}
	decoder := xml.NewDecoder(lr)
	var items []string
	var totalBytes int64
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		tok, err := decoder.Token()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, invalid("invalid_import_file", "Excel 共享字符串表格式无效")
		}
		if lr.N <= 0 {
			return nil, invalid("invalid_import_file", "Excel 共享字符串表超过大小限制")
		}
		start, ok := tok.(xml.StartElement)
		if !ok || start.Name.Local != "si" {
			continue
		}
		text, err := decodeXLSXStringItem(decoder, "si")
		if err != nil {
			return nil, err
		}
		if err := validateImportCellContent(text); err != nil {
			return nil, err
		}
		totalBytes += int64(len(text))
		if totalBytes > recordImportMaxSharedStringsBytes {
			return nil, importExpandedSizeLimitError()
		}
		items = append(items, text)
	}
	return items, nil
}

// decodeXLSXStringItem extracts text from an <si> or <is> element while
// skipping phonetic runs (<rPh>) and enforcing per-cell byte/rune limits before
// materializing oversized strings.
func decodeXLSXStringItem(decoder *xml.Decoder, endLocal string) (string, error) {
	var b strings.Builder
	runeCount := 0
	depth := 1
	inPhonetic := 0
	inText := false
	for depth > 0 {
		tok, err := decoder.Token()
		if err != nil {
			return "", invalid("invalid_import_file", "Excel 文本单元格格式无效")
		}
		switch t := tok.(type) {
		case xml.StartElement:
			depth++
			if t.Name.Local == "rPh" {
				inPhonetic++
			} else if t.Name.Local == "t" && inPhonetic == 0 {
				inText = true
			}
		case xml.EndElement:
			depth--
			if t.Name.Local == "rPh" && inPhonetic > 0 {
				inPhonetic--
			} else if t.Name.Local == "t" {
				inText = false
			}
			if depth == 0 && t.Name.Local == endLocal {
				return b.String(), nil
			}
		case xml.CharData:
			if inText && inPhonetic == 0 {
				if b.Len()+len(t) > recordImportMaxCellBytes {
					return "", importCellTooLargeError()
				}
				chunk := string(t)
				runeCount += utf8.RuneCountInString(chunk)
				if runeCount > recordImportMaxCellRunes {
					return "", importCellTooLargeError()
				}
				b.WriteString(chunk)
			}
		}
	}
	return b.String(), nil
}

type xlsxPercentageStyle struct {
	decimalPlaces int
	isPercentage  bool
}

var simpleXLSXPercentageFormat = regexp.MustCompile(`^[0#?]+(?:,[0#?]+)*(?:\.([0#?]+))?%$`)

func loadXLSXPercentageStyles(entries map[string]*zip.File) ([]xlsxPercentageStyle, error) {
	entry, ok := entries["xl/styles.xml"]
	if !ok {
		return nil, nil
	}
	raw, err := readBoundedZipEntry(entry, recordImportMaxZipEntryUnzipBytes)
	if err != nil {
		return nil, err
	}
	var styles struct {
		NumFmts struct {
			Items []struct {
				ID   int    `xml:"numFmtId,attr"`
				Code string `xml:"formatCode,attr"`
			} `xml:"numFmt"`
		} `xml:"numFmts"`
		CellXfs struct {
			Items []struct {
				NumFmtID int `xml:"numFmtId,attr"`
			} `xml:"xf"`
		} `xml:"cellXfs"`
	}
	if err := xml.Unmarshal(raw, &styles); err != nil {
		return nil, invalid("invalid_import_file", "Excel 样式表格式无效")
	}
	customPercent := make(map[int]xlsxPercentageStyle, len(styles.NumFmts.Items))
	for _, nf := range styles.NumFmts.Items {
		if isPercentageNumberFormat(nf.Code) {
			customPercent[nf.ID] = xlsxPercentageStyle{
				decimalPlaces: xlsxCustomPercentageDecimalPlaces(nf.Code),
				isPercentage:  true,
			}
		}
	}
	result := make([]xlsxPercentageStyle, len(styles.CellXfs.Items))
	for i, xf := range styles.CellXfs.Items {
		switch xf.NumFmtID {
		case 9: // 0%
			result[i] = xlsxPercentageStyle{decimalPlaces: 0, isPercentage: true}
		case 10: // 0.00%
			result[i] = xlsxPercentageStyle{decimalPlaces: 2, isPercentage: true}
		default:
			result[i] = customPercent[xf.NumFmtID]
		}
	}
	return result, nil
}

func xlsxCustomPercentageDecimalPlaces(code string) int {
	if parts := simpleXLSXPercentageFormat.FindStringSubmatch(strings.TrimSpace(code)); parts != nil {
		return min(len(parts[1]), 30)
	}
	// Keep a normalized percentage for layouts with multiple sections or literals.
	return 10
}

func isPercentageNumberFormat(code string) bool {
	inQuotes := false
	inBrackets := false
	escaped := false
	for i := 0; i < len(code); i++ {
		ch := code[i]
		if escaped {
			escaped = false
			continue
		}
		if ch == '\\' && !inQuotes && !inBrackets {
			escaped = true
			continue
		}
		if ch == '"' && !inBrackets {
			inQuotes = !inQuotes
			continue
		}
		if !inQuotes {
			if ch == '[' {
				inBrackets = true
				continue
			}
			if ch == ']' {
				inBrackets = false
				continue
			}
			if !inBrackets && ch == '%' {
				return true
			}
		}
	}
	return false
}

func resolveWorksheetZipPath(entries map[string]*zip.File, sheetName string) (string, error) {
	wbEntry, ok := entries["xl/workbook.xml"]
	if !ok {
		return "", invalid("invalid_import_file", "Excel 文件缺少工作簿定义")
	}
	wbRaw, err := readBoundedZipEntry(wbEntry, recordImportMaxZipEntryUnzipBytes)
	if err != nil {
		return "", err
	}
	var wb struct {
		Sheets []struct {
			Name string `xml:"name,attr"`
			RID  string `xml:"http://schemas.openxmlformats.org/officeDocument/2006/relationships id,attr"`
		} `xml:"sheets>sheet"`
	}
	if err := xml.Unmarshal(wbRaw, &wb); err != nil {
		return "", invalid("invalid_import_file", "Excel 工作簿定义格式无效")
	}
	var targetRID string
	for _, s := range wb.Sheets {
		if s.Name == sheetName {
			targetRID = s.RID
			break
		}
	}
	if targetRID == "" {
		return "", invalid("empty_import_file", "Excel 文件不包含可用的工作表")
	}
	relsEntry, ok := entries["xl/_rels/workbook.xml.rels"]
	if !ok {
		return "", invalid("invalid_import_file", "Excel 文件缺少工作表关系定义")
	}
	relsRaw, err := readBoundedZipEntry(relsEntry, recordImportMaxZipEntryUnzipBytes)
	if err != nil {
		return "", err
	}
	var rels struct {
		Items []struct {
			ID     string `xml:"Id,attr"`
			Target string `xml:"Target,attr"`
		} `xml:"Relationship"`
	}
	if err := xml.Unmarshal(relsRaw, &rels); err != nil {
		return "", invalid("invalid_import_file", "Excel 工作表关系格式无效")
	}
	for _, rel := range rels.Items {
		if rel.ID != targetRID {
			continue
		}
		target := strings.ReplaceAll(rel.Target, "\\", "/")
		if strings.HasPrefix(target, "/") {
			target = strings.TrimPrefix(path.Clean(target), "/")
		} else {
			target = strings.TrimPrefix(path.Clean("/xl/"+target), "/")
		}
		if _, exists := entries[target]; exists {
			return target, nil
		}
	}
	return "", invalid("invalid_import_file", "无法定位 Excel 工作表内容")
}

func parseXLSXColumnIndex(cellRef string) (int, bool) {
	col := 0
	letters := 0
	for i := 0; i < len(cellRef); i++ {
		ch := cellRef[i]
		if ch >= 'A' && ch <= 'Z' {
			col = col*26 + int(ch-'A'+1)
			letters++
		} else if ch >= 'a' && ch <= 'z' {
			col = col*26 + int(ch-'a'+1)
			letters++
		} else {
			break
		}
		if letters > 3 {
			return 0, false
		}
	}
	return col, letters > 0 && col > 0
}

// formatPercentageScaled converts a raw Excel numeric percentage cell (e.g.
// "0.5", "0.29", "1.25e-1") to its display percentage representation ("50%",
// "29%", "12.5%") using exact decimal arithmetic without binary float drift.
func formatPercentageScaled(raw string, decimalPlaces int) (string, bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || !importDecimalPattern.MatchString(trimmed) {
		return "", false
	}
	rat, ok := new(big.Rat).SetString(trimmed)
	if !ok {
		return "", false
	}
	rat.Mul(rat, big.NewRat(100, 1))
	formatted := rat.FloatString(decimalPlaces)
	if strings.Contains(formatted, ".") {
		formatted = strings.TrimRight(formatted, "0")
		formatted = strings.TrimRight(formatted, ".")
	}
	if formatted == "-0" {
		formatted = "0"
	}
	return formatted + "%", true
}

func streamRecordImportXLSX(ctx context.Context, reader io.Reader, date1904 *bool, onRow func(rowNumber int, cells []string) error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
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

	// Pre-flight ZIP directory and sharedStrings bounds before invoking excelize.
	_, entries, err := preflightXLSXZip(raw)
	if err != nil {
		return err
	}
	sharedStrings, err := loadValidatedSharedStrings(ctx, entries)
	if err != nil {
		return err
	}
	percentStyles, err := loadXLSXPercentageStyles(entries)
	if err != nil {
		return err
	}

	tmpDir, err := os.MkdirTemp(xlsxTempBaseDir, "ones-xlsx-*")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(tmpDir) }()

	file, openErr := excelize.OpenReader(bytes.NewReader(raw), excelize.Options{
		RawCellValue:      true,
		TmpDir:            tmpDir,
		UnzipSizeLimit:    recordImportUnzipSizeLimit,
		UnzipXMLSizeLimit: recordImportUnzipXMLSizeLimit,
	})
	if file != nil {
		defer func() { _ = file.Close() }()
	}
	if openErr != nil {
		return invalid("invalid_import_file", "无法解析 Excel 文件，请上传有效的 .xlsx 文件")
	}

	if date1904 != nil {
		props, err := file.GetWorkbookProps()
		if err != nil {
			return invalid("invalid_import_file", "无法读取 Excel 日期系统")
		}
		*date1904 = props.Date1904 != nil && *props.Date1904
	}

	sheetName := firstVisibleImportSheet(file)
	if sheetName == "" {
		return invalid("empty_import_file", "Excel 文件不包含可用的工作表")
	}
	sheetPath, err := resolveWorksheetZipPath(entries, sheetName)
	if err != nil {
		return err
	}
	return streamWorksheetXML(ctx, entries[sheetPath], sharedStrings, percentStyles, onRow)
}

func streamWorksheetXML(
	ctx context.Context,
	sheetEntry *zip.File,
	sharedStrings []string,
	percentStyles []xlsxPercentageStyle,
	onRow func(rowNumber int, cells []string) error,
) error {
	rc, err := sheetEntry.Open()
	if err != nil {
		return invalid("invalid_import_file", "无法读取 Excel 工作表内容")
	}
	defer func() { _ = rc.Close() }()

	lr := &io.LimitedReader{R: rc, N: recordImportMaxZipEntryUnzipBytes + 1}
	decoder := xml.NewDecoder(lr)

	inSheetData := false
	prevRow := 0
	columnLimit := MaxRecordImportColumns
	consecutiveEmpty := 0
	var totalExpandedBytes int64

	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		tok, err := decoder.Token()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return invalid("invalid_import_file", "读取 Excel 工作表内容失败")
		}
		if lr.N <= 0 {
			return invalid("invalid_import_file", "Excel 工作表解压体积超过限制")
		}
		switch t := tok.(type) {
		case xml.StartElement:
			switch t.Name.Local {
			case "sheetData":
				inSheetData = true
			case "row":
				if !inSheetData {
					continue
				}
				rowNum := prevRow + 1
				for _, attr := range t.Attr {
					if attr.Name.Local == "r" {
						parsed, parseErr := strconv.Atoi(strings.TrimSpace(attr.Value))
						if parseErr != nil || parsed <= prevRow || parsed > recordImportMaxPhysicalRows {
							return importEmptyRowGapError()
						}
						rowNum = parsed
						break
					}
				}
				if rowNum > recordImportMaxPhysicalRows {
					return importEmptyRowGapError()
				}
				gap := rowNum - prevRow - 1
				if gap > 0 {
					consecutiveEmpty += gap
					if consecutiveEmpty > recordImportMaxConsecutiveEmptyRows {
						return importEmptyRowGapError()
					}
					for emptyRow := prevRow + 1; emptyRow < rowNum; emptyRow++ {
						if err := ctx.Err(); err != nil {
							return err
						}
						if err := onRow(emptyRow, nil); err != nil {
							return err
						}
					}
				}
				rowLimit := columnLimit
				if rowNum == 1 {
					rowLimit++ // a full-width error report has one diagnostic column
				}
				cells, rowBytes, err := decodeWorksheetRow(ctx, decoder, lr, sharedStrings, percentStyles, rowLimit)
				if err != nil {
					return err
				}
				if rowNum == 1 && len(cells) > columnLimit {
					diagnostic := cells[MaxRecordImportColumns]
					if diagnostic != importColError && diagnostic != "错误说明" {
						return importColumnLimitError()
					}
					columnLimit++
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
				prevRow = rowNum
				if err := onRow(rowNum, cells); err != nil {
					return err
				}
			}
		case xml.EndElement:
			if t.Name.Local == "sheetData" {
				return nil
			}
		}
	}
	return nil
}

func decodeWorksheetRow(
	ctx context.Context,
	decoder *xml.Decoder,
	lr *io.LimitedReader,
	sharedStrings []string,
	percentStyles []xlsxPercentageStyle, columnLimit int,
) ([]string, int64, error) {
	var cells []string
	var rowBytes int64
	nextCol := 1
	cellCount := 0

	for {
		if err := ctx.Err(); err != nil {
			return nil, 0, err
		}
		tok, err := decoder.Token()
		if err != nil {
			return nil, 0, invalid("invalid_import_file", "读取 Excel 行数据失败")
		}
		if lr.N <= 0 {
			return nil, 0, invalid("invalid_import_file", "Excel 工作表解压体积超过限制")
		}
		switch t := tok.(type) {
		case xml.EndElement:
			if t.Name.Local == "row" {
				return cells, rowBytes, nil
			}
		case xml.StartElement:
			if t.Name.Local != "c" {
				if err := decoder.Skip(); err != nil {
					return nil, 0, invalid("invalid_import_file", "读取 Excel 行数据失败")
				}
				continue
			}
			cellCount++
			if cellCount > columnLimit {
				return nil, 0, importColumnLimitError()
			}
			var cellRef, cellType, styleAttr string
			for _, attr := range t.Attr {
				switch attr.Name.Local {
				case "r":
					cellRef = attr.Value
				case "t":
					cellType = attr.Value
				case "s":
					styleAttr = attr.Value
				}
			}
			col := nextCol
			if cellRef != "" {
				parsedCol, ok := parseXLSXColumnIndex(cellRef)
				if !ok {
					return nil, 0, invalid("invalid_import_file", "Excel 单元格坐标无效")
				}
				col = parsedCol
			}
			if col > columnLimit {
				return nil, 0, importColumnLimitError()
			}
			nextCol = col + 1

			val, err := decodeWorksheetCellValue(decoder, cellType, styleAttr, sharedStrings, percentStyles)
			if err != nil {
				return nil, 0, err
			}
			if val != "" {
				if err := validateImportCellContent(val); err != nil {
					return nil, 0, err
				}
				rowBytes += int64(len(val))
				if rowBytes > recordImportMaxRowExpandedBytes {
					return nil, 0, importExpandedSizeLimitError()
				}
			}
			if len(cells) < col {
				grown := make([]string, col)
				copy(grown, cells)
				cells = grown
			}
			cells[col-1] = val
		}
	}
}

func decodeWorksheetCellValue(
	decoder *xml.Decoder,
	cellType, styleAttr string,
	sharedStrings []string,
	percentStyles []xlsxPercentageStyle,
) (string, error) {
	var rawVal string
	var hasVal bool
	var inlineVal string
	var hasInline bool

	depth := 1
	for depth > 0 {
		tok, err := decoder.Token()
		if err != nil {
			return "", invalid("invalid_import_file", "读取 Excel 单元格失败")
		}
		switch t := tok.(type) {
		case xml.StartElement:
			switch t.Name.Local {
			case "v":
				var v string
				if err := decoder.DecodeElement(&v, &t); err != nil {
					return "", invalid("invalid_import_file", "读取 Excel 单元格值失败")
				}
				rawVal = v
				hasVal = true
			case "is":
				text, err := decodeXLSXStringItem(decoder, "is")
				if err != nil {
					return "", err
				}
				inlineVal = text
				hasInline = true
			default:
				if err := decoder.Skip(); err != nil {
					return "", invalid("invalid_import_file", "读取 Excel 单元格失败")
				}
			}
		case xml.EndElement:
			depth--
		}
	}

	switch cellType {
	case "s":
		if !hasVal {
			return "", nil
		}
		idx, err := strconv.Atoi(strings.TrimSpace(rawVal))
		if err != nil || idx < 0 || idx >= len(sharedStrings) {
			return "", invalid("invalid_import_file", "Excel 共享字符串引用无效")
		}
		return sharedStrings[idx], nil
	case "inlineStr":
		if hasInline {
			return inlineVal, nil
		}
		return "", nil
	case "b":
		if !hasVal {
			return "", nil
		}
		switch strings.TrimSpace(rawVal) {
		case "1", "true", "TRUE":
			return "TRUE", nil
		case "0", "false", "FALSE":
			return "FALSE", nil
		default:
			return rawVal, nil
		}
	case "str", "e":
		return rawVal, nil
	default:
		// Apply the display precision of a numeric percentage cell.
		if !hasVal || styleAttr == "" || len(percentStyles) == 0 {
			return rawVal, nil
		}
		if styleIdx, err := strconv.Atoi(strings.TrimSpace(styleAttr)); err == nil && styleIdx >= 0 && styleIdx < len(percentStyles) {
			style := percentStyles[styleIdx]
			if style.isPercentage {
				if scaled, ok := formatPercentageScaled(rawVal, style.decimalPlaces); ok {
					return scaled, nil
				}
			}
		}
		return rawVal, nil
	}
}
