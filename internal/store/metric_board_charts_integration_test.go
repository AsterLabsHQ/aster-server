package store_test

import (
	"encoding/json"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"ones.local/backend/internal/store"
	"ones.local/backend/internal/testworld/definitionfixture"
	"ones.local/backend/internal/testworld/metricsfixture"
)

func TestMetricBoardChartLifecycleOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := newDefinitionTestStore(db)
	admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	project, err := createProjectInOwnSpace(repo, ctx, admin, store.CreateProjectInput{Name: "度量看板图表管理"})
	must(t, err)
	_, err = publishProjectDefinition(ctx, repo, admin, project.ID, sampleProjectDefinition())
	must(t, err)
	board, err := viewsServiceForTest(repo).CreateMetricBoard(ctx, viewsActorForTest(admin), store.MetricBoardScope{ProjectID: project.ID}, store.MetricBoardInput{Name: "交付度量"})
	must(t, err)
	input := store.MetricBoardChartInput{
		MetricChartInput: store.MetricChartInput{Name: "数量", Display: store.MetricChartDisplay{Type: "indicator"},
			Query: store.PanoramaMetricQueryInput{Measures: []store.PanoramaMetricMeasure{{ID: "count", Operation: "count"}}}},
		Source: store.MetricBoardChartSource{Kind: "project", ProjectID: project.ID},
		Layout: json.RawMessage(`{"y":1,"x":3,"size":{"width":4,"height":2}}`),
	}
	chart, err := viewsServiceForTest(repo).CreateMetricBoardChart(ctx, viewsActorForTest(admin), board.ID, input)
	must(t, err)
	owner := store.MetricChartOwner{Kind: "metric_board", ID: board.ID}
	if !chart.Available || chart.Owner != owner || chart.Source == nil || chart.Source.ProjectID != project.ID {
		t.Fatalf("incorrect board chart owner or source: %+v", chart)
	}
	input.Revision = chart.Revision
	input.Layout = json.RawMessage(`{"size":{"height":2,"width":4},"x":3,"y":1}`)
	unchanged, err := viewsServiceForTest(repo).UpdateMetricBoardChart(ctx, viewsActorForTest(admin), board.ID, chart.ID, input)
	must(t, err)
	if unchanged.Revision != chart.Revision {
		t.Fatalf("equivalent layout advanced chart revision: %+v", unchanged)
	}
	input.Layout = json.RawMessage(`{"x":4}`)
	changed, err := viewsServiceForTest(repo).UpdateMetricBoardChart(ctx, viewsActorForTest(admin), board.ID, chart.ID, input)
	must(t, err)
	input.Revision, input.Layout = changed.Revision, json.RawMessage(`{"x":4e0}`)
	unchanged, err = viewsServiceForTest(repo).UpdateMetricBoardChart(ctx, viewsActorForTest(admin), board.ID, chart.ID, input)
	must(t, err)
	if unchanged.Revision != changed.Revision {
		t.Fatalf("same JSONB value advanced the chart revision: %+v", unchanged)
	}
	result, err := queryMetricBoardChart(repo, ctx, admin, board.ID, chart.ID)
	must(t, err)
	if changed.Revision != chart.Revision+1 || result.ChartRevision != changed.Revision || result.BoardRevision != board.Revision {
		t.Fatalf("layout is not on the chart revision: %+v %+v", changed, result)
	}
	input.Revision = changed.Revision
	for _, invalid := range []string{`[3,4]`, `{"position":"\u0000"}`, `{"x":1e10000}`, `{"x":1e200000}`} {
		input.Layout = json.RawMessage(invalid)
		_, err = viewsServiceForTest(repo).UpdateMetricBoardChart(ctx, viewsActorForTest(admin), board.ID, chart.ID, input)
		requireDomainError(t, err, http.StatusBadRequest, "invalid_metric_chart_layout")
	}
	unassignedBoard, err := uuid.NewV7()
	must(t, err)
	_, err = db.ExecContext(ctx, `UPDATE metric_charts SET metric_board_id=$3
		WHERE (tenant_id,id)=($1,$2)`, admin.TenantID, chart.ID, unassignedBoard.String())
	if err == nil || !strings.Contains(err.Error(), "metric_charts_board_fk") {
		t.Fatalf("expected typed board owner FK rejection: %v", err)
	}
	must(t, viewsServiceForTest(repo).DeleteMetricBoardChart(ctx, viewsActorForTest(admin), board.ID, chart.ID, changed.Revision))
	must(t, viewsServiceForTest(repo).DeleteMetricBoard(ctx, viewsActorForTest(admin), board.ID, board.Revision))
	_, err = viewsServiceForTest(repo).MetricBoardChartRecycleBin(ctx, viewsActorForTest(admin), board.ID, store.RecordPageQuery{})
	requireDomainError(t, err, http.StatusNotFound, "metric_board_not_found")
	_, err = viewsServiceForTest(repo).RestoreMetricBoardFromRecycleBin(ctx, viewsActorForTest(admin), board.ID, board.Revision+1)
	must(t, err)
	listed, err := viewsServiceForTest(repo).MetricBoardCharts(ctx, viewsActorForTest(admin), board.ID)
	must(t, err)
	if len(listed) != 0 {
		t.Fatalf("restoring the board revived a deleted chart: %+v", listed)
	}
	page, err := viewsServiceForTest(repo).MetricBoardChartRecycleBin(ctx, viewsActorForTest(admin), board.ID, store.RecordPageQuery{})
	must(t, err)
	if len(page.Items) != 1 || page.Items[0].Owner != owner || page.Items[0].ID != chart.ID {
		t.Fatalf("board did not preserve child tombstone: %+v", page)
	}
	restored, err := viewsServiceForTest(repo).RestoreMetricBoardChartFromRecycleBin(ctx, viewsActorForTest(admin), board.ID, chart.ID, page.Items[0].Revision)
	must(t, err)
	current, err := viewsServiceForTest(repo).MetricBoardChart(ctx, viewsActorForTest(admin), board.ID, chart.ID)
	must(t, err)
	var layout map[string]int
	must(t, json.Unmarshal(current.Layout, &layout))
	if current.Revision != restored.Revision || len(layout) != 1 || layout["x"] != 4 {
		t.Fatalf("restored chart lost placement: %+v", current)
	}
	audit, err := definitionServiceForTest(repo).ProjectConfigurationAudit(ctx, definitionActorForTest(admin), project.ID, definitionfixture.ProjectConfigurationAuditQuery{EventType: "project.metric_chart_restored"})
	must(t, err)
	if len(audit.Items) != 1 || audit.Items[0].Resource.ID != chart.ID {
		t.Fatalf("chart restoration is missing from project configuration audit: %+v", audit)
	}
	detail, err := definitionServiceForTest(repo).ProjectConfigurationAuditEvent(ctx, definitionActorForTest(admin), project.ID, audit.Items[0].ID)
	must(t, err)
	if detail.Details["ownerKind"] != "metric_board" || detail.Details["ownerId"] != board.ID {
		t.Fatalf("chart restoration lost its board audit scope: %+v", detail)
	}
}

