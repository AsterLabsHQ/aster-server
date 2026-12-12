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

func TestPercentileAndScenarioFilter(t *testing.T) {
	vals := []float64{10, 20, 30, 40, 50, 60, 70, 80, 90, 100}
	if p50 := percentile(vals, 50); p50 != 55 {
		t.Fatalf("p50 = %v, want 55", p50)
	}
	if p95 := percentile(vals, 95); p95 < 95 || p95 > 96 {
		t.Fatalf("p95 = %v, want ~95.5", p95)
	}
	if got := ParseScenarioList("a, b , ,c"); len(got) != 3 || got[0] != "a" || got[1] != "b" || got[2] != "c" {
		t.Fatalf("ParseScenarioList = %v", got)
	}
	if got := ParseScenarioList("all"); got != nil {
		t.Fatalf("ParseScenarioList(all) = %v, want nil", got)
	}
}

func TestTenantBenchRoutingOnPostgres(t *testing.T) {
	baseDSN := os.Getenv("ONES_TEST_DATABASE_URL")
	if baseDSN == "" {
		t.Skip("set ONES_TEST_DATABASE_URL to run PostgreSQL multi-tenant benchmark integration test")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	db := openSeededBenchTestSchema(t, ctx, baseDSN, tinyMultiTenantScale, 42)
	manifests, err := LoadManifests(ctx, db)
	if err != nil || len(manifests) != 2 {
		t.Fatalf("expected two tenant fixtures, got %d: %v", len(manifests), err)
	}
	read := ReadBenchOptions{
		Scenarios: []string{"http_project_list_page1", "http_record_detail_and_history"},
		MinIters:  1, MaxIters: 1, IncludeHTTP: true, GitCommit: "test",
	}
	write := WriteBenchOptions{
		Scenarios: []string{"single_project_50w"}, Duration: time.Second,
		SingleWriters: 1, DrainTimeout: 30 * time.Second, GitCommit: "test",
	}
	for _, slug := range []string{"", "unknown-tenant"} {
		read.TenantSlug, write.TenantSlug = slug, slug
		if _, err := runReadBenchOnDB(ctx, db, "", read); err == nil {
			t.Fatalf("ambiguous or unknown read tenant %q accepted", slug)
		}
		if _, err := runWriteBenchOnDB(ctx, db, write); err == nil {
			t.Fatalf("ambiguous or unknown write tenant %q accepted", slug)
		}
	}
	count := func(m Manifest) int64 {
		t.Helper()
		var n int64
		if err := db.QueryRowContext(ctx, `SELECT count(*) FROM records WHERE tenant_id = $1`, m.TenantID).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	for _, m := range manifests {
		read.TenantSlug = m.TenantSlug
		r, err := runReadBenchOnDB(ctx, db, "", read)
		if err != nil {
			t.Fatal(err)
		}
		if r.TenantID != m.TenantID || r.TenantSlug != m.TenantSlug || r.OrganizationHost != m.TenantSlug+"."+benchHTTPPrimaryDomain ||
			r.RowCounts["records"] != count(m) || len(r.Scenarios) != 2 || r.Machine.JIT == "" {
			t.Fatalf("mismatched report for %s", m.TenantSlug)
		}
		for _, sc := range r.Scenarios {
			if sc.Transport != "http" || len(sc.Identities) != 3 {
				t.Fatalf("unexpected HTTP control %s", sc.Name)
			}
			for _, id := range sc.Identities {
				if !id.Applicable || id.Errors != 0 || id.Iterations != 1 || id.AvgRows < 1 {
					t.Fatalf("%s/%s/%s failed or had no rows: %s", m.TenantSlug, sc.Name, id.Identity, id.LastError)
				}
			}
		}
	}
	// Keep all credentials and resource IDs intact. Route only the Host to
	// another seeded organization and require authentication to reject it.
	wrongHost := manifests[0]
	wrongHost.TenantSlug = manifests[1].TenantSlug
	r, err := runTenantReads(ctx, db, "", wrongHost, read)
	if err != nil || len(r.Scenarios) != 2 {
		t.Fatalf("cross-organization HTTP run: %v", err)
	}
	for _, sc := range r.Scenarios {
		for _, id := range sc.Identities {
			if id.Errors != 1 || !strings.HasPrefix(id.LastError, "HTTP 401:") {
				t.Fatalf("wrong Host allowed %s/%s or failed outside authentication: %s", sc.Name, id.Identity, id.LastError)
			}
		}
	}
	beforeFirst, beforeSecond := count(manifests[0]), count(manifests[1])
	write.TenantSlug = manifests[1].TenantSlug
	w, err := runWriteBenchOnDB(ctx, db, write)
	if err != nil {
		t.Fatal(err)
	}
	if w.TenantID != manifests[1].TenantID || w.TenantSlug != write.TenantSlug || len(w.Scenarios) != 1 ||
		w.Scenarios[0].TotalSucceeded == 0 || w.Scenarios[0].UnexpectedErrors != 0 || !w.Scenarios[0].Reconciliation.Reconciled ||
		count(manifests[0]) != beforeFirst || count(manifests[1]) <= beforeSecond {
		t.Fatalf("write benchmark did not isolate the selected tenant: %+v", w)
	}
	if w.Scenarios[0].LockSampleScope != "database" || !strings.Contains(FormatWriteBenchMarkdown(w), "全库锁等待采样") {
		t.Fatal("lock observations must disclose their database-wide scope")
	}
	checkDeliveryRetries(t, db, manifests[0], manifests[1])
}

func TestRunReadBenchEndToEndOnPostgres(t *testing.T) {
	baseDSN := os.Getenv("ONES_TEST_DATABASE_URL")
	if baseDSN == "" {
		t.Skip("set ONES_TEST_DATABASE_URL to run PostgreSQL read benchmark integration test")
	}

	// Public RunReadBench must refuse ones_test.
	if _, err := RunReadBench(context.Background(), baseDSN, ReadBenchOptions{}); !errors.Is(err, ErrWrongDatabase) {
		t.Fatalf("RunReadBench against ONES_TEST_DATABASE_URL = %v, want ErrWrongDatabase", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()

	var suffix [6]byte
	if _, err := rand.Read(suffix[:]); err != nil {
		t.Fatal(err)
	}
	schema := "bench_read_" + hex.EncodeToString(suffix[:])

	adminDB, err := sql.Open("pgx", baseDSN)
	if err != nil {
		t.Fatal(err)
	}
	defer adminDB.Close()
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
	schemaDSN := parsed.String()

	db, err := sql.Open("pgx", schemaDSN)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	if err := migrateBenchDB(ctx, db); err != nil {
		t.Fatal(err)
	}
	if _, err := seedDatabase(ctx, db, SeedOptions{Scale: tinyTestScale, Seed: 7, Reset: false, Verify: true}); err != nil {
		t.Fatalf("seedDatabase failed: %v", err)
	}

	report, err := runReadBenchOnDB(ctx, db, schemaDSN, ReadBenchOptions{
		Duration:    50 * time.Millisecond,
		MinIters:    2,
		MaxIters:    3,
		IncludeHTTP: true,
		ExplainSlow: true,
		GitCommit:   "testcommit",
	})
	if err != nil {
		t.Fatalf("runReadBenchOnDB failed: %v", err)
	}
	if len(report.Scenarios) != 20 {
		t.Fatalf("expected 20 scenarios (15 store + 5 http), got %d", len(report.Scenarios))
	}
	treeRows := map[string]int{"project_tree_page1": 6, "project_tree_expand_parent": 4, "project_schedule_window": 10}
	seenTreeScenarios := 0
	for _, sc := range report.Scenarios {
		wantTreeRows, treeScenario := treeRows[sc.Name]
		if treeScenario {
			seenTreeScenarios++
		}
		if len(sc.Identities) != 3 {
			t.Fatalf("scenario %s expected 3 identities, got %d", sc.Name, len(sc.Identities))
		}
		for _, id := range sc.Identities {
			if id.Applicable && id.Errors > 0 {
				t.Fatalf("scenario %s identity %s had %d errors: %s", sc.Name, id.Identity, id.Errors, id.LastError)
			}
			if id.Applicable && id.Iterations < 2 {
				t.Fatalf("scenario %s identity %s ran %d iterations, want >= 2", sc.Name, id.Identity, id.Iterations)
			}
			if treeScenario && (!id.Applicable || id.AvgRows != float64(wantTreeRows) || len(id.HierarchyExplains) != 1 ||
				!strings.Contains(id.HierarchyExplains[0].Plan, "Execution Time")) {
				t.Fatalf("scenario %s/%s lacks verified rows or a child query plan: %+v", sc.Name, id.Identity, id)
			}
		}
	}
	if seenTreeScenarios != len(treeRows) {
		t.Fatalf("ran %d new benchmark scenarios, want %d", seenTreeScenarios, len(treeRows))
	}

	// Verify EXPLAIN capture works explicitly on a real query.
	tracedDB, tracer, err := openTracedDB(schemaDSN)
	if err != nil {
		t.Fatal(err)
	}
	defer tracedDB.Close()
	m, err := LoadManifest(ctx, db, "")
	if err != nil {
		t.Fatal(err)
	}
	subject := m.RestrictedMember.Subject
	tracer.reset(true)
	if _, err := newBenchNotificationService(tracedDB).CountUnreadMemberNotifications(ctx, subject, "", ""); err != nil {
		t.Fatal(err)
	}
	captured := tracer.snapshot()
	tracer.reset(false)
	explains := captureSlowExplains(ctx, db, captured, 1)
	if len(explains) != 1 || !strings.Contains(explains[0].Plan, "Execution Time") {
		t.Fatalf("expected EXPLAIN ANALYZE output with Execution Time, got: %+v", explains)
	}

	// Verify report Markdown + JSON serialization.
	outPrefix := filepath.Join(t.TempDir(), "2026-12-02-TEST")
	mdPath, jsonPath, err := WriteReadBenchReport(outPrefix, report)
	if err != nil {
		t.Fatalf("WriteReadBenchReport failed: %v", err)
	}
	mdRaw, err := os.ReadFile(mdPath)
	if err != nil || !strings.Contains(string(mdRaw), "读取基准报告") || !strings.Contains(string(mdRaw), "testcommit") ||
		!strings.Contains(string(mdRaw), "层级子项执行计划") {
		t.Fatalf("unexpected markdown report: err=%v len=%d", err, len(mdRaw))
	}
	jsonRaw, err := os.ReadFile(jsonPath)
	if err != nil || !strings.Contains(string(jsonRaw), `"gitCommit": "testcommit"`) {
		t.Fatalf("unexpected json report: err=%v len=%d", err, len(jsonRaw))
	}
}
