package server_test

import (
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	definitionmodel "github.com/AsterLabsHQ/aster-server/internal/biz/definition/model"
	openplatformbiz "github.com/AsterLabsHQ/aster-server/internal/biz/openplatform"
	viewsquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/views"
	viewsmodel "github.com/AsterLabsHQ/aster-server/internal/biz/views/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/definitionfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/metricsfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestProjectTreeMetricChartsBecomeUnavailableOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openViewIntegrationDB(t, ctx)
	repo := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	space, err := repo.Definition.CreateSpace(ctx, definitionActorForAPITest(t, admin), "树视图图表可用性")
	must(t, err)
	release := publishViewFixtureTemplate(t, repo, admin, space.ID, configmodel.ProjectDefinition{
		Types:          []configmodel.ProjectWorkItemType{{ID: "work", Key: "work", Name: "工作项"}},
		HierarchyTrees: []configmodel.ProjectHierarchyTree{{ID: "portfolio", Name: "项目层级", RootTypeID: "work"}},
	})
	project, err := createViewFixtureProjectFromTemplate(ctx, repo, definitionActorForAPITest(t, admin), configmodel.CreateProjectInput{Name: "图表来源项目", SpaceID: space.ID}, release)
	must(t, err)
	viewInput := viewsmodel.ViewInput{Name: "共享工作项视图", TypeID: "work", Mode: "list", Visibility: "shared"}
	view, err := repo.Views.CreateView(ctx, viewFixtureActor(t, admin), project.ID, viewInput)
	must(t, err)
	input := viewsmodel.MetricChartInput{Name: "工作项数量", Display: viewsmodel.MetricChartDisplay{Type: "table"},
		Query: viewsmodel.PanoramaMetricQueryInput{Measures: []viewsmodel.PanoramaMetricMeasure{{ID: "count", Operation: "count"}}}}
	chart, err := repo.Views.CreateProjectViewMetricChart(ctx, viewFixtureActor(t, admin), project.ID, view.ID, input)
	must(t, err)
	before, err := repo.Metrics.QueryProjectViewMetricChart(ctx, viewFixtureMetricCaller(t, admin), project.ID, view.ID, chart.ID)
	must(t, err)
	snapshotInput := input
	snapshotInput.Name, snapshotInput.UpdateMode = "工作项快照", "snapshot"
	snapshotChart, err := repo.Views.CreateProjectViewMetricChart(ctx, viewFixtureActor(t, admin), project.ID, view.ID, snapshotInput)
	must(t, err)
	board, err := repo.Views.CreateMetricBoard(ctx, viewFixtureActor(t, admin), viewsmodel.MetricBoardScope{ProjectID: project.ID}, viewsmodel.MetricBoardInput{Name: "图表看板"})
	must(t, err)
	boardChart, err := repo.Views.CreateMetricBoardChart(ctx, viewFixtureActor(t, admin), board.ID, viewsmodel.MetricBoardChartInput{MetricChartInput: input,
		Source: viewsmodel.MetricBoardChartSource{Kind: "project_view", ProjectID: project.ID, ViewID: view.ID}})
	must(t, err)
	_, err = repo.Metrics.QueryMetricBoardChart(ctx, viewFixtureMetricCaller(t, admin), board.ID, boardChart.ID)
	must(t, err)

	update := viewInput
	update.Mode, update.Tree = "tree", &viewsmodel.ProjectTreeViewSettings{TreeID: "portfolio", Depth: 1}
	converted, err := repo.Views.UpdateView(ctx, viewFixtureActor(t, admin), project.ID, view.ID, viewsmodel.ProjectViewEditInput{ViewInput: update,
		Revision: view.SettingsRevision, ReplaceCriteria: true})
	must(t, err)
	if !converted.CanQuery {
		t.Fatalf("the view should still support its native tree query: %+v", converted)
	}
	_, err = newTestViewsReader(t, db, repo).QueryProjectViewTree(ctx, admin, project.ID, view.ID, viewsquery.TreeQuery{})
	must(t, err)
	listed, err := repo.Views.ProjectViewMetricCharts(ctx, viewFixtureActor(t, admin), project.ID, view.ID)
	must(t, err)
	if len(listed) != 2 {
		t.Fatalf("conversion lost saved charts: %+v", listed)
	}
	for _, item := range listed {
		if item.Available || item.Query != nil || item.Display != nil {
			t.Fatalf("unsupported tree chart still advertises a flat query: %+v", item)
		}
		_, err = repo.Metrics.QueryProjectViewMetricChart(ctx, viewFixtureMetricCaller(t, admin), project.ID, view.ID, item.ID)
		requireDomainError(t, err, http.StatusConflict, "metric_chart_unavailable")
	}
	_, err = repo.Metrics.DrilldownProjectViewMetricChart(ctx, viewFixtureMetricCaller(t, admin), project.ID, view.ID, chart.ID, metricsfixture.ProjectViewMetricDrilldownInput{
		MeasureID: "count", Keys: []*string{}, ViewRevision: before.ViewRevision, ChartRevision: chart.Revision,
	})
	requireDomainError(t, err, http.StatusConflict, "metric_chart_unavailable")
	_, err = repo.Views.CreateProjectViewMetricChart(ctx, viewFixtureActor(t, admin), project.ID, view.ID, input)
	requireDomainError(t, err, http.StatusConflict, "metric_chart_unavailable")
	_, err = repo.Metrics.QueryMetricBoardChart(ctx, viewFixtureMetricCaller(t, admin), board.ID, boardChart.ID)
	requireDomainError(t, err, http.StatusConflict, "metric_chart_unavailable")
	metadata, err := repo.Views.MetricBoardChart(ctx, viewFixtureActor(t, admin), board.ID, boardChart.ID)
	must(t, err)
	if metadata.Available {
		t.Fatalf("board chart still advertises the underlying tree source: %+v", metadata)
	}
	must(t, repo.Views.DeleteProjectViewMetricChart(ctx, viewFixtureActor(t, admin), project.ID, view.ID, snapshotChart.ID, snapshotChart.Revision))
	_, err = repo.Views.RestoreProjectViewMetricChartFromRecycleBin(ctx, viewFixtureActor(t, admin), project.ID, view.ID, snapshotChart.ID, snapshotChart.Revision+1)
	must(t, err)

	_, err = repo.Views.UpdateView(ctx, viewFixtureActor(t, admin), project.ID, view.ID, viewsmodel.ProjectViewEditInput{ViewInput: viewInput,
		Revision: converted.SettingsRevision, ReplaceCriteria: true})
	must(t, err)
	_, err = repo.Metrics.QueryProjectViewMetricChart(ctx, viewFixtureMetricCaller(t, admin), project.ID, view.ID, chart.ID)
	must(t, err)
	_, err = repo.Metrics.QueryMetricBoardChart(ctx, viewFixtureMetricCaller(t, admin), board.ID, boardChart.ID)
	must(t, err)
}

func TestProjectViewMetricChartLifecycleOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openViewIntegrationDB(t, ctx)
	repo := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	collaborator := testworld.Actor{TenantID: admin.TenantID, MemberID: "zhou"}
	reader := testworld.Actor{TenantID: admin.TenantID, MemberID: "lin"}
	space, err := repo.Definition.CreateSpace(ctx, definitionActorForAPITest(t, admin), "图表绑定验收")
	must(t, err)
	release := publishViewFixtureTemplate(t, repo, admin, space.ID, configmodel.ProjectDefinition{
		Revision: 1, Types: []configmodel.ProjectWorkItemType{{ID: "work", Key: "work", Name: "工作项"}},
	})
	makeProject := func(name string) definitionmodel.Project {
		t.Helper()
		project, err := createViewFixtureProjectFromTemplate(ctx, repo, definitionActorForAPITest(t, admin), configmodel.CreateProjectInput{Name: name, SpaceID: space.ID}, release)
		must(t, err)
		return project
	}
	project, other := makeProject("图表归属项目"), makeProject("独立图表项目")
	for _, actor := range []testworld.Actor{collaborator, reader} {
		_, err := repo.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, admin), project.ID, actor.MemberID, "viewer")
		must(t, err)
	}
	viewInput := viewsmodel.ViewInput{Name: "项目共享视图", TypeID: "work", Mode: "list", Visibility: "shared", Access: &viewsmodel.ViewAccessSettings{
		Mode: "project", Grants: []viewsmodel.ViewAccessGrant{{MemberID: collaborator.MemberID, Role: "collaborator"}},
	}}
	shared, err := repo.Views.CreateView(ctx, viewFixtureActor(t, admin), project.ID, viewInput)
	must(t, err)
	viewInput.Name, viewInput.Access = "其他项目共享视图", nil
	otherView, err := repo.Views.CreateView(ctx, viewFixtureActor(t, admin), other.ID, viewInput)
	must(t, err)
	viewInput.Name, viewInput.Visibility = "查看者的个人视图", "private"
	private, err := repo.Views.CreateView(ctx, viewFixtureActor(t, reader), project.ID, viewInput)
	must(t, err)
	viewInput.Name, viewInput.Visibility = "仅授权成员共享视图", "shared"
	viewInput.Access = &viewsmodel.ViewAccessSettings{Mode: "restricted", Grants: []viewsmodel.ViewAccessGrant{{MemberID: reader.MemberID, Role: "viewer"}}}
	restricted, err := repo.Views.CreateView(ctx, viewFixtureActor(t, admin), project.ID, viewInput)
	must(t, err)

	input := viewsmodel.MetricChartInput{Name: "工作项数量", Display: viewsmodel.MetricChartDisplay{Type: "table"},
		Query: viewsmodel.PanoramaMetricQueryInput{Measures: []viewsmodel.PanoramaMetricMeasure{{ID: "count", Operation: "count"}}}}
	_, err = repo.Views.CreateProjectViewMetricChart(ctx, viewFixtureActor(t, reader), project.ID, shared.ID, input)
	requireDomainError(t, err, http.StatusForbidden, "project_admin_required")
	chart, err := repo.Views.CreateProjectViewMetricChart(ctx, viewFixtureActor(t, collaborator), project.ID, shared.ID, input)
	must(t, err)
	owner := viewsmodel.MetricChartOwner{Kind: "project_view", ProjectID: project.ID, ID: shared.ID}
	if chart.Owner != owner || !viewsmodel.ValidMetricChartID(chart.ID) || chart.Revision != 1 || chart.Query == nil {
		t.Fatalf("invalid saved project chart: %+v", chart)
	}
	privateChart, err := repo.Views.CreateProjectViewMetricChart(ctx, viewFixtureActor(t, reader), project.ID, private.ID, input)
	must(t, err)
	_, err = repo.Views.CreateProjectViewMetricChart(ctx, viewFixtureActor(t, admin), project.ID, restricted.ID, input)
	must(t, err)
	_, err = repo.Views.ProjectViewMetricChart(ctx, viewFixtureActor(t, admin), project.ID, private.ID, privateChart.ID)
	requireDomainError(t, err, http.StatusNotFound, "view_not_found")
	_, err = repo.Views.ProjectViewMetricChart(ctx, viewFixtureActor(t, admin), other.ID, otherView.ID, chart.ID)
	requireDomainError(t, err, http.StatusNotFound, "metric_chart_not_found")
	_, err = db.ExecContext(ctx, `UPDATE metric_charts SET project_id=$3 WHERE (tenant_id,id)=($1,$2)`, admin.TenantID, chart.ID, other.ID)
	var fk *pgconn.PgError
	if !errors.As(err, &fk) || fk.Code != "23503" || fk.ConstraintName != "metric_charts_project_view_fk" {
		t.Fatalf("project view owner foreign key did not reject the wrong project: %v", err)
	}

	scopes := []string{openplatformbiz.ApplicationScopeWorkItemsRead}
	credential := installViewFixtureApp(t, repo, admin, project, "图表只读应用", "viewer", scopes)
	app := issueViewFixtureApp(t, repo, credential, scopes)
	for _, principal := range []testworld.Actor{reader, app} {
		charts, err := repo.Views.ProjectViewMetricCharts(ctx, viewFixtureActor(t, principal), project.ID, shared.ID)
		must(t, err)
		if len(charts) != 1 || charts[0].Owner != owner || !charts[0].Available || charts[0].Query != nil || charts[0].Display == nil {
			t.Fatalf("project chart reader projection returned the wrong settings: %+v", charts)
		}
	}
	_, err = repo.Views.ProjectViewMetricCharts(ctx, viewFixtureActor(t, app), project.ID, private.ID)
	requireDomainError(t, err, http.StatusNotFound, "view_not_found")
	_, err = repo.Views.ProjectViewMetricCharts(ctx, viewFixtureActor(t, app), project.ID, restricted.ID)
	requireDomainError(t, err, http.StatusNotFound, "view_not_found")
	requireDomainError(t, repo.Views.DeleteProjectViewMetricChart(ctx, viewFixtureActor(t, app), project.ID, shared.ID, chart.ID, chart.Revision), http.StatusForbidden, "application_operation_forbidden")
	_, err = repo.Views.ProjectViewMetricChartRecycleBin(ctx, viewFixtureActor(t, reader), project.ID, shared.ID, viewsmodel.RecordPageQuery{})
	requireDomainError(t, err, http.StatusForbidden, "project_admin_required")

	input.Revision = chart.Revision
	unchanged, err := repo.Views.UpdateProjectViewMetricChart(ctx, viewFixtureActor(t, collaborator), project.ID, shared.ID, chart.ID, input)
	must(t, err)
	if unchanged.Revision != chart.Revision {
		t.Fatalf("equivalent chart update advanced the revision: %+v", unchanged)
	}
	input.Display.ShowValues = true
	updated, err := repo.Views.UpdateProjectViewMetricChart(ctx, viewFixtureActor(t, admin), project.ID, shared.ID, chart.ID, input)
	must(t, err)
	if updated.Revision != chart.Revision+1 || updated.Display == nil || !updated.Display.ShowValues {
		t.Fatalf("display-only update did not advance revision: %+v", updated)
	}
	_, err = repo.Views.UpdateProjectViewMetricChart(ctx, viewFixtureActor(t, collaborator), project.ID, shared.ID, chart.ID, input)
	requireDomainError(t, err, http.StatusConflict, "stale_metric_chart_revision")
	_, err = db.ExecContext(ctx, `ALTER TABLE event_outbox ADD CONSTRAINT fail_project_chart_delete
		CHECK(event_type <> 'project.metric_chart_deleted') NOT VALID`)
	must(t, err)
	if err := repo.Views.DeleteProjectViewMetricChart(ctx, viewFixtureActor(t, collaborator), project.ID, shared.ID, chart.ID, updated.Revision); err == nil || !strings.Contains(err.Error(), "fail_project_chart_delete") {
		t.Fatalf("expected chart transaction to fail with its outbox: %v", err)
	}
	_, err = db.ExecContext(ctx, `ALTER TABLE event_outbox DROP CONSTRAINT fail_project_chart_delete`)
	must(t, err)
	live, err := repo.Views.ProjectViewMetricChart(ctx, viewFixtureActor(t, admin), project.ID, shared.ID, chart.ID)
	must(t, err)
	if live.Revision != updated.Revision {
		t.Fatalf("failed outbox partially deleted chart: %+v", live)
	}
	must(t, repo.Views.DeleteProjectViewMetricChart(ctx, viewFixtureActor(t, collaborator), project.ID, shared.ID, chart.ID, updated.Revision))
	page, err := repo.Views.ProjectViewMetricChartRecycleBin(ctx, viewFixtureActor(t, collaborator), project.ID, shared.ID, viewsmodel.RecordPageQuery{})
	must(t, err)
	if len(page.Items) != 1 || page.Items[0].Owner != owner || page.Items[0].Revision != updated.Revision+1 || page.Items[0].DeletedByMemberID != collaborator.MemberID {
		t.Fatalf("invalid chart recycle entry: %+v", page)
	}
	_, err = repo.Metrics.QueryProjectViewMetricChart(ctx, viewFixtureMetricCaller(t, app), project.ID, shared.ID, chart.ID)
	requireDomainError(t, err, http.StatusNotFound, "metric_chart_not_found")
	must(t, repo.Views.DeleteView(ctx, viewFixtureActor(t, admin), project.ID, shared.ID, shared.LifecycleRevision))
	_, err = repo.Views.RestoreProjectViewMetricChartFromRecycleBin(ctx, viewFixtureActor(t, collaborator), project.ID, shared.ID, chart.ID, updated.Revision+1)
	requireDomainError(t, err, http.StatusNotFound, "view_not_found")
	_, err = repo.Views.RestoreViewFromRecycleBin(ctx, viewFixtureActor(t, admin), project.ID, shared.ID, projectViewTombstoneRevisionFixture(t, repo, admin, project.ID, shared.ID))
	must(t, err)
	restored, err := repo.Views.RestoreProjectViewMetricChartFromRecycleBin(ctx, viewFixtureActor(t, collaborator), project.ID, shared.ID, chart.ID, updated.Revision+1)
	must(t, err)
	if restored.Owner != owner || restored.Revision != updated.Revision+2 {
		t.Fatalf("invalid chart restoration receipt: %+v", restored)
	}
	_, err = repo.Views.UpdateProjectViewAccess(ctx, viewFixtureActor(t, admin), project.ID, shared.ID, viewsmodel.ViewAccessInput{
		Revision: shared.Revision + 2, ViewAccessSettings: viewsmodel.ViewAccessSettings{Mode: "project"},
	})
	must(t, err)
	requireDomainError(t, repo.Views.DeleteProjectViewMetricChart(ctx, viewFixtureActor(t, collaborator), project.ID, shared.ID, chart.ID, restored.Revision),
		http.StatusForbidden, "project_admin_required")

	var sharedEvents, safeEvents, privateEvents int
	must(t, db.QueryRowContext(ctx, `SELECT count(*) FILTER(WHERE a.resource_id=$3),
		count(*) FILTER(WHERE a.resource_id=$3 AND o.customer_visible=false AND o.payload->'data'=a.details
			AND a.details=jsonb_build_object('chartId',$3::text,'ownerKind','project_view','ownerId',$5::text,'revision',a.resource_revision)),
		count(*) FILTER(WHERE a.resource_id=$4)
		FROM audit_events a JOIN event_outbox o ON (o.tenant_id,o.project_id,o.event_id)=(a.tenant_id,a.project_id,a.id)
		WHERE (a.tenant_id,a.project_id)=($1,$2) AND a.resource_type='metric_chart'`,
		admin.TenantID, project.ID, chart.ID, privateChart.ID, shared.ID).Scan(&sharedEvents, &safeEvents, &privateEvents))
	if sharedEvents != 4 || safeEvents != 4 || privateEvents != 0 {
		t.Fatalf("invalid project metric audit projection: shared=%d safe=%d private=%d", sharedEvents, safeEvents, privateEvents)
	}

	for _, change := range []struct {
		action   string
		revision int64
	}{
		{"created", chart.Revision}, {"updated", updated.Revision},
		{"deleted", updated.Revision + 1}, {"restored", restored.Revision},
	} {
		eventType := "project.metric_chart_" + change.action
		audit, err := repo.Definition.ProjectConfigurationAudit(ctx, definitionActorForAPITest(t, admin), project.ID, definitionfixture.ProjectConfigurationAuditQuery{EventType: eventType})
		must(t, err)
		var entry definitionfixture.ProjectConfigurationAuditEntry
		for _, event := range audit.Items {
			if event.Resource.ID == privateChart.ID {
				t.Fatalf("personal chart appeared in project configuration history: %+v", event)
			}
			if event.Resource.ID == chart.ID {
				entry = event
			}
		}
		if entry.ID == "" || entry.Type != eventType || entry.Resource.Type != "metric_chart" || entry.Resource.Revision != change.revision {
			t.Fatalf("configuration history lost %s or its chart revision: %+v", eventType, audit)
		}
		if change.action == "created" {
			// Fixture-only enrichment checks the read projection independently of the event writer.
			_, err = db.ExecContext(ctx, `UPDATE audit_events SET details=details||
				'{"query":{"search":"secret"},"display":{"type":"table"},"name":"private"}'::jsonb
				WHERE (tenant_id,project_id,id)=($1,$2,$3)`, admin.TenantID, project.ID, entry.ID)
			must(t, err)
		}
		detail, err := repo.Definition.ProjectConfigurationAuditEvent(ctx, definitionActorForAPITest(t, admin), project.ID, entry.ID)
		must(t, err)
		if detail.Resource != entry.Resource || len(detail.Details) != 4 || detail.Details["chartId"] != chart.ID ||
			detail.Details["ownerKind"] != "project_view" || detail.Details["ownerId"] != shared.ID || detail.Details["revision"] != change.revision {
			t.Fatalf("configuration audit detail did not project only safe chart metadata: %+v", detail)
		}
	}
	_, err = repo.Definition.ProjectConfigurationAudit(ctx, definitionActorForAPITest(t, collaborator), project.ID, definitionfixture.ProjectConfigurationAuditQuery{EventType: "project.metric_chart_created"})
	requireDomainError(t, err, http.StatusForbidden, "project_admin_required")
}
