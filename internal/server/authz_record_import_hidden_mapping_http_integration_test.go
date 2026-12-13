package server_test

import (
	"net/http"
	"reflect"
	"testing"
	"time"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	importexportbiz "github.com/AsterLabsHQ/aster-server/internal/biz/importexport"
)

func TestAuthorizationRecordImportHiddenMappingHTTPNoninterferenceOnPostgres(t *testing.T) {
	world := newAuthzWorkItemWorld(t)
	draft := world.http.definitionDraft(world.owner, world.project.ID)
	const locked, hidden = "import-write-locked", "import-hidden-guess"

	definition := draft.read().Configuration
	definition.Fields = append(definition.Fields, configmodel.ProjectField{
		ID: locked, Key: locked, Name: "审核备注", Kind: "text",
	})
	definition.Types[0].FieldBindings = append(definition.Types[0].FieldBindings, configmodel.ProjectFieldBinding{
		FieldID: locked, WriteRoleIDs: []string{"review-lead"},
	})
	draft.publish(draft.save(definition))

	importPath := "/open/v1/projects/" + world.project.ID + "/record-imports"
	// No built-in ID is spelled out: finding the guessed field must not flip
	// the whole sheet into field-ID mode and change the other columns.
	const content = "名称," + hidden + ",审核备注,未知业务列\n导入工作项,填入值,审核值,其他值\n"
	upload := authzImportUpload(t, importPath, "ticket-world", content)
	uploadBefore := authzImportDecode[importexportbiz.RecordImportSession](t, upload.query(world.http, world.reader), http.StatusCreated)
	if uploadBefore.HeaderMode != "name" || uploadBefore.HeaderRows != 1 || len(uploadBefore.Columns) != 4 ||
		uploadBefore.Columns[0].Target != "__title" || uploadBefore.Columns[1].ErrorCode != "unknown_column" ||
		uploadBefore.Columns[2].ErrorCode != "field_write_forbidden" || uploadBefore.Columns[2].TargetName != "审核备注" ||
		uploadBefore.Columns[3].ErrorCode != "unknown_column" {
		t.Fatalf("missing and write-only-denied fixture controls are wrong: %+v", uploadBefore)
	}

	mapping := authzImportJSON(t, http.MethodPut, importPath+"/"+uploadBefore.ID+"/mapping", "",
		importexportbiz.UpdateRecordImportMappingInput{Columns: []importexportbiz.RecordImportColumnMappingInput{{Index: 1, Target: hidden}}})
	mappedBefore := authzImportDecode[importexportbiz.RecordImportSession](t, mapping.query(world.http, world.reader), http.StatusOK)
	if mappedBefore.Columns[1].Target != hidden || mappedBefore.Columns[1].ErrorCode != "unknown_column" ||
		mappedBefore.Columns[1].TargetName != "" || mappedBefore.Columns[1].TargetKind != "" {
		t.Fatalf("explicit absent target produced unexpected mapping: %+v", mappedBefore.Columns[1])
	}

	definition = draft.read().Configuration
	definition.Fields = append(definition.Fields, configmodel.ProjectField{
		ID: hidden, Key: hidden, Name: "内部风控字段", Kind: "text",
	})
	definition.Types[0].FieldBindings = append(definition.Types[0].FieldBindings, configmodel.ProjectFieldBinding{
		FieldID: hidden, ReadRoleIDs: []string{"review-lead"},
	})
	draft.publish(draft.save(definition))

	adminControl := authzImportDecode[importexportbiz.RecordImportSession](t, upload.query(world.http, world.owner), http.StatusCreated)
	if adminControl.HeaderMode != "id" || adminControl.Columns[1].Status != "matched" ||
		adminControl.Columns[1].Target != hidden || adminControl.Columns[1].TargetName != "内部风控字段" {
		t.Fatalf("administrator could not see the now-present optional field: %+v", adminControl)
	}
	uploadAfter := authzImportDecode[importexportbiz.RecordImportSession](t, upload.query(world.http, world.reader), http.StatusCreated)
	mappedAfter := authzImportDecode[importexportbiz.RecordImportSession](t, mapping.query(world.http, world.reader), http.StatusOK)
	if mappedAfter.ID != mappedBefore.ID || mappedAfter.MappingRevision != mappedBefore.MappingRevision+1 {
		t.Fatalf("expected the same session to advance one mapping revision: before=%+v after=%+v", mappedBefore, mappedAfter)
	}

	// Uploads have different generated IDs and clocks. Reapplying the exact
	// mapping on the same session legitimately advances its revision and clock.
	for _, session := range []*importexportbiz.RecordImportSession{&uploadBefore, &uploadAfter} {
		session.ID = ""
		session.CreatedAt, session.UpdatedAt, session.ExpiresAt = time.Time{}, time.Time{}, time.Time{}
	}
	mappedAfter.MappingRevision = mappedBefore.MappingRevision
	mappedBefore.UpdatedAt, mappedAfter.UpdatedAt = time.Time{}, time.Time{}
	if !reflect.DeepEqual(uploadBefore, uploadAfter) {
		t.Errorf("identical uploaded sheet changed after adding an unreadable field: before=%+v after=%+v", uploadBefore, uploadAfter)
	}
	if !reflect.DeepEqual(mappedBefore, mappedAfter) {
		t.Errorf("identical explicit target changed after adding an unreadable field: before=%+v after=%+v", mappedBefore, mappedAfter)
	}
}
