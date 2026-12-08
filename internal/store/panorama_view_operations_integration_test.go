package store_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"

	"ones.local/backend/internal/store"
	"ones.local/backend/internal/testworld/panoramafixture"
)

func TestPanoramaColumnOperationsOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := newDefinitionTestStore(db)
	owner := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	reader := store.Principal{TenantID: owner.TenantID, MemberID: "zhou"}
	project := func(prefix string, participants bool) store.Project {
		t.Helper()
		space, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(owner), prefix+" 来源")
		must(t, err)
		fields := []store.ProjectField{
			{ID: prefix + "-estimate", Key: prefix + "-estimate", Name: "预计工时", Kind: "number"},
			{ID: prefix + "-phase", Key: prefix + "-phase", Name: "处理阶段", Kind: "select",
				Options: []store.Option{{ID: prefix + "-queued", Label: "待处理"}, {ID: prefix + "-done", Label: "已完成"}}},
			{ID: prefix + "-description", Key: prefix + "-description", Name: "说明", Kind: "text"},
			{ID: prefix + "-secret", Key: prefix + "-secret", Name: "内部备注", Kind: "text"},
		}
		kind := store.ProjectWorkItemType{ID: "work", Key: "work", Name: "工作项", RoleIDs: []string{"review"}}
		if participants {
			kind.Visibility = "participants"
		}
		for _, field := range fields {
			kind.FieldBindings = append(kind.FieldBindings, store.ProjectFieldBinding{FieldID: field.ID})
		}
		kind.FieldBindings[3].ReadRoleIDs = []string{"review"}
		draft := store.ProjectDefinition{Revision: 1, Types: []store.ProjectWorkItemType{kind}, Fields: fields,
			Roles: []store.ProjectRoleDefinition{{ID: "review", Key: "review", Name: "评审"}}}
		release := publishDefinitionFixture(t, repo, owner, space.ID, draft)
		result, err := createProjectFromDefinition(ctx, repo, owner, store.CreateProjectInput{Name: prefix, SpaceID: space.ID}, release.Revision)
		must(t, err)
		_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(owner), result.ID, reader.MemberID, "viewer")
		must(t, err)
		return result
	}
	first, second, hidden := project("one", false), project("two", false), project("hidden", true)
	_, err := definitionServiceForTest(repo).SetSpaceMember(ctx, definitionActorForTest(owner), first.SpaceID, reader.MemberID, "member")
	must(t, err)
	large := strings.Repeat("a", 9000)
	create := func(project store.Project, title, estimate, phase, description string) store.Record {
		t.Helper()
		values := map[string]json.RawMessage{project.Name + "-secret": json.RawMessage(`"private"`)}
		if description != "" {
			raw, err := json.Marshal(description)
			must(t, err)
			values[project.Name+"-description"] = raw
		}
		if estimate != "" {
			values[project.Name+"-estimate"] = json.RawMessage(estimate)
		}
		if phase != "" {
			values[project.Name+"-phase"] = json.RawMessage(`"` + project.Name + "-" + phase + `"`)
		}
		record, err := createRecordForTest(repo, ctx, owner, project.ID, store.CreateRecordInput{TypeID: "work", Title: title, Values: values}, "")
		must(t, err)
		return record
	}
	high := create(first, "B", "9007199254740993", "queued", large)
	next := create(second, "A", "9007199254740992", "queued", "Zulu")
	low := create(second, "C", "2", "done", "")
	empty := create(first, "D", "", "", "Équipe")
	create(hidden, "不可见", "42", "done", "private")
	columns := []store.PanoramaViewColumn{
		{ID: "effort", Name: "工时"}, {ID: "phase", Name: "阶段"}, {ID: "description", Name: "说明"},
		{ID: "secret", Name: "内部备注"}, {ID: "private-type", Name: "参与者类型"}, {ID: "second-only", Name: "第二项目工时"},
	}
	for index, field := range []string{"estimate", "phase", "description", "secret"} {
		for _, item := range []store.Project{first, second} {
			columns[index].Mappings = append(columns[index].Mappings, store.PanoramaViewColumnMapping{
				ProjectID: item.ID, TypeID: "work", FieldID: item.Name + "-" + field,
			})
		}
	}
	columns[4].Mappings = []store.PanoramaViewColumnMapping{{ProjectID: hidden.ID, TypeID: "work", FieldID: "hidden-estimate"}}
	columns[5].Mappings = []store.PanoramaViewColumnMapping{{ProjectID: second.ID, TypeID: "work", FieldID: "two-estimate"}}
	view, err := viewsServiceForTest(repo).CreatePanoramaView(ctx, viewsActorForTest(owner), store.PanoramaViewInput{
		Name: "聚合列", SpaceID: first.SpaceID, Visibility: "shared", Sort: "title_asc", Columns: columns,
		Sources: []store.PanoramaViewSource{
			{ProjectID: first.ID, TypeID: "work"}, {ProjectID: second.ID, TypeID: "work",
				Filter: &store.RecordQueryFilter{FieldID: "two-estimate", Operator: "is_set"}}, {ProjectID: hidden.ID, TypeID: "work"},
		},
	})
	must(t, err)
	detail, err := viewsServiceForTest(repo).PanoramaView(ctx, viewsActorForTest(reader), view.ID)
	must(t, err)
	wantColumns := []struct{ id, kind string }{
		{"effort", "number"}, {"phase", "select"}, {"description", "text"}, {"second-only", "number"},
	}
	if len(detail.Columns) != len(wantColumns) {
		t.Fatalf("unexpected reader columns: %+v", detail.Columns)
	}
	for i, expected := range wantColumns {
		if column := detail.Columns[i]; column.ID != expected.id || column.OperationsKind != expected.kind || len(column.Mappings) != 0 {
			t.Fatalf("unexpected reader column metadata: %+v", column)
		}
	}
	list, err := viewsServiceForTest(repo).PanoramaViews(ctx, viewsActorForTest(reader))
	must(t, err)
	if len(list) != 1 || list[0].Columns[0].OperationsKind != "" {
		t.Fatalf("list exposed runtime capability: %+v", list)
	}
	query := func(input panoramafixture.ViewQueryInput) panoramafixture.ViewPage {
		t.Helper()
		page, err := queryPanoramaView(repo, ctx, reader, view.ID, input)
		must(t, err)
		return page
	}
	assertOrder := func(input panoramafixture.ViewQueryInput, want []string) {
		t.Helper()
		var actual []string
		input.Limit = 1
		for range want {
			page := query(input)
			if len(page.Items) != 1 {
				t.Fatalf("expected one item in page: %+v", page)
			}
			actual = append(actual, page.Items[0].Record.ID)
			input.Cursor = page.NextCursor
		}
		if !slices.Equal(actual, want) || input.Cursor != "" {
			t.Fatalf("row order = %v, want %v with no remaining cursor", actual, want)
		}
	}
	assertOrder(panoramafixture.ViewQueryInput{SortColumnID: "effort"}, []string{low.ID, next.ID, high.ID, empty.ID})
	assertOrder(panoramafixture.ViewQueryInput{SortColumnID: "effort", SortDirection: "desc"}, []string{high.ID, next.ID, low.ID, empty.ID})
	assertOrder(panoramafixture.ViewQueryInput{GroupColumnID: "phase", SortColumnID: "effort", SortDirection: "desc"}, []string{low.ID, high.ID, next.ID, empty.ID})
	assertOrder(panoramafixture.ViewQueryInput{SortColumnID: "description"}, []string{next.ID, high.ID, empty.ID, low.ID})
	filter := panoramafixture.ViewQueryInput{GroupColumnID: "phase", Filter: &panoramafixture.RecordQueryFilter{All: []panoramafixture.RecordQueryFilter{
		{FieldID: "phase", Operator: "eq", Value: json.RawMessage(`"待处理"`)},
		{Any: []panoramafixture.RecordQueryFilter{{FieldID: "effort", Operator: "gt", Value: json.RawMessage("9007199254740992")}}},
	}}}
	page := query(filter)
	if len(page.Items) != 1 || page.Items[0].Record.ID != high.ID || page.Items[0].GroupValue == nil ||
		*page.Items[0].GroupValue != "待处理" || page.Items[0].DisplayValues["effort"] != "9007199254740993" {
		t.Fatalf("unexpected grouped and filtered results: %+v", page)
	}
	assertOrder(panoramafixture.ViewQueryInput{Filter: &panoramafixture.RecordQueryFilter{FieldID: "second-only", Operator: "is_empty"}},
		[]string{high.ID, empty.ID})
	assertOrder(panoramafixture.ViewQueryInput{Filter: &panoramafixture.RecordQueryFilter{FieldID: "description", Operator: "contains", Value: json.RawMessage(`"équipe"`)}},
		[]string{empty.ID})
	_, err = queryPanoramaView(repo, ctx, owner, view.ID, panoramafixture.ViewQueryInput{SortColumnID: "secret"})
	requireDomainError(t, err, http.StatusBadRequest, "invalid_panorama_view_column")
	_, err = queryPanoramaView(repo, ctx, reader, view.ID, panoramafixture.ViewQueryInput{GroupColumnID: "private-type"})
	requireDomainError(t, err, http.StatusBadRequest, "invalid_panorama_view_column")
	ordered := panoramafixture.ViewQueryInput{SortColumnID: "effort", SortDirection: "desc", Limit: 1}
	ordered.Cursor = query(ordered).NextCursor
	changed := ordered
	changed.SortDirection = "asc"
	_, err = queryPanoramaView(repo, ctx, reader, view.ID, changed)
	requireDomainError(t, err, http.StatusBadRequest, "invalid_cursor")
	_, err = setWorkItemArchived(repo, ctx, owner, first.ID, high.ID, lifecycleFixtureRevision(t, repo, owner, first.ID, high.ID), true)
	must(t, err)
	_, err = queryPanoramaView(repo, ctx, reader, view.ID, ordered)
	requireDomainError(t, err, http.StatusConflict, "stale_query_cursor")
	revoke := panoramafixture.ViewQueryInput{SortColumnID: "second-only", Limit: 1}
	revoke.Cursor = query(revoke).NextCursor
	must(t, definitionServiceForTest(repo).RemoveProjectMember(ctx, definitionActorForTest(owner), second.ID, reader.MemberID))
	_, err = queryPanoramaView(repo, ctx, reader, view.ID, revoke)
	requireDomainError(t, err, http.StatusConflict, "stale_query_cursor")
	detail, err = viewsServiceForTest(repo).PanoramaView(ctx, viewsActorForTest(reader), view.ID)
	must(t, err)
	if len(detail.Columns) != len(wantColumns)-1 || slices.ContainsFunc(detail.Columns, func(column store.PanoramaViewColumn) bool {
		return column.ID == "second-only"
	}) {
		t.Fatalf("last mapping revoked but column still displayed: %+v", detail.Columns)
	}
}
