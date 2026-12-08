package store_test

import (
	"database/sql"
	"errors"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"

	"ones.local/backend/internal/store"
	"ones.local/backend/internal/testworld/metricsfixture"
)

func TestPanoramaMetricChartRecycleBinOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := newDefinitionTestStore(db)
	owner := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID, RequestID: "panorama-chart-owner"}
	editor := store.Principal{TenantID: owner.TenantID, MemberID: "zhou", RequestID: "panorama-chart-editor"}
	reader := store.Principal{TenantID: owner.TenantID, MemberID: "lin"}
	outsider := store.Principal{TenantID: owner.TenantID, MemberID: "chen"}
	app := store.Principal{TenantID: owner.TenantID, AppID: "chart-recycle-app", InstallationID: "chart-recycle-installation"}
	foreign := otherTenantAdmin(t, db)
	space, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(owner), "指标图表回收空间")
	must(t, err)
	release := publishDefinitionFixture(t, repo, owner, space.ID, store.ProjectDefinition{
		Revision: 1, Types: []store.ProjectWorkItemType{{ID: "work", Key: "work", Name: "工作项"}},
	})
	project, err := createProjectFromDefinition(ctx, repo, owner, store.CreateProjectInput{
		Name: "指标图表回收来源", SpaceID: space.ID}, release.Revision)
	must(t, err)
	for _, actor := range []store.Principal{editor, reader, outsider} {
		_, err = definitionServiceForTest(repo).SetSpaceMember(ctx, definitionActorForTest(owner), space.ID, actor.MemberID, "member")
		must(t, err)
		_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(owner), project.ID, actor.MemberID, "viewer")
		must(t, err)
	}
	match, err := createRecordForTest(repo, ctx, owner, project.ID, store.CreateRecordInput{TypeID: "work", Title: "matched-fixture"}, "")
	must(t, err)
	_, err = createRecordForTest(repo, ctx, owner, project.ID, store.CreateRecordInput{TypeID: "work", Title: "another work item"}, "")
	must(t, err)
	viewInput := store.PanoramaViewInput{
		Name: "共享图表视图", SpaceID: space.ID, Visibility: "shared",
		Sources: []store.PanoramaViewSource{{ProjectID: project.ID, TypeID: "work"}},
		Access: &store.ViewAccessSettings{Mode: "restricted", Grants: []store.ViewAccessGrant{
			{MemberID: editor.MemberID, Role: "collaborator"}, {MemberID: reader.MemberID, Role: "viewer"},
		}},
	}
	view, err := viewsServiceForTest(repo).CreatePanoramaView(ctx, viewsActorForTest(owner), viewInput)
	must(t, err)
	viewInput.Name = "第二个共享视图"
	otherView, err := viewsServiceForTest(repo).CreatePanoramaView(ctx, viewsActorForTest(owner), viewInput)
	must(t, err)
	chartInput := store.MetricChartInput{Display: store.MetricChartDisplay{Type: "table"}, Query: store.PanoramaMetricQueryInput{
		Search: "matched-fixture", Measures: []store.PanoramaMetricMeasure{{ID: "count", Operation: "count"}},
	}}
	create := func(actor store.Principal, viewID, name string) store.MetricChart {
		t.Helper()
		input := chartInput
		input.Name = name
		chart, err := viewsServiceForTest(repo).CreatePanoramaMetricChart(ctx, viewsActorForTest(actor), viewID, input)
		must(t, err)
		return chart
	}
	first := create(editor, view.ID, "第一个回收图表")
	second := create(owner, view.ID, "第二个回收图表")
	live := create(owner, view.ID, "继续使用的图表")
	assertEntry := func(entry store.MetricChartRecycleBinEntry, chart store.MetricChart, deleter store.Principal, revision int64) {
		t.Helper()
		if entry.ID != chart.ID || entry.Name != chart.Name || entry.Owner != chart.Owner || entry.Revision != revision ||
			entry.DeletedAt.IsZero() || entry.DeletedByMemberID != deleter.MemberID {
			t.Fatalf("bad chart recycle metadata: %+v", entry)
		}
	}
	bin := func(actor store.Principal, viewID string, query store.RecordPageQuery) store.MetricChartRecycleBinPage {
		t.Helper()
		page, err := viewsServiceForTest(repo).PanoramaMetricChartRecycleBin(ctx, viewsActorForTest(actor), viewID, query)
		must(t, err)
		return page
	}
	if page := bin(editor, view.ID, store.RecordPageQuery{}); page.Items == nil || len(page.Items) != 0 {
		t.Fatalf("live charts appeared in recycle bin: %+v", page)
	}
	var lastReadRevision metricsfixture.PanoramaReadRevision
	assertQuery := func(chartRevision int64) {
		t.Helper()
		metrics, err := queryPanoramaMetricChart(repo, ctx, reader, view.ID, first.ID)
		must(t, err)
		lastReadRevision = metrics.ViewRevision
		if !metricsfixture.ValidPanoramaReadRevision(metrics.ViewRevision) || metrics.ChartRevision != chartRevision || len(metrics.Buckets) != 1 || metrics.Buckets[0].RowCount != 1 {
			t.Fatalf("stored chart lost its effect or revision: %+v", metrics)
		}
		page, err := drilldownPanoramaMetricChart(repo, ctx, reader, view.ID, first.ID, metricsfixture.PanoramaMetricDrilldownInput{
			ViewRevision: metrics.ViewRevision, ChartRevision: chartRevision, MeasureID: "count", Keys: []*string{},
		})
		must(t, err)
		if len(page.Items) != 1 || page.Items[0].Record.ID != match.ID || page.Items[0].Contribution != "1" {
			t.Fatalf("stored chart drilldown lost its original record: %+v", page)
		}
	}
	assertQuery(first.Revision)
	if first.Owner != (store.MetricChartOwner{Kind: "panorama_view", ID: view.ID}) || !store.ValidMetricChartID(first.ID) {
		t.Fatalf("chart lost its scoped owner or UUIDv7 identity: %+v", first)
	}
	_, err = viewsServiceForTest(repo).PanoramaMetricChart(ctx, viewsActorForTest(editor), otherView.ID, first.ID)
	requireDomainError(t, err, http.StatusNotFound, "metric_chart_not_found")
	_, err = queryPanoramaMetricChart(repo, ctx, editor, otherView.ID, first.ID)
	requireDomainError(t, err, http.StatusNotFound, "metric_chart_not_found")
	requireDomainError(t, viewsServiceForTest(repo).DeletePanoramaMetricChart(ctx, viewsActorForTest(editor), otherView.ID, first.ID, first.Revision), http.StatusNotFound, "metric_chart_not_found")
	assertMetricChartStorageScope(t, db, owner.TenantID, foreign.TenantID, otherView.ID, first)

	assertRollback := func(eventType string, mutate func() error) {
		t.Helper()
		const constraint = "test_fail_panorama_chart_recycle"
		_, err := db.ExecContext(ctx, `ALTER TABLE space_event_outbox ADD CONSTRAINT `+constraint+` CHECK (event_type <> '`+eventType+`') NOT VALID`)
		must(t, err)
		failure := mutate()
		_, err = db.ExecContext(ctx, `ALTER TABLE space_event_outbox DROP CONSTRAINT `+constraint)
		must(t, err)
		var residue int
		must(t, db.QueryRowContext(ctx, `SELECT count(*) FROM space_audit_events
			WHERE (tenant_id,space_id,resource_id,event_type)=($1,$2,$3,$4)`, owner.TenantID, space.ID, first.ID, eventType).Scan(&residue))
		if failure == nil || !strings.Contains(failure.Error(), constraint) || residue != 0 {
			t.Fatalf("forced outbox rejection left partial chart audit: %v / %d events", failure, residue)
		}
	}
	for _, denied := range []struct {
		actor  store.Principal
		status int
		code   string
	}{
		{reader, http.StatusForbidden, "space_admin_required"},
		{outsider, http.StatusNotFound, "panorama_view_not_found"},
		{foreign, http.StatusNotFound, "panorama_view_not_found"},
		{app, http.StatusForbidden, "application_operation_forbidden"},
	} {
		_, err = viewsServiceForTest(repo).PanoramaMetricChartRecycleBin(ctx, viewsActorForTest(denied.actor), view.ID, store.RecordPageQuery{})
		requireDomainError(t, err, denied.status, denied.code)
		_, err = viewsServiceForTest(repo).RestorePanoramaMetricChartFromRecycleBin(ctx, viewsActorForTest(denied.actor), view.ID, first.ID, first.Revision)
		requireDomainError(t, err, denied.status, denied.code)
	}
	requireDomainError(t, viewsServiceForTest(repo).DeletePanoramaMetricChart(ctx, viewsActorForTest(editor), view.ID, first.ID, first.Revision+1), http.StatusConflict, "stale_metric_chart_revision")
	assertRollback("space.metric_chart_deleted", func() error {
		return viewsServiceForTest(repo).DeletePanoramaMetricChart(ctx, viewsActorForTest(editor), view.ID, first.ID, first.Revision)
	})
	assertQuery(first.Revision)
	must(t, viewsServiceForTest(repo).DeletePanoramaMetricChart(ctx, viewsActorForTest(editor), view.ID, first.ID, first.Revision))
	must(t, viewsServiceForTest(repo).DeletePanoramaMetricChart(ctx, viewsActorForTest(owner), view.ID, second.ID, second.Revision))
	page := bin(editor, view.ID, store.RecordPageQuery{Limit: 1})
	if len(page.Items) != 1 || page.NextCursor == "" {
		t.Fatalf("chart recycle bin omitted pagination: %+v", page)
	}
	assertEntry(page.Items[0], second, owner, second.Revision+1)
	next := bin(editor, view.ID, store.RecordPageQuery{Limit: 1, Cursor: page.NextCursor})
	if len(next.Items) != 1 || next.NextCursor != "" {
		t.Fatalf("unexpected second recycle page: %+v", next)
	}
	assertEntry(next.Items[0], first, editor, first.Revision+1)
	_, err = viewsServiceForTest(repo).PanoramaMetricChartRecycleBin(ctx, viewsActorForTest(owner), view.ID, store.RecordPageQuery{Cursor: page.NextCursor})
	requireDomainError(t, err, http.StatusBadRequest, "invalid_cursor")
	_, err = viewsServiceForTest(repo).PanoramaMetricChartRecycleBin(ctx, viewsActorForTest(editor), otherView.ID, store.RecordPageQuery{Cursor: page.NextCursor})
	requireDomainError(t, err, http.StatusBadRequest, "invalid_cursor")
	_, err = viewsServiceForTest(repo).RestorePanoramaMetricChartFromRecycleBin(ctx, viewsActorForTest(editor), otherView.ID, first.ID, first.Revision+1)
	requireDomainError(t, err, http.StatusNotFound, "metric_chart_not_found")
	_, err = viewsServiceForTest(repo).RestorePanoramaMetricChartFromRecycleBin(ctx, viewsActorForTest(editor), view.ID, first.ID, first.Revision)
	requireDomainError(t, err, http.StatusConflict, "stale_metric_chart_revision")
	_, err = viewsServiceForTest(repo).PanoramaMetricChart(ctx, viewsActorForTest(reader), view.ID, first.ID)
	requireDomainError(t, err, http.StatusNotFound, "metric_chart_not_found")
	_, err = queryPanoramaMetricChart(repo, ctx, reader, view.ID, first.ID)
	requireDomainError(t, err, http.StatusNotFound, "metric_chart_not_found")
	_, err = drilldownPanoramaMetricChart(repo, ctx, reader, view.ID, first.ID, metricsfixture.PanoramaMetricDrilldownInput{
		ViewRevision: lastReadRevision, ChartRevision: first.Revision, MeasureID: "count", Keys: []*string{},
	})
	requireDomainError(t, err, http.StatusNotFound, "metric_chart_not_found")
	update := chartInput
	update.Name, update.Revision = "已回收图表不能直接修改", first.Revision+1
	_, err = viewsServiceForTest(repo).UpdatePanoramaMetricChart(ctx, viewsActorForTest(editor), view.ID, first.ID, update)
	requireDomainError(t, err, http.StatusNotFound, "metric_chart_not_found")
	requireDomainError(t, viewsServiceForTest(repo).DeletePanoramaMetricChart(ctx, viewsActorForTest(editor), view.ID, first.ID, first.Revision+1), http.StatusNotFound, "metric_chart_not_found")
	charts, err := viewsServiceForTest(repo).PanoramaMetricCharts(ctx, viewsActorForTest(reader), view.ID)
	must(t, err)
	if len(charts) != 1 || charts[0].ID != live.ID {
		t.Fatalf("a tombstone appeared in the ordinary chart list: %+v", charts)
	}

	currentView, err := viewsServiceForTest(repo).PanoramaView(ctx, viewsActorForTest(owner), view.ID)
	must(t, err)
	must(t, viewsServiceForTest(repo).DeletePanoramaView(ctx, viewsActorForTest(owner), view.ID, currentView.Revision))
	_, err = viewsServiceForTest(repo).PanoramaMetricChartRecycleBin(ctx, viewsActorForTest(editor), view.ID, store.RecordPageQuery{})
	requireDomainError(t, err, http.StatusNotFound, "panorama_view_not_found")
	_, err = viewsServiceForTest(repo).RestorePanoramaMetricChartFromRecycleBin(ctx, viewsActorForTest(owner), view.ID, first.ID, first.Revision+1)
	requireDomainError(t, err, http.StatusNotFound, "panorama_view_not_found")
	_, err = viewsServiceForTest(repo).PanoramaMetricChart(ctx, viewsActorForTest(owner), view.ID, live.ID)
	requireDomainError(t, err, http.StatusNotFound, "panorama_view_not_found")
	deletedViews, err := viewsServiceForTest(repo).PanoramaViewRecycleBin(ctx, viewsActorForTest(owner), space.ID, store.RecordPageQuery{})
	must(t, err)
	if len(deletedViews.Items) != 1 || deletedViews.Items[0].ID != view.ID {
		t.Fatalf("panorama tombstone is missing from the space recycle bin: %+v", deletedViews)
	}
	_, err = viewsServiceForTest(repo).RestorePanoramaViewFromRecycleBin(ctx, viewsActorForTest(owner), space.ID, view.ID, deletedViews.Items[0].Revision)
	must(t, err)
	if surviving, err := viewsServiceForTest(repo).PanoramaMetricChart(ctx, viewsActorForTest(reader), view.ID, live.ID); err != nil || surviving.Revision != live.Revision {
		t.Fatalf("view recovery lost the original live chart: %+v / %v", surviving, err)
	}
	if retained := bin(editor, view.ID, store.RecordPageQuery{}); len(retained.Items) != 2 {
		t.Fatalf("view recovery lost its original chart tombstones: %+v", retained)
	}
	assertRollback("space.metric_chart_restored", func() error {
		_, err := viewsServiceForTest(repo).RestorePanoramaMetricChartFromRecycleBin(ctx, viewsActorForTest(editor), view.ID, first.ID, first.Revision+1)
		return err
	})
	_, err = viewsServiceForTest(repo).PanoramaMetricChart(ctx, viewsActorForTest(editor), view.ID, first.ID)
	requireDomainError(t, err, http.StatusNotFound, "metric_chart_not_found")
	recovered, err := viewsServiceForTest(repo).RestorePanoramaMetricChartFromRecycleBin(ctx, viewsActorForTest(editor), view.ID, first.ID, first.Revision+1)
	must(t, err)
	assertEntry(recovered, first, editor, first.Revision+2)
	if !recovered.DeletedAt.Equal(next.Items[0].DeletedAt) {
		t.Fatalf("restore returned incorrect original deletion timestamp: %+v", recovered)
	}
	chart, err := viewsServiceForTest(repo).PanoramaMetricChart(ctx, viewsActorForTest(editor), view.ID, first.ID)
	must(t, err)
	if chart.Revision != recovered.Revision || chart.Owner != first.Owner ||
		!reflect.DeepEqual(chart.Query, first.Query) || !reflect.DeepEqual(chart.Display, first.Display) {
		t.Fatalf("chart definition changed after restoration: %+v", chart)
	}
	assertQuery(recovered.Revision)
	_, err = viewsServiceForTest(repo).UpdatePanoramaMetricChart(ctx, viewsActorForTest(editor), view.ID, first.ID, update)
	requireDomainError(t, err, http.StatusConflict, "stale_metric_chart_revision")

	// Seed the capacity boundary using a copy of a valid stored definition.
	// Only active charts count. Filling the final slot must leave the tombstone intact.
	_, err = db.ExecContext(ctx, `INSERT INTO metric_charts (tenant_id,owner_kind,panorama_view_id,id,name,revision,query_definition,display)
		SELECT c.tenant_id,c.owner_kind,c.panorama_view_id,('00000000-0000-7000-8000-'||lpad(to_hex(slot),12,'0'))::uuid,
			'容量图表 '||slot,1,c.query_definition,c.display
		FROM metric_charts c CROSS JOIN generate_series(1,47) slot
		WHERE (c.tenant_id,c.panorama_view_id,c.id)=($1,$2,$3)`, owner.TenantID, view.ID, live.ID)
	must(t, err)
	last := create(editor, view.ID, "最后一个活跃图表位置")
	_, err = viewsServiceForTest(repo).RestorePanoramaMetricChartFromRecycleBin(ctx, viewsActorForTest(editor), view.ID, second.ID, second.Revision+1)
	requireDomainError(t, err, http.StatusConflict, "metric_chart_limit")
	stillDeleted := bin(editor, view.ID, store.RecordPageQuery{})
	if len(stillDeleted.Items) != 1 {
		t.Fatalf("capacity failure changed recycle membership: %+v", stillDeleted)
	}
	assertEntry(stillDeleted.Items[0], second, owner, second.Revision+1)
	must(t, viewsServiceForTest(repo).DeletePanoramaMetricChart(ctx, viewsActorForTest(editor), view.ID, last.ID, last.Revision))
	spaceFreed, err := viewsServiceForTest(repo).RestorePanoramaMetricChartFromRecycleBin(ctx, viewsActorForTest(editor), view.ID, second.ID, second.Revision+1)
	must(t, err)
	assertEntry(spaceFreed, second, owner, second.Revision+2)

	var operations, exact int
	must(t, db.QueryRowContext(ctx, `SELECT count(*),count(*) FILTER (WHERE a.actor_member_id=$4 AND a.request_id=$5
		AND o.payload->'data'=a.details AND a.details=jsonb_build_object('chartId',$3::text,'ownerKind','panorama_view',
			'ownerId',$6::text,'revision',a.resource_revision)
		AND o.payload #>> '{resource,revision}'=a.resource_revision::text)
		FROM space_audit_events a JOIN space_event_outbox o ON (o.tenant_id,o.space_id,o.event_id)=(a.tenant_id,a.space_id,a.id)
		WHERE (a.tenant_id,a.space_id,a.resource_type,a.resource_id)=($1,$2,'metric_chart',$3)
		AND ((a.event_type='space.metric_chart_deleted' AND a.resource_revision=$7)
		OR (a.event_type='space.metric_chart_restored' AND a.resource_revision=$8))`, owner.TenantID, space.ID,
		first.ID, editor.MemberID, editor.RequestID, view.ID, first.Revision+1, recovered.Revision).Scan(&operations, &exact))
	if operations != 2 || exact != 2 {
		t.Fatalf("shared chart recycle lost audit or exposed query settings: %d/%d", operations, exact)
	}
	audit, err := definitionServiceForTest(repo).SpaceAudit(ctx, definitionActorForTest(owner), space.ID, store.SpaceAuditQuery{EventType: "space.metric_chart_restored"})
	must(t, err)
	if len(audit.Items) != 2 || audit.Items[1].Resource == nil || audit.Items[1].Resource.ID != first.ID {
		t.Fatalf("shared restore was omitted from space audit: %+v", audit)
	}
	detail, err := definitionServiceForTest(repo).SpaceAuditEvent(ctx, definitionActorForTest(owner), space.ID, audit.Items[1].ID)
	must(t, err)
	if len(detail.Details) != 4 || detail.Details["chartId"] != first.ID || detail.Details["ownerKind"] != "panorama_view" ||
		detail.Details["ownerId"] != view.ID || detail.Details["revision"] != recovered.Revision {
		t.Fatalf("chart restoration audit returned incorrect metadata: %+v", detail)
	}

	viewInput.Name, viewInput.Visibility, viewInput.Access = "个人图表视图", "private", nil
	private, err := viewsServiceForTest(repo).CreatePanoramaView(ctx, viewsActorForTest(editor), viewInput)
	must(t, err)
	privateChart := create(editor, private.ID, "个人图表")
	must(t, viewsServiceForTest(repo).DeletePanoramaMetricChart(ctx, viewsActorForTest(editor), private.ID, privateChart.ID, privateChart.Revision))
	_, err = viewsServiceForTest(repo).PanoramaMetricChartRecycleBin(ctx, viewsActorForTest(owner), private.ID, store.RecordPageQuery{})
	requireDomainError(t, err, http.StatusNotFound, "panorama_view_not_found")
	privateRestored, err := viewsServiceForTest(repo).RestorePanoramaMetricChartFromRecycleBin(ctx, viewsActorForTest(editor), private.ID, privateChart.ID, privateChart.Revision+1)
	must(t, err)
	assertEntry(privateRestored, privateChart, editor, privateChart.Revision+2)
	var privateEvents int
	must(t, db.QueryRowContext(ctx, `SELECT count(*) FROM space_audit_events
		WHERE (tenant_id,space_id,resource_id)=($1,$2,$3)`, owner.TenantID, space.ID, privateChart.ID).Scan(&privateEvents))
	if privateEvents != 0 {
		t.Fatalf("personal chart lifecycle leaked into the shared space audit: %d", privateEvents)
	}
	_, err = db.ExecContext(ctx, `DELETE FROM panorama_views WHERE (tenant_id,id)=($1,$2)`, owner.TenantID, view.ID)
	must(t, err)
	var owned, privateOwned int
	must(t, db.QueryRowContext(ctx, `SELECT count(*) FILTER (WHERE panorama_view_id=$2),count(*) FILTER (WHERE panorama_view_id=$3)
		FROM metric_charts WHERE tenant_id=$1`, owner.TenantID, view.ID, private.ID).Scan(&owned, &privateOwned))
	if owned != 0 || privateOwned != 1 {
		t.Fatalf("hard deleting the view should remove all its charts only: %d owned and %d unrelated", owned, privateOwned)
	}
}

