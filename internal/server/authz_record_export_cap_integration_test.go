package server_test

import (
	"bytes"
	"encoding/csv"
	"encoding/json"
	"net/http"
	"slices"
	"strconv"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	workitemquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/workitem"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
)

func TestAuthorizationExportCapCountsOnlyExportableRowsOnPostgres(t *testing.T) {
	world := newAuthzWorkItemWorld(t)
	const typeID, formulaID = "export-cap-item", "export-cap-sort"
	draft := authzWorldResult(world.definitions.ProjectDefinitionDraft(world.ctx, world.adminActor, world.project.ID)).require(t)
	definition := draft.Configuration
	definition.Types = append(definition.Types, configmodel.ProjectWorkItemType{
		ID: typeID, Key: typeID, Name: "导出测试工作项",
		FieldBindings: []configmodel.ProjectFieldBinding{{FieldID: formulaID}},
		ActionPolicy:  &configmodel.WorkItemActionPolicy{Export: &configmodel.WorkItemActionRule{Assignees: true}},
	})
	definition.Fields = append(definition.Fields, configmodel.ProjectField{
		ID: formulaID, Key: formulaID, Name: "导出排序", Kind: "formula",
		Formula: &configmodel.FormulaDefinition{
			ResultKind: "number",
			Expression: configmodel.FormulaExpression{Op: "literal", Kind: "number", Value: json.RawMessage("1")},
		},
	})
	draft = authzWorldResult(world.definitions.SaveProjectDefinitionDraft(world.ctx, world.adminActor, world.project.ID,
		configmodel.SaveProjectDefinitionDraftInput{Revision: draft.Revision, BaseProjectRevision: draft.BaseProjectRevision, Configuration: definition})).require(t)
	authzWorldResult(world.definitions.PublishProjectDefinitionDraft(world.ctx, world.adminActor, world.project.ID,
		configmodel.PublishProjectDefinitionDraftInput{Revision: draft.Revision, BaseProjectRevision: draft.BaseProjectRevision})).require(t)
	allowed := authzWorldResult(createAPITestRecord(world.http.t, world.workItems, world.ctx, world.admin, world.project.ID, workitemmodel.CreateWorkItemInput{
		TypeID: typeID, Title: "可导出的工作项", AssigneeIDs: []string{world.editor.MemberID},
	}, "")).require(t)

	// The template row uses the normal creation route and a real workflow pin.
	// Copies are project-visible and intentionally have no export assignee.
	insertDenied := func(first, last int) string {
		t.Helper()
		var count int
		var firstID string
		err := world.db.QueryRowContext(world.ctx, `WITH inserted AS (
			INSERT INTO records (tenant_id,project_id,id,type_id,title,status,attributes,config_revision,flow_key,created_by_member_id)
			SELECT item.tenant_id,item.project_id,('019232bc-0080-7000-8001-' || lpad(to_hex(ordinal),12,'0'))::uuid,
				item.type_id,format('仅可读取的工作项 %s', ordinal),item.status,item.attributes,item.config_revision,item.flow_key,item.created_by_member_id
			FROM records item CROSS JOIN generate_series($4::integer,$5::integer) AS fixture(ordinal)
			WHERE (item.tenant_id,item.project_id,item.id)=($1,$2,$3)
			RETURNING id
		) SELECT count(*),min(id::text) FROM inserted`, world.admin.TenantID, world.project.ID, allowed.ID, first, last).
			Scan(&count, &firstID)
		if err != nil || count != last-first+1 {
			t.Fatalf("seeded %d of %d export-denied rows: %v", count, last-first+1, err)
		}
		return firstID
	}
	const limit = workitemquery.MaxRecordExportRows
	insertDenied(1, limit-1)
	exportPath := "/open/v1/projects/" + world.project.ID + "/records:export"
	cases := []struct {
		name  string
		input workitemquery.RecordExportInput
	}{
		{name: "ordinary", input: workitemquery.RecordExportInput{
			Query: &workitemquery.RecordQueryInput{TypeIDs: []string{typeID}, Sort: "title_asc"}, Columns: []string{"__id", "__title"},
		}},
		{name: "formula sort", input: workitemquery.RecordExportInput{
			Query:   &workitemquery.RecordQueryInput{TypeIDs: []string{typeID}, FormulaSort: &workitemquery.RecordFormulaSort{FieldID: formulaID, Direction: "asc"}},
			Columns: []string{"__id", "__title"},
		}},
	}
	capture := func(t *testing.T, scenario string, input workitemquery.RecordExportInput) []testworld.Response {
		t.Helper()
		query := world.query(http.MethodPost, world.reader, "", func(string) (string, any) { return exportPath, input })
		return captureAuthzWorld(t, scenario, query, http.StatusOK, 1)
	}
	before := make([][]testworld.Response, len(cases))
	for i, test := range cases {
		before[i] = capture(t, test.name+" at the limit of readable rows", test.input)
		page := before[i][0]
		rows, err := csv.NewReader(bytes.NewReader(page.Body)).ReadAll()
		if err != nil || page.Headers["X-Exported-Records"] != "1" || len(rows) != 2 || !slices.Equal(rows[1], []string{allowed.ID, allowed.Title}) {
			t.Fatalf("%s fixture must export just the single authorized work item, got %q (%v)", test.name, page.Body, err)
		}
	}
	deniedID := insertDenied(limit, limit)
	world.http.request(http.MethodGet, "/open/v1/projects/"+world.project.ID+"/records/"+deniedID, world.reader, nil, http.StatusOK)
	world.http.expectProblem(http.MethodPost, exportPath, world.reader, workitemquery.RecordExportInput{RecordIDs: []string{deniedID}},
		http.StatusNotFound, "record_export_unavailable")
	for i, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			after := capture(t, "same single exportable row above the limit of readable rows", test.input)
			if err := testworld.Equal(before[i], after); err != nil {
				t.Fatal(err)
			}
		})
	}

	// Positive boundary controls with the same actor and requests. Grant all rows
	// but one, export exactly the limit, then grant the last one. Formula queries
	// have a lower limit of their own.
	grant := func(last bool, want int64) {
		t.Helper()
		insert := authzWorldResult(world.db.ExecContext(world.ctx, `INSERT INTO record_assignees (tenant_id,project_id,record_id,member_id)
			SELECT tenant_id,project_id,id,$4 FROM records WHERE (tenant_id,project_id,type_id)=($1,$2,$3)
			AND id<>$5 AND ((id=$6)=$7::boolean)`,
			world.admin.TenantID, world.project.ID, typeID, world.editor.MemberID, allowed.ID, deniedID, last)).require(t)
		if count := authzWorldResult(insert.RowsAffected()).require(t); count != want {
			t.Fatalf("granted export on %d rows, want %d", count, want)
		}
	}
	grant(false, limit-1)
	response := capture(t, "the limit of exportable rows", cases[0].input)
	if count := response[0].Headers["X-Exported-Records"]; count != strconv.Itoa(limit) {
		t.Fatalf("last permitted export contains %s rows, want %d", count, limit)
	}
	world.http.expectProblem(http.MethodPost, exportPath, world.reader, cases[1].input, http.StatusBadRequest, "formula_query_limit")
	var selected []string
	lines := authzWorldResult(csv.NewReader(bytes.NewReader(response[0].Body)).ReadAll()).require(t)
	for _, line := range lines[1:] {
		selected = append(selected, line[0])
	}
	response = capture(t, "the limit of selected rows", workitemquery.RecordExportInput{RecordIDs: selected, Columns: []string{"__id"}})
	if count := response[0].Headers["X-Exported-Records"]; count != strconv.Itoa(limit) {
		t.Fatalf("the selection exported %s rows, want %d", count, limit)
	}
	grant(true, 1)
	world.http.expectProblem(http.MethodPost, exportPath, world.reader, cases[0].input, http.StatusBadRequest, "record_export_limit")
}
