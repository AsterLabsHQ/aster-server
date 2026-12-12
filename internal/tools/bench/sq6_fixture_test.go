package bench

import (
	"database/sql"
	"os"
	"strings"
	"testing"
)

func TestSQ6SignoffScale(t *testing.T) {
	scale, err := ParseScale(" sq6 ")
	if err != nil {
		t.Fatal(err)
	}
	if scale != SQ6SignoffScale || scale.Projects != 50 || scale.TotalRecords != 2_000_000 || scale.LargestProjectRecords != 500_000 {
		t.Fatalf("unexpected SQ6 scale: %+v", scale)
	}
	counts := scale.ProjectRecordCounts()
	total := counts[0]
	for _, count := range counts[1:] {
		total += count
		if count != 30_612 && count != 30_613 {
			t.Fatalf("unexpected records in a secondary project: %d", count)
		}
	}
	if len(counts) != scale.Projects || counts[0] != 500_000 || total != 2_000_000 {
		t.Fatalf("unexpected SQ6 project counts: %v (total %d)", counts, total)
	}

	if _, err := LoadSQ6FixtureVolumes(t.Context(), nil, Manifest{ScaleName: ScaleM.Name}); err == nil {
		t.Fatal("legacy M fixture must be rejected for SQ6")
	}
}

func TestSQ6FixtureVolumesOnPostgres(t *testing.T) {
	dsn := os.Getenv("ONES_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set ONES_TEST_DATABASE_URL to run PostgreSQL SQ6 fixture test")
	}
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)

	ctx := t.Context()
	withSQL := func(query string) {
		t.Helper()
		if _, err := db.ExecContext(ctx, query); err != nil {
			t.Fatal(err)
		}
	}
	withSQL(`
		CREATE TEMP TABLE records (
			tenant_id text NOT NULL,
			project_id text NOT NULL,
			archived_at timestamptz,
			deleted_at timestamptz
		);
		INSERT INTO records VALUES
			('bench-tenant', 'first', NULL, NULL),
			('bench-tenant', 'first', now(), NULL),
			('bench-tenant', 'first', now(), now()),
			('bench-tenant', 'second', NULL, NULL),
			('bench-tenant', 'third', NULL, now()),
			('other-tenant', 'first', NULL, NULL)`)
	scale := Scale{Name: "TEST", Projects: 3, TotalRecords: 5, LargestProjectRecords: 3}
	manifest := Manifest{ScaleName: scale.Name, TenantID: "bench-tenant", ProjectIDs: []string{"first", "second", "third"}, LargestProjectID: "first"}

	volumes, err := loadSQ6FixtureVolumes(ctx, db, manifest, scale)
	if err != nil {
		t.Fatal(err)
	}
	want := SQ6FixtureVolumes{
		SingleProject: SQ6RecordVolume{Projects: 1, Total: 3, Active: 1, Archived: 1, Deleted: 1},
		MultiProject:  SQ6RecordVolume{Projects: 3, Total: 5, Active: 2, Archived: 1, Deleted: 2},
	}
	if volumes != want {
		t.Fatalf("fixture volumes = %+v, want %+v", volumes, want)
	}

	withSQL(`UPDATE records SET project_id = 'second' WHERE tenant_id = 'bench-tenant' AND project_id = 'third'`)
	if _, err := loadSQ6FixtureVolumes(ctx, db, manifest, scale); err == nil || !strings.Contains(err.Error(), `project "second" has 2 records, want 1`) {
		t.Fatalf("expected redistributed records to fail exact project count check, got %v", err)
	}

	withSQL(`UPDATE records SET project_id = 'unexpected' WHERE tenant_id = 'bench-tenant' AND project_id = 'second' AND deleted_at IS NOT NULL`)
	if _, err := loadSQ6FixtureVolumes(ctx, db, manifest, scale); err == nil || !strings.Contains(err.Error(), `unexpected project "unexpected"`) {
		t.Fatalf("expected unexpected project to fail project identity check, got %v", err)
	}
}
