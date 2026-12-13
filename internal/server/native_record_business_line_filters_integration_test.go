package server_test

import (
	"encoding/csv"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	definitionmodel "github.com/AsterLabsHQ/aster-server/internal/biz/definition/model"
	viewsquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/views"
	workitemquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/workitem"
	viewsmodel "github.com/AsterLabsHQ/aster-server/internal/biz/views/model"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/definitionfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestRecordQueryBusinessLineFiltersAndExportOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openViewIntegrationDB(t, ctx)
	repo := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	member := testworld.Actor{TenantID: admin.TenantID, MemberID: "chen"}
	space, err := repo.Definition.CreateSpace(ctx, definitionActorForAPITest(t, admin), "筛选空间")
	must(t, err)
	foreign, err := repo.Definition.CreateSpace(ctx, definitionActorForAPITest(t, admin), "相同标识的其他空间")
	must(t, err)
	lines := []definitionmodel.BusinessLineDefinition{
		{ID: "parent", Name: "主业务线", Active: true, RoutingKey: "delivery"},
		{ID: "child", Name: "子业务线", ParentID: "parent", Active: true},
		{ID: "other", Name: "独立业务", Active: true},
	}
	directory, err := repo.Definition.ReplaceSpaceBusinessLines(ctx, definitionActorForAPITest(t, admin), space.ID, definitionfixture.ReplaceBusinessLineDirectoryInput{Items: lines})
	must(t, err)
	_, err = repo.Definition.ReplaceSpaceBusinessLines(ctx, definitionActorForAPITest(t, admin), foreign.ID, definitionfixture.ReplaceBusinessLineDirectoryInput{
		Items: []definitionmodel.BusinessLineDefinition{{ID: "other", Name: "其他空间相同标识", Active: true, RoutingKey: "delivery"}},
	})
	must(t, err)
	var config configmodel.ProjectDefinition
	config.Types = []configmodel.ProjectWorkItemType{
		{ID: "issue", Key: "issue", Name: "事项"},
		{ID: "limited", Key: "limited", Name: "参与者事项", Visibility: "participants"},
	}
	release := publishViewFixtureTemplate(t, repo, admin, space.ID, config)
	project, err := createViewFixtureProjectFromTemplate(ctx, repo, definitionActorForAPITest(t, admin), configmodel.CreateProjectInput{Name: "筛选项目", SpaceID: space.ID}, release)
	must(t, err)
	_, err = repo.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, admin), project.ID, member.MemberID, "editor")
	must(t, err)
	create := func(kind, line, title string) string {
		t.Helper()
		record, err := createAPITestRecord(t, repo.WorkItems, ctx, admin, project.ID, workitemmodel.CreateWorkItemInput{Title: title, TypeID: kind, BusinessLineID: line}, "")
		must(t, err)
		return record.ID
	}
	parent := create("issue", "parent", "主线记录")
	child := create("issue", "child", "子线记录")
	other := create("issue", "other", "独立记录")
	none := create("issue", "", "未分配记录")
	hidden := create("limited", "child", "不对成员公开")
	lines[1].Active = false
	directory, err = repo.Definition.ReplaceSpaceBusinessLines(ctx, definitionActorForAPITest(t, admin), space.ID, definitionfixture.ReplaceBusinessLineDirectoryInput{Revision: directory.Revision, Items: lines})
	must(t, err)
	view, err := repo.Views.CreateView(ctx, viewFixtureActor(t, admin), project.ID, viewsmodel.ViewInput{
		Name: "主线及未分配", Visibility: "shared", Mode: "list",
		BusinessLineFilter: &viewsmodel.BusinessLineFilter{RoutingKeys: []string{"delivery"}, IncludeDescendants: true, IncludeUnassigned: true},
	})
	must(t, err)
	check := func(query workitemquery.RecordQueryInput, expected ...string) {
		t.Helper()
		page, err := repo.WorkItemQuery.QueryRecords(ctx, viewFixtureWorkItemCaller(t, member), project.ID, query)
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
	check(workitemquery.RecordQueryInput{ViewID: view.ID}, parent, child, none)
	check(workitemquery.RecordQueryInput{ViewID: view.ID, BusinessLineFilter: &viewsquery.BusinessLineFilter{LineIDs: []string{"child", "other"}}}, child)
	check(workitemquery.RecordQueryInput{ViewID: view.ID, BusinessLineID: "other"})
	check(workitemquery.RecordQueryInput{BusinessLineFilter: &viewsquery.BusinessLineFilter{IncludeUnassigned: true}}, none)
	check(workitemquery.RecordQueryInput{BusinessLineFilter: &viewsquery.BusinessLineFilter{LineIDs: []string{"foreign"}}})
	check(workitemquery.RecordQueryInput{BusinessLineFilter: &viewsquery.BusinessLineFilter{RoutingKeys: []string{"foreign"}, IncludeUnassigned: true}}, none)
	check(workitemquery.RecordQueryInput{BusinessLineFilter: &viewsquery.BusinessLineFilter{LineIDs: []string{"parent"}, IncludeDescendants: true}}, parent, child)

	result, err := repo.WorkItemQuery.ExportRecords(ctx, viewFixtureWorkItemCaller(t, member), project.ID, workitemquery.RecordExportInput{
		Query: &workitemquery.RecordQueryInput{ViewID: view.ID}, Columns: []string{"__id", "__title"},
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

	query := workitemquery.RecordQueryInput{ViewID: view.ID, Limit: 1}
	page, err := repo.WorkItemQuery.QueryRecords(ctx, viewFixtureWorkItemCaller(t, member), project.ID, query)
	must(t, err)
	if page.NextCursor == "" {
		t.Fatal("expected a cursor for the saved view")
	}
	lines[0].RoutingKey, lines[2].RoutingKey = "", "delivery"
	_, err = repo.Definition.ReplaceSpaceBusinessLines(ctx, definitionActorForAPITest(t, admin), space.ID, definitionfixture.ReplaceBusinessLineDirectoryInput{Revision: directory.Revision, Items: lines})
	must(t, err)
	query.Cursor = page.NextCursor
	_, err = repo.WorkItemQuery.QueryRecords(ctx, viewFixtureWorkItemCaller(t, member), project.ID, query)
	requireDomainError(t, err, http.StatusConflict, "stale_query_cursor")
	check(workitemquery.RecordQueryInput{ViewID: view.ID}, other, none)
}
