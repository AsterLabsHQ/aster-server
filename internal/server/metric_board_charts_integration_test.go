package server_test

import (
	"encoding/json"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	definitionmodel "github.com/AsterLabsHQ/aster-server/internal/biz/definition/model"
	openplatformbiz "github.com/AsterLabsHQ/aster-server/internal/biz/openplatform"
	viewsmodel "github.com/AsterLabsHQ/aster-server/internal/biz/views/model"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/definitionfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/metricsfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestMetricBoardChartLifecycleOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openViewIntegrationDB(t, ctx)
	repo := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	project, err := metricDigestProjectInOwnSpace(ctx, repo.Definition, definitionActorForAPITest(t, admin), configmodel.CreateProjectInput{Name: "度量看板图表管理"})
	must(t, err)
	_, err = publishAPITestDefinition(ctx, repo.Definition, definitionActorForAPITest(t, admin), project.ID, projectfixture.SampleDefinition())
	must(t, err)
	board, err := repo.Views.CreateMetricBoard(ctx, viewsActorForAPITest(t, admin), viewsmodel.MetricBoardScope{ProjectID: project.ID}, viewsmodel.MetricBoardInput{Name: "交付度量"})
	must(t, err)
	input := viewsmodel.MetricBoardChartInput{
		MetricChartInput: viewsmodel.MetricChartInput{Name: "数量", Display: viewsmodel.MetricChartDisplay{Type: "indicator"},
			Query: viewsmodel.PanoramaMetricQueryInput{Measures: []viewsmodel.PanoramaMetricMeasure{{ID: "count", Operation: "count"}}}},
		Source: viewsmodel.MetricBoardChartSource{Kind: "project", ProjectID: project.ID},
		Layout: json.RawMessage(`{"y":1,"x":3,"size":{"width":4,"height":2}}`),
	}
	chart, err := repo.Views.CreateMetricBoardChart(ctx, viewsActorForAPITest(t, admin), board.ID, input)
	must(t, err)
	owner := viewsmodel.MetricChartOwner{Kind: "metric_board", ID: board.ID}
	if !chart.Available || chart.Owner != owner || chart.Source == nil || chart.Source.ProjectID != project.ID {
		t.Fatalf("incorrect board chart owner or source: %+v", chart)
	}
	input.Revision = chart.Revision
	input.Layout = json.RawMessage(`{"size":{"height":2,"width":4},"x":3,"y":1}`)
	unchanged, err := repo.Views.UpdateMetricBoardChart(ctx, viewsActorForAPITest(t, admin), board.ID, chart.ID, input)
	must(t, err)
	if unchanged.Revision != chart.Revision {
		t.Fatalf("equivalent layout advanced chart revision: %+v", unchanged)
	}
	input.Layout = json.RawMessage(`{"x":4}`)
	changed, err := repo.Views.UpdateMetricBoardChart(ctx, viewsActorForAPITest(t, admin), board.ID, chart.ID, input)
	must(t, err)
	input.Revision, input.Layout = changed.Revision, json.RawMessage(`{"x":4e0}`)
	unchanged, err = repo.Views.UpdateMetricBoardChart(ctx, viewsActorForAPITest(t, admin), board.ID, chart.ID, input)
	must(t, err)
	if unchanged.Revision != changed.Revision {
		t.Fatalf("same JSONB value advanced the chart revision: %+v", unchanged)
	}
	result, err := repo.Metrics.QueryMetricBoardChart(ctx, viewFixtureMetricCaller(t, admin), board.ID, chart.ID)
	must(t, err)
	if changed.Revision != chart.Revision+1 || result.ChartRevision != changed.Revision || result.BoardRevision != board.Revision {
		t.Fatalf("layout is not on the chart revision: %+v %+v", changed, result)
	}
	input.Revision = changed.Revision
	for _, invalid := range []string{`[3,4]`, `{"position":"\u0000"}`, `{"x":1e10000}`, `{"x":1e200000}`} {
		input.Layout = json.RawMessage(invalid)
		_, err = repo.Views.UpdateMetricBoardChart(ctx, viewsActorForAPITest(t, admin), board.ID, chart.ID, input)
		requireMetricSnapshotError(t, err, http.StatusBadRequest, "invalid_metric_chart_layout")
	}
	unassignedBoard, err := uuid.NewV7()
	must(t, err)
	_, err = db.ExecContext(ctx, `UPDATE metric_charts SET metric_board_id=$3
		WHERE (tenant_id,id)=($1,$2)`, admin.TenantID, chart.ID, unassignedBoard.String())
	if err == nil || !strings.Contains(err.Error(), "metric_charts_board_fk") {
		t.Fatalf("expected typed board owner FK rejection: %v", err)
	}
	must(t, repo.Views.DeleteMetricBoardChart(ctx, viewsActorForAPITest(t, admin), board.ID, chart.ID, changed.Revision))
	must(t, repo.Views.DeleteMetricBoard(ctx, viewsActorForAPITest(t, admin), board.ID, board.Revision))
	_, err = repo.Views.MetricBoardChartRecycleBin(ctx, viewsActorForAPITest(t, admin), board.ID, viewsmodel.RecordPageQuery{})
	requireMetricSnapshotError(t, err, http.StatusNotFound, "metric_board_not_found")
	_, err = repo.Views.RestoreMetricBoardFromRecycleBin(ctx, viewsActorForAPITest(t, admin), board.ID, board.Revision+1)
	must(t, err)
	listed, err := repo.Views.MetricBoardCharts(ctx, viewsActorForAPITest(t, admin), board.ID)
	must(t, err)
	if len(listed) != 0 {
		t.Fatalf("restoring the board revived a deleted chart: %+v", listed)
	}
	page, err := repo.Views.MetricBoardChartRecycleBin(ctx, viewsActorForAPITest(t, admin), board.ID, viewsmodel.RecordPageQuery{})
	must(t, err)
	if len(page.Items) != 1 || page.Items[0].Owner != owner || page.Items[0].ID != chart.ID {
		t.Fatalf("board did not preserve child tombstone: %+v", page)
	}
	restored, err := repo.Views.RestoreMetricBoardChartFromRecycleBin(ctx, viewsActorForAPITest(t, admin), board.ID, chart.ID, page.Items[0].Revision)
	must(t, err)
	current, err := repo.Views.MetricBoardChart(ctx, viewsActorForAPITest(t, admin), board.ID, chart.ID)
	must(t, err)
	var layout map[string]int
	must(t, json.Unmarshal(current.Layout, &layout))
	if current.Revision != restored.Revision || len(layout) != 1 || layout["x"] != 4 {
		t.Fatalf("restored chart lost placement: %+v", current)
	}
	audit, err := repo.Definition.ProjectConfigurationAudit(ctx, definitionActorForAPITest(t, admin), project.ID, definitionfixture.ProjectConfigurationAuditQuery{EventType: "project.metric_chart_restored"})
	must(t, err)
	if len(audit.Items) != 1 || audit.Items[0].Resource.ID != chart.ID {
		t.Fatalf("chart restoration is missing from project configuration audit: %+v", audit)
	}
	detail, err := repo.Definition.ProjectConfigurationAuditEvent(ctx, definitionActorForAPITest(t, admin), project.ID, audit.Items[0].ID)
	must(t, err)
	if detail.Details["ownerKind"] != "metric_board" || detail.Details["ownerId"] != board.ID {
		t.Fatalf("chart restoration lost its board audit scope: %+v", detail)
	}
}

