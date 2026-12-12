package api_test

import (
	"encoding/json"
	"net/http"
	"ones.local/backend/internal/contracts/viewscontract"
	"ones.local/backend/internal/contracts/workitemcontract"
	"ones.local/backend/internal/domain/identity"
	"ones.local/backend/internal/domain/openplatform"
	"ones.local/backend/internal/kernel/configmodel"
	"ones.local/backend/internal/platform/schema"
	"ones.local/backend/internal/tools/testworld"
	"ones.local/backend/internal/tools/testworld/projectfixture"
	"testing"

	"ones.local/backend/internal/tools/testworld/metricsfixture"
)

func TestSavedMetricSnapshotReadModesOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openViewIntegrationDB(t, ctx)
	repo := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	reader := testworld.Actor{TenantID: admin.TenantID, MemberID: "lin"}
	project, err := metricDigestProjectInOwnSpace(ctx, repo.Definition, definitionActorForAPITest(t, admin), configmodel.CreateProjectInput{Name: "图表快照验收"})
	must(t, err)
	group, err := repo.Identity.CreateTenantPermissionGroup(ctx, identityTestSubject(t, admin), admin.RequestID, identity.CreateTenantPermissionGroupInput{Name: "快照受限字段组", MemberIDs: []string{admin.MemberID}})
	must(t, err)
	_, err = publishAPITestDefinition(ctx, repo.Definition, definitionActorForAPITest(t, admin), project.ID, configmodel.ProjectDefinition{
		Types: []configmodel.ProjectWorkItemType{{ID: "work", Key: "work", Name: "事项",
			FieldBindings: []configmodel.ProjectFieldBinding{{FieldID: "sealed"}, {FieldID: "amount", ReadGroupIDs: []string{group.ID}}},
			VisibilityRules: []configmodel.WorkItemVisibilityRule{{ID: "participation", Name: "参与者可见", Match: "all", Participants: true,
				Conditions: []configmodel.WorkItemVisibilityCondition{{FieldID: "sealed", Operator: "equals", Value: json.RawMessage("true")}}}},
		}},
		Fields: []configmodel.ProjectField{{ID: "sealed", Key: "sealed", Name: "保密", Kind: "boolean"},
			{ID: "amount", Key: "amount", Name: "内部金额", Kind: "number"}},
	})
	must(t, err)
	_, err = repo.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, admin), project.ID, reader.MemberID, "viewer")
	must(t, err)
	create := func(title, sealed string) workitemcontract.Record {
		t.Helper()
		item, err := repo.WorkItems.CreateRecord(ctx, workItemActorForAPITest(t, admin), project.ID, workitemcontract.CreateWorkItemInput{TypeID: "work", Title: title,
			Values: map[string]json.RawMessage{"sealed": json.RawMessage(sealed), "amount": json.RawMessage("7")}}, "")
		must(t, err)
		return item
	}
	first := create("已纳入的公开项", "false")
	create("只对参与人可见", "true")
	projectView, err := repo.Views.CreateView(ctx, viewsActorForAPITest(t, admin), project.ID, viewscontract.ViewInput{
		Name: "项目统计", TypeID: "work", Visibility: "shared", Mode: "metrics",
	})
	must(t, err)
	panorama, err := repo.Views.CreatePanoramaView(ctx, viewsActorForAPITest(t, admin), viewscontract.PanoramaViewInput{
		Name: "全景统计", SpaceID: project.SpaceID, Visibility: "shared",
		Sources: []viewscontract.PanoramaViewSource{{ProjectID: project.ID, TypeID: "work"}},
	})
	must(t, err)
	board, err := repo.Views.CreateMetricBoard(ctx, viewsActorForAPITest(t, admin), viewscontract.MetricBoardScope{ProjectID: project.ID}, viewscontract.MetricBoardInput{Name: "看板统计"})
	must(t, err)
	input := viewscontract.MetricChartInput{Name: "事项数", UpdateMode: "snapshot", Display: viewscontract.MetricChartDisplay{Type: "indicator"},
		Query: viewscontract.PanoramaMetricQueryInput{Measures: []viewscontract.PanoramaMetricMeasure{{ID: "count", Operation: "count"}}}}
	projectChart, err := repo.Views.CreateProjectViewMetricChart(ctx, viewsActorForAPITest(t, admin), project.ID, projectView.ID, input)
	must(t, err)
	panoramaChart, err := repo.Views.CreatePanoramaMetricChart(ctx, viewsActorForAPITest(t, admin), panorama.ID, input)
	must(t, err)
	boardInput := viewscontract.MetricBoardChartInput{MetricChartInput: input,
		Source: viewscontract.MetricBoardChartSource{Kind: "project_view", ProjectID: project.ID, ViewID: projectView.ID}}
	boardChart, err := repo.Views.CreateMetricBoardChart(ctx, viewsActorForAPITest(t, admin), board.ID, boardInput)
	must(t, err)
	projectRef := viewscontract.MetricChartRef{Kind: "project_view", ChartID: projectChart.ID, ProjectID: project.ID, ViewID: projectView.ID}
	panoramaRef := viewscontract.MetricChartRef{Kind: "panorama_view", ChartID: panoramaChart.ID, ViewID: panorama.ID}
	boardRef := viewscontract.MetricChartRef{Kind: "metric_board", ChartID: boardChart.ID, BoardID: board.ID}
	refresh := func(ref viewscontract.MetricChartRef, revision int64) viewscontract.MetricChartSnapshot {
		t.Helper()
		item, err := repo.Views.RefreshMetricChartSnapshot(ctx, viewsActorForAPITest(t, admin), viewscontract.MetricChartSnapshotRefreshInput{Chart: ref, ChartRevision: revision})
		must(t, err)
		if !item.Available || item.Result == nil || item.Chart != ref || item.CapturedAt.IsZero() || item.ChartRevision != revision {
			t.Fatalf("invalid snapshot: %+v", item)
		}
		return item
	}
	expectCount := func(raw any, count int64) {
		t.Helper()
		buckets, ok := raw.([]metricsfixture.PanoramaMetricBucket)
		if !ok {
			t.Fatalf("expected metric buckets, got %T", raw)
		}
		if len(buckets) != 1 || buckets[0].RowCount != count {
			t.Fatalf("metric count should be %d: %+v", count, buckets)
		}
	}
	scopes := []string{openplatform.ApplicationScopeWorkItemsRead}
	credential := installViewFixtureApp(t, repo, admin, project, "快照只读应用", "viewer", scopes)
	app := issueViewFixtureApp(t, repo, credential, scopes)
	refreshInput := viewscontract.MetricChartSnapshotRefreshInput{Chart: projectRef, ChartRevision: projectChart.Revision}
	_, err = repo.Views.RefreshMetricChartSnapshot(ctx, viewsActorForAPITest(t, app), refreshInput)
	requireMetricSnapshotError(t, err, http.StatusForbidden, "application_operation_forbidden")
	_, err = repo.Views.RefreshMetricChartSnapshot(ctx, viewsActorForAPITest(t, reader), refreshInput)
	requireMetricSnapshotError(t, err, http.StatusForbidden, "project_admin_required")
	_, err = repo.Metrics.QueryProjectViewMetricChart(ctx, viewFixtureMetricCaller(t, reader), project.ID, projectView.ID, projectChart.ID)
	requireMetricSnapshotError(t, err, http.StatusConflict, "metric_chart_snapshot_missing")
	projectSnapshot := refresh(projectRef, projectChart.Revision)
	panoramaSnapshot := refresh(panoramaRef, panoramaChart.Revision)
	boardSnapshot := refresh(boardRef, boardChart.Revision)
	create("快照之后新增的公开项", "false")
	for _, ref := range []viewscontract.MetricChartRef{projectRef, panoramaRef, boardRef} {
		export, err := repo.Metrics.ExportMetricChartCSV(ctx, viewFixtureMetricCaller(t, app), ref)
		must(t, err)
		if export.Count != 1 || string(export.CSV) != "row_count,metric:count\n1,1\n" {
			t.Fatalf("%s export did not use the authorized frozen result: %q", ref.Kind, export.CSV)
		}
	}
	for _, candidate := range []testworld.Actor{admin, reader, app} {
		result, err := repo.Metrics.QueryProjectViewMetricChart(ctx, viewFixtureMetricCaller(t, candidate), project.ID, projectView.ID, projectChart.ID)
		must(t, err)
		expectCount(result.Buckets, 1)
		if result.Snapshot == nil || result.Snapshot.ID != projectSnapshot.ID || !result.PermissionFiltered {
			t.Fatalf("project chart lost snapshot metadata: %+v", result)
		}
		snapshot, err := repo.Metrics.MetricChartSnapshot(ctx, viewFixtureMetricCaller(t, candidate), projectSnapshot.ID)
		must(t, err)
		if !snapshot.Available || snapshot.Result == nil {
			t.Fatalf("current reader could not open snapshot: %+v", snapshot)
		}
		expectCount(snapshot.Result.Buckets, 1)
		_, err = repo.Metrics.DrilldownProjectViewMetricChart(ctx, viewFixtureMetricCaller(t, candidate), project.ID, projectView.ID, projectChart.ID,
			metricsfixture.ProjectViewMetricDrilldownInput{ViewRevision: result.ViewRevision, ChartRevision: result.ChartRevision, Keys: []*string{}, MeasureID: "count"})
		requireMetricSnapshotError(t, err, http.StatusConflict, "metric_chart_snapshot_drilldown_unsupported")
	}
	panoramaResult, err := repo.Metrics.QueryPanoramaMetricChart(ctx, viewFixtureMetricCaller(t, app), panorama.ID, panoramaChart.ID)
	must(t, err)
	expectCount(panoramaResult.Buckets, 1)
	if panoramaResult.Snapshot == nil || panoramaResult.Snapshot.ID != panoramaSnapshot.ID {
		t.Fatalf("panorama chart lost snapshot metadata: %+v", panoramaResult)
	}
	_, err = repo.Metrics.DrilldownPanoramaMetricChart(ctx, viewFixtureMetricCaller(t, app), panorama.ID, panoramaChart.ID,
		metricsfixture.PanoramaMetricDrilldownInput{ViewRevision: panoramaResult.ViewRevision, ChartRevision: panoramaResult.ChartRevision, Keys: []*string{}, MeasureID: "count"})
	requireMetricSnapshotError(t, err, http.StatusConflict, "metric_chart_snapshot_drilldown_unsupported")
	fixedRecords := []viewscontract.PanoramaViewRecordRef{{ProjectID: project.ID, RecordID: first.ID}}
	fixedView, err := repo.Views.CreatePanoramaView(ctx, viewsActorForAPITest(t, admin), viewscontract.PanoramaViewInput{
		Name: "固定成员快照", SpaceID: project.SpaceID, Visibility: "shared", Scope: "fixed",
		Sources: []viewscontract.PanoramaViewSource{{ProjectID: project.ID, TypeID: "work"}}, Records: &fixedRecords,
	})
	must(t, err)
	fixedChart, err := repo.Views.CreatePanoramaMetricChart(ctx, viewsActorForAPITest(t, admin), fixedView.ID, input)
	must(t, err)
	fixedRef := viewscontract.MetricChartRef{Kind: "panorama_view", ChartID: fixedChart.ID, ViewID: fixedView.ID}
	fixedSnapshot := refresh(fixedRef, fixedChart.Revision)
	fixedCapture, err := repo.Metrics.MetricChartSnapshot(ctx, viewFixtureMetricCaller(t, app), fixedSnapshot.ID)
	must(t, err)
	if !fixedCapture.Available || fixedCapture.Result == nil {
		t.Fatalf("ordinary fixed member did not authorize snapshot proof: %+v", fixedCapture)
	}
	_, err = repo.Views.UpdatePanoramaViewMembership(ctx, viewsActorForAPITest(t, admin), fixedView.ID, viewscontract.PanoramaViewMembershipInput{
		Revision: fixedView.Revision, RemoveRecords: fixedRecords,
	})
	must(t, err)
	fixedCapture, err = repo.Metrics.MetricChartSnapshot(ctx, viewFixtureMetricCaller(t, app), fixedSnapshot.ID)
	must(t, err)
	if fixedCapture.Available || fixedCapture.Result != nil {
		t.Fatalf("removed fixed member still authorized snapshot proof: %+v", fixedCapture)
	}
	_, err = repo.Metrics.QueryPanoramaMetricChart(ctx, viewFixtureMetricCaller(t, app), fixedView.ID, fixedChart.ID)
	requireMetricSnapshotError(t, err, http.StatusConflict, "metric_chart_snapshot_unavailable")

	boardResult, err := repo.Metrics.QueryMetricBoardChart(ctx, viewFixtureMetricCaller(t, app), board.ID, boardChart.ID)
	must(t, err)
	expectCount(boardResult.Buckets, 1)
	if boardResult.Snapshot == nil || boardResult.Snapshot.ID != boardSnapshot.ID {
		t.Fatalf("board chart lost snapshot metadata: %+v", boardResult)
	}
	_, err = repo.Metrics.DrilldownMetricBoardChart(ctx, viewFixtureMetricCaller(t, app), board.ID, boardChart.ID,
		metricsfixture.MetricBoardChartDrilldownInput{BoardRevision: boardResult.BoardRevision, ChartRevision: boardResult.ChartRevision,
			SourceRevision: boardResult.SourceRevision, Keys: []*string{}, MeasureID: "count"})
	requireMetricSnapshotError(t, err, http.StatusConflict, "metric_chart_snapshot_drilldown_unsupported")

	boardInput.Source = viewscontract.MetricBoardChartSource{Kind: "project", ProjectID: project.ID}
	boardInput.Revision = boardChart.Revision
	_, err = repo.Views.UpdateMetricBoardChart(ctx, viewsActorForAPITest(t, admin), board.ID, boardChart.ID, boardInput)
	must(t, err)
	boardHistory, err := repo.Metrics.MetricChartSnapshotHistory(ctx, viewFixtureMetricCaller(t, app), boardRef)
	must(t, err)
	if len(boardHistory) != 1 || boardHistory[0].Available || boardHistory[0].Result != nil {
		t.Fatalf("changed source exposed prior board result: %+v", boardHistory)
	}
	_, err = repo.Metrics.QueryMetricBoardChart(ctx, viewFixtureMetricCaller(t, app), board.ID, boardChart.ID)
	requireMetricSnapshotError(t, err, http.StatusConflict, "metric_chart_snapshot_missing")

	_, err = repo.WorkItems.UpdateRecord(ctx, workItemActorForAPITest(t, admin), project.ID, first.ID, workitemcontract.UpdateRecordTxInput{
		Revision: first.Revision, Values: map[string]json.RawMessage{"sealed": json.RawMessage("true")},
	})
	must(t, err)
	_, err = repo.Metrics.QueryProjectViewMetricChart(ctx, viewFixtureMetricCaller(t, admin), project.ID, projectView.ID, projectChart.ID)
	requireMetricSnapshotError(t, err, http.StatusConflict, "metric_chart_snapshot_unavailable")
	_, err = repo.Metrics.ExportMetricChartCSV(ctx, viewFixtureMetricCaller(t, admin), projectRef)
	requireMetricSnapshotError(t, err, http.StatusConflict, "metric_chart_snapshot_unavailable")
	revoked, err := repo.Metrics.MetricChartSnapshot(ctx, viewFixtureMetricCaller(t, reader), projectSnapshot.ID)
	must(t, err)
	if revoked.Available || revoked.Result != nil {
		t.Fatalf("permission change exposed historical values: %+v", revoked)
	}
	replacement := refresh(projectRef, projectChart.Revision)
	expectCount(replacement.Result.Buckets, 1)
	history, err := repo.Metrics.MetricChartSnapshotHistory(ctx, viewFixtureMetricCaller(t, app), projectRef)
	must(t, err)
	if len(history) != 2 || history[0].ID != replacement.ID || !history[0].Available || history[0].Result != nil ||
		history[1].ID != projectSnapshot.ID || history[1].Available || history[1].Result != nil {
		t.Fatalf("history exposed data or omitted a refresh: %+v", history)
	}
	secretInput := input
	secretInput.Display = viewscontract.MetricChartDisplay{Type: "table"}
	secretInput.Query.Measures = []viewscontract.PanoramaMetricMeasure{{ID: "total", Operation: "sum", ColumnID: "amount"}}
	secretChart, err := repo.Views.CreateProjectViewMetricChart(ctx, viewsActorForAPITest(t, admin), project.ID, projectView.ID, secretInput)
	must(t, err)
	secretRef := projectRef
	secretRef.ChartID = secretChart.ID
	_, err = repo.Views.RefreshMetricChartSnapshot(ctx, viewsActorForAPITest(t, admin), viewscontract.MetricChartSnapshotRefreshInput{Chart: secretRef, ChartRevision: secretChart.Revision})
	requireMetricSnapshotError(t, err, http.StatusBadRequest, "metric_snapshot_requires_public_query")
	_, err = repo.Metrics.ExportMetricChartCSV(ctx, viewFixtureMetricCaller(t, reader), secretRef)
	requireMetricSnapshotError(t, err, http.StatusConflict, "metric_chart_unavailable")

	input.UpdateMode, input.Revision = "live", projectChart.Revision
	liveChart, err := repo.Views.UpdateProjectViewMetricChart(ctx, viewsActorForAPITest(t, admin), project.ID, projectView.ID, projectChart.ID, input)
	must(t, err)
	live, err := repo.Metrics.QueryProjectViewMetricChart(ctx, viewFixtureMetricCaller(t, admin), project.ID, projectView.ID, projectChart.ID)
	must(t, err)
	expectCount(live.Buckets, 3)
	if live.Snapshot != nil || liveChart.UpdateMode != "live" {
		t.Fatalf("switching to live retained snapshot mode: %+v", live)
	}
	adminExport, err := repo.Metrics.ExportMetricChartCSV(ctx, viewFixtureMetricCaller(t, admin), projectRef)
	must(t, err)
	readerExport, err := repo.Metrics.ExportMetricChartCSV(ctx, viewFixtureMetricCaller(t, reader), projectRef)
	must(t, err)
	if string(adminExport.CSV) != "row_count,metric:count\n3,3\n" || string(readerExport.CSV) != "row_count,metric:count\n1,1\n" {
		t.Fatalf("live export did not apply the reader's ACL: admin=%q reader=%q", adminExport.CSV, readerExport.CSV)
	}
	must(t, repo.OpenPlatform.RemoveApplicationProjectGrant(ctx, identityTestSubject(t, admin), admin.RequestID, credential.Installation.ID, project.ID))
	_, err = repo.Metrics.ExportMetricChartCSV(ctx, viewFixtureMetricCaller(t, app), projectRef)
	requireMetricSnapshotError(t, err, http.StatusNotFound, "project_not_found")
	_, err = repo.Metrics.MetricChartSnapshot(ctx, viewFixtureMetricCaller(t, app), replacement.ID)
	requireMetricSnapshotError(t, err, http.StatusNotFound, "metric_chart_snapshot_not_found")
	page, err := repo.Metrics.DrilldownProjectViewMetricChart(ctx, viewFixtureMetricCaller(t, admin), project.ID, projectView.ID, projectChart.ID,
		metricsfixture.ProjectViewMetricDrilldownInput{ViewRevision: live.ViewRevision, ChartRevision: live.ChartRevision, Keys: []*string{}, MeasureID: "count"})
	must(t, err)
	if len(page.Items) != 3 {
		t.Fatalf("switching to live did not restore drilldown: %+v", page)
	}
	retained, err := repo.Metrics.MetricChartSnapshot(ctx, viewFixtureMetricCaller(t, reader), replacement.ID)
	must(t, err)
	if !retained.Available || retained.Result == nil {
		t.Fatalf("switching to live removed prior capture: %+v", retained)
	}
	input.Revision, input.UpdateMode, input.Display = 0, "snapshot", viewscontract.MetricChartDisplay{Type: "bar"}
	input.Query.Dimensions = []viewscontract.PanoramaMetricDimension{{Kind: "project"}, {Kind: "column", ColumnID: "sealed"}}
	grouped, err := repo.Views.CreateProjectViewMetricChart(ctx, viewsActorForAPITest(t, admin), project.ID, projectView.ID, input)
	must(t, err)
	groupedRef := projectRef
	groupedRef.ChartID = grouped.ID
	groupedSnapshot := refresh(groupedRef, grouped.Revision)
	_, err = db.ExecContext(ctx, `UPDATE metric_charts SET display='{"type":"bar","dimensions":[0]}' WHERE (tenant_id,id)=($1,$2)`,
		admin.TenantID, grouped.ID)
	must(t, err)
	_, err = repo.Metrics.QueryProjectViewMetricChart(ctx, viewFixtureMetricCaller(t, admin), project.ID, projectView.ID, grouped.ID)
	requireMetricSnapshotError(t, err, http.StatusConflict, "metric_chart_unavailable")
	invalidDisplay, err := repo.Metrics.MetricChartSnapshot(ctx, viewFixtureMetricCaller(t, admin), groupedSnapshot.ID)
	must(t, err)
	if invalidDisplay.Available || invalidDisplay.Result != nil {
		t.Fatalf("invalid display exposed a stored aggregate: %+v", invalidDisplay)
	}
}
