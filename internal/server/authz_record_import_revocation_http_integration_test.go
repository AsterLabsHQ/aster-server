package server_test

import (
	"bytes"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/xuri/excelize/v2"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	identitybiz "github.com/AsterLabsHQ/aster-server/internal/biz/identity"
	importexportbiz "github.com/AsterLabsHQ/aster-server/internal/biz/importexport"
	importexportdata "github.com/AsterLabsHQ/aster-server/internal/data/importexport"
)

func TestAuthorizationRecordImportRevokedMetadataHTTPOnPostgres(t *testing.T) {
	world := newAuthzWorkItemWorld(t)
	const (
		fieldID       = "rank-world"
		warningID     = "import-warning"
		relationID    = "__relation.import-protected-relation"
		genericReason = "此行未导入，部分错误详情当前不可用"
	)
	group := authzWorldResult(world.identity.CreateTenantPermissionGroup(world.ctx, identityTestSubject(t, world.admin), world.admin.RequestID, identitybiz.CreateTenantPermissionGroupInput{
		Name: "导入目录权限组", MemberIDs: []string{world.admin.MemberID, world.editor.MemberID},
	})).require(t)
	draft := world.http.definitionDraft(world.owner, world.project.ID)
	definition := draft.read().Configuration
	kind := &definition.Types[0]
	for i := range kind.FieldBindings {
		if kind.FieldBindings[i].FieldID == fieldID {
			kind.FieldBindings[i].ReadGroupIDs = []string{group.ID}
		}
	}
	definition.Fields = append(definition.Fields, configmodel.ProjectField{ID: warningID, Key: warningID, Name: "当前内部标签", Kind: "text"})
	kind.FieldBindings = append(kind.FieldBindings, configmodel.ProjectFieldBinding{FieldID: warningID, ReadGroupIDs: []string{group.ID}})
	for i := range definition.Forms {
		if definition.Forms[i].ID == kind.CreateFormID {
			definition.Forms[i].Fields = append(definition.Forms[i].Fields, configmodel.ProjectFormField{FieldID: warningID})
		}
	}
	definition.Types = append(definition.Types, configmodel.ProjectWorkItemType{
		ID: "import-protected-type", Key: "import-protected-type", Name: "受限关联工作项", ReadGroupIDs: []string{group.ID},
		FieldBindings: []configmodel.ProjectFieldBinding{}, RoleIDs: []string{}, WorkflowIDs: []string{},
	})
	definition.Relations = append(definition.Relations, configmodel.Relation{
		ID: "import-protected-relation", Name: "受限关联列", ReverseName: "反向导入关系",
		SourceTypeID: "ticket-world", TargetTypeID: "import-protected-type",
	})
	draft.publish(draft.save(definition))

	collection := "/open/v1/projects/" + world.project.ID + "/record-imports"
	const sheet = "__title,state-world,sheet-order,import-warning,sheet-relation\n" +
		"名称,交付状态,,上传旧标签,\n" +
		"有效任务,done-world,3,有效备注,\n" +
		"无效任务,done-world,not-a-number,保留原始备注,\n"
	prepare := func() (string, string) {
		t.Helper()
		upload := authzImportUpload(t, collection, "ticket-world", sheet)
		session := authzImportDecode[importexportbiz.RecordImportSession](t, upload.query(world.http, world.reader), http.StatusCreated)
		path := collection + "/" + session.ID
		mapping := authzImportJSON(t, http.MethodPut, path+"/mapping", "", importexportbiz.UpdateRecordImportMappingInput{
			Columns: []importexportbiz.RecordImportColumnMappingInput{{Index: 2, Target: fieldID}, {Index: 4, Target: relationID}},
		})
		mapped := authzImportDecode[importexportbiz.RecordImportSession](t, mapping.query(world.http, world.reader), http.StatusOK)
		if mapped.HeaderRows != 2 || len(mapped.Columns) != 5 || mapped.Columns[2].TargetName != "交付顺序" ||
			mapped.Columns[3].WarningCode != "label_header_mismatch" || mapped.Columns[4].TargetName != "受限关联列" {
			t.Fatalf("import catalog controls were missing before revocation: %+v", mapped)
		}
		preview := authzImportRequest{method: http.MethodPost, path: path + ":preview"}
		result := authzImportDecode[importexportbiz.RecordImportPreviewResult](t, preview.query(world.http, world.reader), http.StatusOK)
		if result.CreatableRows != 1 || result.ErrorRows != 1 || result.PreviewHash == "" ||
			len(result.RowErrors) != 1 || result.RowErrors[0].Column != fieldID || result.RowErrors[0].Code != "invalid_field_value" {
			t.Fatalf("import was expected to contain one valid and one invalid row: %+v", result)
		}
		return path, result.PreviewHash
	}
	apply := func(path, hash, key string) authzImportRequest {
		return authzImportJSON(t, http.MethodPost, path+":apply", key, importexportbiz.ApplyRecordImportInput{PreviewHash: hash})
	}

	finishedPath, finishedHash := prepare()
	finishedApply := apply(finishedPath, finishedHash, "revoked-metadata-finished")
	authzImportDecode[importexportbiz.RecordImportSession](t, finishedApply.query(world.http, world.reader), http.StatusAccepted)
	for range 4 {
		if !authzWorldResult(world.importer.RunNextRecordImport(world.ctx)).require(t) {
			break
		}
	}
	finished := authzImportDecode[importexportbiz.RecordImportSession](t, world.get(world.reader, finishedPath), http.StatusOK)
	if finished.Status != importexportdata.RecordImportStatusPartiallySucceeded || finished.CreatedRows != 1 || finished.FailedRows != 1 {
		t.Fatalf("positive control did not execute the approved import: %+v", finished)
	}
	pendingPath, pendingHash := prepare()
	queuedPath, queuedHash := prepare()
	queued := authzImportDecode[importexportbiz.RecordImportSession](t, apply(queuedPath, queuedHash, "revoked-metadata-queued").
		query(world.http, world.reader), http.StatusAccepted)
	authzWorldResult(world.identity.UpdateTenantPermissionGroup(world.ctx, identityTestSubject(t, world.admin), world.admin.RequestID, group.ID, identitybiz.UpdateTenantPermissionGroupInput{
		Name: group.Name, Revision: group.Revision, Active: true, MemberIDs: []string{world.admin.MemberID},
	})).require(t)

	checkColumns := func(columns []importexportbiz.RecordImportColumn) {
		t.Helper()
		if len(columns) != 5 || columns[1].Target != "state-world" || columns[2].RawHeader != "sheet-order" ||
			columns[3].LabelHeader != "上传旧标签" || columns[4].RawHeader != "sheet-relation" {
			t.Fatalf("readable fields or uploader data changed: %+v", columns)
		}
		for _, col := range columns[2:] {
			if col.Target != "" || col.TargetName != "" || col.TargetKind != "" || col.WarningCode != "" ||
				col.WarningMessage != "" || col.ErrorCode != "unknown_column" {
				t.Fatalf("revoked catalog metadata was returned: %+v", col)
			}
		}
	}
	checkSession := func(session importexportbiz.RecordImportSession, status string) {
		t.Helper()
		checkColumns(session.Columns)
		if session.Status != status || session.PreviewHash != "" {
			t.Fatalf("unexpected status or stale preview proof: %+v", session)
		}
	}
	pending := authzImportDecode[importexportbiz.RecordImportSession](t, world.get(world.reader, pendingPath), http.StatusOK)
	checkSession(pending, importexportdata.RecordImportStatusPending)
	admin := authzImportDecode[importexportbiz.RecordImportSession](t, world.get(world.owner, pendingPath), http.StatusOK)
	if admin.Columns[2].TargetName != "交付顺序" || admin.Columns[3].WarningCode != "label_header_mismatch" ||
		admin.Columns[4].Target != relationID || admin.Columns[4].TargetName != "受限关联列" {
		t.Fatalf("administrator could not read the same current catalog: %+v", admin)
	}
	replay := authzImportDecode[importexportbiz.RecordImportSession](t, finishedApply.query(world.http, world.reader), http.StatusAccepted)
	checkSession(replay, importexportdata.RecordImportStatusPartiallySucceeded)
	if replay.CreatedRows != 1 || replay.FailedRows != 1 {
		t.Fatalf("replay changed the historical job result: %+v", replay)
	}

	report := func(authorization, path, format string) [][]string {
		t.Helper()
		req := authzImportRequest{method: http.MethodGet, path: path + "/errors?format=" + format}
		response := captureAuthzWorld(t, "record import error report", req.query(world.http, authorization), http.StatusOK, 1)[0]
		if format == importexportbiz.RecordImportFormatCSV {
			var rows [][]string
			if err := importexportdata.StreamRecordImportFile(format, bytes.NewReader(response.Body), func(_ int, row []string) error {
				rows = append(rows, row)
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			return rows
		}
		workbook := authzWorldResult(excelize.OpenReader(bytes.NewReader(response.Body))).require(t)
		t.Cleanup(func() { _ = workbook.Close() })
		return authzWorldResult(workbook.GetRows(workbook.GetSheetName(0))).require(t)
	}
	for _, test := range []struct {
		path   string
		format string
	}{{pendingPath, importexportbiz.RecordImportFormatCSV}, {finishedPath, importexportbiz.RecordImportFormatXLSX}} {
		rows := report(world.reader, test.path, test.format)
		want := [][]string{
			{"__title", "state-world", "sheet-order", warningID, "sheet-relation", "__import_error"},
			{"名称", "交付状态", "", "上传旧标签", "", "错误说明"},
			{"无效任务", "done-world", "not-a-number", "保留原始备注", "", genericReason},
		}
		if !reflect.DeepEqual(rows, want) {
			t.Fatalf("revoked %s report = %q, want %q", test.format, rows, want)
		}
		adminRows := report(world.owner, test.path, test.format)
		if len(adminRows) != 3 || len(adminRows[2]) != 6 || adminRows[0][2] != fieldID ||
			adminRows[0][4] != relationID || adminRows[1][2] != "交付顺序" || adminRows[1][4] != "受限关联列" ||
			!strings.Contains(adminRows[2][5], "["+fieldID+"] 数字字段需要有效的数字") {
			t.Fatalf("authorized %s diagnostic or headers were not retained: %q", test.format, adminRows)
		}
	}

	authzImportProblem(t, apply(pendingPath, pendingHash, "revoked-metadata-pending").
		query(world.http, world.reader), http.StatusConflict, "stale_import_preview")
	if !authzWorldResult(world.importer.RunNextRecordImport(world.ctx)).require(t) {
		t.Fatal("worker did not finalize the revoked queued job")
	}
	stopped := authzImportDecode[importexportbiz.RecordImportSession](t, world.get(world.reader, queuedPath), http.StatusOK)
	checkSession(stopped, importexportdata.RecordImportStatusFailed)
	if stopped.ID != queued.ID || stopped.CreatedRows != 0 || stopped.SkippedRows != 2 ||
		stopped.ErrorCode != "record_import_mapping_unavailable" {
		t.Fatalf("queued job ran after its mapping lost authorization: %+v", stopped)
	}

	mapping := authzImportJSON(t, http.MethodPut, pendingPath+"/mapping", "", importexportbiz.UpdateRecordImportMappingInput{
		Columns: []importexportbiz.RecordImportColumnMappingInput{{Index: 1, Target: "state-world"}},
	})
	checkSession(authzImportDecode[importexportbiz.RecordImportSession](t, mapping.query(world.http, world.reader), http.StatusOK),
		importexportdata.RecordImportStatusPending)
	explicitMapping := authzImportJSON(t, http.MethodPut, pendingPath+"/mapping", "", importexportbiz.UpdateRecordImportMappingInput{
		Columns: []importexportbiz.RecordImportColumnMappingInput{{Index: 2, Target: fieldID}},
	})
	echoed := authzImportDecode[importexportbiz.RecordImportSession](t, explicitMapping.query(world.http, world.reader), http.StatusOK)
	if echoed.Columns[2].Target != fieldID || echoed.Columns[2].TargetName != "" || echoed.Columns[2].TargetKind != "" ||
		echoed.Columns[4].Target != "" {
		t.Fatalf("mapping response did not limit the target echo to this request: %+v", echoed.Columns)
	}
	preview := authzImportDecode[importexportbiz.RecordImportPreviewResult](t,
		(authzImportRequest{method: http.MethodPost, path: pendingPath + ":preview"}).query(world.http, world.reader), http.StatusOK)
	checkColumns(preview.Columns)
	if preview.PreviewHash != "" || len(preview.ColumnErrors) != 3 || preview.ColumnErrors[0].Target != "" {
		t.Fatalf("fresh preview reused a revoked target: %+v", preview)
	}
	cancel := authzImportRequest{method: http.MethodPost, path: pendingPath + ":cancel"}
	for range 2 {
		checkSession(authzImportDecode[importexportbiz.RecordImportSession](t, cancel.query(world.http, world.reader), http.StatusOK),
			importexportdata.RecordImportStatusCanceled)
	}
}