func TestSavedPanoramaChartApplicationReadsRequireEverySourceGrantOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openViewIntegrationDB(t, ctx)
	repo := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	projectA, err := metricDigestProjectInOwnSpace(ctx, repo.Definition, definitionActorForAPITest(t, admin), configmodel.CreateProjectInput{Name: "全景来源甲"})
	must(t, err)
	projectB, err := metricDigestProjectInOwnSpace(ctx, repo.Definition, definitionActorForAPITest(t, admin), configmodel.CreateProjectInput{Name: "全景来源乙"})
	must(t, err)
	definition := projectfixture.SampleDefinition()
	definition.Types = append(definition.Types, configmodel.ProjectWorkItemType{ID: "sealed", Key: "sealed", Name: "受限项", Visibility: "participants"})
	for _, project := range []definitionmodel.Project{projectA, projectB} {
		_, err := publishAPITestDefinition(ctx, repo.Definition, definitionActorForAPITest(t, admin), project.ID, definition)
		must(t, err)
		_, err = repo.WorkItems.CreateWorkItem(ctx, workItemActorForAPITest(t, admin), project.ID, workitemmodel.CreateWorkItemInput{TypeID: "bug", Title: "公共项"}, "")
		must(t, err)
	}
	_, err = repo.WorkItems.CreateWorkItem(ctx, workItemActorForAPITest(t, admin), projectA.ID, workitemmodel.CreateWorkItemInput{TypeID: "sealed", Title: "受限项"}, "")
	must(t, err)
	view, err := repo.Views.CreatePanoramaView(ctx, viewsActorForAPITest(t, admin), viewsmodel.PanoramaViewInput{Name: "全景公共汇总", SpaceID: projectA.SpaceID, Visibility: "shared",
		Sources: []viewsmodel.PanoramaViewSource{{ProjectID: projectA.ID, TypeID: "bug"}, {ProjectID: projectA.ID, TypeID: "sealed"}, {ProjectID: projectB.ID, TypeID: "bug"}},
	})
	must(t, err)
	input := viewsmodel.MetricChartInput{Name: "可见数量", Display: viewsmodel.MetricChartDisplay{Type: "indicator"},
		Query: viewsmodel.PanoramaMetricQueryInput{Measures: []viewsmodel.PanoramaMetricMeasure{{ID: "count", Operation: "count"}}}}
	chart, err := repo.Views.CreatePanoramaMetricChart(ctx, viewsActorForAPITest(t, admin), view.ID, input)
	must(t, err)
	scopes := []string{openplatformbiz.ApplicationScopeWorkItemsRead}
	credential := installViewFixtureApp(t, repo, admin, projectA, "全景只读应用", "viewer", scopes)
	app := issueViewFixtureApp(t, repo, credential, scopes)
	_, err = repo.Views.PanoramaMetricCharts(ctx, viewsActorForAPITest(t, app), view.ID)
	requireMetricSnapshotError(t, err, http.StatusNotFound, "panorama_view_not_found")
	_, err = repo.OpenPlatform.PutApplicationProjectGrant(ctx, identityTestSubject(t, admin), admin.RequestID, credential.Installation.ID, projectB.ID, openplatformbiz.SetApplicationProjectGrantInput{Role: "viewer", AutomationAssign: false})
	must(t, err)
	listed, err := repo.Views.PanoramaMetricCharts(ctx, viewsActorForAPITest(t, app), view.ID)
	must(t, err)
	if len(listed) != 1 || !listed[0].Available || listed[0].Query != nil || listed[0].Display == nil {
		t.Fatalf("unexpected application panorama chart metadata: %+v", listed)
	}
	projectBoard, err := repo.Views.CreateMetricBoard(ctx, viewsActorForAPITest(t, admin), viewsmodel.MetricBoardScope{ProjectID: projectA.ID}, viewsmodel.MetricBoardInput{Name: "项目看板"})
	must(t, err)
	spaceBoard, err := repo.Views.CreateMetricBoard(ctx, viewsActorForAPITest(t, admin), viewsmodel.MetricBoardScope{SpaceID: projectA.SpaceID}, viewsmodel.MetricBoardInput{Name: "空间看板"})
	must(t, err)
	boardInput := viewsmodel.MetricBoardChartInput{MetricChartInput: input, Source: viewsmodel.MetricBoardChartSource{Kind: "panorama_view", ViewID: view.ID}}
	boardChart, err := repo.Views.CreateMetricBoardChart(ctx, viewsActorForAPITest(t, admin), projectBoard.ID, boardInput)
	must(t, err)
	_, err = repo.Views.CreateMetricBoardChart(ctx, viewsActorForAPITest(t, admin), spaceBoard.ID, boardInput)
	requireMetricSnapshotError(t, err, http.StatusConflict, "metric_chart_unavailable")
	boardResult, err := repo.Metrics.QueryMetricBoardChart(ctx, viewFixtureMetricCaller(t, app), projectBoard.ID, boardChart.ID)
	must(t, err)
	if !boardResult.PermissionFiltered || len(boardResult.Buckets) != 1 || boardResult.Buckets[0].RowCount != 2 {
		t.Fatalf("project board did not respect panorama source authorization: %+v", boardResult)
	}
	result, err := repo.Metrics.QueryPanoramaMetricChart(ctx, viewFixtureMetricCaller(t, app), view.ID, chart.ID)
	must(t, err)
	if !result.PermissionFiltered || len(result.Buckets) != 1 || result.Buckets[0].RowCount != 2 {
		t.Fatalf("application aggregates escaped public row scope: %+v", result)
	}
	memberResult, err := repo.Metrics.QueryPanoramaMetricChart(ctx, viewFixtureMetricCaller(t, admin), view.ID, chart.ID)
	must(t, err)
	if memberResult.PermissionFiltered || len(memberResult.Buckets) != 1 || memberResult.Buckets[0].RowCount != 3 {
		t.Fatalf("member lost valid panorama data: %+v", memberResult)
	}
	drill := metricsfixture.PanoramaMetricDrilldownInput{Keys: []*string{}, MeasureID: "count", ViewRevision: result.ViewRevision, ChartRevision: result.ChartRevision}
	page, err := repo.Metrics.DrilldownPanoramaMetricChart(ctx, viewFixtureMetricCaller(t, app), view.ID, chart.ID, drill)
	must(t, err)
	if len(page.Items) != 2 || !page.PermissionFiltered {
		t.Fatalf("application drilldown did not match the aggregate: %+v", page)
	}
	for _, item := range page.Items {
		if item.Project != nil || item.SpaceName != "" || (item.ProjectID != projectA.ID && item.ProjectID != projectB.ID) || item.Record.TypeID != "bug" {
			t.Fatalf("unexpected application drilldown item: %+v", item)
		}
	}
	viewer := testworld.Actor{TenantID: admin.TenantID, MemberID: "lin"}
	_, err = repo.Definition.SetSpaceMember(ctx, definitionActorForAPITest(t, admin), projectA.SpaceID, viewer.MemberID, "member")
	must(t, err)
	for _, project := range []definitionmodel.Project{projectA, projectB} {
		_, err = repo.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, admin), project.ID, viewer.MemberID, "viewer")
		must(t, err)
	}
	viewerBoard, err := repo.Metrics.QueryMetricBoardChart(ctx, viewFixtureMetricCaller(t, viewer), projectBoard.ID, boardChart.ID)
	must(t, err)
	viewerRequest := metricsfixture.MetricBoardChartDrilldownInput{
		Keys: []*string{}, MeasureID: "count", Limit: 1, BoardRevision: viewerBoard.BoardRevision,
		ChartRevision: viewerBoard.ChartRevision, SourceRevision: viewerBoard.SourceRevision,
	}
	viewerFirst, err := repo.Metrics.DrilldownMetricBoardChart(ctx, viewFixtureMetricCaller(t, viewer), projectBoard.ID, boardChart.ID, viewerRequest)
	must(t, err)
	if len(viewerFirst.Items) != 1 || viewerFirst.NextCursor == "" {
		t.Fatalf("member could not paginate the authorized sources: %+v", viewerFirst)
	}

	snapshotInput := input
	snapshotInput.Name, snapshotInput.UpdateMode = "发布来源的快照", "snapshot"
	snapshotChart, err := repo.Views.CreatePanoramaMetricChart(ctx, viewsActorForAPITest(t, admin), view.ID, snapshotInput)
	must(t, err)
	snapshotRef := viewsmodel.MetricChartRef{Kind: "panorama_view", ViewID: view.ID, ChartID: snapshotChart.ID}
	captured, err := repo.Views.RefreshMetricChartSnapshot(ctx, viewsActorForAPITest(t, admin), viewsmodel.MetricChartSnapshotRefreshInput{
		Chart: snapshotRef, ChartRevision: snapshotChart.Revision,
	})
	must(t, err)
	beforeCapture, err := repo.Metrics.MetricChartSnapshot(ctx, viewFixtureMetricCaller(t, app), captured.ID)
	must(t, err)
	if !beforeCapture.Available || beforeCapture.Result == nil {
		t.Fatalf("app could not read the authorized public snapshot: %+v", beforeCapture)
	}

	donor, err := metricDigestProjectInOwnSpace(ctx, repo.Definition, definitionActorForAPITest(t, admin), configmodel.CreateProjectInput{Name: "后来加入的隐藏来源"})
	must(t, err)
	_, err = publishAPITestDefinition(ctx, repo.Definition, definitionActorForAPITest(t, admin), donor.ID, definition)
	must(t, err)
	_, err = repo.WorkItems.CreateWorkItem(ctx, workItemActorForAPITest(t, admin), donor.ID, workitemmodel.CreateWorkItemInput{TypeID: "bug", Title: "应用无权查看"}, "")
	must(t, err)
	nextSources := append(slices.Clone(view.Sources), viewsmodel.PanoramaViewSource{ProjectID: donor.ID, TypeID: "bug"})
	_, err = repo.Views.UpdatePanoramaView(ctx, viewsActorForAPITest(t, admin), view.ID, viewsmodel.PanoramaViewEditInput{Revision: view.Revision, Sources: &nextSources})
	must(t, err)

	liveMember, err := repo.Metrics.QueryPanoramaMetricChart(ctx, viewFixtureMetricCaller(t, admin), view.ID, chart.ID)
	must(t, err)
	if len(liveMember.Buckets) != 1 || liveMember.Buckets[0].RowCount != 4 {
		t.Fatalf("member chart did not use the visible donor: %+v", liveMember)
	}
	viewerAfter, err := repo.Metrics.QueryMetricBoardChart(ctx, viewFixtureMetricCaller(t, viewer), projectBoard.ID, boardChart.ID)
	must(t, err)
	if !reflect.DeepEqual(viewerBoard, viewerAfter) {
		t.Fatalf("hidden donor changed the member's board chart: before=%+v after=%+v", viewerBoard, viewerAfter)
	}
	viewerRequest.Cursor = viewerFirst.NextCursor
	viewerNext, err := repo.Metrics.DrilldownMetricBoardChart(ctx, viewFixtureMetricCaller(t, viewer), projectBoard.ID, boardChart.ID, viewerRequest)
	must(t, err)
	if len(viewerNext.Items) != 1 || viewerNext.Items[0].Record.ID == viewerFirst.Items[0].Record.ID {
		t.Fatalf("hidden donor invalidated the member's board cursor: %+v", viewerNext)
	}

	appResult, err := repo.Metrics.QueryPanoramaMetricChart(ctx, viewFixtureMetricCaller(t, app), view.ID, chart.ID)
	must(t, err)
	if !reflect.DeepEqual(result, appResult) {
		t.Fatalf("hidden donor changed the published chart: before=%+v after=%+v", result, appResult)
	}
	appBoard, err := repo.Metrics.QueryMetricBoardChart(ctx, viewFixtureMetricCaller(t, app), projectBoard.ID, boardChart.ID)
	must(t, err)
	if !reflect.DeepEqual(boardResult, appBoard) {
		t.Fatalf("hidden donor changed the published board chart: before=%+v after=%+v", boardResult, appBoard)
	}
	appCapture, err := repo.Metrics.MetricChartSnapshot(ctx, viewFixtureMetricCaller(t, app), captured.ID)
	must(t, err)
	if !reflect.DeepEqual(beforeCapture, appCapture) {
		t.Fatalf("hidden donor changed the public snapshot proof: before=%+v after=%+v", beforeCapture, appCapture)
	}
	appDrilldown, err := repo.Metrics.DrilldownPanoramaMetricChart(ctx, viewFixtureMetricCaller(t, app), view.ID, chart.ID, drill)
	must(t, err)
	if !reflect.DeepEqual(page, appDrilldown) {
		t.Fatalf("hidden donor invalidated published chart drilldown: before=%+v after=%+v", page, appDrilldown)
	}

	_, err = repo.Metrics.QueryPanoramaMetrics(ctx, viewFixtureMetricCaller(t, app), view.ID, input.Query)
	requireMetricSnapshotError(t, err, http.StatusForbidden, "application_operation_forbidden")
	mixed := metricsfixture.InstallationSubjectCaller(identityTestSubject(t, app), [32]byte{1})
	_, err = repo.Metrics.QueryPanoramaMetricChart(ctx, mixed, view.ID, chart.ID)
	requireMetricSnapshotError(t, err, http.StatusUnauthorized, "invalid_token")
	_, err = repo.Views.PanoramaView(ctx, viewsActorForAPITest(t, app), view.ID)
	requireMetricSnapshotError(t, err, http.StatusForbidden, "application_operation_forbidden")
	must(t, repo.OpenPlatform.RemoveApplicationProjectGrant(ctx, identityTestSubject(t, admin), admin.RequestID, credential.Installation.ID, projectB.ID))
	_, err = repo.Metrics.MetricChartSnapshot(ctx, viewFixtureMetricCaller(t, app), captured.ID)
	requireStatus(t, err, http.StatusNotFound)
	_, err = repo.Metrics.DrilldownPanoramaMetricChart(ctx, viewFixtureMetricCaller(t, app), view.ID, chart.ID, drill)
	requireMetricSnapshotError(t, err, http.StatusNotFound, "panorama_view_not_found")
	blocked, err := repo.Views.MetricBoardChart(ctx, viewsActorForAPITest(t, app), projectBoard.ID, boardChart.ID)
	must(t, err)
	if blocked.Available || blocked.Query != nil || blocked.Source != nil || blocked.Display != nil {
		t.Fatalf("revoked panorama source remained visible on its project board: %+v", blocked)
	}
}