func TestSavedPanoramaChartApplicationReadsRequireEverySourceGrantOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := newDefinitionTestStore(db)
	admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	projectA, err := createProjectInOwnSpace(repo, ctx, admin, store.CreateProjectInput{Name: "全景来源甲"})
	must(t, err)
	projectB, err := createProjectInOwnSpace(repo, ctx, admin, store.CreateProjectInput{Name: "全景来源乙"})
	must(t, err)
	definition := sampleProjectDefinition()
	definition.Types = append(definition.Types, store.ProjectWorkItemType{ID: "sealed", Key: "sealed", Name: "受限项", Visibility: "participants"})
	for _, project := range []store.Project{projectA, projectB} {
		_, err := publishProjectDefinition(ctx, repo, admin, project.ID, definition)
		must(t, err)
		_, err = createRecordForTest(repo, ctx, admin, project.ID, store.CreateRecordInput{TypeID: "bug", Title: "公共项"}, "")
		must(t, err)
	}
	_, err = createRecordForTest(repo, ctx, admin, projectA.ID, store.CreateRecordInput{TypeID: "sealed", Title: "受限项"}, "")
	must(t, err)
	view, err := viewsServiceForTest(repo).CreatePanoramaView(ctx, viewsActorForTest(admin), store.PanoramaViewInput{Name: "全景公共汇总", SpaceID: projectA.SpaceID, Visibility: "shared",
		Sources: []store.PanoramaViewSource{{ProjectID: projectA.ID, TypeID: "bug"}, {ProjectID: projectA.ID, TypeID: "sealed"}, {ProjectID: projectB.ID, TypeID: "bug"}},
	})
	must(t, err)
	input := store.MetricChartInput{Name: "可见数量", Display: store.MetricChartDisplay{Type: "indicator"},
		Query: store.PanoramaMetricQueryInput{Measures: []store.PanoramaMetricMeasure{{ID: "count", Operation: "count"}}}}
	chart, err := viewsServiceForTest(repo).CreatePanoramaMetricChart(ctx, viewsActorForTest(admin), view.ID, input)
	must(t, err)
	scopes := []string{store.ApplicationScopeWorkItemsRead}
	credential := installLinkTestApplication(t, repo, admin, projectA, "全景只读应用", "viewer", scopes)
	app := issueEventTestPrincipal(t, repo, credential, scopes)
	_, err = viewsServiceForTest(repo).PanoramaMetricCharts(ctx, viewsActorForTest(app), view.ID)
	requireDomainError(t, err, http.StatusNotFound, "panorama_view_not_found")
	_, err = openPlatformTestService(repo).SetApplicationProjectGrant(ctx, openPlatformSubject(admin), admin.RequestID, credential.Installation.ID, projectB.ID, "viewer")
	must(t, err)
	listed, err := viewsServiceForTest(repo).PanoramaMetricCharts(ctx, viewsActorForTest(app), view.ID)
	must(t, err)
	if len(listed) != 1 || !listed[0].Available || listed[0].Query != nil || listed[0].Display == nil {
		t.Fatalf("unexpected application panorama chart metadata: %+v", listed)
	}
	projectBoard, err := viewsServiceForTest(repo).CreateMetricBoard(ctx, viewsActorForTest(admin), store.MetricBoardScope{ProjectID: projectA.ID}, store.MetricBoardInput{Name: "项目看板"})
	must(t, err)
	spaceBoard, err := viewsServiceForTest(repo).CreateMetricBoard(ctx, viewsActorForTest(admin), store.MetricBoardScope{SpaceID: projectA.SpaceID}, store.MetricBoardInput{Name: "空间看板"})
	must(t, err)
	boardInput := store.MetricBoardChartInput{MetricChartInput: input, Source: store.MetricBoardChartSource{Kind: "panorama_view", ViewID: view.ID}}
	boardChart, err := viewsServiceForTest(repo).CreateMetricBoardChart(ctx, viewsActorForTest(admin), projectBoard.ID, boardInput)
	must(t, err)
	_, err = viewsServiceForTest(repo).CreateMetricBoardChart(ctx, viewsActorForTest(admin), spaceBoard.ID, boardInput)
	requireDomainError(t, err, http.StatusConflict, "metric_chart_unavailable")
	boardResult, err := queryMetricBoardChart(repo, ctx, app, projectBoard.ID, boardChart.ID)
	must(t, err)
	if !boardResult.PermissionFiltered || len(boardResult.Buckets) != 1 || boardResult.Buckets[0].RowCount != 2 {
		t.Fatalf("project board did not respect panorama source authorization: %+v", boardResult)
	}
	result, err := queryPanoramaMetricChart(repo, ctx, app, view.ID, chart.ID)
	must(t, err)
	if !result.PermissionFiltered || len(result.Buckets) != 1 || result.Buckets[0].RowCount != 2 {
		t.Fatalf("application aggregates escaped public row scope: %+v", result)
	}
	memberResult, err := queryPanoramaMetricChart(repo, ctx, admin, view.ID, chart.ID)
	must(t, err)
	if memberResult.PermissionFiltered || len(memberResult.Buckets) != 1 || memberResult.Buckets[0].RowCount != 3 {
		t.Fatalf("member lost valid panorama data: %+v", memberResult)
	}
	drill := metricsfixture.PanoramaMetricDrilldownInput{Keys: []*string{}, MeasureID: "count", ViewRevision: result.ViewRevision, ChartRevision: result.ChartRevision}
	page, err := drilldownPanoramaMetricChart(repo, ctx, app, view.ID, chart.ID, drill)
	must(t, err)
	if len(page.Items) != 2 || !page.PermissionFiltered {
		t.Fatalf("application drilldown did not match the aggregate: %+v", page)
	}
	for _, item := range page.Items {
		if item.Project != nil || item.SpaceName != "" || (item.ProjectID != projectA.ID && item.ProjectID != projectB.ID) || item.Record.TypeID != "bug" {
			t.Fatalf("unexpected application drilldown item: %+v", item)
		}
	}
	viewer := store.Principal{TenantID: admin.TenantID, MemberID: "lin"}
	_, err = definitionServiceForTest(repo).SetSpaceMember(ctx, definitionActorForTest(admin), projectA.SpaceID, viewer.MemberID, "member")
	must(t, err)
	for _, project := range []store.Project{projectA, projectB} {
		_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), project.ID, viewer.MemberID, "viewer")
		must(t, err)
	}
	viewerBoard, err := queryMetricBoardChart(repo, ctx, viewer, projectBoard.ID, boardChart.ID)
	must(t, err)
	viewerRequest := metricsfixture.MetricBoardChartDrilldownInput{
		Keys: []*string{}, MeasureID: "count", Limit: 1, BoardRevision: viewerBoard.BoardRevision,
		ChartRevision: viewerBoard.ChartRevision, SourceRevision: viewerBoard.SourceRevision,
	}
	viewerFirst, err := drilldownMetricBoardChart(repo, ctx, viewer, projectBoard.ID, boardChart.ID, viewerRequest)
	must(t, err)
	if len(viewerFirst.Items) != 1 || viewerFirst.NextCursor == "" {
		t.Fatalf("member could not paginate the authorized sources: %+v", viewerFirst)
	}

	snapshotInput := input
	snapshotInput.Name, snapshotInput.UpdateMode = "发布来源的快照", "snapshot"
	snapshotChart, err := viewsServiceForTest(repo).CreatePanoramaMetricChart(ctx, viewsActorForTest(admin), view.ID, snapshotInput)
	must(t, err)
	snapshotRef := store.MetricChartRef{Kind: "panorama_view", ViewID: view.ID, ChartID: snapshotChart.ID}
	captured, err := viewsServiceForTest(repo).RefreshMetricChartSnapshot(ctx, viewsActorForTest(admin), store.MetricChartSnapshotRefreshInput{
		Chart: snapshotRef, ChartRevision: snapshotChart.Revision,
	})
	must(t, err)
	beforeCapture, err := metricChartSnapshot(repo, ctx, app, captured.ID)
	must(t, err)
	if !beforeCapture.Available || beforeCapture.Result == nil {
		t.Fatalf("app could not read the authorized public snapshot: %+v", beforeCapture)
	}

	donor, err := createProjectInOwnSpace(repo, ctx, admin, store.CreateProjectInput{Name: "后来加入的隐藏来源"})
	must(t, err)
	_, err = publishProjectDefinition(ctx, repo, admin, donor.ID, definition)
	must(t, err)
	_, err = createRecordForTest(repo, ctx, admin, donor.ID, store.CreateRecordInput{TypeID: "bug", Title: "应用无权查看"}, "")
	must(t, err)
	nextSources := append(slices.Clone(view.Sources), store.PanoramaViewSource{ProjectID: donor.ID, TypeID: "bug"})
	_, err = viewsServiceForTest(repo).UpdatePanoramaView(ctx, viewsActorForTest(admin), view.ID, store.PanoramaViewEditInput{Revision: view.Revision, Sources: &nextSources})
	must(t, err)

	liveMember, err := queryPanoramaMetricChart(repo, ctx, admin, view.ID, chart.ID)
	must(t, err)
	if len(liveMember.Buckets) != 1 || liveMember.Buckets[0].RowCount != 4 {
		t.Fatalf("member chart did not use the visible donor: %+v", liveMember)
	}
	viewerAfter, err := queryMetricBoardChart(repo, ctx, viewer, projectBoard.ID, boardChart.ID)
	must(t, err)
	if !reflect.DeepEqual(viewerBoard, viewerAfter) {
		t.Fatalf("hidden donor changed the member's board chart: before=%+v after=%+v", viewerBoard, viewerAfter)
	}
	viewerRequest.Cursor = viewerFirst.NextCursor
	viewerNext, err := drilldownMetricBoardChart(repo, ctx, viewer, projectBoard.ID, boardChart.ID, viewerRequest)
	must(t, err)
	if len(viewerNext.Items) != 1 || viewerNext.Items[0].Record.ID == viewerFirst.Items[0].Record.ID {
		t.Fatalf("hidden donor invalidated the member's board cursor: %+v", viewerNext)
	}

	appResult, err := queryPanoramaMetricChart(repo, ctx, app, view.ID, chart.ID)
	must(t, err)
	if !reflect.DeepEqual(result, appResult) {
		t.Fatalf("hidden donor changed the published chart: before=%+v after=%+v", result, appResult)
	}
	appBoard, err := queryMetricBoardChart(repo, ctx, app, projectBoard.ID, boardChart.ID)
	must(t, err)
	if !reflect.DeepEqual(boardResult, appBoard) {
		t.Fatalf("hidden donor changed the published board chart: before=%+v after=%+v", boardResult, appBoard)
	}
	appCapture, err := metricChartSnapshot(repo, ctx, app, captured.ID)
	must(t, err)
	if !reflect.DeepEqual(beforeCapture, appCapture) {
		t.Fatalf("hidden donor changed the public snapshot proof: before=%+v after=%+v", beforeCapture, appCapture)
	}
	appDrilldown, err := drilldownPanoramaMetricChart(repo, ctx, app, view.ID, chart.ID, drill)
	must(t, err)
	if !reflect.DeepEqual(page, appDrilldown) {
		t.Fatalf("hidden donor invalidated published chart drilldown: before=%+v after=%+v", page, appDrilldown)
	}

	_, err = queryPanoramaMetrics(repo, ctx, app, view.ID, input.Query)
	requireDomainError(t, err, http.StatusForbidden, "application_operation_forbidden")
	mixed := app
	mixed.MemberID = admin.MemberID
	_, err = queryPanoramaMetricChart(repo, ctx, mixed, view.ID, chart.ID)
	requireDomainError(t, err, http.StatusUnauthorized, "invalid_token")
	_, err = viewsServiceForTest(repo).PanoramaView(ctx, viewsActorForTest(app), view.ID)
	requireDomainError(t, err, http.StatusForbidden, "application_operation_forbidden")
	must(t, openPlatformTestService(repo).RemoveApplicationProjectGrant(ctx, openPlatformSubject(admin), admin.RequestID, credential.Installation.ID, projectB.ID))
	_, err = metricChartSnapshot(repo, ctx, app, captured.ID)
	requireStatus(t, err, http.StatusNotFound)
	_, err = drilldownPanoramaMetricChart(repo, ctx, app, view.ID, chart.ID, drill)
	requireDomainError(t, err, http.StatusNotFound, "panorama_view_not_found")
	blocked, err := viewsServiceForTest(repo).MetricBoardChart(ctx, viewsActorForTest(app), projectBoard.ID, boardChart.ID)
	must(t, err)
	if blocked.Available || blocked.Query != nil || blocked.Source != nil || blocked.Display != nil {
		t.Fatalf("revoked panorama source remained visible on its project board: %+v", blocked)
	}
}
