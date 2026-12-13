package server_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"

	crossspacemodel "github.com/AsterLabsHQ/aster-server/internal/biz/crossspace/model"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	identitybiz "github.com/AsterLabsHQ/aster-server/internal/biz/identity"
	importexportbiz "github.com/AsterLabsHQ/aster-server/internal/biz/importexport"
	workitemquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/workitem"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	importexportdata "github.com/AsterLabsHQ/aster-server/internal/data/importexport"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
)

func TestAuthorizationExportHeadersIgnoreUnreadableTypesOnPostgres(t *testing.T) {
	world := newAuthzWorkItemWorld(t)
	const (
		publicType, hiddenType                     = "export-header-public", "export-header-hidden"
		publicField, hiddenField, selector         = "export-header-value", "export-header-secret", "export-header-option"
		publicRelation, hiddenSource, hiddenTarget = "visible-relation", "hidden-source", "hidden-target"
	)
	group := authzWorldResult(world.identity.CreateTenantPermissionGroup(world.ctx, identityTestSubject(t, world.admin), world.admin.RequestID, identitybiz.CreateTenantPermissionGroupInput{
		Name: "导出表头私有类型", MemberIDs: []string{world.admin.MemberID},
	})).require(t)
	publish := func(change func(*configmodel.ProjectDefinition)) {
		t.Helper()
		draft := authzWorldResult(world.definitions.ProjectDefinitionDraft(world.ctx, world.adminActor, world.project.ID)).require(t)
		definition := draft.Configuration
		change(&definition)
		draft = authzWorldResult(world.definitions.SaveProjectDefinitionDraft(world.ctx, world.adminActor, world.project.ID,
			configmodel.SaveProjectDefinitionDraftInput{Revision: draft.Revision, BaseProjectRevision: draft.BaseProjectRevision, Configuration: definition})).require(t)
		authzWorldResult(world.definitions.PublishProjectDefinitionDraft(world.ctx, world.adminActor, world.project.ID,
			configmodel.PublishProjectDefinitionDraftInput{Revision: draft.Revision, BaseProjectRevision: draft.BaseProjectRevision})).require(t)
	}
	publish(func(definition *configmodel.ProjectDefinition) {
		definition.Fields = append(definition.Fields,
			configmodel.ProjectField{ID: publicField, Key: publicField, Name: "可读字段标签", Kind: "text"},
			configmodel.ProjectField{ID: hiddenField, Key: hiddenField, Name: "隐藏字段初始标签", Kind: "text"},
			configmodel.ProjectField{ID: selector, Key: selector, Name: "公开分类", Kind: "select",
				Options: []crossspacemodel.CandidateFieldOption{{ID: "eligible", Label: "可关联"}}},
		)
		definition.Types = append(definition.Types,
			configmodel.ProjectWorkItemType{ID: publicType, Key: publicType, Name: "公开导出类型",
				FieldBindings: []configmodel.ProjectFieldBinding{{FieldID: publicField}, {FieldID: selector}}},
			configmodel.ProjectWorkItemType{ID: hiddenType, Key: hiddenType, Name: "受限导出类型", ReadGroupIDs: []string{group.ID},
				FieldBindings: []configmodel.ProjectFieldBinding{{FieldID: hiddenField}}},
		)
		definition.Relations = append(definition.Relations,
			configmodel.Relation{ID: publicRelation, Name: "可读关系标签", ReverseName: "公开反向关系",
				SourceTypeID: publicType, TargetTypeID: publicType, TargetFieldID: selector, TargetOptionID: "eligible"},
			configmodel.Relation{ID: hiddenSource, Name: "隐藏正向初始标签", ReverseName: "隐藏来源反向",
				SourceTypeID: hiddenType, TargetTypeID: publicType},
			configmodel.Relation{ID: hiddenTarget, Name: "隐藏目标正向", ReverseName: "隐藏反向初始标签",
				SourceTypeID: publicType, TargetTypeID: hiddenType},
		)
	})
	create := func(input workitemmodel.CreateWorkItemInput) workitemmodel.Record {
		t.Helper()
		return authzWorldResult(createAPITestRecord(world.http.t, world.workItems, world.ctx, world.admin, world.project.ID, input, "")).require(t)
	}
	anchor := create(workitemmodel.CreateWorkItemInput{TypeID: publicType, Title: "公开导出条目",
		Values: map[string]json.RawMessage{publicField: json.RawMessage(`"导出字段值"`)}})
	peer := create(workitemmodel.CreateWorkItemInput{TypeID: publicType, Title: "公开关联条目",
		Values: map[string]json.RawMessage{selector: json.RawMessage(`"eligible"`)}})
	hidden := create(workitemmodel.CreateWorkItemInput{TypeID: hiddenType, Title: "不可读导出条目",
		Values: map[string]json.RawMessage{hiddenField: json.RawMessage(`"受限字段值"`)}})
	authzWorldResult(world.workItems.CreateLink(world.ctx, workItemActorForAPITest(t, world.admin), world.project.ID,
		workitemmodel.CreateLinkInput{RelationID: publicRelation, SourceID: anchor.ID, TargetID: peer.ID})).require(t)

	project := "/open/v1/projects/" + world.project.ID
	assertHidden := func() {
		t.Helper()
		world.http.expectProblem(http.MethodGet, project+"/record-types/"+hiddenType+"/create-form", world.reader, nil,
			http.StatusForbidden, "record_type_access_forbidden")
		world.http.expectProblem(http.MethodGet, project+"/records/"+hidden.ID, world.reader, nil,
			http.StatusNotFound, "record_not_found")
	}
	columns := []string{"__title", publicField, "__relation." + publicRelation, hiddenField,
		"__relation." + hiddenSource, "__relation_reverse." + hiddenTarget}
	type format struct {
		name, kind string
		importable bool
	}
	formats := []format{
		{"importable CSV", importexportbiz.RecordImportFormatCSV, true},
		{"importable XLSX", importexportbiz.RecordImportFormatXLSX, true},
		{"ordinary XLSX", importexportbiz.RecordImportFormatXLSX, false},
	}
	capture := func(t *testing.T, auth string, variant format) ([]testworld.Response, [][]string) {
		t.Helper()
		request := workitemquery.RecordExportInput{RecordIDs: []string{anchor.ID}, Columns: columns,
			Format: variant.kind, Importable: variant.importable}
		query := world.query(http.MethodPost, auth, "", func(string) (string, any) { return project + "/records:export", request })
		pages := captureAuthzWorld(t, variant.name, query, http.StatusOK, 1)
		contentType := importexportbiz.RecordImportContentTypeCSV
		if variant.kind == importexportbiz.RecordImportFormatXLSX {
			contentType = importexportbiz.RecordImportContentTypeXLSX
		}
		if !strings.HasPrefix(pages[0].ContentType, contentType) {
			t.Fatalf("wrong content type for %s: %s", variant.name, pages[0].ContentType)
		}
		var data [][]string
		err := importexportdata.StreamRecordImportFile(variant.kind, bytes.NewReader(pages[0].Body), func(_ int, cells []string) error {
			if len(cells) > len(columns) {
				t.Errorf("%s unexpectedly added columns: %q", variant.name, cells)
			}
			row := make([]string, len(columns))
			copy(row, cells)
			data = append(data, row)
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		if variant.kind == importexportbiz.RecordImportFormatXLSX {
			// Compare every workbook cell through the real import reader. ZIP metadata
			// is independent of the displayed values and may vary per response.
			pages[0].Body = authzWorldResult(json.Marshal(data)).require(t)
		}
		return pages, data
	}
	assertHidden()
	before := make([][]testworld.Response, len(formats))
	for i, variant := range formats {
		before[i], _ = capture(t, world.reader, variant)
	}
	_, ownerBefore := capture(t, world.owner, formats[0])
	publish(func(definition *configmodel.ProjectDefinition) {
		for i := range definition.Fields {
			if definition.Fields[i].ID == hiddenField {
				definition.Fields[i].Name = "隐藏字段新标签"
			}
		}
		for i := range definition.Relations {
			switch definition.Relations[i].ID {
			case hiddenSource:
				definition.Relations[i].Name = "隐藏正向新标签"
			case hiddenTarget:
				definition.Relations[i].ReverseName = "隐藏反向新标签"
			}
		}
	})
	assertHidden()
	_, ownerAfter := capture(t, world.owner, formats[0])
	if len(ownerBefore) != 3 || len(ownerAfter) != 3 ||
		!slices.Equal(ownerBefore[1][3:], []string{"隐藏字段初始标签", "隐藏正向初始标签", "隐藏反向初始标签"}) ||
		!slices.Equal(ownerAfter[1][3:], []string{"隐藏字段新标签", "隐藏正向新标签", "隐藏反向新标签"}) {
		t.Fatalf("the owner's authorized labels must reflect publication: before %q, after %q", ownerBefore, ownerAfter)
	}
	wantLabels := []string{"名称", "可读字段标签", "可读关系标签", columns[3], columns[4], columns[5]}
	wantData := []string{anchor.Title, "导出字段值", peer.ID, "", "", ""}
	for i, variant := range formats {
		t.Run(variant.name, func(t *testing.T) {
			after, data := capture(t, world.reader, variant)
			if err := testworld.Equal(before[i], after); err != nil {
				t.Fatal(err)
			}
			header := 0
			if variant.importable {
				header = 1
			}
			if len(data) != header+2 || (variant.importable && !slices.Equal(data[0], columns)) ||
				!slices.Equal(data[header], wantLabels) || !slices.Equal(data[header+1], wantData) {
				t.Fatalf("unexpected export headers or data: %q", data)
			}
		})
	}
}
