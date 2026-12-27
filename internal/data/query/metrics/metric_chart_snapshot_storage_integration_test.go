package metrics

import (
	"database/sql"
	"errors"
	"os"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/AsterLabsHQ/aster-server/internal/biz/id"
	metricsquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/metrics"
	viewsmodel "github.com/AsterLabsHQ/aster-server/internal/biz/views/model"
	platformschema "github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/viewsfixture"
)

func TestMain(m *testing.M) {
	os.Exit(pgfixture.Run(m))
}

func TestMetricSnapshotStorageOnPostgres(t *testing.T) {
	const maxMetricChartSnapshots = 12
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	requireMetricSnapshotStorageOK(t, platformschema.SeedDemo(ctx, db))
	tenantID, projectID, memberID := platformschema.DemoTenantID, platformschema.DemoProjectID, platformschema.DemoMemberID
	const viewID = "metric-snapshot-storage"
	const chartRevision = 1
	chartID, err := id.NewString()
	requireMetricSnapshotStorageOK(t, err)
	_, err = db.ExecContext(ctx, `INSERT INTO project_views (tenant_id,project_id,id,created_by_member_id,visibility,revision,settings)
		VALUES ($1,$2,$3,$4,'shared',1,'{"scope":"condition","name":"Snapshot fixture","mode":"list","visibility":"shared","criteriaAudience":"view_readers"}')`,
		tenantID, projectID, viewID, memberID)
	requireMetricSnapshotStorageOK(t, err)
	_, err = db.ExecContext(ctx, `INSERT INTO metric_charts (tenant_id,id,owner_kind,project_id,project_view_id,name,revision,query_definition,display)
		VALUES ($1,$2,'project_view',$3,$4,'Snapshot fixture',1,'{"object":"work_item","measures":[{"id":"count","operation":"count"}]}','{"type":"table"}')`,
		tenantID, chartID, projectID, viewID)
	requireMetricSnapshotStorageOK(t, err)
	var spaceID string
	requireMetricSnapshotStorageOK(t, db.QueryRowContext(ctx, `SELECT space_id FROM projects WHERE (tenant_id,id)=($1,$2)`,
		tenantID, projectID).Scan(&spaceID))
	scope := metricSnapshotScope{Ref: metricsquery.MetricChartRef{Kind: metricChartProjectViewOwner, ProjectID: projectID,
		ChartID: chartID, ViewID: viewID}, ProjectID: projectID, SpaceID: spaceID}
	capture := viewsmodel.SnapshotCalculation{ChartRevision: chartRevision, SourceScope: "scope", QueryScope: "query",
		Result:    metricsquery.MetricChartSnapshotResult{Display: metricsquery.MetricChartDisplay{Type: "table"}},
		ProofJSON: []byte(`{"projectIds":["` + projectID + `"],"fields":[],"keys":[],"records":[],"nodes":[]}`)}
	streamID, err := id.NewString()
	requireMetricSnapshotStorageOK(t, err)
	_, err = db.ExecContext(ctx, `INSERT INTO metric_chart_snapshot_streams (tenant_id,id,owner_kind,saved_chart_id,write_revision)
		VALUES ($1,$2,'metric_board',$3,1)`, tenantID, streamID, chartID)
	var sqlError *pgconn.PgError
	if !errors.As(err, &sqlError) || sqlError.ConstraintName != "metric_chart_snapshot_streams_saved_chart_fk" {
		t.Fatalf("saved chart snapshot was allowed with a different owner kind: %v", err)
	}
	begin := func() *sql.Tx {
		t.Helper()
		tx, err := db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead})
		requireMetricSnapshotStorageOK(t, err)
		t.Cleanup(func() { _ = tx.Rollback() })
		return tx
	}
	write := func(tx *sql.Tx, scope metricSnapshotScope) viewsmodel.MetricChartSnapshot {
		t.Helper()
		item, err := viewsfixture.PersistMetricSnapshotTx(ctx, tx, tenantID, viewsmodel.SnapshotScope(scope), memberID, capture)
		requireMetricSnapshotStorageOK(t, err)
		if !ValidMetricChartSnapshotID(item.ID) || item.CapturedAt.IsZero() || item.Chart != scope.Ref {
			t.Fatalf("unexpected snapshot identity: %+v", item)
		}
		return item
	}
	for range maxMetricChartSnapshots - 1 {
		tx := begin()
		write(tx, scope)
		requireMetricSnapshotStorageOK(t, tx.Commit())
	}
	stale := begin()
	if rows, err := listMetricSnapshots(ctx, stale, tenantID, scope); err != nil || len(rows) != maxMetricChartSnapshots-1 {
		t.Fatalf("could not establish the stale concurrent refresh snapshot: %v, %v", len(rows), err)
	}
	first := begin()
	write(first, scope)
	requireMetricSnapshotStorageOK(t, first.Commit())
	_, err = viewsfixture.PersistMetricSnapshotTx(ctx, stale, tenantID, viewsmodel.SnapshotScope(scope), memberID, capture)
	if !errors.As(err, &sqlError) || sqlError.Code != "40001" {
		t.Fatalf("repeatable-read writer did not detect the stale stream revision: %v", err)
	}
	requireMetricSnapshotStorageOK(t, stale.Rollback())
	retry := begin()
	retained := write(retry, scope)
	requireMetricSnapshotStorageOK(t, retry.Commit())

	aborted := begin()
	rolledBack := write(aborted, scope)
	requireMetricSnapshotStorageOK(t, aborted.Rollback())
	read := begin()
	rows, err := listMetricSnapshots(ctx, read, tenantID, scope)
	requireMetricSnapshotStorageOK(t, err)
	if len(rows) != maxMetricChartSnapshots || rows[0].ID != retained.ID || rows[0].Result != nil || rows[0].Scope != scope {
		t.Fatalf("retention, rollback, or metadata-only history failed: %+v", rows)
	}
	latest, err := latestMetricSnapshot(ctx, read, tenantID, scope)
	requireMetricSnapshotStorageOK(t, err)
	if latest.ID != retained.ID || latest.Result == nil || latest.Result.Buckets == nil || latest.Result.Display.Type != "table" {
		t.Fatalf("latest snapshot lost its payload: %+v", latest)
	}
	if len(latest.Proof.ProjectIDs) != 1 || latest.Proof.ProjectIDs[0] != projectID {
		t.Fatalf("latest snapshot lost its source witness: %+v", latest.Proof)
	}
	if _, err := loadMetricSnapshot(ctx, read, tenantID, rolledBack.ID); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("aborted snapshot was visible: %v", err)
	}
	if _, err := loadMetricSnapshot(ctx, read, "other-tenant", retained.ID); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("snapshot ID crossed tenant scope: %v", err)
	}
	wrongOwner := scope
	wrongOwner.Ref.ViewID = "other-view"
	if _, err := latestMetricSnapshot(ctx, read, tenantID, wrongOwner); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("saved snapshot matched a different view: %v", err)
	}
	if _, err := viewsfixture.PersistMetricSnapshotTx(ctx, read, tenantID, viewsmodel.SnapshotScope(wrongOwner), memberID, capture); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("different saved owner could change snapshot retention: %v", err)
	}
	requireMetricSnapshotStorageOK(t, read.Commit())

	var capturedBy string
	requireMetricSnapshotStorageOK(t, db.QueryRowContext(ctx, `SELECT captured_by_member_id FROM metric_chart_snapshots WHERE (tenant_id,id)=($1,$2)`,
		tenantID, retained.ID).Scan(&capturedBy))
	if capturedBy != memberID {
		t.Fatalf("snapshot lost the initiating member: %q", capturedBy)
	}
	_, err = db.ExecContext(ctx, `DELETE FROM metric_charts WHERE (tenant_id,id)=($1,$2)`, tenantID, chartID)
	requireMetricSnapshotStorageOK(t, err)
	read = begin()
	if _, err := loadMetricSnapshot(ctx, read, tenantID, retained.ID); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("snapshot retained after hard deletion of saved chart: %v", err)
	}
	requireMetricSnapshotStorageOK(t, read.Commit())

	var detailChartID, firstAnchor, secondAnchor, differentTypeAnchor string
	for i, target := range []*string{&firstAnchor, &secondAnchor} {
		requireMetricSnapshotStorageOK(t, db.QueryRowContext(ctx, `SELECT id FROM records WHERE (tenant_id,project_id,type_id)=($1,$2,'shot') ORDER BY id OFFSET $3 LIMIT 1`,
			tenantID, projectID, i).Scan(target))
	}
	requireMetricSnapshotStorageOK(t, db.QueryRowContext(ctx, `SELECT id FROM records WHERE (tenant_id,project_id,type_id)=($1,$2,'asset') LIMIT 1`,
		tenantID, projectID).Scan(&differentTypeAnchor))
	detailChartID, err = id.NewString()
	requireMetricSnapshotStorageOK(t, err)
	_, err = db.ExecContext(ctx, `INSERT INTO project_type_detail_chart_ids (tenant_id,id,project_id,type_id,chart_key)
		VALUES ($1,$2,$3,'shot','record-count')`, tenantID, detailChartID, projectID)
	requireMetricSnapshotStorageOK(t, err)
	detail := metricSnapshotScope{Ref: metricsquery.MetricChartRef{Kind: metricChartDetailOwner, ProjectID: projectID,
		ChartID: detailChartID, RecordID: firstAnchor}, ProjectID: projectID, SpaceID: spaceID, AnchorTypeID: "shot"}
	detailWrite := begin()
	firstDetail := write(detailWrite, detail)
	detail.Ref.RecordID = secondAnchor
	secondDetail := write(detailWrite, detail)
	requireMetricSnapshotStorageOK(t, detailWrite.Commit())
	read = begin()
	rows, err = listMetricSnapshots(ctx, read, tenantID, detail)
	requireMetricSnapshotStorageOK(t, err)
	if len(rows) != 1 || rows[0].ID != secondDetail.ID || rows[0].Scope != detail {
		t.Fatalf("detail snapshot list leaked another anchor: %+v", rows)
	}
	loaded, err := loadMetricSnapshot(ctx, read, tenantID, firstDetail.ID)
	requireMetricSnapshotStorageOK(t, err)
	if loaded.Scope.Ref.RecordID != firstAnchor || loaded.Scope.AnchorTypeID != "shot" || loaded.Scope.SpaceID != spaceID {
		t.Fatalf("snapshot did not recover its exact anchor: %+v", loaded.Scope)
	}
	requireMetricSnapshotStorageOK(t, read.Commit())
	bad := begin()
	detail.Ref.RecordID = differentTypeAnchor
	_, err = viewsfixture.PersistMetricSnapshotTx(ctx, bad, tenantID, viewsmodel.SnapshotScope(detail), memberID, capture)
	if !errors.As(err, &sqlError) || sqlError.ConstraintName != "metric_chart_snapshot_streams_anchor_fk" {
		t.Fatalf("detail snapshot accepted an anchor of a different type: %v", err)
	}
	requireMetricSnapshotStorageOK(t, bad.Rollback())
	bad = begin()
	detail.AnchorTypeID = "asset"
	_, err = viewsfixture.PersistMetricSnapshotTx(ctx, bad, tenantID, viewsmodel.SnapshotScope(detail), memberID, capture)
	if !errors.As(err, &sqlError) || sqlError.ConstraintName != "metric_chart_snapshot_streams_detail_chart_fk" {
		t.Fatalf("detail snapshot accepted another type's chart: %v", err)
	}
	requireMetricSnapshotStorageOK(t, bad.Rollback())
}

func requireMetricSnapshotStorageOK(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}
