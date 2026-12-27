package server_test

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	definitionmodel "github.com/AsterLabsHQ/aster-server/internal/biz/definition/model"
	openplatformbiz "github.com/AsterLabsHQ/aster-server/internal/biz/openplatform"
	viewsmodel "github.com/AsterLabsHQ/aster-server/internal/biz/views/model"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/metricsfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestMetricBoardSourceIntersectionOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openViewIntegrationDB(t, ctx)
	repo := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	reader := testworld.Actor{TenantID: admin.TenantID, MemberID: "lin"}
	const firstAssignee, secondAssignee = "chen", "zhou"
	definition := projectfixture.NodeFlowDefinition()
	definition.Types[0].FieldBindings = append(definition.Types[0].FieldBindings,
		configmodel.ProjectFieldBinding{FieldID: "amount"}, configmodel.ProjectFieldBinding{FieldID: "eligible"})
	definition.Types = append(definition.Types, configmodel.ProjectWorkItemType{ID: "support", Key: "support", Name: "支持事项",
		FieldBindings: []configmodel.ProjectFieldBinding{{FieldID: "amount"}, {FieldID: "extended"}}})
	definition.Fields = append(definition.Fields,
		configmodel.ProjectField{ID: "amount", Key: "amount", Name: "金额", Kind: "number"},
		configmodel.ProjectField{ID: "eligible", Key: "eligible", Name: "纳入条件", Kind: "formula",
			Formula: &configmodel.FormulaDefinition{ResultKind: "boolean", Expression: configmodel.FormulaExpression{Op: "field", FieldID: "extended"}}})
	makeProject := func(name string) definitionmodel.Project {
		t.Helper()
		space, err := repo.Definition.CreateSpace(ctx, definitionActorForAPITest(t, admin), name)
		must(t, err)
		release, err := projectfixture.PublishTemplate(ctx, repo.Definition, definitionActorForAPITest(t, admin), space.ID, definition)
		t.Helper()
		must(t, err)
		project, err := createViewFixtureProjectFromTemplate(ctx, repo, definitionActorForAPITest(t, admin), configmodel.CreateProjectInput{Name: name, SpaceID: space.ID}, release)
		must(t, err)
		for _, memberID := range []string{reader.MemberID, firstAssignee, secondAssignee} {
			_, err := repo.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, admin), project.ID, memberID, "viewer")
			must(t, err)
		}
		return project
	}
	home, other := makeProject("看板归属项目"), makeProject("跨空间来源项目")
	from := time.Date(2020, 6, 1, 0, 0, 0, 0, time.UTC)
	before, within := from.Add(24*time.Hour), from.Add(time.Hour)
	makeRecord := func(project definitionmodel.Project, kind, title, assignee, amount, eligible string, created time.Time) workitemmodel.Record {
		t.Helper()
		input := workitemmodel.CreateWorkItemInput{TypeID: kind, Title: title, AssigneeIDs: []string{assignee},
			Values: map[string]json.RawMessage{"amount": json.RawMessage(amount), "extended": json.RawMessage(eligible)}}
		if kind == "delivery" {
			input.RoleAssignments = map[string][]string{"lead": {admin.MemberID}, "developer": {assignee}, "qa": {assignee}}
		}
		record, err := repo.WorkItems.CreateWorkItem(ctx, workItemActorForAPITest(t, admin), project.ID, input, "")
		must(t, err)
		_, err = db.ExecContext(ctx, `UPDATE records SET created_at=$4 WHERE (tenant_id,project_id,id)=($1,$2,$3)`,
			admin.TenantID, project.ID, record.ID, created)
		must(t, err)
		return record
	}
	first := makeRecord(home, "delivery", "时间下界", firstAssignee, "12", "true", from)
	second := makeRecord(home, "delivery", "第二个选中成员", secondAssignee, "18", "true", within)
	outsidePins := makeRecord(home, "delivery", "固定范围以外", firstAssignee, "50", "true", within)
	outdated := makeRecord(home, "delivery", "时间起点之外", firstAssignee, "100", "true", from.Add(-time.Hour))
	atUpperBound := makeRecord(home, "delivery", "时间结束边界", firstAssignee, "100", "true", before)
	wrongMember := makeRecord(home, "delivery", "其他负责人", reader.MemberID, "100", "true", within)
	wrongFormula := makeRecord(home, "delivery", "公式不满足", firstAssignee, "100", "false", within)
	lowAmount := makeRecord(home, "delivery", "图表金额不满足", firstAssignee, "2", "true", within)
	makeRecord(home, "support", "同项目的未选类型", firstAssignee, "100", "true", within)
	remote := makeRecord(other, "delivery", "跨空间来源", secondAssignee, "20", "true", within)

	pins := []string{first.ID, second.ID, outdated.ID, atUpperBound.ID, wrongMember.ID, wrongFormula.ID, lowAmount.ID}
	viewInput := viewsmodel.ViewInput{Name: "固定范围的公式视图", Visibility: "shared", Mode: "metrics", TypeID: "delivery", Scope: "fixed", RecordIDs: &pins,
		Filter: &viewsmodel.RecordQueryFilter{FieldID: "eligible", Operator: "eq", Value: json.RawMessage("true")}}
	view, err := repo.Views.CreateView(ctx, viewsActorForAPITest(t, admin), home.ID, viewInput)
	must(t, err)
	filters := viewsmodel.MetricBoardFilters{CreatedFrom: &from, CreatedBefore: &before,
		AssigneeMemberIDs: []string{secondAssignee, firstAssignee}, WorkItemTypes: []viewsmodel.MetricBoardTypeFilter{
			{ProjectID: home.ID, TypeID: "delivery"}, {ProjectID: other.ID, TypeID: "delivery"},
		}}
	board, err := repo.Views.CreateMetricBoard(ctx, viewsActorForAPITest(t, admin), viewsmodel.MetricBoardScope{ProjectID: home.ID}, viewsmodel.MetricBoardInput{
		Name: "统一筛选", Filters: filters,
	})
	must(t, err)
	createChart := func(name string, source viewsmodel.MetricBoardChartSource, query viewsmodel.PanoramaMetricQueryInput) viewsmodel.MetricBoardChart {
		t.Helper()
		chart, err := repo.Views.CreateMetricBoardChart(ctx, viewsActorForAPITest(t, admin), board.ID, viewsmodel.MetricBoardChartInput{Source: source,
			MetricChartInput: viewsmodel.MetricChartInput{Name: name, Query: query, Display: viewsmodel.MetricChartDisplay{Type: "table"}}})
		must(t, err)
		return chart
	}
	projectViewSource := viewsmodel.MetricBoardChartSource{Kind: "project_view", ProjectID: home.ID, ViewID: view.ID}
	count := viewsmodel.PanoramaMetricMeasure{ID: "count", Operation: "count"}
	amountQuery := func(column string) viewsmodel.PanoramaMetricQueryInput {
		return viewsmodel.PanoramaMetricQueryInput{Filter: &viewsmodel.RecordQueryFilter{FieldID: column, Operator: "gte", Value: json.RawMessage("10")},
			Measures: []viewsmodel.PanoramaMetricMeasure{count, {ID: "total", Operation: "sum", ColumnID: column}}}
	}
	viewChart := createChart("固定范围金额", projectViewSource, amountQuery("amount"))
	nodeChart := createChart("固定范围节点数", projectViewSource, viewsmodel.PanoramaMetricQueryInput{Object: "node",
		Filter:   &viewsmodel.RecordQueryFilter{FieldID: "name", Operator: "eq", Value: json.RawMessage(`"受理"`)},
		Measures: []viewsmodel.PanoramaMetricMeasure{count}})
	publicFilter := &viewsmodel.RecordQueryFilter{FieldID: "extended", Operator: "eq", Value: json.RawMessage("true")}
	crossSource := viewsmodel.MetricBoardChartSource{Kind: "cross_project", Sources: []viewsmodel.PanoramaViewSource{
		{ProjectID: home.ID, TypeID: "delivery", Filter: publicFilter}, {ProjectID: home.ID, TypeID: "support", Filter: publicFilter},
		{ProjectID: other.ID, TypeID: "delivery", Filter: publicFilter},
	}, Columns: []viewsmodel.PanoramaViewColumn{{ID: "effort", Name: "跨项目金额", Mappings: []viewsmodel.PanoramaViewColumnMapping{
		{ProjectID: home.ID, TypeID: "delivery", FieldID: "amount"}, {ProjectID: home.ID, TypeID: "support", FieldID: "amount"},
		{ProjectID: other.ID, TypeID: "delivery", FieldID: "amount"},
	}}}}
	crossChart := createChart("跨空间来源金额", crossSource, amountQuery("effort"))
	spaceBoard, err := repo.Views.CreateMetricBoard(ctx, viewsActorForAPITest(t, admin), viewsmodel.MetricBoardScope{SpaceID: home.SpaceID}, viewsmodel.MetricBoardInput{Name: "空间范围看板"})
	must(t, err)
	_, err = repo.Views.CreateMetricBoardChart(ctx, viewsActorForAPITest(t, admin), spaceBoard.ID, viewsmodel.MetricBoardChartInput{Source: crossSource,
		MetricChartInput: viewsmodel.MetricChartInput{Name: "跨出空间", Query: amountQuery("effort"), Display: viewsmodel.MetricChartDisplay{Type: "table"}}})
	requireMetricSnapshotError(t, err, http.StatusConflict, "metric_chart_unavailable")

	scopes := []string{openplatformbiz.ApplicationScopeWorkItemsRead}
	credential := installViewFixtureApp(t, repo, admin, home, "看板只读验证", "viewer", scopes)
	_, err = repo.OpenPlatform.PutApplicationProjectGrant(ctx, identityTestSubject(t, admin), admin.RequestID, credential.Installation.ID, other.ID, openplatformbiz.SetApplicationProjectGrantInput{Role: "viewer", AutomationAssign: false})
	must(t, err)
	app := issueViewFixtureApp(t, repo, credential, scopes)
	verify := func(actor testworld.Actor, chart viewsmodel.MetricBoardChart, expectedTotal string, want ...string) metricsfixture.MetricBoardChartDrilldownInput {
		t.Helper()
		result, err := repo.Metrics.QueryMetricBoardChart(ctx, viewFixtureMetricCaller(t, actor), board.ID, chart.ID)
		must(t, err)
		if len(result.Buckets) != 1 || result.Buckets[0].RowCount != int64(len(want)) || !result.PermissionFiltered {
			t.Fatalf("chart candidates did not intersect board conditions: %+v want %v", result, want)
		}
		if expectedTotal != "" && (result.Buckets[0].Values["total"] == nil || *result.Buckets[0].Values["total"] != expectedTotal) {
			t.Fatalf("chart total did not reflect filtered records: %+v want %s", result, expectedTotal)
		}
		input := metricsfixture.MetricBoardChartDrilldownInput{Keys: []*string{}, MeasureID: count.ID, BoardRevision: result.BoardRevision,
			ChartRevision: result.ChartRevision, SourceRevision: result.SourceRevision, Limit: 1}
		var ids []string
		var next metricsfixture.MetricBoardChartDrilldownInput
		for i := range len(want) + 1 {
			page, err := repo.Metrics.DrilldownMetricBoardChart(ctx, viewFixtureMetricCaller(t, actor), board.ID, chart.ID, input)
			must(t, err)
			if !page.PermissionFiltered {
				t.Fatalf("drilldown omitted permission filtering flag: %+v", page)
			}
			for _, item := range page.Items {
				ids = append(ids, item.Record.ID)
			}
			input.Cursor = page.NextCursor
			if i == 0 {
				next = input
			}
			if input.Cursor == "" {
				break
			}
		}
		slices.Sort(ids)
		slices.Sort(want)
		if !slices.Equal(ids, want) || input.Cursor != "" || next.Cursor == "" {
			t.Fatalf("chart drilldown returned %v, want %v with cursor", ids, want)
		}
		return next
	}
	continuation := verify(reader, viewChart, "30", first.ID, second.ID)
	verify(reader, nodeChart, "", first.ID, second.ID, lowAmount.ID)
	verify(app, crossChart, "100", first.ID, second.ID, outsidePins.ID, remote.ID)
	_, err = repo.Metrics.DrilldownMetricBoardChart(ctx, viewFixtureMetricCaller(t, app), board.ID, viewChart.ID, continuation)
	requireMetricSnapshotError(t, err, http.StatusConflict, "stale_metric_board_source")
	appAggregate, err := repo.Metrics.QueryMetricBoardChart(ctx, viewFixtureMetricCaller(t, app), board.ID, viewChart.ID)
	must(t, err)
	foreignCursor := continuation
	foreignCursor.SourceRevision = appAggregate.SourceRevision
	_, err = repo.Metrics.DrilldownMetricBoardChart(ctx, viewFixtureMetricCaller(t, app), board.ID, viewChart.ID, foreignCursor)
	requireMetricSnapshotError(t, err, http.StatusBadRequest, "invalid_cursor")
	viewInput.Name, viewInput.RecordIDs = "重命名关联视图", nil
	_, err = repo.Views.UpdateView(ctx, viewsActorForAPITest(t, admin), home.ID, view.ID, viewsmodel.ProjectViewEditInput{ViewInput: viewInput, Revision: view.SettingsRevision})
	must(t, err)
	_, err = repo.Metrics.DrilldownMetricBoardChart(ctx, viewFixtureMetricCaller(t, reader), board.ID, viewChart.ID, continuation)
	requireMetricSnapshotError(t, err, http.StatusConflict, "stale_metric_board_source")
	continuation.Cursor = ""
	_, err = repo.Metrics.DrilldownMetricBoardChart(ctx, viewFixtureMetricCaller(t, reader), board.ID, viewChart.ID, continuation)
	requireMetricSnapshotError(t, err, http.StatusConflict, "stale_metric_board_source")
	filters.WorkItemTypes = []viewsmodel.MetricBoardTypeFilter{{ProjectID: home.ID, TypeID: "delivery"}}
	board, err = repo.Views.UpdateMetricBoard(ctx, viewsActorForAPITest(t, admin), board.ID, viewsmodel.MetricBoardInput{Name: board.Name, Filters: filters, Revision: board.Revision})
	must(t, err)
	verify(app, crossChart, "80", first.ID, second.ID, outsidePins.ID)
	must(t, repo.OpenPlatform.RemoveApplicationProjectGrant(ctx, identityTestSubject(t, admin), admin.RequestID, credential.Installation.ID, other.ID))
	charts, err := repo.Views.MetricBoardCharts(ctx, viewsActorForAPITest(t, app), board.ID)
	must(t, err)
	crossIndex := slices.IndexFunc(charts, func(chart viewsmodel.MetricBoardChart) bool { return chart.ID == crossChart.ID })
	viewIndex := slices.IndexFunc(charts, func(chart viewsmodel.MetricBoardChart) bool { return chart.ID == viewChart.ID })
	if crossIndex < 0 || charts[crossIndex].Available || charts[crossIndex].Query != nil || charts[crossIndex].Display != nil || charts[crossIndex].Source != nil ||
		viewIndex < 0 || !charts[viewIndex].Available {
		t.Fatalf("revoked source affected other charts or leaked its configuration: %+v", charts)
	}
	_, err = repo.Metrics.QueryMetricBoardChart(ctx, viewFixtureMetricCaller(t, app), board.ID, crossChart.ID)
	requireMetricSnapshotError(t, err, http.StatusConflict, "metric_chart_unavailable")
	verify(app, viewChart, "30", first.ID, second.ID)

	_, err = repo.Views.UpdateMetricBoardAccess(ctx, viewsActorForAPITest(t, admin), board.ID, viewsmodel.ViewAccessInput{Revision: board.Revision,
		ViewAccessSettings: viewsmodel.ViewAccessSettings{Mode: "project", Grants: []viewsmodel.ViewAccessGrant{{MemberID: reader.MemberID, Role: "collaborator"}}},
	})
	must(t, err)
	must(t, repo.Definition.RemoveProjectMember(ctx, definitionActorForAPITest(t, admin), other.ID, reader.MemberID))
	lock, err := db.BeginTx(ctx, nil)
	must(t, err)
	defer lock.Rollback()
	var heldProjectID string
	must(t, lock.QueryRowContext(ctx, `SELECT id FROM projects WHERE (tenant_id,id)=($1,$2) FOR UPDATE`,
		admin.TenantID, other.ID).Scan(&heldProjectID))
	unauthorizedCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	_, err = repo.Views.CreateMetricBoardChart(unauthorizedCtx, viewsActorForAPITest(t, reader), board.ID, viewsmodel.MetricBoardChartInput{
		MetricChartInput: viewsmodel.MetricChartInput{Name: "无权访问的来源", Query: amountQuery("amount"), Display: viewsmodel.MetricChartDisplay{Type: "table"}},
		Source:           viewsmodel.MetricBoardChartSource{Kind: "project", ProjectID: other.ID},
	})
	requireMetricSnapshotError(t, err, http.StatusConflict, "metric_chart_unavailable")
}