func assertMetricChartStorageScope(t *testing.T, db *sql.DB, tenantID, foreignTenantID, otherViewID string, chart store.MetricChart) {
	t.Helper()
	const otherID = "00000000-0000-7000-8000-111111111111"
	const copyChart = `INSERT INTO metric_charts (tenant_id,owner_kind,panorama_view_id,id,name,revision,query_definition,display)
		SELECT $3,$4,$5,$6,c.name,c.revision,c.query_definition,c.display FROM metric_charts c WHERE (c.tenant_id,c.id)=($1,$2)`
	for _, fixture := range []struct {
		tenantID, kind, viewID, id string
		code, constraint           string
	}{
		{tenantID, "panorama_view", otherViewID, chart.ID, "23505", "metric_charts_pkey"},
		{foreignTenantID, "panorama_view", chart.Owner.ID, otherID, "23503", "metric_charts_panorama_view_fk"},
		{tenantID, "unrecognized", chart.Owner.ID, otherID, "23514", "metric_charts_owner_check"},
		{tenantID, "panorama_view", chart.Owner.ID, "00000000-0000-4000-8000-111111111111", "23514", "metric_charts_id_check"},
	} {
		_, err := db.ExecContext(t.Context(), copyChart, tenantID, chart.ID, fixture.tenantID, fixture.kind, fixture.viewID, fixture.id)
		var violation *pgconn.PgError
		if !errors.As(err, &violation) || violation.Code != fixture.code || violation.ConstraintName != fixture.constraint {
			t.Fatalf("metric chart storage did not enforce %s: %v", fixture.constraint, err)
		}
	}
}
