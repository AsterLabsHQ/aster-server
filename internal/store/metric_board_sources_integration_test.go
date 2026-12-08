package store_test

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"testing"
	"time"

	"ones.local/backend/internal/store"
	"ones.local/backend/internal/testworld/metricsfixture"
)

func TestMetricBoardSourceIntersectionOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := newDefinitionTestStore(db)
	admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	reader := store.Principal{TenantID: admin.TenantID, MemberID: "lin"}
	const firstAssignee, secondAssignee = "chen", "zhou"
	definition := nodeFlowConfiguration()
	definition.Types[0].FieldBindings = append(definition.Types[0].FieldBindings,
		store.ProjectFieldBinding{FieldID: "amount"}, store.ProjectFieldBinding{FieldID: "eligible"})
	definition.Types = append(definition.Types, store.ProjectWorkItemType{ID: "support", Key: "support", Name: "支持事项",
		FieldBindings: []store.ProjectFieldBinding{{FieldID: "amount"}, {FieldID: "extended"}}})
	definition.Fields = append(definition.Fields,
		store.ProjectField{ID: "amount", Key: "amount", Name: "金额", Kind: "number"},
		store.ProjectField{ID: "eligible", Key: "eligible", Name: "纳入条件", Kind: "formula",
			Formula: &store.FormulaDefinition{ResultKind: "boolean", Expression: store.FormulaExpression{Op: "field", FieldID: "extended"}}})
	makeProject := func(name string) store.Project {
		t.Helper()
		space, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(admin), name)
		must(t, err)
		release := publishDefinitionFixture(t, repo, admin, space.ID, definition)
		project, err := createProjectFromDefinition(ctx, repo, admin, store.CreateProjectInput{Name: name, SpaceID: space.ID}, release.Revision)
		must(t, err)
		for _, memberID := range []string{reader.MemberID, firstAssignee, secondAssignee} {
			_, err := definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), project.ID, memberID, "viewer")
			must(t, err)
		}
		return project
	}
	home, other := makeProject("看板归属项目"), makeProject("跨空间来源项目")
	from := time.Date(2020, 6, 1, 0, 0, 0, 0, time.UTC)
	before, within := from.Add(24*time.Hour), from.Add(time.Hour)
	makeRecord := func(project store.Project, kind, title, assignee, amount, eligible string, created time.Time) store.Record {
		t.Helper()
		input := store.CreateRecordInput{TypeID: kind, Title: title, AssigneeIDs: []string{assignee},
			Values: map[string]json.RawMessage{"amount": json.RawMessage(amount), "extended": json.RawMessage(eligible)}}
		if kind == "delivery" {
			input.RoleAssignments = map[string][]string{"lead": {admin.MemberID}, "developer": {assignee}, "qa": {assignee}}
		}
		record, err := createRecordForTest(repo, ctx, admin, project.ID, input, "")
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
	viewInput := store.ViewInput{Name: "固定范围的公式视图", Visibility: "shared", Mode: "metrics", TypeID: "delivery", Scope: "fixed", RecordIDs: &pins,
		Filter: &store.RecordQueryFilter{FieldID: "eligible", Operator: "eq", Value: json.RawMessage("true")}}
	view, err := viewsServiceForTest(repo).CreateView(ctx, viewsActorForTest(admin), home.ID, viewInput)
	must(t, err)
	filters := store.MetricBoardFilters{CreatedFrom: &from, CreatedBefore: &before,
		AssigneeMemberIDs: []string{secondAssignee, firstAssignee}, WorkItemTypes: []store.MetricBoardTypeFilter{
			{ProjectID: home.ID, TypeID: "delivery"}, {ProjectID: other.ID, TypeID: "delivery"},
		}}
	board, err := viewsServiceForTest(repo).CreateMetricBoard(ctx, viewsActorForTest(admin), store.MetricBoardScope{ProjectID: home.ID}, store.MetricBoardInput{
		Name: "统一筛选", Filters: filters,
	})
	must(t, err)
	createChart := func(name string, source store.MetricBoardChartSource, query store.PanoramaMetricQueryInput) store.MetricBoardChart {
		t.Helper()
		chart, err := viewsServiceForTest(repo).CreateMetricBoardChart(ctx, viewsActorForTest(admin), board.ID, store.MetricBoardChartInput{Source: source,
			MetricChartInput: store.MetricChartInput{Name: name, Query: query, Display: store.MetricChartDisplay{Type: "table"}}})
		must(t, err)
		return chart
	}
	projectViewSource := store.MetricBoardChartSource{Kind: "project_view", ProjectID: home.ID, ViewID: view.ID}
	count := store.PanoramaMetricMeasure{ID: "count", Operation: "count"}
	amountQuery := func(column string) store.PanoramaMetricQueryInput {
		return store.PanoramaMetricQueryInput{Filter: &store.RecordQueryFilter{FieldID: column, Operator: "gte", Value: json.RawMessage("10")},
			Measures: []store.PanoramaMetricMeasure{count, {ID: "total", Operation: "sum", ColumnID: column}}}
	}
	viewChart := createChart("固定范围金额", projectViewSource, amountQuery("amount"))
	nodeChart := createChart("固定范围节点数", projectViewSource, store.PanoramaMetricQueryInput{Object: "node",
		Filter:   &store.RecordQueryFilter{FieldID: "name", Operator: "eq", Value: json.RawMessage(`"受理"`)},
		Measures: []store.PanoramaMetricMeasure{count}})
	publicFilter := &store.RecordQueryFilter{FieldID: "extended", Operator: "eq", Value: json.RawMessage("true")}
	crossSource := store.MetricBoardChartSource{Kind: "cross_project", Sources: []store.PanoramaViewSource{
		{ProjectID: home.ID, TypeID: "delivery", Filter: publicFilter}, {ProjectID: home.ID, TypeID: "support", Filter: publicFilter},
		{ProjectID: other.ID, TypeID: "delivery", Filter: publicFilter},
	}, Columns: []store.PanoramaViewColumn{{ID: "effort", Name: "跨项目金额", Mappings: []store.PanoramaViewColumnMapping{
		{ProjectID: home.ID, TypeID: "delivery", FieldID: "amount"}, {ProjectID: home.ID, TypeID: "support", FieldID: "amount"},
		{ProjectID: other.ID, TypeID: "delivery", FieldID: "amount"},
	}}}}
	crossChart := createChart("跨空间来源金额", crossSource, amountQuery("effort"))
	spaceBoard, err := viewsServiceForTest(repo).CreateMetricBoard(ctx, viewsActorForTest(admin), store.MetricBoardScope{SpaceID: home.SpaceID}, store.MetricBoardInput{Name: "空间范围看板"})
	must(t, err)
	_, err = viewsServiceForTest(repo).CreateMetricBoardChart(ctx, viewsActorForTest(admin), spaceBoard.ID, store.MetricBoardChartInput{Source: crossSource,
		MetricChartInput: store.MetricChartInput{Name: "跨出空间", Query: amountQuery("effort"), Display: store.MetricChartDisplay{Type: "table"}}})
	requireDomainError(t, err, http.StatusConflict, "metric_chart_unavailable")

	scopes := []string{store.ApplicationScopeWorkItemsRead}
	credential := installLinkTestApplication(t, repo, admin, home, "看板只读验证", "viewer", scopes)
	_, err = openPlatformTestService(repo).SetApplicationProjectGrant(ctx, openPlatformSubject(admin), admin.RequestID, credential.Installation.ID, other.ID, "viewer")
	must(t, err)
	app := issueEventTestPrincipal(t, repo, credential, scopes)
	verify := func(actor store.Principal, chart store.MetricBoardChart, expectedTotal string, want ...string) metricsfixture.MetricBoardChartDrilldownInput {
		t.Helper()
		result, err := queryMetricBoardChart(repo, ctx, actor, board.ID, chart.ID)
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
			page, err := drilldownMetricBoardChart(repo, ctx, actor, board.ID, chart.ID, input)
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
	_, err = drilldownMetricBoardChart(repo, ctx, app, board.ID, viewChart.ID, continuation)
	requireDomainError(t, err, http.StatusConflict, "stale_metric_board_source")
	appAggregate, err := queryMetricBoardChart(repo, ctx, app, board.ID, viewChart.ID)
	must(t, err)
	foreignCursor := continuation
	foreignCursor.SourceRevision = appAggregate.SourceRevision
	_, err = drilldownMetricBoardChart(repo, ctx, app, board.ID, viewChart.ID, foreignCursor)
	requireDomainError(t, err, http.StatusBadRequest, "invalid_cursor")
	viewInput.Name, viewInput.RecordIDs = "重命名关联视图", nil
	_, err = viewsServiceForTest(repo).UpdateView(ctx, viewsActorForTest(admin), home.ID, view.ID, store.ProjectViewEditInput{ViewInput: viewInput, Revision: view.SettingsRevision})
	must(t, err)
	_, err = drilldownMetricBoardChart(repo, ctx, reader, board.ID, viewChart.ID, continuation)
	requireDomainError(t, err, http.StatusConflict, "stale_metric_board_source")
	continuation.Cursor = ""
	_, err = drilldownMetricBoardChart(repo, ctx, reader, board.ID, viewChart.ID, continuation)
	requireDomainError(t, err, http.StatusConflict, "stale_metric_board_source")
	filters.WorkItemTypes = []store.MetricBoardTypeFilter{{ProjectID: home.ID, TypeID: "delivery"}}
	board, err = viewsServiceForTest(repo).UpdateMetricBoard(ctx, viewsActorForTest(admin), board.ID, store.MetricBoardInput{Name: board.Name, Filters: filters, Revision: board.Revision})
	must(t, err)
	verify(app, crossChart, "80", first.ID, second.ID, outsidePins.ID)
	must(t, openPlatformTestService(repo).RemoveApplicationProjectGrant(ctx, openPlatformSubject(admin), admin.RequestID, credential.Installation.ID, other.ID))
	charts, err := viewsServiceForTest(repo).MetricBoardCharts(ctx, viewsActorForTest(app), board.ID)
	must(t, err)
	crossIndex := slices.IndexFunc(charts, func(chart store.MetricBoardChart) bool { return chart.ID == crossChart.ID })
	viewIndex := slices.IndexFunc(charts, func(chart store.MetricBoardChart) bool { return chart.ID == viewChart.ID })
	if crossIndex < 0 || charts[crossIndex].Available || charts[crossIndex].Query != nil || charts[crossIndex].Display != nil || charts[crossIndex].Source != nil ||
		viewIndex < 0 || !charts[viewIndex].Available {
		t.Fatalf("revoked source affected other charts or leaked its configuration: %+v", charts)
	}
	_, err = queryMetricBoardChart(repo, ctx, app, board.ID, crossChart.ID)
	requireDomainError(t, err, http.StatusConflict, "metric_chart_unavailable")
	verify(app, viewChart, "30", first.ID, second.ID)

	_, err = viewsServiceForTest(repo).UpdateMetricBoardAccess(ctx, viewsActorForTest(admin), board.ID, store.ViewAccessInput{Revision: board.Revision,
		ViewAccessSettings: store.ViewAccessSettings{Mode: "project", Grants: []store.ViewAccessGrant{{MemberID: reader.MemberID, Role: "collaborator"}}},
	})
	must(t, err)
	must(t, definitionServiceForTest(repo).RemoveProjectMember(ctx, definitionActorForTest(admin), other.ID, reader.MemberID))
	lock, err := db.BeginTx(ctx, nil)
	must(t, err)
	defer lock.Rollback()
	var heldProjectID string
	must(t, lock.QueryRowContext(ctx, `SELECT id FROM projects WHERE (tenant_id,id)=($1,$2) FOR UPDATE`,
		admin.TenantID, other.ID).Scan(&heldProjectID))
	unauthorizedCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	_, err = viewsServiceForTest(repo).CreateMetricBoardChart(unauthorizedCtx, viewsActorForTest(reader), board.ID, store.MetricBoardChartInput{
		MetricChartInput: store.MetricChartInput{Name: "无权访问的来源", Query: amountQuery("amount"), Display: store.MetricChartDisplay{Type: "table"}},
		Source:           store.MetricBoardChartSource{Kind: "project", ProjectID: other.ID},
	})
	requireDomainError(t, err, http.StatusConflict, "metric_chart_unavailable")
}
