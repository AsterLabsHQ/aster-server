package store_test

import (
	"encoding/json"
	"net/http"
	"testing"

	"ones.local/backend/internal/store"
	"ones.local/backend/internal/testworld/metricsfixture"
)

func TestSavedMetricSnapshotReadModesOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := newDefinitionTestStore(db)
	admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	reader := store.Principal{TenantID: admin.TenantID, MemberID: "lin"}
	project, err := createProjectInOwnSpace(repo, ctx, admin, store.CreateProjectInput{Name: "图表快照验收"})
	must(t, err)
	group, err := identityServiceForTest(repo).CreateTenantPermissionGroup(ctx, identitySubjectForTest(admin), admin.RequestID, store.CreateTenantPermissionGroupInput{Name: "快照受限字段组", MemberIDs: []string{admin.MemberID}})
	must(t, err)
	_, err = publishProjectDefinition(ctx, repo, admin, project.ID, store.ProjectDefinition{
		Types: []store.ProjectWorkItemType{{ID: "work", Key: "work", Name: "事项",
			FieldBindings: []store.ProjectFieldBinding{{FieldID: "sealed"}, {FieldID: "amount", ReadGroupIDs: []string{group.ID}}},
			VisibilityRules: []store.WorkItemVisibilityRule{{ID: "participation", Name: "参与者可见", Match: "all", Participants: true,
				Conditions: []store.WorkItemVisibilityCondition{{FieldID: "sealed", Operator: "equals", Value: json.RawMessage("true")}}}},
		}},
		Fields: []store.ProjectField{{ID: "sealed", Key: "sealed", Name: "保密", Kind: "boolean"},
			{ID: "amount", Key: "amount", Name: "内部金额", Kind: "number"}},
	})
	must(t, err)
	_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), project.ID, reader.MemberID, "viewer")
	must(t, err)
	create := func(title, sealed string) store.Record {
		t.Helper()
		item, err := createRecordForTest(repo, ctx, admin, project.ID, store.CreateRecordInput{TypeID: "work", Title: title,
			Values: map[string]json.RawMessage{"sealed": json.RawMessage(sealed), "amount": json.RawMessage("7")}}, "")
		must(t, err)
		return item
	}
	first := create("已纳入的公开项", "false")
	create("只对参与人可见", "true")
	projectView, err := viewsServiceForTest(repo).CreateView(ctx, viewsActorForTest(admin), project.ID, store.ViewInput{
		Name: "项目统计", TypeID: "work", Visibility: "shared", Mode: "metrics",
	})
	must(t, err)
	panorama, err := viewsServiceForTest(repo).CreatePanoramaView(ctx, viewsActorForTest(admin), store.PanoramaViewInput{
		Name: "全景统计", SpaceID: project.SpaceID, Visibility: "shared",
		Sources: []store.PanoramaViewSource{{ProjectID: project.ID, TypeID: "work"}},
	})
	must(t, err)
	board, err := viewsServiceForTest(repo).CreateMetricBoard(ctx, viewsActorForTest(admin), store.MetricBoardScope{ProjectID: project.ID}, store.MetricBoardInput{Name: "看板统计"})
	must(t, err)
	input := store.MetricChartInput{Name: "事项数", UpdateMode: "snapshot", Display: store.MetricChartDisplay{Type: "indicator"},
		Query: store.PanoramaMetricQueryInput{Measures: []store.PanoramaMetricMeasure{{ID: "count", Operation: "count"}}}}
	projectChart, err := viewsServiceForTest(repo).CreateProjectViewMetricChart(ctx, viewsActorForTest(admin), project.ID, projectView.ID, input)
	must(t, err)
	panoramaChart, err := viewsServiceForTest(repo).CreatePanoramaMetricChart(ctx, viewsActorForTest(admin), panorama.ID, input)
	must(t, err)
	boardInput := store.MetricBoardChartInput{MetricChartInput: input,
		Source: store.MetricBoardChartSource{Kind: "project_view", ProjectID: project.ID, ViewID: projectView.ID}}
	boardChart, err := viewsServiceForTest(repo).CreateMetricBoardChart(ctx, viewsActorForTest(admin), board.ID, boardInput)
	must(t, err)
	projectRef := store.MetricChartRef{Kind: "project_view", ChartID: projectChart.ID, ProjectID: project.ID, ViewID: projectView.ID}
	panoramaRef := store.MetricChartRef{Kind: "panorama_view", ChartID: panoramaChart.ID, ViewID: panorama.ID}
	boardRef := store.MetricChartRef{Kind: "metric_board", ChartID: boardChart.ID, BoardID: board.ID}
	refresh := func(ref store.MetricChartRef, revision int64) store.MetricChartSnapshot {
		t.Helper()
		item, err := viewsServiceForTest(repo).RefreshMetricChartSnapshot(ctx, viewsActorForTest(admin), store.MetricChartSnapshotRefreshInput{Chart: ref, ChartRevision: revision})
		must(t, err)
		if !item.Available || item.Result == nil || item.Chart != ref || item.CapturedAt.IsZero() || item.ChartRevision != revision {
			t.Fatalf("invalid snapshot: %+v", item)
		}
		return item
	}
	expectCount := func(raw any, count int64) {
		t.Helper()
		buckets := convertMetricsValue[[]metricsfixture.PanoramaMetricBucket](raw)
		if len(buckets) != 1 || buckets[0].RowCount != count {
			t.Fatalf("metric count should be %d: %+v", count, buckets)
		}
	}
	scopes := []string{store.ApplicationScopeWorkItemsRead}
	credential := installLinkTestApplication(t, repo, admin, project, "快照只读应用", "viewer", scopes)
	app := issueEventTestPrincipal(t, repo, credential, scopes)
	refreshInput := store.MetricChartSnapshotRefreshInput{Chart: projectRef, ChartRevision: projectChart.Revision}
	_, err = viewsServiceForTest(repo).RefreshMetricChartSnapshot(ctx, viewsActorForTest(app), refreshInput)
	requireDomainError(t, err, http.StatusForbidden, "application_operation_forbidden")
	_, err = viewsServiceForTest(repo).RefreshMetricChartSnapshot(ctx, viewsActorForTest(reader), refreshInput)
	requireDomainError(t, err, http.StatusForbidden, "project_admin_required")
	_, err = queryProjectViewMetricChart(repo, ctx, reader, project.ID, projectView.ID, projectChart.ID)
	requireDomainError(t, err, http.StatusConflict, "metric_chart_snapshot_missing")
	projectSnapshot := refresh(projectRef, projectChart.Revision)
	panoramaSnapshot := refresh(panoramaRef, panoramaChart.Revision)
	boardSnapshot := refresh(boardRef, boardChart.Revision)
	create("快照之后新增的公开项", "false")
	for _, ref := range []store.MetricChartRef{projectRef, panoramaRef, boardRef} {
		export, err := exportMetricChartCSV(repo, ctx, app, ref)
		must(t, err)
		if export.Count != 1 || string(export.CSV) != "row_count,metric:count\n1,1\n" {
			t.Fatalf("%s export did not use the authorized frozen result: %q", ref.Kind, export.CSV)
		}
	}
	for _, candidate := range []store.Principal{admin, reader, app} {
		result, err := queryProjectViewMetricChart(repo, ctx, candidate, project.ID, projectView.ID, projectChart.ID)
		must(t, err)
		expectCount(result.Buckets, 1)
		if result.Snapshot == nil || result.Snapshot.ID != projectSnapshot.ID || !result.PermissionFiltered {
			t.Fatalf("project chart lost snapshot metadata: %+v", result)
		}
		snapshot, err := metricChartSnapshot(repo, ctx, candidate, projectSnapshot.ID)
		must(t, err)
		if !snapshot.Available || snapshot.Result == nil {
			t.Fatalf("current reader could not open snapshot: %+v", snapshot)
		}
		expectCount(snapshot.Result.Buckets, 1)
		_, err = drilldownProjectViewMetricChart(repo, ctx, candidate, project.ID, projectView.ID, projectChart.ID,
			metricsfixture.ProjectViewMetricDrilldownInput{ViewRevision: result.ViewRevision, ChartRevision: result.ChartRevision, Keys: []*string{}, MeasureID: "count"})
		requireDomainError(t, err, http.StatusConflict, "metric_chart_snapshot_drilldown_unsupported")
	}
	panoramaResult, err := queryPanoramaMetricChart(repo, ctx, app, panorama.ID, panoramaChart.ID)
	must(t, err)
	expectCount(panoramaResult.Buckets, 1)
	if panoramaResult.Snapshot == nil || panoramaResult.Snapshot.ID != panoramaSnapshot.ID {
		t.Fatalf("panorama chart lost snapshot metadata: %+v", panoramaResult)
	}
	_, err = drilldownPanoramaMetricChart(repo, ctx, app, panorama.ID, panoramaChart.ID,
		metricsfixture.PanoramaMetricDrilldownInput{ViewRevision: panoramaResult.ViewRevision, ChartRevision: panoramaResult.ChartRevision, Keys: []*string{}, MeasureID: "count"})
	requireDomainError(t, err, http.StatusConflict, "metric_chart_snapshot_drilldown_unsupported")
	fixedRecords := []store.PanoramaViewRecordRef{{ProjectID: project.ID, RecordID: first.ID}}
	fixedView, err := viewsServiceForTest(repo).CreatePanoramaView(ctx, viewsActorForTest(admin), store.PanoramaViewInput{
		Name: "固定成员快照", SpaceID: project.SpaceID, Visibility: "shared", Scope: "fixed",
		Sources: []store.PanoramaViewSource{{ProjectID: project.ID, TypeID: "work"}}, Records: &fixedRecords,
	})
	must(t, err)
	fixedChart, err := viewsServiceForTest(repo).CreatePanoramaMetricChart(ctx, viewsActorForTest(admin), fixedView.ID, input)
	must(t, err)
	fixedRef := store.MetricChartRef{Kind: "panorama_view", ChartID: fixedChart.ID, ViewID: fixedView.ID}
	fixedSnapshot := refresh(fixedRef, fixedChart.Revision)
	fixedCapture, err := metricChartSnapshot(repo, ctx, app, fixedSnapshot.ID)
	must(t, err)
	if !fixedCapture.Available || fixedCapture.Result == nil {
		t.Fatalf("ordinary fixed member did not authorize snapshot proof: %+v", fixedCapture)
	}
	_, err = viewsServiceForTest(repo).UpdatePanoramaViewMembership(ctx, viewsActorForTest(admin), fixedView.ID, store.PanoramaViewMembershipInput{
		Revision: fixedView.Revision, RemoveRecords: fixedRecords,
	})
	must(t, err)
	fixedCapture, err = metricChartSnapshot(repo, ctx, app, fixedSnapshot.ID)
	must(t, err)
	if fixedCapture.Available || fixedCapture.Result != nil {
		t.Fatalf("removed fixed member still authorized snapshot proof: %+v", fixedCapture)
	}
	_, err = queryPanoramaMetricChart(repo, ctx, app, fixedView.ID, fixedChart.ID)
	requireDomainError(t, err, http.StatusConflict, "metric_chart_snapshot_unavailable")

	boardResult, err := queryMetricBoardChart(repo, ctx, app, board.ID, boardChart.ID)
	must(t, err)
	expectCount(boardResult.Buckets, 1)
	if boardResult.Snapshot == nil || boardResult.Snapshot.ID != boardSnapshot.ID {
		t.Fatalf("board chart lost snapshot metadata: %+v", boardResult)
	}
	_, err = drilldownMetricBoardChart(repo, ctx, app, board.ID, boardChart.ID,
		metricsfixture.MetricBoardChartDrilldownInput{BoardRevision: boardResult.BoardRevision, ChartRevision: boardResult.ChartRevision,
			SourceRevision: boardResult.SourceRevision, Keys: []*string{}, MeasureID: "count"})
	requireDomainError(t, err, http.StatusConflict, "metric_chart_snapshot_drilldown_unsupported")

	boardInput.Source = store.MetricBoardChartSource{Kind: "project", ProjectID: project.ID}
	boardInput.Revision = boardChart.Revision
	_, err = viewsServiceForTest(repo).UpdateMetricBoardChart(ctx, viewsActorForTest(admin), board.ID, boardChart.ID, boardInput)
	must(t, err)
	boardHistory, err := metricChartSnapshotHistory(repo, ctx, app, boardRef)
	must(t, err)
	if len(boardHistory) != 1 || boardHistory[0].Available || boardHistory[0].Result != nil {
		t.Fatalf("changed source exposed prior board result: %+v", boardHistory)
	}
	_, err = queryMetricBoardChart(repo, ctx, app, board.ID, boardChart.ID)
	requireDomainError(t, err, http.StatusConflict, "metric_chart_snapshot_missing")

	_, err = updateRecordForTest(repo, ctx, admin, project.ID, first.ID, store.UpdateRecordInput{
		Revision: first.Revision, Values: map[string]json.RawMessage{"sealed": json.RawMessage("true")},
	})
	must(t, err)
	_, err = queryProjectViewMetricChart(repo, ctx, admin, project.ID, projectView.ID, projectChart.ID)
	requireDomainError(t, err, http.StatusConflict, "metric_chart_snapshot_unavailable")
	_, err = exportMetricChartCSV(repo, ctx, admin, projectRef)
	requireDomainError(t, err, http.StatusConflict, "metric_chart_snapshot_unavailable")
	revoked, err := metricChartSnapshot(repo, ctx, reader, projectSnapshot.ID)
	must(t, err)
	if revoked.Available || revoked.Result != nil {
		t.Fatalf("permission change exposed historical values: %+v", revoked)
	}
	replacement := refresh(projectRef, projectChart.Revision)
	expectCount(replacement.Result.Buckets, 1)
	history, err := metricChartSnapshotHistory(repo, ctx, app, projectRef)
	must(t, err)
	if len(history) != 2 || history[0].ID != replacement.ID || !history[0].Available || history[0].Result != nil ||
		history[1].ID != projectSnapshot.ID || history[1].Available || history[1].Result != nil {
		t.Fatalf("history exposed data or omitted a refresh: %+v", history)
	}
	secretInput := input
	secretInput.Display = store.MetricChartDisplay{Type: "table"}
	secretInput.Query.Measures = []store.PanoramaMetricMeasure{{ID: "total", Operation: "sum", ColumnID: "amount"}}
	secretChart, err := viewsServiceForTest(repo).CreateProjectViewMetricChart(ctx, viewsActorForTest(admin), project.ID, projectView.ID, secretInput)
	must(t, err)
	secretRef := projectRef
	secretRef.ChartID = secretChart.ID
	_, err = viewsServiceForTest(repo).RefreshMetricChartSnapshot(ctx, viewsActorForTest(admin), store.MetricChartSnapshotRefreshInput{Chart: secretRef, ChartRevision: secretChart.Revision})
	requireDomainError(t, err, http.StatusBadRequest, "metric_snapshot_requires_public_query")
	_, err = exportMetricChartCSV(repo, ctx, reader, secretRef)
	requireDomainError(t, err, http.StatusConflict, "metric_chart_unavailable")

	input.UpdateMode, input.Revision = "live", projectChart.Revision
	liveChart, err := viewsServiceForTest(repo).UpdateProjectViewMetricChart(ctx, viewsActorForTest(admin), project.ID, projectView.ID, projectChart.ID, input)
	must(t, err)
	live, err := queryProjectViewMetricChart(repo, ctx, admin, project.ID, projectView.ID, projectChart.ID)
	must(t, err)
	expectCount(live.Buckets, 3)
	if live.Snapshot != nil || liveChart.UpdateMode != "live" {
		t.Fatalf("switching to live retained snapshot mode: %+v", live)
	}
	adminExport, err := exportMetricChartCSV(repo, ctx, admin, projectRef)
	must(t, err)
	readerExport, err := exportMetricChartCSV(repo, ctx, reader, projectRef)
	must(t, err)
	if string(adminExport.CSV) != "row_count,metric:count\n3,3\n" || string(readerExport.CSV) != "row_count,metric:count\n1,1\n" {
		t.Fatalf("live export did not apply the reader's ACL: admin=%q reader=%q", adminExport.CSV, readerExport.CSV)
	}
	must(t, openPlatformTestService(repo).RemoveApplicationProjectGrant(ctx, openPlatformSubject(admin), admin.RequestID, credential.Installation.ID, project.ID))
	_, err = exportMetricChartCSV(repo, ctx, app, projectRef)
	requireDomainError(t, err, http.StatusNotFound, "project_not_found")
	_, err = metricChartSnapshot(repo, ctx, app, replacement.ID)
	requireDomainError(t, err, http.StatusNotFound, "metric_chart_snapshot_not_found")
	page, err := drilldownProjectViewMetricChart(repo, ctx, admin, project.ID, projectView.ID, projectChart.ID,
		metricsfixture.ProjectViewMetricDrilldownInput{ViewRevision: live.ViewRevision, ChartRevision: live.ChartRevision, Keys: []*string{}, MeasureID: "count"})
	must(t, err)
	if len(page.Items) != 3 {
		t.Fatalf("switching to live did not restore drilldown: %+v", page)
	}
	retained, err := metricChartSnapshot(repo, ctx, reader, replacement.ID)
	must(t, err)
	if !retained.Available || retained.Result == nil {
		t.Fatalf("switching to live removed prior capture: %+v", retained)
	}
	input.Revision, input.UpdateMode, input.Display = 0, "snapshot", store.MetricChartDisplay{Type: "bar"}
	input.Query.Dimensions = []store.PanoramaMetricDimension{{Kind: "project"}, {Kind: "column", ColumnID: "sealed"}}
	grouped, err := viewsServiceForTest(repo).CreateProjectViewMetricChart(ctx, viewsActorForTest(admin), project.ID, projectView.ID, input)
	must(t, err)
	groupedRef := projectRef
	groupedRef.ChartID = grouped.ID
	groupedSnapshot := refresh(groupedRef, grouped.Revision)
	_, err = db.ExecContext(ctx, `UPDATE metric_charts SET display='{"type":"bar","dimensions":[0]}' WHERE (tenant_id,id)=($1,$2)`,
		admin.TenantID, grouped.ID)
	must(t, err)
	_, err = queryProjectViewMetricChart(repo, ctx, admin, project.ID, projectView.ID, grouped.ID)
	requireDomainError(t, err, http.StatusConflict, "metric_chart_unavailable")
	invalidDisplay, err := metricChartSnapshot(repo, ctx, admin, groupedSnapshot.ID)
	must(t, err)
	if invalidDisplay.Available || invalidDisplay.Result != nil {
		t.Fatalf("invalid display exposed a stored aggregate: %+v", invalidDisplay)
	}
}
