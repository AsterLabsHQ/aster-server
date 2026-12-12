package api_test

import (
	"net/http"
	"reflect"
	"testing"

	querymetrics "ones.local/backend/internal/app/query/metrics"
	"ones.local/backend/internal/contracts/viewscontract"
)

func TestAuthorizationProjectViewMetricsIgnoreProtectedSettingsOnPostgres(t *testing.T) {
	world := newAuthzWorkItemWorld(t)
	world.ticket("Metric alpha", "first hidden note", "1", false)
	world.ticket("Metric beta", "second hidden note", "2", false)
	projectPath := "/open/v1/projects/" + world.project.ID
	view := configurationHTTPDecode[viewscontract.ProjectViewSettings](world.http, http.MethodPost, projectPath+"/views", world.owner, viewscontract.ViewInput{
		Name: "Saved metrics", Visibility: "shared", TypeID: "ticket-world", Mode: "metrics", Columns: &[]string{"rank-world"},
	}, http.StatusCreated)
	viewPath := projectPath + "/views/" + view.ID
	const measure = "count"
	chartInput := viewscontract.MetricChartInput{Name: "Count", Display: viewscontract.MetricChartDisplay{Type: "table"},
		Query: viewscontract.PanoramaMetricQueryInput{Measures: []viewscontract.PanoramaMetricMeasure{{ID: measure, Operation: "count"}}}}
	chart := configurationHTTPDecode[viewscontract.MetricChart](world.http, http.MethodPost, viewPath+"/charts", world.owner, chartInput, http.StatusCreated)
	chartPath := viewPath + "/charts/" + chart.ID
	board := configurationHTTPDecode[viewscontract.MetricBoard](world.http, http.MethodPost, projectPath+"/metric-boards", world.owner,
		viewscontract.MetricBoardInput{Name: "Count board", Access: &viewscontract.ViewAccessSettings{Mode: "project", Grants: []viewscontract.ViewAccessGrant{}}}, http.StatusCreated)
	boardsPath := "/open/v1/metric-boards/" + board.ID + "/charts"
	boardChart := configurationHTTPDecode[viewscontract.MetricBoardChart](world.http, http.MethodPost, boardsPath, world.owner, viewscontract.MetricBoardChartInput{
		MetricChartInput: chartInput, Source: viewscontract.MetricBoardChartSource{Kind: "project_view", ProjectID: world.project.ID, ViewID: view.ID},
	}, http.StatusCreated)
	boardChartPath := boardsPath + "/" + boardChart.ID
	query := func(auth string) querymetrics.ProjectViewMetricResult {
		t.Helper()
		return configurationHTTPDecode[querymetrics.ProjectViewMetricResult](world.http, http.MethodPost, chartPath+":query", auth, nil, http.StatusOK)
	}
	boardQuery := func(auth string) querymetrics.MetricBoardChartResult {
		t.Helper()
		return configurationHTTPDecode[querymetrics.MetricBoardChartResult](world.http, http.MethodPost, boardChartPath+":query", auth, nil, http.StatusOK)
	}
	before, ownerBefore := query(world.reader), query(world.owner)
	boardBefore, boardOwnerBefore := boardQuery(world.reader), boardQuery(world.owner)
	if !querymetrics.ValidProjectViewReadRevision(before.ViewRevision) || before.ViewRevision == ownerBefore.ViewRevision ||
		len(before.Buckets) != 1 || before.Buckets[0].RowCount != 2 || len(boardBefore.Buckets) != 1 || boardBefore.Buckets[0].RowCount != 2 {
		t.Fatalf("invalid saved-metric controls: chart=%+v board=%+v", before, boardBefore)
	}
	drill := querymetrics.ProjectViewMetricDrilldownInput{ViewRevision: before.ViewRevision, ChartRevision: before.ChartRevision,
		Keys: []*string{}, MeasureID: measure, Limit: 1}
	boardDrill := querymetrics.MetricBoardChartDrilldownInput{BoardRevision: boardBefore.BoardRevision, ChartRevision: boardBefore.ChartRevision,
		SourceRevision: boardBefore.SourceRevision, Keys: []*string{}, MeasureID: measure, Limit: 1}
	page := configurationHTTPDecode[querymetrics.ProjectViewMetricDrilldownPage](world.http, http.MethodPost, chartPath+":drilldown",
		world.reader, drill, http.StatusOK)
	boardPage := configurationHTTPDecode[querymetrics.MetricBoardChartDrilldownPage](world.http, http.MethodPost, boardChartPath+":drilldown",
		world.reader, boardDrill, http.StatusOK)
	if page.NextCursor == "" || boardPage.NextCursor == "" {
		t.Fatalf("missing metric continuation: chart=%+v board=%+v", page, boardPage)
	}
	drill.Cursor, boardDrill.Cursor = page.NextCursor, boardPage.NextCursor

	edit := viewscontract.ProjectViewEditInput{ViewInput: view.ViewInput, Revision: view.Revision, ReplaceCriteria: true}
	edit.Columns = &[]string{"rank-world", "notes-world"}
	view = configurationHTTPDecode[viewscontract.ProjectViewSettings](world.http, http.MethodPut, viewPath, world.owner, edit, http.StatusOK)
	if after := query(world.reader); !reflect.DeepEqual(before, after) {
		t.Fatalf("protected view settings changed the saved-chart result: before=%+v after=%+v", before, after)
	}
	if after := boardQuery(world.reader); !reflect.DeepEqual(boardBefore, after) {
		t.Fatalf("protected view settings changed the board source result: before=%+v after=%+v", boardBefore, after)
	}
	if query(world.owner).ViewRevision == ownerBefore.ViewRevision || boardQuery(world.owner).SourceRevision == boardOwnerBefore.SourceRevision {
		t.Fatal("visible settings did not advance the authoritative read proofs")
	}
	second := configurationHTTPDecode[querymetrics.ProjectViewMetricDrilldownPage](world.http, http.MethodPost, chartPath+":drilldown",
		world.reader, drill, http.StatusOK)
	secondBoard := configurationHTTPDecode[querymetrics.MetricBoardChartDrilldownPage](world.http, http.MethodPost, boardChartPath+":drilldown",
		world.reader, boardDrill, http.StatusOK)
	if len(second.Items) != 1 || len(secondBoard.Items) != 1 {
		t.Fatalf("original metric continuation did not return its second visible row: chart=%+v board=%+v", second, secondBoard)
	}
	edit.ViewInput, edit.Revision = view.ViewInput, view.Revision
	edit.Name = "A visible metrics title"
	world.http.request(http.MethodPut, viewPath, world.owner, edit, http.StatusOK)
	world.http.request(http.MethodPost, chartPath+":drilldown", world.reader, drill, http.StatusConflict)
	world.http.request(http.MethodPost, boardChartPath+":drilldown", world.reader, boardDrill, http.StatusConflict)
}
