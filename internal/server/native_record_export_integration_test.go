package server_test

import (
	"bytes"
	"encoding/csv"
	"encoding/json"
	"net/http"
	"reflect"
	"slices"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	identitybiz "github.com/AsterLabsHQ/aster-server/internal/biz/identity"
	openplatformbiz "github.com/AsterLabsHQ/aster-server/internal/biz/openplatform"
	workitemquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/workitem"
	viewsmodel "github.com/AsterLabsHQ/aster-server/internal/biz/views/model"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/openplatformfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestRecordExportOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openViewIntegrationDB(t, ctx)
	repo := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	editor := testworld.Actor{TenantID: admin.TenantID, MemberID: "zhou"}
	viewer := testworld.Actor{TenantID: admin.TenantID, MemberID: "chen"}
	must(t, repo.BootstrapTenantAdmin(ctx, admin.TenantID, admin.MemberID))
	group, err := repo.Identity.CreateTenantPermissionGroup(ctx, identityTestSubject(t, admin), admin.RequestID, identitybiz.CreateTenantPermissionGroupInput{Name: "可导出的观察成员", MemberIDs: []string{viewer.MemberID}})
	must(t, err)
	space, err := repo.Definition.CreateSpace(ctx, definitionActorForAPITest(t, admin), "工作项导出")
	must(t, err)
	draft := projectfixture.SampleDefinition()
	draft.Revision = 1
	draft.Types[0].ActionPolicy = &configmodel.WorkItemActionPolicy{
		Export: &configmodel.WorkItemActionRule{Assignees: true, RoleIDs: []string{"qa"}, GroupIDs: []string{group.ID}},
	}
	draft.Types[0].FieldBindings[1].ReadRoleIDs = []string{"qa"}
	draft.Types[0].FieldBindings = append(draft.Types[0].FieldBindings, configmodel.ProjectFieldBinding{FieldID: "export-score"})
	draft.Fields = append(draft.Fields, configmodel.ProjectField{ID: "export-score", Key: "export-score", Name: "估算分数", Kind: "number"})
	draft.Types[1].Visibility = "participants"
	release := publishViewFixtureTemplate(t, repo, admin, space.ID, draft)
	project, err := createViewFixtureProjectFromTemplate(ctx, repo, definitionActorForAPITest(t, admin), configmodel.CreateProjectInput{Name: "导出权限测试", SpaceID: space.ID}, release)
	must(t, err)
	_, err = repo.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, admin), project.ID, editor.MemberID, "editor")
	must(t, err)
	_, err = repo.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, admin), project.ID, viewer.MemberID, "viewer")
	must(t, err)
	create := func(input workitemmodel.CreateWorkItemInput) workitemmodel.Record {
		t.Helper()
		record, err := createAPITestRecord(t, repo.WorkItems, ctx, admin, project.ID, input, "")
		must(t, err)
		return record
	}
	review := create(workitemmodel.CreateWorkItemInput{TypeID: "bug", Title: "=FORMULA()", RoleAssignments: map[string][]string{"qa": {editor.MemberID}},
		Schedule: &workitemmodel.Schedule{StartDate: "2025-02-01", DueDate: "2025-02-04"},
		Values:   map[string]json.RawMessage{"evidence": json.RawMessage(`"\t@first,\nsecond"`), "export-score": json.RawMessage(`-9007199254740993.3`)}})
	assigned := create(workitemmodel.CreateWorkItemInput{TypeID: "bug", Title: "指派成员", AssigneeIDs: []string{editor.MemberID},
		Values: map[string]json.RawMessage{"evidence": json.RawMessage(`"不可出现在导出"`)}})
	denied := create(workitemmodel.CreateWorkItemInput{TypeID: "bug", Title: "可见但未授权导出"})
	hidden := create(workitemmodel.CreateWorkItemInput{TypeID: "requirement", Title: "非参与成员不可见"})
	archived := create(workitemmodel.CreateWorkItemInput{TypeID: "bug", Title: "已归档", AssigneeIDs: []string{editor.MemberID}})
	_, err = repo.WorkItems.SetRecordArchived(ctx, workItemActorForAPITest(t, admin), project.ID, archived.ID, lifecycleFixtureRevision(t, repo, admin, project.ID, archived.ID), true)
	must(t, err)
	parse := func(result workitemquery.RecordExportResult) [][]string {
		t.Helper()
		rows, err := csv.NewReader(bytes.NewReader(result.CSV)).ReadAll()
		must(t, err)
		if len(rows) != result.Count+1 {
			t.Fatalf("CSV reported %d data rows but contains %d", result.Count, len(rows)-1)
		}
		return rows
	}
	selection := workitemquery.RecordExportInput{RecordIDs: []string{assigned.ID, review.ID},
		Columns: []string{"__id", "__title", "evidence", "export-score", "__schedule", "__assignees"}}
	result, err := repo.WorkItemQuery.ExportRecords(ctx, viewFixtureWorkItemCaller(t, editor), project.ID, selection)
	must(t, err)
	rows := parse(result)
	if len(rows) != 3 || !reflect.DeepEqual(rows[0], []string{"工作项 ID", "名称", "evidence", "export-score", "排期", "执行成员 ID"}) ||
		!reflect.DeepEqual(rows[1], []string{assigned.ID, assigned.Title, "", "", "", editor.MemberID}) {
		t.Fatalf("selection lost its order, headers, or field restrictions: %v", rows)
	}
	if rows[2][0] != review.ID || rows[2][1] != "'=FORMULA()" || rows[2][2] != "'\t@first,\nsecond" || rows[2][3] != "-9007199254740993.3" {
		t.Fatalf("formula text, line breaks, or numeric precision were not exported safely: %q", rows[2])
	}
	var schedule workitemmodel.Schedule
	must(t, json.Unmarshal([]byte(rows[2][4]), &schedule))
	if schedule.StartDate != "2025-02-01" || schedule.DueDate != "2025-02-04" {
		t.Fatalf("unexpected schedule cell: %+v", schedule)
	}
	result, err = repo.WorkItemQuery.ExportRecords(ctx, viewFixtureWorkItemCaller(t, viewer), project.ID, selection)
	must(t, err)
	rows = parse(result)
	if len(rows) != 3 || rows[2][2] != "" || rows[2][3] != "-9007199254740993.3" {
		t.Fatalf("group-authorized viewer did not receive the authorized export projection: %v", rows)
	}
	const missingRecordID = "018fa000-0000-7000-8000-0000000000ee"
	for _, unavailable := range []string{hidden.ID, denied.ID, archived.ID, missingRecordID} {
		mixed := workitemquery.RecordExportInput{RecordIDs: []string{review.ID, unavailable}}
		rejected, err := repo.WorkItemQuery.ExportRecords(ctx, viewFixtureWorkItemCaller(t, editor), project.ID, mixed)
		requireDomainError(t, err, http.StatusNotFound, "record_export_unavailable")
		if rejected.Count != 0 || len(rejected.CSV) != 0 {
			t.Fatalf("failed selection leaked partial output: %+v", rejected)
		}
		mixed.OmitUnavailable = true
		permitted, err := repo.WorkItemQuery.ExportRecords(ctx, viewFixtureWorkItemCaller(t, editor), project.ID, mixed)
		must(t, err)
		if !reflect.DeepEqual(parse(permitted), [][]string{{"名称"}, {"'=FORMULA()"}}) {
			t.Fatalf("permitted subset disclosed an unavailable record: %+v", permitted)
		}
	}
	view, err := repo.Views.CreateView(ctx, viewFixtureActor(t, admin), project.ID, viewsmodel.ViewInput{Name: "需导出的缺陷", TypeID: "bug", Visibility: "shared", Search: "FORMULA", Mode: "list"})
	must(t, err)
	result, err = repo.WorkItemQuery.ExportRecords(ctx, viewFixtureWorkItemCaller(t, editor), project.ID, workitemquery.RecordExportInput{Query: &workitemquery.RecordQueryInput{ViewID: view.ID}})
	must(t, err)
	if result.Count != 1 || parse(result)[1][0] != "'=FORMULA()" {
		t.Fatalf("query criteria ignored the selected view: %+v", result)
	}
	result, err = repo.WorkItemQuery.ExportRecords(ctx, viewFixtureWorkItemCaller(t, editor), project.ID, workitemquery.RecordExportInput{Query: &workitemquery.RecordQueryInput{TypeIDs: []string{"bug"}}})
	must(t, err)
	if result.Count != 2 {
		t.Fatalf("query did not exclude denied or archived rows: %+v", result)
	}
	_, err = repo.WorkItemQuery.ExportRecords(ctx, viewFixtureWorkItemCaller(t, editor), project.ID, workitemquery.RecordExportInput{RecordIDs: []string{}})
	requireDomainError(t, err, http.StatusBadRequest, "invalid_record_export")
	_, err = repo.WorkItemQuery.ExportRecords(ctx, viewFixtureWorkItemCaller(t, editor), project.ID, workitemquery.RecordExportInput{RecordIDs: []string{"unknown-export-record"}})
	requireDomainError(t, err, http.StatusBadRequest, "invalid_record_export")
	scopes := []string{openplatformbiz.ApplicationScopeWorkItemsRead}
	app, err := repo.OpenPlatform.CreateApplication(ctx, identityTestSubject(t, admin), admin.RequestID, openplatformfixture.CreateApplicationInput{Name: "导出测试应用", Visibility: "private", Scopes: scopes})
	must(t, err)
	installation, err := repo.OpenPlatform.InstallApplication(ctx, identityTestSubject(t, admin), admin.RequestID, openplatformfixture.InstallApplicationInput{ApplicationID: app.ID, Scopes: scopes})
	must(t, err)
	_, err = repo.OpenPlatform.PutApplicationProjectGrant(ctx, identityTestSubject(t, admin), admin.RequestID, installation.Installation.ID, project.ID, openplatformbiz.SetApplicationProjectGrantInput{Role: "viewer", AutomationAssign: false})
	must(t, err)
	appActor := issueViewFixtureApp(t, repo, installation, scopes)
	result, err = repo.WorkItemQuery.ExportRecords(ctx, viewFixtureWorkItemCaller(t, appActor), project.ID, workitemquery.RecordExportInput{})
	must(t, err)
	if result.Count != 0 {
		t.Fatal("application read scope bypassed an explicit export restriction")
	}
	must(t, repo.OpenPlatform.RemoveApplicationProjectGrant(ctx, identityTestSubject(t, admin), admin.RequestID, installation.Installation.ID, project.ID))
	_, err = repo.WorkItemQuery.ExportRecords(ctx, viewFixtureWorkItemCaller(t, appActor), project.ID, workitemquery.RecordExportInput{})
	requireViewStatus(t, err, http.StatusNotFound)

	insertRows := func(start, end int) {
		t.Helper()
		_, err := db.ExecContext(ctx, `INSERT INTO records (tenant_id, project_id, id, type_id, title, status, attributes, config_revision, flow_key)
			SELECT tenant_id, project_id, ('019232bc-0080-7000-8001-' || lpad(to_hex(position), 12, '0'))::uuid,
				type_id, title, status, attributes, config_revision, flow_key
			FROM records CROSS JOIN generate_series($4::int, $5::int) position WHERE tenant_id = $1 AND project_id = $2 AND id = $3`,
			admin.TenantID, project.ID, denied.ID, start, end)
		must(t, err)
	}
	const limit = workitemquery.MaxRecordExportRows
	insertRows(1, limit-3)
	paged := workitemquery.RecordExportInput{Query: &workitemquery.RecordQueryInput{TypeIDs: []string{"bug"}, Sort: "title_asc"}, Columns: []string{"__id"}}
	result, err = repo.WorkItemQuery.ExportRecords(ctx, viewFixtureWorkItemCaller(t, admin), project.ID, paged)
	must(t, err)
	rows = parse(result)
	unique := make(map[string]bool)
	ids := make([]string, 0, result.Count)
	for _, row := range rows[1:] {
		unique[row[0]] = true
		ids = append(ids, row[0])
	}
	if result.Count != limit || len(unique) != limit {
		t.Fatalf("paging exported %d rows with %d distinct IDs", result.Count, len(unique))
	}
	slices.Reverse(ids)
	result, err = repo.WorkItemQuery.ExportRecords(ctx, viewFixtureWorkItemCaller(t, admin), project.ID, workitemquery.RecordExportInput{RecordIDs: ids, Columns: []string{"__id"}})
	must(t, err)
	for index, row := range parse(result)[1:] {
		if row[0] != ids[index] {
			t.Fatalf("selection did not preserve ID order at row %d: got %s, want %s", index, row[0], ids[index])
		}
	}
	insertRows(limit-2, limit-2)
	result, err = repo.WorkItemQuery.ExportRecords(ctx, viewFixtureWorkItemCaller(t, admin), project.ID, paged)
	requireDomainError(t, err, http.StatusBadRequest, "record_export_limit")
	if result.Count != 0 || len(result.CSV) != 0 {
		t.Fatalf("over-limit export leaked partial data: %+v", result)
	}
}
