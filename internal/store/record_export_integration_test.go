package store_test

import (
	"bytes"
	"encoding/csv"
	"encoding/json"
	"net/http"
	"reflect"
	"slices"
	"testing"

	"ones.local/backend/internal/store"
	"ones.local/backend/internal/testworld/openplatformfixture"
)

func TestRecordExportOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := store.New(db)
	admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	editor := store.Principal{TenantID: admin.TenantID, MemberID: "zhou"}
	viewer := store.Principal{TenantID: admin.TenantID, MemberID: "chen"}
	must(t, identityServiceForTest(repo).GrantTenantAdmin(ctx, admin.TenantID, admin.MemberID))
	group, err := identityServiceForTest(repo).CreateTenantPermissionGroup(ctx, identitySubjectForTest(admin), admin.RequestID, store.CreateTenantPermissionGroupInput{Name: "可导出的观察成员", MemberIDs: []string{viewer.MemberID}})
	must(t, err)
	space, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(admin), "工作项导出")
	must(t, err)
	draft := sampleProjectDefinition()
	draft.Revision = 1
	draft.Types[0].ActionPolicy = &store.WorkItemActionPolicy{
		Export: &store.WorkItemActionRule{Assignees: true, RoleIDs: []string{"qa"}, GroupIDs: []string{group.ID}},
	}
	draft.Types[0].FieldBindings[1].ReadRoleIDs = []string{"qa"}
	draft.Types[0].FieldBindings = append(draft.Types[0].FieldBindings, store.ProjectFieldBinding{FieldID: "export-score"})
	draft.Fields = append(draft.Fields, store.ProjectField{ID: "export-score", Key: "export-score", Name: "估算分数", Kind: "number"})
	draft.Types[1].Visibility = "participants"
	draft, err = saveDefinitionFixtureDraft(ctx, repo, admin, space.ID, draft)
	must(t, err)
	release, err := publishDefinitionFixtureDraft(ctx, repo, admin, space.ID, draft.Revision)
	must(t, err)
	project, err := createProjectFromDefinition(ctx, repo, admin, store.CreateProjectInput{Name: "导出权限测试", SpaceID: space.ID}, release.Revision)
	must(t, err)
	_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), project.ID, editor.MemberID, "editor")
	must(t, err)
	_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), project.ID, viewer.MemberID, "viewer")
	must(t, err)
	create := func(input store.CreateRecordInput) store.Record {
		t.Helper()
		record, err := createRecordForTest(repo, ctx, admin, project.ID, input, "")
		must(t, err)
		return record
	}
	review := create(store.CreateRecordInput{TypeID: "bug", Title: "=FORMULA()", RoleAssignments: map[string][]string{"qa": {editor.MemberID}},
		Schedule: &store.Schedule{StartDate: "2025-02-01", DueDate: "2025-02-04"},
		Values:   map[string]json.RawMessage{"evidence": json.RawMessage(`"\t@first,\nsecond"`), "export-score": json.RawMessage(`-9007199254740993.3`)}})
	assigned := create(store.CreateRecordInput{TypeID: "bug", Title: "指派成员", AssigneeIDs: []string{editor.MemberID},
		Values: map[string]json.RawMessage{"evidence": json.RawMessage(`"不可出现在导出"`)}})
	denied := create(store.CreateRecordInput{TypeID: "bug", Title: "可见但未授权导出"})
	hidden := create(store.CreateRecordInput{TypeID: "requirement", Title: "非参与成员不可见"})
	archived := create(store.CreateRecordInput{TypeID: "bug", Title: "已归档", AssigneeIDs: []string{editor.MemberID}})
	_, err = setWorkItemArchived(repo, ctx, admin, project.ID, archived.ID, lifecycleFixtureRevision(t, repo, admin, project.ID, archived.ID), true)
	must(t, err)
	parse := func(result store.RecordExportResult) [][]string {
		t.Helper()
		rows, err := csv.NewReader(bytes.NewReader(result.CSV)).ReadAll()
		must(t, err)
		if len(rows) != result.Count+1 {
			t.Fatalf("CSV reported %d data rows but contains %d", result.Count, len(rows)-1)
		}
		return rows
	}
	selection := recordExportInput{RecordIDs: []string{assigned.ID, review.ID},
		Columns: []string{"__id", "__title", "evidence", "export-score", "__schedule", "__assignees"}}
	result, err := exportRecords(repo, ctx, editor, project.ID, selection)
	must(t, err)
	rows := parse(result)
	if len(rows) != 3 || !reflect.DeepEqual(rows[0], []string{"工作项 ID", "名称", "evidence", "export-score", "排期", "执行成员 ID"}) ||
		!reflect.DeepEqual(rows[1], []string{assigned.ID, assigned.Title, "", "", "", editor.MemberID}) {
		t.Fatalf("selection lost its order, headers, or field restrictions: %v", rows)
	}
	if rows[2][0] != review.ID || rows[2][1] != "'=FORMULA()" || rows[2][2] != "'\t@first,\nsecond" || rows[2][3] != "-9007199254740993.3" {
		t.Fatalf("formula text, line breaks, or numeric precision were not exported safely: %q", rows[2])
	}
	var schedule store.Schedule
	must(t, json.Unmarshal([]byte(rows[2][4]), &schedule))
	if schedule.StartDate != "2025-02-01" || schedule.DueDate != "2025-02-04" {
		t.Fatalf("unexpected schedule cell: %+v", schedule)
	}
	result, err = exportRecords(repo, ctx, viewer, project.ID, selection)
	must(t, err)
	rows = parse(result)
	if len(rows) != 3 || rows[2][2] != "" || rows[2][3] != "-9007199254740993.3" {
		t.Fatalf("group-authorized viewer did not receive the authorized export projection: %v", rows)
	}
	const missingRecordID = "018fa000-0000-7000-8000-0000000000ee"
	for _, unavailable := range []string{hidden.ID, denied.ID, archived.ID, missingRecordID} {
		mixed := recordExportInput{RecordIDs: []string{review.ID, unavailable}}
		rejected, err := exportRecords(repo, ctx, editor, project.ID, mixed)
		requireDomainError(t, err, http.StatusNotFound, "record_export_unavailable")
		if rejected.Count != 0 || len(rejected.CSV) != 0 {
			t.Fatalf("failed selection leaked partial output: %+v", rejected)
		}
		mixed.OmitUnavailable = true
		permitted, err := exportRecords(repo, ctx, editor, project.ID, mixed)
		must(t, err)
		if !reflect.DeepEqual(parse(permitted), [][]string{{"名称"}, {"'=FORMULA()"}}) {
			t.Fatalf("permitted subset disclosed an unavailable record: %+v", permitted)
		}
	}
	view, err := viewsServiceForTest(repo).CreateView(ctx, viewsActorForTest(admin), project.ID, store.ViewInput{Name: "需导出的缺陷", TypeID: "bug", Visibility: "shared", Search: "FORMULA", Mode: "list"})
	must(t, err)
	result, err = exportRecords(repo, ctx, editor, project.ID, recordExportInput{Query: &store.RecordQueryInput{ViewID: view.ID}})
	must(t, err)
	if result.Count != 1 || parse(result)[1][0] != "'=FORMULA()" {
		t.Fatalf("query criteria ignored the selected view: %+v", result)
	}
	result, err = exportRecords(repo, ctx, editor, project.ID, recordExportInput{Query: &store.RecordQueryInput{TypeIDs: []string{"bug"}}})
	must(t, err)
	if result.Count != 2 {
		t.Fatalf("query did not exclude denied or archived rows: %+v", result)
	}
	_, err = exportRecords(repo, ctx, editor, project.ID, recordExportInput{RecordIDs: []string{}})
	requireDomainError(t, err, http.StatusBadRequest, "invalid_record_export")
	_, err = exportRecords(repo, ctx, editor, project.ID, recordExportInput{RecordIDs: []string{"unknown-export-record"}})
	requireDomainError(t, err, http.StatusBadRequest, "invalid_record_export")
	scopes := []string{store.ApplicationScopeWorkItemsRead}
	app, err := openPlatformTestService(repo).CreateApplication(ctx, openPlatformSubject(admin), admin.RequestID, openplatformfixture.CreateApplicationInput{Name: "导出测试应用", Visibility: "private", Scopes: scopes})
	must(t, err)
	installation, err := openPlatformTestService(repo).InstallApplication(ctx, openPlatformSubject(admin), admin.RequestID, openplatformfixture.InstallApplicationInput{ApplicationID: app.ID, Scopes: scopes})
	must(t, err)
	_, err = openPlatformTestService(repo).SetApplicationProjectGrant(ctx, openPlatformSubject(admin), admin.RequestID, installation.Installation.ID, project.ID, "viewer")
	must(t, err)
	appActor := issueEventTestPrincipal(t, repo, installation, scopes)
	result, err = exportRecords(repo, ctx, appActor, project.ID, recordExportInput{})
	must(t, err)
	if result.Count != 0 {
		t.Fatal("application read scope bypassed an explicit export restriction")
	}
	must(t, openPlatformTestService(repo).RemoveApplicationProjectGrant(ctx, openPlatformSubject(admin), admin.RequestID, installation.Installation.ID, project.ID))
	_, err = exportRecords(repo, ctx, appActor, project.ID, recordExportInput{})
	requireStatus(t, err, http.StatusNotFound)

	insertRows := func(start, end int) {
		t.Helper()
		_, err := db.ExecContext(ctx, `INSERT INTO records (tenant_id, project_id, id, type_id, title, status, attributes, config_revision, flow_key)
			SELECT tenant_id, project_id, ('019232bc-0080-7000-8001-' || lpad(to_hex(position), 12, '0'))::uuid,
				type_id, title, status, attributes, config_revision, flow_key
			FROM records CROSS JOIN generate_series($4::int, $5::int) position WHERE tenant_id = $1 AND project_id = $2 AND id = $3`,
			admin.TenantID, project.ID, denied.ID, start, end)
		must(t, err)
	}
	insertRows(1, 497)
	paged := recordExportInput{Query: &store.RecordQueryInput{TypeIDs: []string{"bug"}, Sort: "title_asc"}, Columns: []string{"__id"}}
	result, err = exportRecords(repo, ctx, admin, project.ID, paged)
	must(t, err)
	rows = parse(result)
	unique := make(map[string]bool)
	ids := make([]string, 0, result.Count)
	for _, row := range rows[1:] {
		unique[row[0]] = true
		ids = append(ids, row[0])
	}
	if result.Count != 500 || len(unique) != 500 {
		t.Fatalf("paging exported %d rows with %d distinct IDs", result.Count, len(unique))
	}
	slices.Reverse(ids)
	result, err = exportRecords(repo, ctx, admin, project.ID, recordExportInput{RecordIDs: ids, Columns: []string{"__id"}})
	must(t, err)
	for index, row := range parse(result)[1:] {
		if row[0] != ids[index] {
			t.Fatalf("selection did not preserve ID order at row %d: got %s, want %s", index, row[0], ids[index])
		}
	}
	insertRows(498, 498)
	result, err = exportRecords(repo, ctx, admin, project.ID, paged)
	requireDomainError(t, err, http.StatusBadRequest, "record_export_limit")
	if result.Count != 0 || len(result.CSV) != 0 {
		t.Fatalf("over-limit export leaked partial data: %+v", result)
	}
}
