package server_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	definitionmodel "github.com/AsterLabsHQ/aster-server/internal/biz/definition/model"
	viewsmodel "github.com/AsterLabsHQ/aster-server/internal/biz/views/model"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/metricsfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestPanoramaMetricDrilldownOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openViewIntegrationDB(t, ctx)
	repo := projectfixture.New(db)
	owner := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	reader := testworld.Actor{TenantID: owner.TenantID, MemberID: "zhou"}
	other := testworld.Actor{TenantID: owner.TenantID, MemberID: "lin"}
	home, err := repo.Definition.CreateSpace(ctx, definitionActorForAPITest(t, owner), "多维度评审空间")
	must(t, err)
	for _, actor := range []testworld.Actor{reader, other} {
		_, err = repo.Definition.SetSpaceMember(ctx, definitionActorForAPITest(t, owner), home.ID, actor.MemberID, "member")
		must(t, err)
	}
	createProject := func(prefix string) definitionmodel.Project {
		t.Helper()
		space, err := repo.Definition.CreateSpace(ctx, definitionActorForAPITest(t, owner), "来源空间 "+prefix)
		must(t, err)
		work := configmodel.ProjectWorkItemType{ID: "issue", Key: "issue", Name: "交付项", RoleIDs: []string{"review"}, FieldBindings: []configmodel.ProjectFieldBinding{
			{FieldID: "phase"}, {FieldID: "effort"}, {FieldID: "enabled"}, {FieldID: "secret", ReadRoleIDs: []string{"review"}},
		}}
		release := publishViewFixtureTemplate(t, repo, owner, space.ID, configmodel.ProjectDefinition{Revision: 1,
			Types: []configmodel.ProjectWorkItemType{work, {ID: "private", Key: "private", Name: "私有交付项", Visibility: "participants"}},
			Fields: []configmodel.ProjectField{
				{ID: "phase", Key: "phase", Name: "阶段", Kind: "select", Options: []configmodel.Option{
					{ID: prefix + "-pending", Label: "待处理"}, {ID: prefix + "-done", Label: "已完成"},
				}},
				{ID: "effort", Key: "effort", Name: "估分", Kind: "number"},
				{ID: "enabled", Key: "enabled", Name: "已评审", Kind: "boolean"},
				{ID: "secret", Key: "secret", Name: "内部记录", Kind: "text"},
			},
			Roles: []configmodel.ProjectRoleDefinition{{ID: "review", Key: "review", Name: "评审者"}},
		})
		project, err := createViewFixtureProjectFromTemplate(ctx, repo, definitionActorForAPITest(t, owner), configmodel.CreateProjectInput{Name: prefix, SpaceID: space.ID}, release)
		must(t, err)
		for _, actor := range []testworld.Actor{reader, other} {
			_, err = repo.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, owner), project.ID, actor.MemberID, "viewer")
			must(t, err)
		}
		return project
	}
	first, second := createProject("north"), createProject("south")
	issue := func(project definitionmodel.Project, title, phase, effort string, enabled bool) viewsmodel.PanoramaViewRecordRef {
		t.Helper()
		flag, err := json.Marshal(enabled)
		must(t, err)
		values := map[string]json.RawMessage{
			"phase": json.RawMessage(`"` + project.Name + "-" + phase + `"`), "enabled": flag, "secret": json.RawMessage(`"不可见备注"`),
		}
		if effort != "" {
			values["effort"] = json.RawMessage(effort)
		}
		item, err := createAPITestRecord(t, repo.WorkItems, ctx, owner, project.ID, workitemmodel.CreateWorkItemInput{TypeID: "issue", Title: title, Values: values}, "")
		must(t, err)
		return viewsmodel.PanoramaViewRecordRef{ProjectID: project.ID, RecordID: item.ID}
	}
	a := issue(first, "A active effort", "pending", "2.25", true)
	b := issue(first, "B active count only", "pending", "", true)
	c := issue(first, "C active zero", "pending", "0", true)
	d := issue(first, "D closed", "done", "99", true)
	e := issue(second, "A active effort", "pending", "1.25", true)
	f := issue(second, "F active effort", "pending", "7", true)
	filtered := issue(second, "G excluded by source", "pending", "300", false)
	issue(first, "H excluded by fixed list", "pending", "200", true)
	privateRef := func(title string, assignees ...string) viewsmodel.PanoramaViewRecordRef {
		t.Helper()
		item, err := createAPITestRecord(t, repo.WorkItems, ctx, owner, first.ID, workitemmodel.CreateWorkItemInput{TypeID: "private", Title: title, AssigneeIDs: assignees}, "")
		must(t, err)
		return viewsmodel.PanoramaViewRecordRef{ProjectID: first.ID, RecordID: item.ID}
	}
	visible := privateRef("I private and assigned", reader.MemberID)
	hidden := privateRef("J private and unassigned")
	selection := []viewsmodel.PanoramaViewRecordRef{a, b, c, d, e, f, filtered, visible, hidden}
	mapped := func(id string) viewsmodel.PanoramaViewColumn {
		return viewsmodel.PanoramaViewColumn{ID: id, Name: id, Mappings: []viewsmodel.PanoramaViewColumnMapping{
			{ProjectID: first.ID, TypeID: "issue", FieldID: id}, {ProjectID: second.ID, TypeID: "issue", FieldID: id},
		}}
	}
	view, err := repo.Views.CreatePanoramaView(ctx, viewFixtureActor(t, owner), viewsmodel.PanoramaViewInput{
		Name: "跨项目多维图表", SpaceID: home.ID, Visibility: "shared", Scope: "fixed", Sort: "title_asc", Records: &selection,
		Sources: []viewsmodel.PanoramaViewSource{
			{ProjectID: first.ID, TypeID: "issue"}, {ProjectID: first.ID, TypeID: "private"},
			{ProjectID: second.ID, TypeID: "issue", Filter: &viewsmodel.RecordQueryFilter{FieldID: "enabled", Operator: "eq", Value: json.RawMessage("true")}},
		},
		Columns: []viewsmodel.PanoramaViewColumn{mapped("phase"), mapped("effort"), mapped("enabled"), mapped("secret")},
	})
	must(t, err)
	input := viewsmodel.PanoramaMetricQueryInput{
		Dimensions: []viewsmodel.PanoramaMetricDimension{{Kind: "project"}, {Kind: "column", ColumnID: "phase"}},
		Measures:   []viewsmodel.PanoramaMetricMeasure{{ID: "count", Operation: "count"}, {ID: "sum", Operation: "sum", ColumnID: "effort"}},
	}
	keyValue := func(value string) *string { return &value }
	firstKey, secondKey := []*string{keyValue(first.ID), keyValue("待处理")}, []*string{keyValue(second.ID), keyValue("待处理")}
	result, err := repo.Metrics.QueryPanoramaMetrics(ctx, viewFixtureMetricCaller(t, reader), view.ID, input)
	must(t, err)
	if len(result.Buckets) != 4 {
		t.Fatalf("multi-dimensional count included an invisible source record or lost grouping: %+v", result)
	}
	findBucket := func(result metricsfixture.PanoramaMetricResult, keys []*string, count int64) metricsfixture.PanoramaMetricBucket {
		t.Helper()
		for _, bucket := range result.Buckets {
			if slices.EqualFunc(bucket.Keys, keys, func(a, b *string) bool {
				return a == b || (a != nil && b != nil && *a == *b)
			}) {
				if bucket.RowCount != count || bucket.Key != nil {
					t.Fatalf("incorrect multi-bucket projection: %+v", bucket)
				}
				return bucket
			}
		}
		t.Fatalf("requested tuple missing from result: %+v", result)
		return metricsfixture.PanoramaMetricBucket{}
	}
	group := findBucket(result, firstKey, 3)
	if group.Values["sum"] == nil || *group.Values["sum"] != "2.25" {
		t.Fatalf("work item values did not reconcile with the group: %+v", group)
	}
	findBucket(result, secondKey, 2)
	findBucket(result, []*string{keyValue(first.ID), nil}, 1)
	reversed := input
	reversed.Dimensions = []viewsmodel.PanoramaMetricDimension{input.Dimensions[1], input.Dimensions[0]}
	result, err = repo.Metrics.QueryPanoramaMetrics(ctx, viewFixtureMetricCaller(t, reader), view.ID, reversed)
	must(t, err)
	findBucket(result, []*string{keyValue("待处理"), keyValue(first.ID)}, 3)
	fourDimensions := input
	fourDimensions.Dimensions = append(slices.Clone(input.Dimensions),
		viewsmodel.PanoramaMetricDimension{Kind: "column", ColumnID: "effort"}, viewsmodel.PanoramaMetricDimension{Kind: "column", ColumnID: "enabled"})
	fourKeys := []*string{keyValue(first.ID), keyValue("待处理"), keyValue("0"), keyValue("true")}
	result, err = repo.Metrics.QueryPanoramaMetrics(ctx, viewFixtureMetricCaller(t, reader), view.ID, fourDimensions)
	must(t, err)
	findBucket(result, fourKeys, 1)
	mixed := input
	mixed.Dimension = &input.Dimensions[0]
	_, err = repo.Metrics.QueryPanoramaMetrics(ctx, viewFixtureMetricCaller(t, reader), view.ID, mixed)
	requireViewStatus(t, err, http.StatusBadRequest)

	adHoc := metricsfixture.PanoramaMetricDrilldownInput{Query: metricsQueryInput(input), Keys: firstKey, MeasureID: "count", ViewRevision: readPanoramaQueryRevision(t, repo, reader, view.ID, input), Limit: 1}
	firstPage, err := repo.Metrics.DrilldownPanoramaMetrics(ctx, viewFixtureMetricCaller(t, reader), view.ID, adHoc)
	must(t, err)
	if len(firstPage.Items) != 1 || firstPage.NextCursor == "" || firstPage.ViewRevision != adHoc.ViewRevision || firstPage.ChartRevision != 0 {
		t.Fatalf("invalid first page of count drilldown: %+v", firstPage)
	}
	adHoc.Cursor = firstPage.NextCursor
	bad := adHoc
	bad.Keys = secondKey
	_, err = repo.Metrics.DrilldownPanoramaMetrics(ctx, viewFixtureMetricCaller(t, reader), view.ID, bad)
	requireViewStatus(t, err, http.StatusBadRequest)
	bad = adHoc
	bad.MeasureID = "sum"
	_, err = repo.Metrics.DrilldownPanoramaMetrics(ctx, viewFixtureMetricCaller(t, reader), view.ID, bad)
	requireViewStatus(t, err, http.StatusBadRequest)
	bad = adHoc
	bad.ViewRevision = readPanoramaQueryRevision(t, repo, other, view.ID, input)
	_, err = repo.Metrics.DrilldownPanoramaMetrics(ctx, viewFixtureMetricCaller(t, other), view.ID, bad)
	requireViewStatus(t, err, http.StatusBadRequest)
	counted := append([]metricsfixture.PanoramaMetricDrilldownItem{}, firstPage.Items...)
	for pageIndex := 0; adHoc.Cursor != "" && pageIndex < 4; pageIndex++ {
		page, err := repo.Metrics.DrilldownPanoramaMetrics(ctx, viewFixtureMetricCaller(t, reader), view.ID, adHoc)
		must(t, err)
		counted = append(counted, page.Items...)
		adHoc.Cursor = page.NextCursor
	}
	assertItems := func(items []metricsfixture.PanoramaMetricDrilldownItem, expected map[string]string) {
		t.Helper()
		if len(items) != len(expected) {
			t.Fatalf("unexpected drilldown rows: %+v", items)
		}
		seen := make(map[string]bool, len(expected))
		for _, item := range items {
			if seen[item.Record.ID] || item.Contribution != expected[item.Record.ID] || item.Contribution == "" || item.Record.Values["secret"] != nil {
				t.Fatalf("incorrect or unauthorized contribution: %+v", item)
			}
			seen[item.Record.ID] = true
		}
	}
	if adHoc.Cursor != "" {
		t.Fatal("a finite three-record bucket never finished paging")
	}
	assertItems(counted, map[string]string{a.RecordID: "1", b.RecordID: "1", c.RecordID: "1"})
	adHoc.MeasureID, adHoc.Limit = "sum", 100
	page, err := repo.Metrics.DrilldownPanoramaMetrics(ctx, viewFixtureMetricCaller(t, reader), view.ID, adHoc)
	must(t, err)
	assertItems(page.Items, map[string]string{a.RecordID: "2.25", c.RecordID: "0"})
	adHoc.Keys, adHoc.MeasureID = []*string{keyValue(first.ID), nil}, "count"
	page, err = repo.Metrics.DrilldownPanoramaMetrics(ctx, viewFixtureMetricCaller(t, reader), view.ID, adHoc)
	must(t, err)
	assertItems(page.Items, map[string]string{visible.RecordID: "1"})
	adHoc.MeasureID = "sum"
	page, err = repo.Metrics.DrilldownPanoramaMetrics(ctx, viewFixtureMetricCaller(t, reader), view.ID, adHoc)
	must(t, err)
	assertItems(page.Items, nil)
	page, err = repo.Metrics.DrilldownPanoramaMetrics(ctx, viewFixtureMetricCaller(t, reader), view.ID, metricsfixture.PanoramaMetricDrilldownInput{
		Query: metricsQueryInput(fourDimensions), Keys: fourKeys, MeasureID: "sum", ViewRevision: readPanoramaQueryRevision(t, repo, reader, view.ID, fourDimensions),
	})
	must(t, err)
	assertItems(page.Items, map[string]string{c.RecordID: "0"})

	legacy := input
	legacy.Dimensions = nil
	legacy.Dimension = &viewsmodel.PanoramaMetricDimension{Kind: "column", ColumnID: "effort"}
	legacy.Filter = &viewsmodel.RecordQueryFilter{FieldID: "phase", Operator: "eq", Value: json.RawMessage(`"待处理"`)}
	legacyResult, err := repo.Metrics.QueryPanoramaMetrics(ctx, viewFixtureMetricCaller(t, reader), view.ID, legacy)
	must(t, err)
	if !slices.ContainsFunc(legacyResult.Buckets, func(bucket metricsfixture.PanoramaMetricBucket) bool {
		return bucket.Key != nil && *bucket.Key == "2.25" && bucket.Keys == nil
	}) {
		t.Fatalf("legacy scalar key changed when adding multi-dimensional grouping: %+v", legacyResult)
	}
	legacyDrill := metricsfixture.PanoramaMetricDrilldownInput{Query: metricsQueryInput(legacy), Keys: []*string{keyValue("2.25")}, MeasureID: "sum", ViewRevision: legacyResult.ViewRevision}
	page, err = repo.Metrics.DrilldownPanoramaMetrics(ctx, viewFixtureMetricCaller(t, reader), view.ID, legacyDrill)
	must(t, err)
	assertItems(page.Items, map[string]string{a.RecordID: "2.25"})
	legacy.Dimension = &viewsmodel.PanoramaMetricDimension{Kind: "column", ColumnID: "phase"}
	legacyDrill.Query = metricsQueryInput(legacy)
	legacyDrill.ViewRevision = readPanoramaQueryRevision(t, repo, reader, view.ID, legacy)
	legacyDrill.Keys, legacyDrill.MeasureID, legacyDrill.Limit = []*string{keyValue("待处理")}, "count", 1
	allSources := make([]metricsfixture.PanoramaMetricDrilldownItem, 0, 5)
	for range 5 {
		page, err := repo.Metrics.DrilldownPanoramaMetrics(ctx, viewFixtureMetricCaller(t, reader), view.ID, legacyDrill)
		must(t, err)
		if len(page.Items) != 1 {
			t.Fatalf("cross-project tie did not page exactly one row: %+v", page)
		}
		allSources = append(allSources, page.Items...)
		legacyDrill.Cursor = page.NextCursor
	}
	if legacyDrill.Cursor != "" {
		t.Fatal("cross-project tie returned an extra page")
	}
	assertItems(allSources, map[string]string{a.RecordID: "1", b.RecordID: "1", c.RecordID: "1", e.RecordID: "1", f.RecordID: "1"})
	total := viewsmodel.PanoramaMetricQueryInput{Search: "C active", Measures: input.Measures}
	page, err = repo.Metrics.DrilldownPanoramaMetrics(ctx, viewFixtureMetricCaller(t, reader), view.ID, metricsfixture.PanoramaMetricDrilldownInput{
		Query: metricsQueryInput(total), Keys: []*string{}, MeasureID: "sum", ViewRevision: readPanoramaQueryRevision(t, repo, reader, view.ID, total),
	})
	must(t, err)
	assertItems(page.Items, map[string]string{c.RecordID: "0"})

	chart, err := repo.Views.CreatePanoramaMetricChart(ctx, viewFixtureActor(t, owner), view.ID, viewsmodel.MetricChartInput{Display: viewsmodel.MetricChartDisplay{Type: "table"}, Name: "多维发布检查", Query: input})
	must(t, err)
	saved, err := repo.Metrics.QueryPanoramaMetricChart(ctx, viewFixtureMetricCaller(t, reader), view.ID, chart.ID)
	must(t, err)
	findBucket(saved, secondKey, 2)
	request := metricsfixture.PanoramaMetricDrilldownInput{Keys: secondKey, MeasureID: "sum", ViewRevision: saved.ViewRevision, ChartRevision: saved.ChartRevision, Limit: 1}
	page, err = repo.Metrics.DrilldownPanoramaMetricChart(ctx, viewFixtureMetricCaller(t, reader), view.ID, chart.ID, request)
	must(t, err)
	if len(page.Items) != 1 || page.NextCursor == "" || page.ChartRevision != chart.Revision || page.Items[0].Project.ID != second.ID {
		t.Fatalf("incorrect saved drilldown page: %+v", page)
	}
	request.Cursor = page.NextCursor
	must(t, repo.Definition.RemoveProjectMember(ctx, definitionActorForAPITest(t, owner), second.ID, reader.MemberID))
	_, err = repo.Metrics.DrilldownPanoramaMetricChart(ctx, viewFixtureMetricCaller(t, reader), view.ID, chart.ID, request)
	requireDomainError(t, err, http.StatusConflict, "stale_panorama_view_revision")
	request.ViewRevision = readPanoramaChartRevision(t, repo, reader, view.ID, chart.ID)
	request.Cursor = ""
	page, err = repo.Metrics.DrilldownPanoramaMetricChart(ctx, viewFixtureMetricCaller(t, reader), view.ID, chart.ID, request)
	must(t, err)
	assertItems(page.Items, nil)
	_, err = repo.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, owner), second.ID, reader.MemberID, "viewer")
	must(t, err)
	updated, err := repo.Views.UpdatePanoramaMetricChart(ctx, viewFixtureActor(t, owner), view.ID, chart.ID, viewsmodel.MetricChartInput{Display: viewsmodel.MetricChartDisplay{Type: "table"},
		Name: "多维发布检查已修改", Query: input, Revision: saved.ChartRevision,
	})
	must(t, err)
	_, err = repo.Metrics.DrilldownPanoramaMetricChart(ctx, viewFixtureMetricCaller(t, reader), view.ID, chart.ID, request)
	requireDomainError(t, err, http.StatusConflict, "stale_metric_chart_revision")
	request.ViewRevision = readPanoramaChartRevision(t, repo, reader, view.ID, chart.ID)
	request.ChartRevision, request.Limit = updated.Revision, 10
	page, err = repo.Metrics.DrilldownPanoramaMetricChart(ctx, viewFixtureMetricCaller(t, reader), view.ID, chart.ID, request)
	must(t, err)
	assertItems(page.Items, map[string]string{e.RecordID: "1.25", f.RecordID: "7"})
	_, err = repo.Views.UpdatePanoramaViewMembership(ctx, viewFixtureActor(t, owner), view.ID, viewsmodel.PanoramaViewMembershipInput{
		Revision: view.Revision, RemoveRecords: []viewsmodel.PanoramaViewRecordRef{e},
	})
	must(t, err)
	_, err = repo.Metrics.DrilldownPanoramaMetricChart(ctx, viewFixtureMetricCaller(t, reader), view.ID, chart.ID, request)
	requireViewStatus(t, err, http.StatusConflict)
	request.ViewRevision = readPanoramaChartRevision(t, repo, reader, view.ID, chart.ID)
	page, err = repo.Metrics.DrilldownPanoramaMetricChart(ctx, viewFixtureMetricCaller(t, reader), view.ID, chart.ID, request)
	must(t, err)
	assertItems(page.Items, map[string]string{f.RecordID: "7"})
	anchorRequest := metricsfixture.PanoramaMetricDrilldownInput{Query: metricsQueryInput(input), Keys: firstKey, MeasureID: "sum", ViewRevision: readPanoramaQueryRevision(t, repo, reader, view.ID, input), Limit: 1}
	page, err = repo.Metrics.DrilldownPanoramaMetrics(ctx, viewFixtureMetricCaller(t, reader), view.ID, anchorRequest)
	must(t, err)
	if page.NextCursor == "" || len(page.Items) != 1 {
		t.Fatalf("expected an anchor before the underlying work item changes: %+v", page)
	}
	anchor := page.Items[0].Record
	newTitle := "Updated title after the first drilldown page"
	ownedAnchor, err := repo.WorkItems.Record(ctx, workItemActorForAPITest(t, owner), first.ID, anchor.ID)
	must(t, err)
	_, err = repo.WorkItems.UpdateWorkItem(ctx, workItemActorForAPITest(t, owner), first.ID, anchor.ID, workitemmodel.UpdateWorkItemInput{
		Revision: ownedAnchor.WorkItemRevision, Title: &newTitle,
	})
	must(t, err)
	anchorRequest.Cursor = page.NextCursor
	_, err = repo.Metrics.DrilldownPanoramaMetrics(ctx, viewFixtureMetricCaller(t, reader), view.ID, anchorRequest)
	requireDomainError(t, err, http.StatusConflict, "stale_query_cursor")
}
