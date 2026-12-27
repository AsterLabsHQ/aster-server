package bench

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"net/url"
	"os"
	"reflect"
	"testing"
	"time"

	"github.com/google/uuid"
	_ "github.com/jackc/pgx/v5/stdlib"

	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
)

var tinyMultiTenantScale = Scale{
	Name: "TEST", Tenants: 2, Members: 24, Spaces: 4, Projects: 8, AutomationProjects: 8,
	TotalRecords: 480, LargestProjectRecords: 200, PanoramaSources: 8,
	PlanRows: 40, CommentsMax: 3, NotificationsPerMember: 12,
}

func TestValidateDSN(t *testing.T) {
	accepted := []string{
		"postgres://ones:ones_local@127.0.0.1:55432/ones_bench?sslmode=disable",
		"postgresql://ones:pass@localhost:5432/ones_bench",
		"host=127.0.0.1 port=55432 user=ones dbname=ones_bench sslmode=disable",
	}
	for _, dsn := range accepted {
		if err := ValidateDSN(dsn); err != nil {
			t.Fatalf("ValidateDSN(%q) unexpectedly failed: %v", dsn, err)
		}
	}

	rejected := []string{
		"",
		"postgres://ones:ones_local@127.0.0.1:55432/ones?sslmode=disable",
		"postgres://ones:ones_local@127.0.0.1:55432/ones_dev?sslmode=disable",
		"postgres://ones:ones_local@127.0.0.1:55432/ones_test?sslmode=disable",
		"postgres://ones:ones_local@127.0.0.1:55432/postgres?sslmode=disable",
		"host=127.0.0.1 dbname=ones_bench_extra",
	}
	for _, dsn := range rejected {
		err := ValidateDSN(dsn)
		if !errors.Is(err, ErrWrongDatabase) {
			t.Fatalf("ValidateDSN(%q) = %v, want ErrWrongDatabase", dsn, err)
		}
	}
}

func TestParseScaleAndProjectRecordCounts(t *testing.T) {
	for _, tc := range []struct {
		raw          string
		name         string
		members      int
		spaces       int
		projects     int
		totalRecords int
		largestProj  int
		panoramaSrc  int
		planRows     int
		notifsPerMem int
	}{
		{"S", "S", 200, 5, 50, 20_000, 5_000, 20, 500, 200},
		{"m", "M", 1_000, 20, 200, 200_000, 50_000, 100, 2_000, 1_000},
		{"m10", "M10", 1_000, 20, 200, 200_000, 50_000, 100, 2_000, 1_000},
		{"", "M", 1_000, 20, 200, 200_000, 50_000, 100, 2_000, 1_000},
		{"L", "L", 5_000, 50, 1_000, 1_000_000, 100_000, 200, 2_000, 2_000},
	} {
		s, err := ParseScale(tc.raw)
		if err != nil {
			t.Fatalf("ParseScale(%q) failed: %v", tc.raw, err)
		}
		if s.Name != tc.name || s.Members != tc.members || s.Spaces != tc.spaces ||
			s.Projects != tc.projects || s.TotalRecords != tc.totalRecords ||
			s.LargestProjectRecords != tc.largestProj || s.PanoramaSources != tc.panoramaSrc ||
			s.PlanRows != tc.planRows || s.NotificationsPerMember != tc.notifsPerMem {
			t.Fatalf("ParseScale(%q) = %+v", tc.raw, s)
		}
		counts := s.ProjectRecordCounts()
		if len(counts) != s.Projects || counts[0] != s.LargestProjectRecords {
			t.Fatalf("ProjectRecordCounts(%q): len=%d first=%d", tc.raw, len(counts), counts[0])
		}
		sum := 0
		for _, c := range counts {
			sum += c
		}
		if sum != s.TotalRecords {
			t.Fatalf("ProjectRecordCounts(%q) sum=%d, want %d", tc.raw, sum, s.TotalRecords)
		}
	}
	if _, err := ParseScale("XL"); err == nil {
		t.Fatal("expected ParseScale(XL) to fail")
	}
}

func TestDeterministicUUIDv7(t *testing.T) {
	g1 := newSeedRNG(42)
	g2 := newSeedRNG(42)
	for i := 0; i < 16; i++ {
		ts := benchBaseTime.Add(time.Duration(i) * time.Second)
		u1 := g1.nextUUIDv7(ts)
		u2 := g2.nextUUIDv7(ts)
		if u1 != u2 {
			t.Fatalf("iteration %d: %s != %s", i, u1, u2)
		}
		if u1.Version() != 7 {
			t.Fatalf("expected UUID version 7, got %d (%s)", u1.Version(), u1)
		}
		if u1.Variant() != uuid.RFC4122 {
			t.Fatalf("expected RFC4122 variant, got %v", u1.Variant())
		}
	}
}

