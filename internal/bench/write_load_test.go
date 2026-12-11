package bench

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	_ "github.com/jackc/pgx/v5/stdlib"
)

func TestRunWriteBenchEndToEndOnPostgres(t *testing.T) {
	baseDSN := os.Getenv("ONES_TEST_DATABASE_URL")
	if baseDSN == "" {
		t.Skip("set ONES_TEST_DATABASE_URL to run PostgreSQL write load integration test")
	}

	// Public RunWriteBench must refuse ones_test.
	if _, err := RunWriteBench(context.Background(), baseDSN, WriteBenchOptions{}); !errors.Is(err, ErrWrongDatabase) {
		t.Fatalf("RunWriteBench against ONES_TEST_DATABASE_URL = %v, want ErrWrongDatabase", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()

	db := openSeededBenchTestSchema(t, ctx, baseDSN, 11)

	report, err := runWriteBenchOnDB(ctx, db, WriteBenchOptions{
		Duration:          2 * time.Second,
		DrainTimeout:      30 * time.Second,
		SingleWriters:     4,
		MultiWriters:      8,
		MultiProjectCount: 4,
		GitCommit:         "writetest",
	})
	if err != nil {
		t.Fatalf("runWriteBenchOnDB failed: %v", err)
	}
	if len(report.Scenarios) != 2 {
		t.Fatalf("expected 2 write scenarios, got %d", len(report.Scenarios))
	}
	for _, sc := range report.Scenarios {
		if sc.Deadlocks != 0 {
			t.Fatalf("scenario %s had %d deadlocks: %v", sc.Name, sc.Deadlocks, sc.SampleErrors)
		}
		if sc.UnexpectedErrors != 0 {
			t.Fatalf("scenario %s had %d unexpected errors: %v", sc.Name, sc.UnexpectedErrors, sc.SampleErrors)
		}
		if sc.TotalSucceeded == 0 {
			t.Fatalf("scenario %s had 0 succeeded writes", sc.Name)
		}
		if !sc.Reconciliation.Reconciled {
			t.Fatalf("scenario %s failed reconciliation: %+v", sc.Name, sc.Reconciliation)
		}
	}

	outPrefix := filepath.Join(t.TempDir(), "2026-12-02-write")
	mdPath, jsonPath, err := WriteWriteBenchReport(outPrefix, report)
	if err != nil {
		t.Fatalf("WriteWriteBenchReport failed: %v", err)
	}
	mdRaw, err := os.ReadFile(mdPath)
	if err != nil || !strings.Contains(string(mdRaw), "并发写入压测报告") || !strings.Contains(string(mdRaw), "writetest") {
		t.Fatalf("unexpected write markdown report: err=%v len=%d", err, len(mdRaw))
	}
	jsonRaw, err := os.ReadFile(jsonPath)
	if err != nil || !strings.Contains(string(jsonRaw), `"gitCommit": "writetest"`) {
		t.Fatalf("unexpected write json report: err=%v len=%d", err, len(jsonRaw))
	}
}

func openSeededBenchTestSchema(t *testing.T, ctx context.Context, baseDSN string, seed int64) *sql.DB {
	t.Helper()
	var suffix [6]byte
	if _, err := rand.Read(suffix[:]); err != nil {
		t.Fatal(err)
	}
	schema := "bench_write_" + hex.EncodeToString(suffix[:])

	adminDB, err := sql.Open("pgx", baseDSN)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = adminDB.Close() })
	if _, err := adminDB.ExecContext(ctx, `CREATE SCHEMA `+schema); err != nil {
		t.Fatal(err)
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
	t.Cleanup(func() { _ = db.Close() })
	db.SetMaxOpenConns(16)

	if err := migrateBenchDB(ctx, db); err != nil {
		t.Fatal(err)
	}
	if _, err := seedDatabase(ctx, db, SeedOptions{Scale: tinyTestScale, Seed: seed, Reset: false, Verify: true}); err != nil {
		t.Fatalf("seedDatabase failed: %v", err)
	}
	return db
}
