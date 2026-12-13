package importexport

import (
	"slices"
	"strings"

	importexportbiz "github.com/AsterLabsHQ/aster-server/internal/biz/importexport"
)

// recordImportSource abstracts external or native column-header matching,
// mapping validation, and cell-to-record translation. Adding a new migration
// source (such as Jira or generic CSV) only requires registering an adapter
// that translates its columns and values into ONES fields without changing
// the session, preview, or background execution pipeline.
type recordImportSource interface {
	Name() string
	MatchHeaders(schema recordImportSchemaContext, row1, row2 []string) (headerMode string, headerRows int, columns []importexportbiz.RecordImportColumn)
	EvaluateMappings(schema recordImportSchemaContext, columns []importexportbiz.RecordImportColumn) []importexportbiz.RecordImportColumn
	ParseRow(schema recordImportSchemaContext, columns []importexportbiz.RecordImportColumn, members recordImportMemberDirectory, rowNumber int, rawCells []string) parsedImportRow
}

type onesRecordImportSource struct{}

func (onesRecordImportSource) Name() string {
	return importexportbiz.RecordImportSourceOnes
}

func (onesRecordImportSource) MatchHeaders(schema recordImportSchemaContext, row1, row2 []string) (string, int, []importexportbiz.RecordImportColumn) {
	return matchRecordImportHeaders(schema, row1, row2)
}

func (onesRecordImportSource) EvaluateMappings(schema recordImportSchemaContext, columns []importexportbiz.RecordImportColumn) []importexportbiz.RecordImportColumn {
	return evaluateRecordImportColumnMappings(schema, columns)
}

func (onesRecordImportSource) ParseRow(schema recordImportSchemaContext, columns []importexportbiz.RecordImportColumn, members recordImportMemberDirectory, rowNumber int, rawCells []string) parsedImportRow {
	return parseImportRow(schema, columns, members, rowNumber, rawCells)
}

var recordImportSources = map[string]recordImportSource{
	importexportbiz.RecordImportSourceOnes: onesRecordImportSource{},
}

// SupportedRecordImportSources returns the sorted list of registered import
// source formats. Currently only the native "ones" source is supported.
func SupportedRecordImportSources() []string {
	names := make([]string, 0, len(recordImportSources))
	for name := range recordImportSources {
		names = append(names, name)
	}
	slices.Sort(names)
	return names
}

func resolveRecordImportSource(raw string) (recordImportSource, error) {
	name := strings.ToLower(strings.TrimSpace(raw))
	if name == "" {
		name = importexportbiz.RecordImportSourceOnes
	}
	source, ok := recordImportSources[name]
	if !ok {
		return nil, invalid("unsupported_import_source", "暂不支持该导入来源格式，当前仅支持 ones")
	}
	return source, nil
}
