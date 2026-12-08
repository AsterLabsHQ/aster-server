package store_test

import (
	"encoding/csv"
	"net/http"
	"slices"
	"strings"
	"testing"

	"ones.local/backend/internal/store"
	"ones.local/backend/internal/testworld/definitionfixture"
)

func TestRecordQueryBusinessLineFiltersAndExportOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := newDefinitionTestStore(db)
	admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	member := store.Principal{TenantID: admin.TenantID, MemberID: "chen"}
	space, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(admin), "筛选空间")
	must(t, err)
	foreign, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(admin), "相同标识的其他空间")
	must(t, err)
	lines := []store.BusinessLineDefinition{
		{ID: "parent", Name: "主业务线", Active: true, RoutingKey: "delivery"},
		{ID: "child", Name: "子业务线", ParentID: "parent", Active: true},
		{ID: "other", Name: "独立业务", Active: true},
	}
	directory, err := definitionServiceForTest(repo).ReplaceSpaceBusinessLines(ctx, definitionActorForTest(admin), space.ID, definitionfixture.ReplaceBusinessLineDirectoryInput{Items: lines})
	must(t, err)
	_, err = definitionServiceForTest(repo).ReplaceSpaceBusinessLines(ctx, definitionActorForTest(admin), foreign.ID, definitionfixture.ReplaceBusinessLineDirectoryInput{
		Items: []store.BusinessLineDefinition{{ID: "other", Name: "其他空间相同标识", Active: true, RoutingKey: "delivery"}},
	})
	must(t, err)
	config, err := definitionFixtureDraft(ctx, repo, admin, space.ID)
	must(t, err)
	config.Types = []store.ProjectWorkItemType{
		{ID: "issue", Key: "issue", Name: "事项"},
		{ID: "limited", Key: "limited", Name: "参与者事项", Visibility: "participants"},
	}
	release := publishDefinitionFixture(t, repo, admin, space.ID, config)
	project, err := createProjectFromDefinition(ctx, repo, admin, store.CreateProjectInput{Name: "筛选项目", SpaceID: space.ID}, release.Revision)
	must(t, err)
	_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), project.ID, member.MemberID, "editor")
	must(t, err)
	create := func(kind, line, title string) string {
		t.Helper()
		record, err := createRecordForTest(repo, ctx, admin, project.ID, store.CreateRecordInput{Title: title, TypeID: kind, BusinessLineID: line}, "")
		must(t, err)
		return record.ID
	}
	parent := create("issue", "parent", "主线记录")
	child := create("issue", "child", "子线记录")
	other := create("issue", "other", "独立记录")
	none := create("issue", "", "未分配记录")
	hidden := create("limited", "child", "不对成员公开")
	lines[1].Active = false
	directory, err = definitionServiceForTest(repo).ReplaceSpaceBusinessLines(ctx, definitionActorForTest(admin), space.ID, definitionfixture.ReplaceBusinessLineDirectoryInput{Revision: directory.Revision, Items: lines})
	must(t, err)
	view, err := viewsServiceForTest(repo).CreateView(ctx, viewsActorForTest(admin), project.ID, store.ViewInput{
		Name: "主线及未分配", Visibility: "shared", Mode: "list",
		BusinessLineFilter: &store.BusinessLineFilter{RoutingKeys: []string{"delivery"}, IncludeDescendants: true, IncludeUnassigned: true},
	})
	must(t, err)
	check := func(query store.RecordQueryInput, expected ...string) {
		t.Helper()
		page, err := queryRecords(repo, ctx, member, project.ID, query)
		must(t, err)
		ids := make([]string, 0, len(page.Items))
		for _, item := range page.Items {
			ids = append(ids, item.ID)
		}
		slices.Sort(ids)
		slices.Sort(expected)
		if !slices.Equal(ids, expected) {
			t.Fatalf("business line query returned %v, want %v: %+v", ids, expected, query)
		}
	}
	check(store.RecordQueryInput{ViewID: view.ID}, parent, child, none)
	check(store.RecordQueryInput{ViewID: view.ID, BusinessLineFilter: &store.BusinessLineFilter{LineIDs: []string{"child", "other"}}}, child)
	check(store.RecordQueryInput{ViewID: view.ID, BusinessLineID: "other"})
	check(store.RecordQueryInput{BusinessLineFilter: &store.BusinessLineFilter{IncludeUnassigned: true}}, none)
	check(store.RecordQueryInput{BusinessLineFilter: &store.BusinessLineFilter{LineIDs: []string{"foreign"}}})
	check(store.RecordQueryInput{BusinessLineFilter: &store.BusinessLineFilter{RoutingKeys: []string{"foreign"}, IncludeUnassigned: true}}, none)
	check(store.RecordQueryInput{BusinessLineFilter: &store.BusinessLineFilter{LineIDs: []string{"parent"}, IncludeDescendants: true}}, parent, child)

	result, err := exportRecords(repo, ctx, member, project.ID, recordExportInput{
		Query: &store.RecordQueryInput{ViewID: view.ID}, Columns: []string{"__id", "__title"},
	})
	must(t, err)
	cells, err := csv.NewReader(strings.NewReader(string(result.CSV))).ReadAll()
	must(t, err)
	var exported []string
	for _, row := range cells[1:] {
		exported = append(exported, row[0])
	}
	slices.Sort(exported)
	expected := []string{parent, child, none}
	slices.Sort(expected)
	if result.Count != len(expected) || !slices.Equal(exported, expected) || slices.Contains(exported, hidden) {
		t.Fatalf("CSV did not match the view and permissions: %s", result.CSV)
	}

	query := store.RecordQueryInput{ViewID: view.ID, Limit: 1}
	page, err := queryRecords(repo, ctx, member, project.ID, query)
	must(t, err)
	if page.NextCursor == "" {
		t.Fatal("expected a cursor for the saved view")
	}
	lines[0].RoutingKey, lines[2].RoutingKey = "", "delivery"
	_, err = definitionServiceForTest(repo).ReplaceSpaceBusinessLines(ctx, definitionActorForTest(admin), space.ID, definitionfixture.ReplaceBusinessLineDirectoryInput{Revision: directory.Revision, Items: lines})
	must(t, err)
	query.Cursor = page.NextCursor
	_, err = queryRecords(repo, ctx, member, project.ID, query)
	requireDomainError(t, err, http.StatusConflict, "stale_query_cursor")
	check(store.RecordQueryInput{ViewID: view.ID}, other, none)
}
