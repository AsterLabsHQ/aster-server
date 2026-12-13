package server_test

import (
	"reflect"
	"testing"
	"time"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	viewsmodel "github.com/AsterLabsHQ/aster-server/internal/biz/views/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/searchfixture"
)

func TestGlobalSearchCatalogPrivateChangesKeepPublishedTimestampOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openViewIntegrationDB(t, ctx)
	repo := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	reader := testworld.Actor{TenantID: admin.TenantID, MemberID: "zhou"}
	const term = "目录摘要授权时间"
	definition := projectfixture.SampleDefinition()
	project := newSearchAcceptanceProject(t, repo, admin, term+"项目", definition)
	_, err := repo.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, admin), project.ID, reader.MemberID, "viewer")
	must(t, err)
	board, err := repo.Views.CreateMetricBoard(ctx, viewFixtureActor(t, admin), viewsmodel.MetricBoardScope{ProjectID: project.ID},
		viewsmodel.MetricBoardInput{Name: term + "看板"})
	must(t, err)
	chartInput := viewsmodel.MetricBoardChartInput{
		MetricChartInput: viewsmodel.MetricChartInput{
			Name: term + "指标", Display: viewsmodel.MetricChartDisplay{Type: "indicator"},
			Query: viewsmodel.PanoramaMetricQueryInput{
				Measures: []viewsmodel.PanoramaMetricMeasure{{ID: "count", Operation: "count"}},
			},
		},
		Source: viewsmodel.MetricBoardChartSource{Kind: "project", ProjectID: project.ID},
	}
	chart, err := repo.Views.CreateMetricBoardChart(ctx, viewFixtureActor(t, admin), board.ID, chartInput)
	must(t, err)
	boardRef := searchfixture.RecentSearchItemRef{Kind: "dashboard", ID: board.ID}
	must(t, recordRecentSearchItemNative(repo, ctx, reader, boardRef))

	input := searchfixture.GlobalSearchInput{
		Query: term, Categories: []string{searchfixture.SearchProjects, searchfixture.SearchCharts},
		SpaceIDs: []string{project.SpaceID},
	}
	search := func(input searchfixture.GlobalSearchInput) map[string]searchfixture.SearchItem {
		t.Helper()
		result, err := globalSearchNative(t, repo, ctx, reader, input)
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
	recentBefore, err := recentSearchItemsNative(t, repo, ctx, reader)
	must(t, err)
	assertRecentSearchIDs(t, recentBefore, board.ID)
	var cutoff time.Time
	for _, item := range before {
		if item.UpdatedAt.After(cutoff) {
			cutoff = item.UpdatedAt
		}
	}
	cutoff = cutoff.Add(time.Microsecond)

	definition.Types = append(definition.Types, configmodel.ProjectWorkItemType{
		ID: "unshared-kind", Key: "unshared-kind", Name: "私有工作项类型", Visibility: "participants",
	})
	_, err = publishAPITestDefinition(ctx, repo.Definition, definitionActorForAPITest(t, admin), project.ID, definition)
	must(t, err)
	boardChanged, err := repo.Views.UpdateMetricBoard(ctx, viewFixtureActor(t, admin), board.ID, viewsmodel.MetricBoardInput{
		Name: board.Name, Revision: board.Revision, Filters: viewsmodel.MetricBoardFilters{
			WorkItemTypes: []viewsmodel.MetricBoardTypeFilter{{ProjectID: project.ID, TypeID: "unshared-kind"}},
		},
	})
	must(t, err)
	chartInput.Revision = chart.Revision
	chartInput.Query.Measures[0].ID = "replacement_count"
	chartChanged, err := repo.Views.UpdateMetricBoardChart(ctx, viewFixtureActor(t, admin), board.ID, chart.ID, chartInput)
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
	recentAfter, err := recentSearchItemsNative(t, repo, ctx, reader)
	must(t, err)
	if !reflect.DeepEqual(recentBefore, recentAfter) {
		t.Fatalf("private board settings changed recent search: before %+v, after %+v", recentBefore, recentAfter)
	}

	boardName := term + "看板重新命名"
	_, err = repo.Views.UpdateMetricBoard(ctx, viewFixtureActor(t, admin), board.ID, viewsmodel.MetricBoardInput{
		Name: boardName, Revision: boardChanged.Revision, Filters: boardChanged.Filters,
	})
	must(t, err)
	chartInput.Revision, chartInput.Name = chartChanged.Revision, term+"指标重新命名"
	_, err = repo.Views.UpdateMetricBoardChart(ctx, viewFixtureActor(t, admin), board.ID, chart.ID, chartInput)
	must(t, err)
	renamed := search(input)
	if len(renamed) != 2 || renamed[board.ID].Title != boardName || renamed[chart.ID].Title != chartInput.Name {
		t.Fatalf("renamed catalog entries did not move into the date window: %+v", renamed)
	}
}
