package store_test

import (
	"reflect"
	"testing"
	"time"

	"ones.local/backend/internal/store"
	"ones.local/backend/internal/testworld/searchfixture"
)

func TestGlobalSearchCatalogPrivateChangesKeepPublishedTimestampOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := newDefinitionTestStore(db)
	admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	reader := store.Principal{TenantID: admin.TenantID, MemberID: "zhou"}
	const term = "目录摘要授权时间"
	definition := sampleProjectDefinition()
	project := newSearchAcceptanceProject(t, repo, admin, term+"项目", definition)
	_, err := definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), project.ID, reader.MemberID, "viewer")
	must(t, err)
	board, err := viewsServiceForTest(repo).CreateMetricBoard(ctx, viewsActorForTest(admin), store.MetricBoardScope{ProjectID: project.ID},
		store.MetricBoardInput{Name: term + "看板"})
	must(t, err)
	chartInput := store.MetricBoardChartInput{
		MetricChartInput: store.MetricChartInput{
			Name: term + "指标", Display: store.MetricChartDisplay{Type: "indicator"},
			Query: store.PanoramaMetricQueryInput{
				Measures: []store.PanoramaMetricMeasure{{ID: "count", Operation: "count"}},
			},
		},
		Source: store.MetricBoardChartSource{Kind: "project", ProjectID: project.ID},
	}
	chart, err := viewsServiceForTest(repo).CreateMetricBoardChart(ctx, viewsActorForTest(admin), board.ID, chartInput)
	must(t, err)
	boardRef := searchfixture.RecentSearchItemRef{Kind: "dashboard", ID: board.ID}
	must(t, recordRecentSearchItem(repo, ctx, reader, boardRef))

	input := searchfixture.GlobalSearchInput{
		Query: term, Categories: []string{searchfixture.SearchProjects, searchfixture.SearchCharts},
		SpaceIDs: []string{project.SpaceID},
	}
	search := func(input searchfixture.GlobalSearchInput) map[string]searchfixture.SearchItem {
		t.Helper()
		result, err := globalSearch(repo, ctx, reader, input)
		must(t, err)
		items := make(map[string]searchfixture.SearchItem)
		for _, group := range result.Groups {
			for _, item := range group.Items {
				items[item.ID] = item
			}
		}
		return items
	}
	before := search(input)
	if len(before) != 3 || before[project.ID].Kind != "project" || before[board.ID].Kind != "dashboard" ||
		before[chart.ID].Kind != "chart" {
		t.Fatalf("expected a visible project, board and chart, got %+v", before)
	}
	recentBefore, err := recentSearchItems(repo, ctx, reader)
	must(t, err)
	assertRecentSearchIDs(t, recentBefore, board.ID)
	var cutoff time.Time
	for _, item := range before {
		if item.UpdatedAt.After(cutoff) {
			cutoff = item.UpdatedAt
		}
	}
	cutoff = cutoff.Add(time.Microsecond)

	definition.Types = append(definition.Types, store.ProjectWorkItemType{
		ID: "unshared-kind", Key: "unshared-kind", Name: "私有工作项类型", Visibility: "participants",
	})
	_, err = publishProjectDefinition(ctx, repo, admin, project.ID, definition)
	must(t, err)
	boardChanged, err := viewsServiceForTest(repo).UpdateMetricBoard(ctx, viewsActorForTest(admin), board.ID, store.MetricBoardInput{
		Name: board.Name, Revision: board.Revision, Filters: store.MetricBoardFilters{
			WorkItemTypes: []store.MetricBoardTypeFilter{{ProjectID: project.ID, TypeID: "unshared-kind"}},
		},
	})
	must(t, err)
	chartInput.Revision = chart.Revision
	chartInput.Query.Measures[0].ID = "replacement_count"
	chartChanged, err := viewsServiceForTest(repo).UpdateMetricBoardChart(ctx, viewsActorForTest(admin), board.ID, chart.ID, chartInput)
	must(t, err)
	if boardChanged.Revision <= board.Revision || chartChanged.Revision <= chart.Revision {
		t.Fatal("owner settings changes did not advance the internal revisions")
	}
	if after := search(input); !reflect.DeepEqual(before, after) {
		t.Fatalf("private settings changed the search catalog:\nbefore %+v\n after %+v", before, after)
	}
	input.UpdatedFrom = &cutoff
	if after := search(input); len(after) != 0 {
		t.Fatalf("private settings moved items into the date window: %+v", after)
	}
	recentAfter, err := recentSearchItems(repo, ctx, reader)
	must(t, err)
	if !reflect.DeepEqual(recentBefore, recentAfter) {
		t.Fatalf("private board settings changed recent search: before %+v, after %+v", recentBefore, recentAfter)
	}

	boardName := term + "看板重新命名"
	_, err = viewsServiceForTest(repo).UpdateMetricBoard(ctx, viewsActorForTest(admin), board.ID, store.MetricBoardInput{
		Name: boardName, Revision: boardChanged.Revision, Filters: boardChanged.Filters,
	})
	must(t, err)
	chartInput.Revision, chartInput.Name = chartChanged.Revision, term+"指标重新命名"
	_, err = viewsServiceForTest(repo).UpdateMetricBoardChart(ctx, viewsActorForTest(admin), board.ID, chart.ID, chartInput)
	must(t, err)
	renamed := search(input)
	if len(renamed) != 2 || renamed[board.ID].Title != boardName || renamed[chart.ID].Title != chartInput.Name {
		t.Fatalf("renamed catalog entries did not move into the date window: %+v", renamed)
	}
}
