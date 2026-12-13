package server_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	importexportbiz "github.com/AsterLabsHQ/aster-server/internal/biz/importexport"
	workitemquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/workitem"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
)

func publishAuthzImportRelations(t *testing.T, world authzWorkItemWorld, relations ...configmodel.Relation) {
	t.Helper()
	draft := authzWorldResult(world.definitions.ProjectDefinitionDraft(world.ctx, world.adminActor, world.project.ID)).require(t)
	definition := draft.Configuration
	definition.Relations = append(definition.Relations, relations...)
	draft = authzWorldResult(world.definitions.SaveProjectDefinitionDraft(world.ctx, world.adminActor, world.project.ID, configmodel.SaveProjectDefinitionDraftInput{
		Revision: draft.Revision, BaseProjectRevision: draft.BaseProjectRevision, Configuration: definition,
	})).require(t)
	authzWorldResult(world.definitions.PublishProjectDefinitionDraft(world.ctx, world.adminActor, world.project.ID, configmodel.PublishProjectDefinitionDraftInput{
		Revision: draft.Revision, BaseProjectRevision: draft.BaseProjectRevision,
	})).require(t)
}

func authzImportUploadForPreview(t *testing.T, world authzWorkItemWorld, projectPath, authorization, typeID, content string) testworld.Query {
	t.Helper()
	path := projectPath + "/record-imports"
	request := authzImportUpload(t, path, typeID, content)
	session := authzImportDecode[importexportbiz.RecordImportSession](t, request.query(world.http, authorization), http.StatusCreated)
	if session.ID == "" || session.HeaderRows != 2 {
		t.Fatalf("upload did not recognize the two fixture headers: %+v", session)
	}
	preview := authzImportRequest{method: http.MethodPost, path: path + "/" + session.ID + ":preview"}
	return preview.query(world.http, authorization)
}

func compareAuthzImportPreviews(t *testing.T, before, after []testworld.Response) {
	t.Helper()
	if err := testworld.Equal(before, after); err != nil {
		t.Fatalf("preview for the identical upload changed along with protected state: %v", err)
	}
}

func requireAuthzImportPreviewRows(t *testing.T, observation []testworld.Response, total, ready int, rowErrors map[int]string) {
	t.Helper()
	var preview importexportbiz.RecordImportPreviewResult
	if err := json.Unmarshal(observation[0].Body, &preview); err != nil {
		t.Fatal(err)
	}
	if preview.TotalRows != total || preview.CreatableRows != ready || preview.ErrorRows != len(rowErrors) ||
		len(preview.ColumnErrors) != 0 || len(preview.RowErrors) != len(rowErrors) || len(preview.PreviewHash) != 64 {
		t.Fatalf("invalid preview controls for %d ready rows and errors %v: %+v", ready, rowErrors, preview)
	}
	var previousRow int
	for _, row := range preview.RowErrors {
		if row.RowNumber <= previousRow || rowErrors[row.RowNumber] != row.Code {
			t.Fatalf("unexpected row error %+v, want %v", row, rowErrors)
		}
		previousRow = row.RowNumber
	}
}

func TestAuthorizationImportPreviewBoundedRelationNoninterferenceOnPostgres(t *testing.T) {
	world := newAuthzWorkItemWorld(t)
	const sourceCap, targetCap, unbounded = "import-capped-source", "import-capped-target", "import-uncapped"
	one := 1
	publishAuthzImportRelations(t, world,
		configmodel.Relation{ID: sourceCap, Name: "单目标", ReverseName: "来源", SourceTypeID: "ticket-world", TargetTypeID: "ticket-world", SourceMax: &one},
		configmodel.Relation{ID: targetCap, Name: "目标", ReverseName: "单来源", SourceTypeID: "ticket-world", TargetTypeID: "ticket-world", TargetMax: &one},
		configmodel.Relation{ID: unbounded, Name: "开放关联", ReverseName: "开放反向关联", SourceTypeID: "ticket-world", TargetTypeID: "ticket-world"},
	)
	anchor := world.ticket("可见固定端点", "", "1", false)
	hidden := world.ticket("参与者专属占用项", "", "2", true)
	projectPath := "/open/v1/projects/" + world.project.ID
	world.http.request(http.MethodGet, projectPath+"/records/"+anchor.ID, world.reader, nil, http.StatusOK)
	world.http.expectProblem(http.MethodGet, projectPath+"/records/"+hidden.ID, world.reader, nil, http.StatusNotFound, "record_not_found")

	csv := strings.Join([]string{
		"__title,state-world,__relation_reverse." + sourceCap + ",__relation." + targetCap + ",__relation." + unbounded,
		"名称,交付状态,来源,目标,开放关联",
		"现有来源有上限,done-world," + anchor.ID + ",,",
		"现有目标有上限,done-world,," + anchor.ID + ",",
		"打开无上限关联,done-world,,," + anchor.ID,
	}, "\n") + "\n"
	editorPreview := authzImportUploadForPreview(t, world, projectPath, world.reader, "ticket-world", csv)
	adminPreview := authzImportUploadForPreview(t, world, projectPath, world.owner, "ticket-world", csv)
	before := captureAuthzWorld(t, "editor preview without protected occupants", editorPreview, http.StatusOK, 1)
	requireAuthzImportPreviewRows(t, captureAuthzWorld(t, "admin preview with both positions free", adminPreview, http.StatusOK, 1), 3, 3, nil)

	visible := world.query(http.MethodPost, world.reader, "", func(string) (string, any) {
		return projectPath + "/records:export", workitemquery.RecordExportInput{
			RecordIDs: []string{anchor.ID},
			Columns:   []string{"__title", "state-world", "__relation." + sourceCap, "__relation_reverse." + targetCap},
			Format:    importexportbiz.RecordImportFormatCSV, Importable: true,
		}
	})
	visibleBefore := captureAuthzWorld(t, "visible export before protected occupancy", visible, http.StatusOK, 1)
	for _, link := range []workitemmodel.Link{
		{RelationID: sourceCap, SourceID: anchor.ID, TargetID: hidden.ID},
		{RelationID: targetCap, SourceID: hidden.ID, TargetID: anchor.ID},
	} {
		world.http.request(http.MethodPost, projectPath+"/links", world.owner, link, http.StatusCreated)
	}
	if err := testworld.Equal(visibleBefore, captureAuthzWorld(t, "visible export after protected occupancy", visible, http.StatusOK, 1)); err != nil {
		t.Fatalf("bounded relation setup changed the visible export: %v", err)
	}
	requireAuthzImportPreviewRows(t, captureAuthzWorld(t, "admin preview with both positions occupied", adminPreview, http.StatusOK, 1),
		3, 1, map[int]string{3: "relation_limit", 4: "relation_limit"})
	after := captureAuthzWorld(t, "editor preview with protected occupants", editorPreview, http.StatusOK, 1)
	compareAuthzImportPreviews(t, before, after)
	requireAuthzImportPreviewRows(t, after, 3, 1, map[int]string{3: "record_link_capacity_forbidden", 4: "record_link_capacity_forbidden"})
}

