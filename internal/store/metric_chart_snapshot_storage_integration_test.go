package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/stdlib"

	"ones.local/backend/internal/testworld/viewsfixture"
	"ones.local/backend/internal/viewskit"
)

func TestMetricSnapshotStorageOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openMetricSnapshotStorageTestDB(t)
	repo := New(db)
	viewsSvc := ViewsServiceForTest(repo)
	actor := Principal{TenantID: DemoTenantID, MemberID: DemoMemberID}
	viewInput := ViewInput{Name: "快照存储测试", Mode: "list", Visibility: "shared"}
	view, err := viewsSvc.CreateView(ctx, ViewsActor(actor), DemoProjectID, viewInput)
	requireMetricSnapshotStorageOK(t, err)
	chart, err := viewsSvc.CreateProjectViewMetricChart(ctx, ViewsActor(actor), DemoProjectID, view.ID, MetricChartInput{
		Name: "工作项数量", Display: MetricChartDisplay{Type: "table"},
		Query: PanoramaMetricQueryInput{Measures: []PanoramaMetricMeasure{{ID: "count", Operation: "count"}}},
	})
	requireMetricSnapshotStorageOK(t, err)
	var spaceID string
	requireMetricSnapshotStorageOK(t, db.QueryRowContext(ctx, `SELECT space_id FROM projects WHERE (tenant_id,id)=($1,$2)`,
		actor.TenantID, DemoProjectID).Scan(&spaceID))
	scope := metricSnapshotScope{Ref: MetricChartRef{Kind: metricChartProjectViewOwner, ProjectID: DemoProjectID,
		ChartID: chart.ID, ViewID: view.ID}, ProjectID: DemoProjectID, SpaceID: spaceID}
	proofJSON, err := json.Marshal(metricSnapshotProof{
		ProjectIDs: []string{DemoProjectID},
		Fields:     []metricSnapshotField{},
		Records:    []metricSnapshotRecord{},
		Nodes:      []metricSnapshotNode{},
	})
	requireMetricSnapshotStorageOK(t, err)
	capture := viewskit.SnapshotCalculation{ChartRevision: chart.Revision, SourceScope: "scope", QueryScope: "query",
		Result:    MetricChartSnapshotResult{Display: MetricChartDisplay{Type: "table"}},
		ProofJSON: proofJSON}
	streamID, err := newSystemID()
	requireMetricSnapshotStorageOK(t, err)
	_, err = db.ExecContext(ctx, `INSERT INTO metric_chart_snapshot_streams (tenant_id,id,owner_kind,saved_chart_id,write_revision)
		VALUES ($1,$2,'metric_board',$3,1)`, actor.TenantID, streamID, chart.ID)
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
	write := func(tx *sql.Tx, scope metricSnapshotScope) MetricChartSnapshot {
		t.Helper()
		item, err := viewsfixture.PersistMetricSnapshotTx(ctx, tx, actor.TenantID, scope, actor.MemberID, capture)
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
	if rows, err := listMetricSnapshots(ctx, stale, actor.TenantID, scope); err != nil || len(rows) != maxMetricChartSnapshots-1 {
		t.Fatalf("could not establish the stale concurrent refresh snapshot: %v, %v", len(rows), err)
	}
	first := begin()
	write(first, scope)
	requireMetricSnapshotStorageOK(t, first.Commit())
	_, err = viewsfixture.PersistMetricSnapshotTx(ctx, stale, actor.TenantID, scope, actor.MemberID, capture)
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
	rows, err := listMetricSnapshots(ctx, read, actor.TenantID, scope)
	requireMetricSnapshotStorageOK(t, err)
	if len(rows) != maxMetricChartSnapshots || rows[0].ID != retained.ID || rows[0].Result != nil || rows[0].Scope != scope {
		t.Fatalf("retention, rollback, or metadata-only history failed: %+v", rows)
	}
	latest, err := latestMetricSnapshot(ctx, read, actor.TenantID, scope)
	requireMetricSnapshotStorageOK(t, err)
	if latest.ID != retained.ID || latest.Result == nil || latest.Result.Buckets == nil || latest.Result.Display.Type != "table" {
		t.Fatalf("latest snapshot lost its payload: %+v", latest)
	}
	if len(latest.Proof.ProjectIDs) != 1 || latest.Proof.ProjectIDs[0] != DemoProjectID {
		t.Fatalf("latest snapshot lost its source witness: %+v", latest.Proof)
	}
	if _, err := loadMetricSnapshot(ctx, read, actor.TenantID, rolledBack.ID); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("aborted snapshot was visible: %v", err)
	}
	if _, err := loadMetricSnapshot(ctx, read, "other-tenant", retained.ID); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("snapshot ID crossed tenant scope: %v", err)
	}
	wrongOwner := scope
	wrongOwner.Ref.ViewID = "other-view"
	if _, err := latestMetricSnapshot(ctx, read, actor.TenantID, wrongOwner); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("saved snapshot matched a different view: %v", err)
	}
	if _, err := viewsfixture.PersistMetricSnapshotTx(ctx, read, actor.TenantID, wrongOwner, actor.MemberID, capture); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("different saved owner could change snapshot retention: %v", err)
	}
	requireMetricSnapshotStorageOK(t, read.Commit())

	var capturedBy string
	requireMetricSnapshotStorageOK(t, db.QueryRowContext(ctx, `SELECT captured_by_member_id FROM metric_chart_snapshots WHERE (tenant_id,id)=($1,$2)`,
		actor.TenantID, retained.ID).Scan(&capturedBy))
	if capturedBy != actor.MemberID {
		t.Fatalf("snapshot lost the initiating member: %q", capturedBy)
	}
	_, err = db.ExecContext(ctx, `DELETE FROM metric_charts WHERE (tenant_id,id)=($1,$2)`, actor.TenantID, chart.ID)
	requireMetricSnapshotStorageOK(t, err)
	read = begin()
	if _, err := loadMetricSnapshot(ctx, read, actor.TenantID, retained.ID); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("snapshot retained after hard deletion of saved chart: %v", err)
	}
	requireMetricSnapshotStorageOK(t, read.Commit())

	var detailChartID, firstAnchor, secondAnchor, differentTypeAnchor string
	for i, target := range []*string{&firstAnchor, &secondAnchor} {
		requireMetricSnapshotStorageOK(t, db.QueryRowContext(ctx, `SELECT id FROM records WHERE (tenant_id,project_id,type_id)=($1,$2,'shot') ORDER BY id OFFSET $3 LIMIT 1`,
			actor.TenantID, DemoProjectID, i).Scan(target))
	}
	requireMetricSnapshotStorageOK(t, db.QueryRowContext(ctx, `SELECT id FROM records WHERE (tenant_id,project_id,type_id)=($1,$2,'asset') LIMIT 1`,
		actor.TenantID, DemoProjectID).Scan(&differentTypeAnchor))
	detailChartID, err = newSystemID()
	requireMetricSnapshotStorageOK(t, err)
	_, err = db.ExecContext(ctx, `INSERT INTO project_type_detail_chart_ids (tenant_id,id,project_id,type_id,chart_key)
		VALUES ($1,$2,$3,'shot','record-count')`, actor.TenantID, detailChartID, DemoProjectID)
	requireMetricSnapshotStorageOK(t, err)
	detail := metricSnapshotScope{Ref: MetricChartRef{Kind: metricChartDetailOwner, ProjectID: DemoProjectID,
		ChartID: detailChartID, RecordID: firstAnchor}, ProjectID: DemoProjectID, SpaceID: spaceID, AnchorTypeID: "shot"}
	detailWrite := begin()
	firstDetail := write(detailWrite, detail)
	detail.Ref.RecordID = secondAnchor
	secondDetail := write(detailWrite, detail)
	requireMetricSnapshotStorageOK(t, detailWrite.Commit())
	read = begin()
	rows, err = listMetricSnapshots(ctx, read, actor.TenantID, detail)
	requireMetricSnapshotStorageOK(t, err)
	if len(rows) != 1 || rows[0].ID != secondDetail.ID || rows[0].Scope != detail {
		t.Fatalf("detail snapshot list leaked another anchor: %+v", rows)
	}
	loaded, err := loadMetricSnapshot(ctx, read, actor.TenantID, firstDetail.ID)
	requireMetricSnapshotStorageOK(t, err)
	if loaded.Scope.Ref.RecordID != firstAnchor || loaded.Scope.AnchorTypeID != "shot" || loaded.Scope.SpaceID != spaceID {
		t.Fatalf("snapshot did not recover its exact anchor: %+v", loaded.Scope)
	}
	requireMetricSnapshotStorageOK(t, read.Commit())
	bad := begin()
	detail.Ref.RecordID = differentTypeAnchor
	_, err = viewsfixture.PersistMetricSnapshotTx(ctx, bad, actor.TenantID, detail, actor.MemberID, capture)
	if !errors.As(err, &sqlError) || sqlError.ConstraintName != "metric_chart_snapshot_streams_anchor_fk" {
		t.Fatalf("detail snapshot accepted an anchor of a different type: %v", err)
	}
	requireMetricSnapshotStorageOK(t, bad.Rollback())
	bad = begin()
	detail.AnchorTypeID = "asset"
	_, err = viewsfixture.PersistMetricSnapshotTx(ctx, bad, actor.TenantID, detail, actor.MemberID, capture)
	if !errors.As(err, &sqlError) || sqlError.ConstraintName != "metric_chart_snapshot_streams_detail_chart_fk" {
		t.Fatalf("detail snapshot accepted another type's chart: %v", err)
	}
	requireMetricSnapshotStorageOK(t, bad.Rollback())
}

