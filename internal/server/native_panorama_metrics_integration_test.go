package server_test

import (
	"encoding/json"
	"math/big"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	definitionmodel "github.com/AsterLabsHQ/aster-server/internal/biz/definition/model"
	identitybiz "github.com/AsterLabsHQ/aster-server/internal/biz/identity"
	viewsmodel "github.com/AsterLabsHQ/aster-server/internal/biz/views/model"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/metricsfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestPanoramaMetricsOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openViewIntegrationDB(t, ctx)
	repo := projectfixture.New(db)
	owner := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	editor := testworld.Actor{TenantID: owner.TenantID, MemberID: "zhou"}
	reader := testworld.Actor{TenantID: owner.TenantID, MemberID: "lin"}
	outsider := testworld.Actor{TenantID: owner.TenantID, MemberID: "chen"}
	home, err := repo.Definition.CreateSpace(ctx, definitionActorForAPITest(t, owner), "全景度量评审")
	must(t, err)
	for _, actor := range []testworld.Actor{editor, reader, outsider} {
		_, err := repo.Definition.SetSpaceMember(ctx, definitionActorForAPITest(t, owner), home.ID, actor.MemberID, "member")
		must(t, err)
	}
	team, err := repo.Definition.CreateSpaceUserGroup(ctx, definitionActorForAPITest(t, owner), home.ID, identitybiz.CreateTenantPermissionGroupInput{
		Name: "指标维护组", MemberIDs: []string{editor.MemberID},
	})
	must(t, err)
	newProject := func(prefix string) definitionmodel.Project {
		t.Helper()
		space, err := repo.Definition.CreateSpace(ctx, definitionActorForAPITest(t, owner), prefix+"配置空间")
		must(t, err)
		release := publishViewFixtureTemplate(t, repo, owner, space.ID, configmodel.ProjectDefinition{
			Revision: 1, Types: []configmodel.ProjectWorkItemType{
				{ID: "work", Key: "work", Name: "工作项", RoleIDs: []string{"review"}, FieldBindings: []configmodel.ProjectFieldBinding{
					{FieldID: "amount"}, {FieldID: "phase"}, {FieldID: "included"}, {FieldID: "secret", ReadRoleIDs: []string{"review"}},
				}},
				{ID: "private", Key: "private", Name: "受限记录", Visibility: "participants"},
			},
			Fields: []configmodel.ProjectField{
				{ID: "amount", Key: "amount", Name: "估算工时", Kind: "number"},
				{ID: "phase", Key: "phase", Name: "处理阶段", Kind: "select", Options: []configmodel.Option{
					{ID: prefix + "-pending", Label: "待处理"}, {ID: prefix + "-done", Label: "完成"},
				}},
				{ID: "included", Key: "included", Name: "是否纳入", Kind: "boolean"},
				{ID: "secret", Key: "secret", Name: "受限数值", Kind: "number"},
			},
			Roles: []configmodel.ProjectRoleDefinition{{ID: "review", Key: "review", Name: "评审"}},
		})
		project, err := createViewFixtureProjectFromTemplate(ctx, repo, definitionActorForAPITest(t, owner), configmodel.CreateProjectInput{Name: prefix, SpaceID: space.ID}, release)
		must(t, err)
		for _, actor := range []testworld.Actor{editor, reader, outsider} {
			_, err := repo.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, owner), project.ID, actor.MemberID, "viewer")
			must(t, err)
		}
		return project
	}
	first, second := newProject("first"), newProject("second")
	makeRecord := func(project definitionmodel.Project, title, phase, amount string, included bool) viewsmodel.PanoramaViewRecordRef {
		t.Helper()
		include, err := json.Marshal(included)
		must(t, err)
		values := map[string]json.RawMessage{"phase": json.RawMessage(`"` + project.Name + "-" + phase + `"`), "included": include, "secret": json.RawMessage("88")}
		if amount != "" {
			values["amount"] = json.RawMessage(amount)
		}
		item, err := createAPITestRecord(t, repo.WorkItems, ctx, owner, project.ID, workitemmodel.CreateWorkItemInput{TypeID: "work", Title: title, Values: values}, "")
		must(t, err)
		return viewsmodel.PanoramaViewRecordRef{ProjectID: project.ID, RecordID: item.ID}
	}
	large := makeRecord(first, "Release first", "pending", "9007199254740993", true)
	negative := makeRecord(first, "Release second", "done", "-2.5", true)
	small := makeRecord(second, "Release third", "pending", "0.25", true)
	unfilled := makeRecord(second, "Release fourth", "done", "", true)
	filtered := makeRecord(second, "Release excluded by source", "pending", "1000", false)
	makeRecord(first, "Release excluded by fixed scope", "pending", "2000", true)
	privateRef := func(title string, assignees ...string) viewsmodel.PanoramaViewRecordRef {
		t.Helper()
		item, err := createAPITestRecord(t, repo.WorkItems, ctx, owner, first.ID, workitemmodel.CreateWorkItemInput{TypeID: "private", Title: title, AssigneeIDs: assignees}, "")
		must(t, err)
		return viewsmodel.PanoramaViewRecordRef{ProjectID: first.ID, RecordID: item.ID}
	}
	readable := privateRef("Release readable for named reader", reader.MemberID)
	hidden := privateRef("Release private for owner")
	selected := []viewsmodel.PanoramaViewRecordRef{large, negative, small, unfilled, filtered, readable, hidden}
	column := func(id, label, field string, projects ...definitionmodel.Project) viewsmodel.PanoramaViewColumn {
		result := viewsmodel.PanoramaViewColumn{ID: id, Name: label}
		for _, project := range projects {
			result.Mappings = append(result.Mappings, viewsmodel.PanoramaViewColumnMapping{ProjectID: project.ID, TypeID: "work", FieldID: field})
		}
		return result
	}
	view, err := repo.Views.CreatePanoramaView(ctx, viewFixtureActor(t, owner), viewsmodel.PanoramaViewInput{
		Name: "发布评审指标", SpaceID: home.ID, Visibility: "shared", Scope: "fixed", Records: &selected,
		Access: &viewsmodel.ViewAccessSettings{Mode: "restricted", Grants: []viewsmodel.ViewAccessGrant{{MemberID: reader.MemberID, Role: "viewer"}},
			GroupGrants: []viewsmodel.ViewAccessGroupGrant{{GroupID: team.ID, Role: "collaborator"}}},
		Sources: []viewsmodel.PanoramaViewSource{
			{ProjectID: first.ID, TypeID: "work"}, {ProjectID: first.ID, TypeID: "private"},
			{ProjectID: second.ID, TypeID: "work", Filter: &viewsmodel.RecordQueryFilter{FieldID: "included", Operator: "eq", Value: json.RawMessage("true")}},
		},
		Columns: []viewsmodel.PanoramaViewColumn{
			column("effort", "估算投入", "amount", first, second), column("phase", "阶段", "phase", first, second),
			column("restricted", "保密", "secret", first, second), column("second-effort", "第二来源投入", "amount", second),
		},
		DefaultOperations: &viewsmodel.PanoramaViewOperations{Filter: &viewsmodel.RecordQueryFilter{FieldID: "phase", Operator: "eq", Value: json.RawMessage(`"完成"`)}},
	})
	must(t, err)
	measure := func(id, operation, columnID string) viewsmodel.PanoramaMetricMeasure {
		return viewsmodel.PanoramaMetricMeasure{ID: id, Operation: operation, ColumnID: columnID}
	}
	input := viewsmodel.PanoramaMetricQueryInput{
		Search: "Release", Dimension: &viewsmodel.PanoramaMetricDimension{Kind: "column", ColumnID: "phase"},
		Measures: []viewsmodel.PanoramaMetricMeasure{
			measure("count", "count", ""), measure("sum", "sum", "effort"), measure("avg", "avg", "effort"),
			measure("min", "min", "effort"), measure("max", "max", "effort"),
		},
	}
	query := func(actor testworld.Actor, in viewsmodel.PanoramaMetricQueryInput) metricsfixture.PanoramaMetricResult {
		t.Helper()
		result, err := repo.Metrics.QueryPanoramaMetrics(ctx, viewFixtureMetricCaller(t, actor), view.ID, in)
		must(t, err)
		if !metricsfixture.ValidPanoramaReadRevision(result.ViewRevision) || result.ChartRevision != 0 {
			t.Fatalf("metric used a different view revision: %+v", result)
		}
		return result
	}
	key := func(result metricsfixture.PanoramaMetricResult, name string) metricsfixture.PanoramaMetricBucket {
		t.Helper()
		for _, bucket := range result.Buckets {
			if bucket.Key != nil && *bucket.Key == name {
				return bucket
			}
		}
		t.Fatalf("metric missed group %q: %+v", name, result.Buckets)
		return metricsfixture.PanoramaMetricBucket{}
	}
	value := func(bucket metricsfixture.PanoramaMetricBucket, id, expected string) {
		t.Helper()
		raw := bucket.Values[id]
		if raw == nil {
			t.Fatalf("missing metric %s for group %+v", id, bucket)
		}
		got, parsed := new(big.Rat).SetString(*raw)
		want, valid := new(big.Rat).SetString(expected)
		if !parsed || !valid || got.Cmp(want) != 0 {
			t.Fatalf("metric %s = %s, want %s", id, *raw, expected)
		}
	}
	result := query(reader, input)
	if len(result.Buckets) != 3 {
		t.Fatalf("grouping lost nil mapping or merged distinct labels: %+v", result)
	}
	pending, done, nilBucket := key(result, "待处理"), key(result, "完成"), result.Buckets[2]
	if pending.RowCount != 2 || done.RowCount != 2 || nilBucket.Key != nil || nilBucket.RowCount != 1 || nilBucket.Values["sum"] != nil {
		t.Fatalf("metrics widened a source, counted unselected items or exposed private records: %+v", result)
	}
	value(pending, "count", "2")
	value(pending, "sum", "9007199254740993.25")
	value(pending, "min", "0.25")
	value(pending, "max", "9007199254740993")
	value(done, "sum", "-2.5")
	value(done, "avg", "-2.5")
	value(nilBucket, "count", "1")
	projectQuery := input
	projectQuery.Dimension = &viewsmodel.PanoramaMetricDimension{Kind: "project"}
	projects := query(reader, projectQuery)
	if len(projects.Buckets) != 2 || key(projects, first.ID).RowCount != 3 || key(projects, second.ID).RowCount != 2 {
		t.Fatalf("project dimension altered record authorization: %+v", projects)
	}
	filteredQuery := input
	filteredQuery.Dimension = nil
	filteredQuery.Filter = &viewsmodel.RecordQueryFilter{FieldID: "phase", Operator: "eq", Value: json.RawMessage(`"完成"`)}
	filteredResult := query(reader, filteredQuery)
	if len(filteredResult.Buckets) != 1 || filteredResult.Buckets[0].Key != nil || filteredResult.Buckets[0].RowCount != 2 {
		t.Fatalf("chart filter or grand total scope is incorrect: %+v", filteredResult)
	}
	filteredQuery.Search = "nothing matching"
	empty := query(reader, filteredQuery)
	if len(empty.Buckets) != 1 || empty.Buckets[0].RowCount != 0 || empty.Buckets[0].Values["sum"] != nil {
		t.Fatalf("an empty query should produce a zero grand total and null numeric values: %+v", empty)
	}
	value(empty.Buckets[0], "count", "0")
	invalid := input
	invalid.Measures = []viewsmodel.PanoramaMetricMeasure{measure("private", "sum", "restricted")}
	_, err = repo.Metrics.QueryPanoramaMetrics(ctx, viewFixtureMetricCaller(t, owner), view.ID, invalid)
	requireViewStatus(t, err, http.StatusBadRequest)
	_, err = repo.Metrics.QueryPanoramaMetrics(ctx, viewFixtureMetricCaller(t, outsider), view.ID, input)
	requireDomainError(t, err, http.StatusNotFound, "panorama_view_not_found")
	_, err = repo.Metrics.QueryPanoramaMetrics(ctx, viewFixtureMetricCaller(t, testworld.Actor{TenantID: owner.TenantID, AppID: "test-app"}), view.ID, input)
	requireDomainError(t, err, http.StatusForbidden, "application_operation_forbidden")
	t.Run("measure conditions do not change the bucket scope", func(t *testing.T) {
		exercisePanoramaConditionalMetrics(t, repo, owner, reader, view, large, small, negative)
	})
	t.Run("derived metrics and contributing records", func(t *testing.T) {
		exercisePanoramaDerivedMetrics(t, repo, owner, reader, view,
			[2]viewsmodel.PanoramaViewRecordRef{large, small}, [2]viewsmodel.PanoramaViewRecordRef{negative, unfilled}, readable)
	})

	chartInput := viewsmodel.MetricChartInput{Display: viewsmodel.MetricChartDisplay{Type: "table"}, Name: "分阶段估算", Query: input}
	_, err = repo.Views.CreatePanoramaMetricChart(ctx, viewFixtureActor(t, reader), view.ID, chartInput)
	requireViewStatus(t, err, http.StatusForbidden)
	chart, err := repo.Views.CreatePanoramaMetricChart(ctx, viewFixtureActor(t, editor), view.ID, chartInput)
	must(t, err)
	if !chart.Available || chart.Revision != 1 || chart.Query == nil || chart.Display == nil || chart.Display.Type != "table" ||
		chart.Owner != (viewsmodel.MetricChartOwner{Kind: "panorama_view", ID: view.ID}) || !viewsmodel.ValidMetricChartID(chart.ID) {
		t.Fatalf("unexpected saved metric chart: %+v", chart)
	}
	list, err := repo.Views.PanoramaMetricCharts(ctx, viewFixtureActor(t, reader), view.ID)
	must(t, err)
	position := slices.IndexFunc(list, func(candidate viewsmodel.MetricChart) bool { return candidate.ID == chart.ID })
	if position < 0 || list[position].Owner != chart.Owner || !list[position].Available || list[position].Query != nil ||
		list[position].Display == nil || list[position].Display.Type != "table" {
		t.Fatalf("authorized viewer could not list saved metrics: %+v", list)
	}
	saved, err := repo.Metrics.QueryPanoramaMetricChart(ctx, viewFixtureMetricCaller(t, reader), view.ID, chart.ID)
	must(t, err)
	if saved.ChartRevision != chart.Revision || !metricsfixture.ValidPanoramaReadRevision(saved.ViewRevision) {
		t.Fatalf("saved metric response lost either source revision: %+v", saved)
	}
	value(key(saved, "待处理"), "sum", "9007199254740993.25")
	chartInput.Revision, chartInput.Display = chart.Revision, viewsmodel.MetricChartDisplay{Type: "bar", ShowValues: true}
	_, err = db.ExecContext(ctx, `ALTER TABLE space_event_outbox ADD CONSTRAINT test_panorama_metrics_outbox_rollback
		CHECK(event_type <> 'space.metric_chart_updated') NOT VALID`)
	must(t, err)
	if _, err := repo.Views.UpdatePanoramaMetricChart(ctx, viewFixtureActor(t, editor), view.ID, chart.ID, chartInput); err == nil {
		t.Fatal("chart settings committed without their audit event")
	}
	retained, err := repo.Views.PanoramaMetricChart(ctx, viewFixtureActor(t, editor), view.ID, chart.ID)
	must(t, err)
	if retained.Revision != chart.Revision || retained.Name != chart.Name || retained.Display == nil || retained.Display.Type != "table" {
		t.Fatalf("outbox failure partially committed chart update: %+v", retained)
	}
	_, err = db.ExecContext(ctx, `ALTER TABLE space_event_outbox DROP CONSTRAINT test_panorama_metrics_outbox_rollback`)
	must(t, err)
	updated, err := repo.Views.UpdatePanoramaMetricChart(ctx, viewFixtureActor(t, editor), view.ID, chart.ID, chartInput)
	must(t, err)
	if updated.Revision != chart.Revision+1 || updated.Name != chartInput.Name || updated.Display == nil || updated.Display.Type != "bar" || !updated.Display.ShowValues {
		t.Fatalf("display-only update did not advance the chart revision: %+v", updated)
	}
	_, err = repo.Views.UpdatePanoramaMetricChart(ctx, viewFixtureActor(t, editor), view.ID, chart.ID, chartInput)
	requireViewStatus(t, err, http.StatusConflict)
	viewAgain, err := repo.Views.PanoramaView(ctx, viewFixtureActor(t, owner), view.ID)
	must(t, err)
	if viewAgain.Revision != view.Revision {
		t.Fatalf("editing a chart changed the underlying view revision: %+v", viewAgain)
	}
	secondOnly := viewsmodel.MetricChartInput{Display: viewsmodel.MetricChartDisplay{Type: "table"}, Name: "第二来源投入", Query: viewsmodel.PanoramaMetricQueryInput{
		Measures: []viewsmodel.PanoramaMetricMeasure{measure("sum", "sum", "second-effort")},
	}}
	chart2, err := repo.Views.CreatePanoramaMetricChart(ctx, viewFixtureActor(t, owner), view.ID, secondOnly)
	must(t, err)
	must(t, repo.Definition.RemoveProjectMember(ctx, definitionActorForAPITest(t, owner), second.ID, reader.MemberID))
	unavailable, err := repo.Views.PanoramaMetricChart(ctx, viewFixtureActor(t, reader), view.ID, chart2.ID)
	must(t, err)
	if unavailable.Available || unavailable.Query != nil || unavailable.Display != nil {
		t.Fatalf("saved chart exposed a configuration tied to an unavailable source: %+v", unavailable)
	}
	_, err = repo.Metrics.QueryPanoramaMetricChart(ctx, viewFixtureMetricCaller(t, reader), view.ID, chart2.ID)
	requireViewStatus(t, err, http.StatusConflict)
	saved, err = repo.Metrics.QueryPanoramaMetricChart(ctx, viewFixtureMetricCaller(t, reader), view.ID, chart.ID)
	must(t, err)
	if saved.ChartRevision != updated.Revision || !metricsfixture.ValidPanoramaReadRevision(saved.ViewRevision) {
		t.Fatalf("metric calculations used the wrong definition revision: %+v", saved)
	}
	pending = key(saved, "待处理")
	if pending.RowCount != 1 {
		t.Fatalf("revoked source still affected saved metric: %+v", saved)
	}
	value(pending, "sum", "9007199254740993")
	requireViewStatus(t, repo.Views.DeletePanoramaMetricChart(ctx, viewFixtureActor(t, reader), view.ID, chart.ID, updated.Revision), http.StatusForbidden)
	must(t, repo.Views.DeletePanoramaMetricChart(ctx, viewFixtureActor(t, editor), view.ID, chart.ID, updated.Revision))
	_, err = repo.Views.PanoramaMetricChart(ctx, viewFixtureActor(t, reader), view.ID, chart.ID)
	requireViewStatus(t, err, http.StatusNotFound)
	var entries int
	var payloads string
	must(t, db.QueryRowContext(ctx, `SELECT count(*), COALESCE(string_agg((payload->'data')::text, ''), '') FROM space_event_outbox
		WHERE (tenant_id,space_id)=($1,$2) AND payload->'data'->>'chartId'=$3`, owner.TenantID, home.ID, chart.ID).Scan(&entries, &payloads))
	if entries != 3 || strings.Contains(payloads, "measures") || strings.Contains(payloads, "display") ||
		strings.Contains(payloads, "Release") || strings.Contains(payloads, "phase") {
		t.Fatalf("metric chart events missing or leaked saved criteria: %d %s", entries, payloads)
	}
	audit, err := repo.Definition.SpaceAudit(ctx, definitionActorForAPITest(t, owner), home.ID, definitionmodel.SpaceAuditQuery{EventType: "space.metric_chart_updated"})
	must(t, err)
	if len(audit.Items) != 1 || audit.Items[0].Resource == nil || audit.Items[0].Resource.ID != chart.ID {
		t.Fatalf("shared chart update was not recorded in the space audit: %+v", audit)
	}
	auditDetail, err := repo.Definition.SpaceAuditEvent(ctx, definitionActorForAPITest(t, owner), home.ID, audit.Items[0].ID)
	must(t, err)
	if len(auditDetail.Details) != 4 || auditDetail.Details["chartId"] != chart.ID || auditDetail.Details["ownerKind"] != "panorama_view" ||
		auditDetail.Details["ownerId"] != view.ID || auditDetail.Details["revision"] != updated.Revision {
		t.Fatalf("space audit did not project safe chart metadata: %+v", auditDetail)
	}
	_, err = repo.Definition.UpdateSpaceUserGroup(ctx, definitionActorForAPITest(t, owner), home.ID, team.ID, identitybiz.UpdateTenantPermissionGroupInput{
		Name: team.Name, Active: true, Revision: team.Revision, MemberIDs: []string{},
	})
	must(t, err)
	_, err = repo.Metrics.QueryPanoramaMetricChart(ctx, viewFixtureMetricCaller(t, editor), view.ID, chart2.ID)
	requireDomainError(t, err, http.StatusNotFound, "panorama_view_not_found")
	_, err = repo.Views.CreatePanoramaMetricChart(ctx, viewFixtureActor(t, editor), view.ID, secondOnly)
	requireDomainError(t, err, http.StatusNotFound, "panorama_view_not_found")

	capacity, err := repo.Views.CreatePanoramaView(ctx, viewFixtureActor(t, owner), viewsmodel.PanoramaViewInput{SpaceID: home.ID, Visibility: "private", Name: "分组边界",
		Sources: []viewsmodel.PanoramaViewSource{{ProjectID: first.ID, TypeID: "work"}},
		Columns: []viewsmodel.PanoramaViewColumn{column("effort", "估算投入", "amount", first)},
	})
	must(t, err)
	capacityInput := viewsmodel.PanoramaMetricQueryInput{Search: "Metric bucket fixture", Dimension: &viewsmodel.PanoramaMetricDimension{Kind: "column", ColumnID: "effort"},
		Measures: []viewsmodel.PanoramaMetricMeasure{measure("count", "count", "")}}
	for i := range 200 {
		makeRecord(first, "Metric bucket fixture", "pending", strconv.Itoa(i), true)
	}
	allowed, err := repo.Metrics.QueryPanoramaMetrics(ctx, viewFixtureMetricCaller(t, owner), capacity.ID, capacityInput)
	must(t, err)
	if len(allowed.Buckets) != 200 {
		t.Fatalf("metric query did not return all 200 allowed buckets: %d", len(allowed.Buckets))
	}
	makeRecord(first, "Metric bucket fixture", "pending", "200", true)
	_, err = repo.Metrics.QueryPanoramaMetrics(ctx, viewFixtureMetricCaller(t, owner), capacity.ID, capacityInput)
	requireDomainError(t, err, http.StatusBadRequest, "panorama_metric_bucket_limit")
	makeRecord(first, "Small exponent fixture", "pending", "1e-5000", true)
	capacityInput.Search = "Small exponent fixture"
	_, err = repo.Metrics.QueryPanoramaMetrics(ctx, viewFixtureMetricCaller(t, owner), capacity.ID, capacityInput)
	requireDomainError(t, err, http.StatusBadRequest, "panorama_metric_key_limit")
	capacityInput.Dimension = nil
	capacityInput.Measures = []viewsmodel.PanoramaMetricMeasure{measure("sum", "sum", "effort")}
	_, err = repo.Metrics.QueryPanoramaMetrics(ctx, viewFixtureMetricCaller(t, owner), capacity.ID, capacityInput)
	requireDomainError(t, err, http.StatusBadRequest, "panorama_metric_value_limit")
}