func TestAuthorizationImportPreviewHierarchyNoninterferenceOnPostgres(t *testing.T) {
	world := newAuthzWorkItemWorld(t)
	const hierarchy = "import-parent"
	publishAuthzImportRelations(t, world, configmodel.Relation{
		ID: hierarchy, Name: "子工作项", ReverseName: "父工作项", SourceTypeID: "ticket-world", TargetTypeID: "ticket-world", Hierarchy: true,
	})
	parent := world.ticket("共同可见父项", "", "1", false)
	projectPath := "/open/v1/projects/" + world.project.ID
	var last workitemmodel.Record
	// Make a nine-edge chain. The two worlds differ only by its final
	// attachment to the shared parent, so that its depth becomes ten.
	for i := range 10 {
		next := world.ticket("隐私祖先", "", fmt.Sprint(i), true)
		if i > 0 {
			world.http.request(http.MethodPost, projectPath+"/links", world.owner,
				workitemmodel.Link{RelationID: hierarchy, SourceID: last.ID, TargetID: next.ID}, http.StatusCreated)
		}
		last = next
	}
	world.http.request(http.MethodGet, projectPath+"/records/"+parent.ID, world.reader, nil, http.StatusOK)
	world.http.expectProblem(http.MethodGet, projectPath+"/records/"+last.ID, world.reader, nil, http.StatusNotFound, "record_not_found")

	csv := strings.Join([]string{
		"__title,state-world,__parent",
		"名称,交付状态,父工作项",
		"使用已存在父项,done-world," + parent.ID,
		"文件内的父项,done-world,",
		"文件内的子项,done-world,#4",
	}, "\n") + "\n"
	editorPreview := authzImportUploadForPreview(t, world, projectPath, world.reader, "ticket-world", csv)
	adminPreview := authzImportUploadForPreview(t, world, projectPath, world.owner, "ticket-world", csv)
	before := captureAuthzWorld(t, "editor preview without hidden ancestry", editorPreview, http.StatusOK, 1)
	requireAuthzImportPreviewRows(t, captureAuthzWorld(t, "admin preview at depth zero", adminPreview, http.StatusOK, 1), 3, 3, nil)

	visible := world.query(http.MethodPost, world.reader, "", func(string) (string, any) {
		return projectPath + "/records:export", workitemquery.RecordExportInput{
			RecordIDs: []string{parent.ID}, Columns: []string{"__title", "state-world", "__parent"},
			Format: importexportbiz.RecordImportFormatCSV, Importable: true,
		}
	})
	visibleBefore := captureAuthzWorld(t, "visible export before hidden ancestry", visible, http.StatusOK, 1)
	world.http.request(http.MethodPost, projectPath+"/links", world.owner,
		workitemmodel.Link{RelationID: hierarchy, SourceID: last.ID, TargetID: parent.ID}, http.StatusCreated)
	if err := testworld.Equal(visibleBefore, captureAuthzWorld(t, "visible export after hidden ancestry", visible, http.StatusOK, 1)); err != nil {
		t.Fatalf("hierarchy setup changed the visible export: %v", err)
	}
	requireAuthzImportPreviewRows(t, captureAuthzWorld(t, "admin preview at depth ten", adminPreview, http.StatusOK, 1),
		3, 2, map[int]string{3: "record_hierarchy_too_deep"})
	after := captureAuthzWorld(t, "editor preview with hidden ancestry", editorPreview, http.StatusOK, 1)
	compareAuthzImportPreviews(t, before, after)
	requireAuthzImportPreviewRows(t, after, 3, 1, map[int]string{
		3: "record_hierarchy_write_forbidden",
		5: "record_hierarchy_write_forbidden",
	})

	const taskCSV = "__title,__parent\n名称,父工作项\n文件内父任务,\n文件内子任务,#3\n"
	taskPreview := authzImportUploadForPreview(t, world, projectPath, world.reader, "public-plan-task", taskCSV)
	requireAuthzImportPreviewRows(t, captureAuthzWorld(t, "editor native task preview", taskPreview, http.StatusOK, 1), 2, 2, nil)
}