func openMetricSnapshotStorageTestDB(t *testing.T) *sql.DB {
	t.Helper()
	dsn := os.Getenv("ONES_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set ONES_TEST_DATABASE_URL to enable the PostgreSQL integration test")
	}
	cfg, err := pgx.ParseConfig(dsn)
	requireMetricSnapshotStorageOK(t, err)
	admin := stdlib.OpenDB(*cfg)
	t.Cleanup(func() { requireMetricSnapshotStorageOK(t, admin.Close()) })
	id, err := newSystemID()
	requireMetricSnapshotStorageOK(t, err)
	schema := pgx.Identifier{"ones_snapshot_" + id}.Sanitize()
	_, err = admin.ExecContext(t.Context(), "CREATE SCHEMA "+schema)
	requireMetricSnapshotStorageOK(t, err)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		_, err := admin.ExecContext(ctx, "DROP SCHEMA "+schema+" CASCADE")
		if err != nil {
			t.Error(err)
		}
	})
	cfg.RuntimeParams["search_path"] = schema
	db := stdlib.OpenDB(*cfg)
	t.Cleanup(func() { requireMetricSnapshotStorageOK(t, db.Close()) })
	requireMetricSnapshotStorageOK(t, Migrate(t.Context(), db))
	requireMetricSnapshotStorageOK(t, SeedDemo(t.Context(), db))
	return db
}

func requireMetricSnapshotStorageOK(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}
