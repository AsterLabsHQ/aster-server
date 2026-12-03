package bench

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"net/url"
	"os"
	"testing"
	"time"

	"github.com/google/uuid"
	_ "github.com/jackc/pgx/v5/stdlib"

	"ones.local/backend/internal/store"
)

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
		raw           string
		name          string
		members       int
		spaces        int
		projects      int
		totalRecords  int
		largestProj   int
		panoramaSrc   int
		planRows      int
		notifsPerMem  int
	}{
		{"S", "S", 200, 5, 50, 20_000, 5_000, 20, 500, 200},
		{"m", "M", 1_000, 20, 200, 200_000, 50_000, 100, 2_000, 1_000},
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

	if err := store.Migrate(ctx, db); err != nil {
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
	if run1.TenantID != run2.TenantID {
		t.Fatalf("same seed produced different tenant IDs: %s vs %s", run1.TenantID, run2.TenantID)
	}
	for tbl, n1 := range run1.RowCounts {
		if n2 := run2.RowCounts[tbl]; n1 != n2 {
			t.Fatalf("table %s row count differed across deterministic runs: %d vs %d", tbl, n1, n2)
		}
	}
}
