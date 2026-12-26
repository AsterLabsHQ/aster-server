package importexport

import (
	"context"
	"testing"

	importexportbiz "github.com/AsterLabsHQ/aster-server/internal/biz/importexport"
	importexportmodel "github.com/AsterLabsHQ/aster-server/internal/biz/importexport/model"
)

func TestUpdateDisplayHeaderRejectsValidIdentifier(t *testing.T) {
	schema, err := (&Service{}).buildRecordImportSchemaContext(t.Context(), importexportbiz.Actor{}, recordAccess{},
		ProjectDefinition{}, ProjectWorkItemType{ID: "bug"}, importexportbiz.RecordImportModeUpdate)
	if err != nil {
		t.Fatal(err)
	}
	for header, id := range map[string]string{
		"__code": "  bug-1  ",
		"__id":   "01961409-0ed9-720a-902a-100000000001",
	} {
		_, n, _ := matchRecordImportHeaders(schema, []string{header, "__title"}, []string{id, "名称"})
		if n != 1 {
			t.Errorf("lost data row for %s = %q", header, id)
		}
	}
}

func TestCustomCodeColumnKeepsItsFieldMeaning(t *testing.T) {
	kind := ProjectWorkItemType{
		ID:            "bug",
		Fields:        map[string]Field{"__code": {ID: "__code", Kind: "text", Name: "外部编号"}},
		FieldBindings: []importexportmodel.FieldBinding{{FieldID: "__code"}},
	}
	access := recordAccess{AllowsField: func(context.Context, string, Field, bool) (bool, error) { return true, nil }}
	for _, mode := range []string{importexportbiz.RecordImportModeCreate, importexportbiz.RecordImportModeUpdate} {
		schema, err := (&Service{}).buildRecordImportSchemaContext(t.Context(), importexportbiz.Actor{}, access, ProjectDefinition{}, kind, mode)
		if err != nil {
			t.Fatal(err)
		}
		_, _, cols := matchRecordImportHeaders(schema, []string{"__code", "__title"}, nil)
		if cols[0].Status != "matched" || cols[0].TargetKind != "text" || cols[0].TargetName != "外部编号" {
			t.Fatalf("%s custom column = %+v", mode, cols[0])
		}
		if mode != importexportbiz.RecordImportModeUpdate {
			continue
		}
		if _, found := findUpdateIdentifierColumn(cols); found {
			t.Fatalf("custom code resolved as an identifier: %+v", cols)
		}
		if issues := recordImportMappingErrors(mode, cols); len(issues) != 1 || issues[0].ErrorCode != "missing_identifier_column" {
			t.Fatalf("missing identifier issues = %+v", issues)
		}
		_, _, both := matchRecordImportHeaders(schema, []string{"__code", "__id"}, nil)
		mapped := evaluateRecordImportColumnMappings(schema, both)
		id, found := findUpdateIdentifierColumn(mapped)
		if !found || id.Target != "__id" || mapped[0].Ignored || mapped[0].Status != "matched" || len(recordImportMappingErrors(mode, mapped)) != 0 {
			t.Fatalf("custom code + ID = %+v", mapped)
		}
	}
	access.AllowsField = func(context.Context, string, Field, bool) (bool, error) { return false, nil }
	hidden, err := (&Service{}).buildRecordImportSchemaContext(t.Context(), importexportbiz.Actor{}, access, ProjectDefinition{}, kind, importexportbiz.RecordImportModeUpdate)
	if err != nil {
		t.Fatal(err)
	}
	if _, exists := hidden.byID["__code"]; exists {
		t.Fatal("hidden custom field became an identifier")
	}
}