func TestSeedDatabaseDeterminismAndVerificationOnPostgres(t *testing.T) {
	baseDSN := os.Getenv("ONES_TEST_DATABASE_URL")
	if baseDSN == "" {
		t.Skip("set ONES_TEST_DATABASE_URL to run PostgreSQL bench seed integration test")
	}

	// Confirm the public Seed entrypoint refuses ones_test.
	if _, err := Seed(context.Background(), baseDSN, SeedOptions{Scale: tinyTestScale, Seed: 42}); !errors.Is(err, ErrWrongDatabase) {
		t.Fatalf("Seed against ONES_TEST_DATABASE_URL = %v, want ErrWrongDatabase", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()

	var suffix [6]byte
	if _, err := rand.Read(suffix[:]); err != nil {
		t.Fatal(err)
	}
	schema := "bench_test_" + hex.EncodeToString(suffix[:])

	adminDB, err := sql.Open("pgx", baseDSN)
	if err != nil {
		t.Fatal(err)
	}
	defer adminDB.Close()
	if _, err := adminDB.ExecContext(ctx, `CREATE SCHEMA `+schema); err != nil {
		t.Fatalf("create temp schema: %v", err)
	}
	t.Cleanup(func() {
		_, _ = adminDB.ExecContext(context.Background(), `DROP SCHEMA IF EXISTS `+schema+` CASCADE`)
	})

	parsed, err := url.Parse(baseDSN)
	if err != nil {
		t.Fatal(err)
	}
	q := parsed.Query()
	q.Set("search_path", schema)
	parsed.RawQuery = q.Encode()

	db, err := sql.Open("pgx", parsed.String())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	if err := migrateBenchDB(ctx, db); err != nil {
		t.Fatalf("migrate temp schema: %v", err)
	}

	run1, err := seedDatabase(ctx, db, SeedOptions{
		Scale:  tinyTestScale,
		Seed:   42,
		Reset:  false,
		Verify: true,
	})
	if err != nil {
		t.Fatalf("first seedDatabase run failed: %v", err)
	}
	if !run1.VerificationPassed {
		t.Fatal("expected VerificationPassed=true on run 1")
	}
	if run1.RowCounts["records"] != int64(tinyTestScale.TotalRecords) {
		t.Fatalf("records count = %d, want %d", run1.RowCounts["records"], tinyTestScale.TotalRecords)
	}
	if run1.RowCounts["projects"] != int64(tinyTestScale.Projects) {
		t.Fatalf("projects count = %d, want %d", run1.RowCounts["projects"], tinyTestScale.Projects)
	}
	if run1.RowCounts["member_notifications"] != int64(tinyTestScale.Members*tinyTestScale.NotificationsPerMember) {
		t.Fatalf("member_notifications count = %d, want %d", run1.RowCounts["member_notifications"], tinyTestScale.Members*tinyTestScale.NotificationsPerMember)
	}
	if run1.RowCounts["record_hierarchy_links"] != 10 || run1.RowCounts["record_plan_revisions"] != 5 {
		t.Fatalf("unexpected deterministic tree fixture counts: hierarchy=%d plans=%d",
			run1.RowCounts["record_hierarchy_links"], run1.RowCounts["record_plan_revisions"])
	}

	run2, err := seedDatabase(ctx, db, SeedOptions{
		Scale:  tinyTestScale,
		Seed:   42,
		Reset:  false,
		Verify: true,
	})
	if err != nil {
		t.Fatalf("second seedDatabase run failed: %v", err)
	}
	if run1.Checksum != run2.Checksum {
		t.Fatalf("same seed produced different checksums: %s vs %s", run1.Checksum, run2.Checksum)
	}
	if len(run1.Tenants) != 1 || !reflect.DeepEqual(run1.Tenants, run2.Tenants) {
		t.Fatalf("same seed produced different tenant reports: %+v vs %+v", run1.Tenants, run2.Tenants)
	}
	if run1.Checksum != run1.Tenants[0].Checksum || run1.RowCounts["automation_rules"] != 8 {
		t.Fatal("single-tenant seed changed the checksum or automation budget")
	}
	for tbl, n1 := range run1.RowCounts {
		if n2 := run2.RowCounts[tbl]; n1 != n2 {
			t.Fatalf("table %s row count differed across deterministic runs: %d vs %d", tbl, n1, n2)
		}
	}
}

func TestM10PartitionsDatabaseTotals(t *testing.T) {
	if ScaleM10.Tenants != 10 {
		t.Fatalf("M10 must use ten tenants, got %d", ScaleM10.Tenants)
	}
	counts := ScaleM10.ProjectRecordCounts()
	for i := range ScaleM10.Tenants {
		s := ScaleM10.tenantScale(i)
		if s.Tenants != 1 || s.Projects != 20 || s.AutomationProjects != 5 || s.Members != 100 || s.Spaces != 2 ||
			s.PlanRows != 200 || s.PanoramaSources != 10 || s.NotificationsPerMember != 1_000 {
			t.Fatalf("wrong allocation for tenant %d: %+v", i, s)
		}
		largest := 5_000
		if i == 0 {
			largest = 50_000
		}
		if counts[i*20] != largest || s.TotalRecords != largest+10_500 {
			t.Fatalf("tenant %d has unexpected volume: %+v", i, s)
		}
		for j, n := range counts[i*20 : (i+1)*20] {
			if n <= 0 || (j > 0 && n >= largest) {
				t.Fatalf("tenant %d project %d has invalid volume %d", i, j, n)
			}
		}
	}
}

func TestM10TreeAndScheduleTotals(t *testing.T) {
	single := Manifest{ScaleName: ScaleM.Name}.treeShape()
	for _, seed := range []int64{42, 137} {
		var links, revisions int
		for i := range ScaleM10.Tenants {
			m := Manifest{ScaleName: ScaleM10.Name, Seed: seed, TenantSlug: tenantSlug(ScaleM10.Name, seed, i, ScaleM10.Tenants)}
			shape := m.treeShape()
			want := 120
			if i == 0 {
				want = 134
			}
			if shape.childCount() != want || shape.wideChildren != 80 || shape.childPage != 50 ||
				shape.rootPage != 20 || shape.normalChildren != 2 || shape.roots <= shape.rootPage {
				t.Fatalf("unexpected tree shape for %s: %+v", m.TenantSlug, shape)
			}
			links += shape.childCount()
			revisions += shape.childCount() / 2
		}
		if links != 1214 || links != single.childCount() || revisions != 607 {
			t.Fatalf("M10 totals changed for seed %d: links=%d revisions=%d", seed, links, revisions)
		}
	}
}

func TestMultiTenantSeedAndManifestOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	opts := SeedOptions{Scale: tinyMultiTenantScale, Seed: 42, Verify: true}
	var previous SeedReport
	for pass := range 2 {
		report, err := seedDatabase(ctx, db, opts)
		if err != nil {
			t.Fatal(err)
		}
		if !report.VerificationPassed || len(report.Tenants) != 2 ||
			report.RowCounts["records"] != 480 || report.RowCounts["projects"] != 8 ||
			report.RowCounts["record_hierarchy_links"] != 20 || report.RowCounts["record_plan_revisions"] != 10 ||
			report.RowCounts["member_notifications"] != 288 || report.RowCounts["automation_rules"] != 16 {
			t.Fatalf("unexpected report: %+v", report)
		}
		if pass > 0 && (report.Checksum != previous.Checksum || !reflect.DeepEqual(report.Tenants, previous.Tenants)) {
			t.Fatalf("same seed changed the tenant data: %+v vs %+v", report.Tenants, previous.Tenants)
		}
		previous = report
	}
	manifests, err := LoadManifests(ctx, db)
	if err != nil || len(manifests) != 2 {
		t.Fatalf("loaded %d manifests, err=%v", len(manifests), err)
	}
	for i, m := range manifests {
		tenant := previous.Tenants[i]
		var policies, charts int64
		if err := db.QueryRowContext(ctx, `SELECT
            (SELECT count(*) FROM spaces s JOIN space_access_policies p ON (p.tenant_id,p.space_id)=(s.tenant_id,s.id)
                WHERE s.tenant_id=$1 AND p.revision=1),
            (SELECT count(*) FROM metric_charts WHERE tenant_id=$1 AND query_definition->>'object'='work_item')`,
			tenant.TenantID).Scan(&policies, &charts); err != nil {
			t.Fatal(err)
		}
		if policies != tenant.RowCounts["spaces"] || charts == 0 || charts != tenant.RowCounts["metric_charts"] {
			t.Fatalf("tenant %d has %d initial access policies and %d work item charts", i, policies, charts)
		}
		if m.Seed != opts.Seed || m.ScaleName != opts.Scale.Name || m.TenantID != tenant.TenantID ||
			m.TenantSlug != tenant.TenantSlug || m.TenantSlug != []string{"bench-test-s42-t01", "bench-test-s42-t02"}[i] ||
			m.Admin.TenantID() != m.TenantID || m.RestrictedMember.TenantID() != m.TenantID || m.App.TenantID() != m.TenantID ||
			len(m.ProjectIDs) != 4 || len(m.AutomationProjectIDs) != 4 || len(m.MemberIDs) != 12 || len(m.SpaceIDs) != 2 || m.PanoramaSourceCount != 4 {
			t.Fatalf("invalid manifest for tenant %d (%s)", i, m.TenantSlug)
		}
		if tenant.RowCounts["records"] != int64(opts.Scale.tenantScale(i).TotalRecords) || tenant.RowCounts["member_notifications"] != 144 {
			t.Fatalf("wrong tenant counts: %+v", tenant)
		}
	}
	a, b := manifests[0], manifests[1]
	if a.TenantID == b.TenantID || a.LargestProjectID != b.LargestProjectID || a.DetailRecordID == b.DetailRecordID ||
		a.AdminToken() == b.AdminToken() || a.RestrictedMemberToken() == b.RestrictedMemberToken() || a.AppToken() == b.AppToken() {
		t.Fatal("tenant-local targets must use distinct tenant identities, tokens and records")
	}
	if _, err := LoadManifest(ctx, db, ""); err == nil {
		t.Fatal("multi-tenant fixture was implicitly narrowed to one tenant")
	}
}
