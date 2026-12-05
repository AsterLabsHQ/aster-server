package store_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"

	"ones.local/backend/internal/store"
)

type testDBMode string

const (
	testDBModeSchema           testDBMode = "schema"
	testDBModeSchemaOnce       testDBMode = "schema-once"
	testDBModeTemplateWAL      testDBMode = "template-wal"
	testDBModeTemplateFileCopy testDBMode = "template-filecopy"
)

type testDBProfile struct {
	mu                sync.Mutex
	mode              testDBMode
	calls             int
	templateInit      time.Duration
	templateSizeBytes int64
	createTotal       time.Duration
	migrate1Total     time.Duration
	seed1Total        time.Duration
	migrate2Total     time.Duration
	seed2Total        time.Duration
	testBodyTotal     time.Duration
	dropTotal         time.Duration
	activeClones      int64
	peakActiveClones  int64
	startWall         time.Time
}

var (
	e4Profile  = &testDBProfile{startWall: time.Now()}
	testDBDSNs sync.Map // map[*sql.DB]string
	e4Template e4TemplateManager
)

type e4TemplateManager struct {
	initOnce     sync.Once
	initErr      error
	cloneMu      sync.Mutex
	sem          chan struct{}
	adminDSN     string
	adminDB      *sql.DB
	templateName string
	schemaName   string
}

func currentTestDBMode() testDBMode {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("ONES_TEST_DB_MODE"))) {
	case "", "schema":
		return testDBModeSchema
	case "schema-once":
		return testDBModeSchemaOnce
	case "template", "template-wal":
		return testDBModeTemplateWAL
	case "template-filecopy":
		return testDBModeTemplateFileCopy
	default:
		return testDBModeSchema
	}
}

func TestMain(m *testing.M) {
	e4Profile.startWall = time.Now()
	e4Profile.mode = currentTestDBMode()
	code := m.Run()
	e4Template.teardown()
	if os.Getenv("ONES_TEST_DB_PROFILE") == "1" {
		e4Profile.printSummary()
	}
	os.Exit(code)
}

func (p *testDBProfile) recordBody(d time.Duration) {
	p.mu.Lock()
	p.testBodyTotal += d
	p.mu.Unlock()
}

func (p *testDBProfile) recordDrop(d time.Duration) {
	p.mu.Lock()
	p.dropTotal += d
	p.mu.Unlock()
}

func (p *testDBProfile) trackCloneEnter() {
	cur := atomic.AddInt64(&p.activeClones, 1)
	for {
		peak := atomic.LoadInt64(&p.peakActiveClones)
		if cur <= peak || atomic.CompareAndSwapInt64(&p.peakActiveClones, peak, cur) {
			break
		}
	}
}

func (p *testDBProfile) trackCloneExit() {
	atomic.AddInt64(&p.activeClones, -1)
}

func (p *testDBProfile) printSummary() {
	p.mu.Lock()
	defer p.mu.Unlock()
	wall := time.Since(p.startWall)
	setupSum := p.templateInit + p.createTotal + p.migrate1Total + p.seed1Total + p.migrate2Total + p.seed2Total + p.dropTotal
	payload := map[string]any{
		"mode":                string(p.mode),
		"calls":               p.calls,
		"wall_ms":             wall.Milliseconds(),
		"template_init_ms":    p.templateInit.Milliseconds(),
		"template_size_bytes": p.templateSizeBytes,
		"create_ms":           p.createTotal.Milliseconds(),
		"migrate1_ms":         p.migrate1Total.Milliseconds(),
		"seed1_ms":            p.seed1Total.Milliseconds(),
		"migrate2_ms":         p.migrate2Total.Milliseconds(),
		"seed2_ms":            p.seed2Total.Milliseconds(),
		"test_body_ms":        p.testBodyTotal.Milliseconds(),
		"drop_ms":             p.dropTotal.Milliseconds(),
		"total_harness_ms":    setupSum.Milliseconds(),
		"peak_active_clones":  atomic.LoadInt64(&p.peakActiveClones),
	}
	raw, _ := json.Marshal(payload)
	fmt.Fprintf(os.Stderr, "E4_PROFILE_JSON=%s\n", string(raw))
}

func testDBConfigFor(t *testing.T, db *sql.DB) *pgx.ConnConfig {
	t.Helper()
	dsn := os.Getenv("ONES_TEST_DATABASE_URL")
	if v, ok := testDBDSNs.Load(db); ok {
		if specific, ok := v.(string); ok && specific != "" {
			dsn = specific
		}
	}
	cfg, err := pgx.ParseConfig(dsn)
	must(t, err)
	return cfg
}

func rewriteDSNDatabase(baseDSN, dbName string) (string, error) {
	cfg, err := pgx.ParseConfig(baseDSN)
	if err != nil {
		return "", err
	}
	// Rebuild a clean libpq keyword/URI DSN preserving user, password, host, port, sslmode.
	// Using pgx.ConnConfig directly avoids URL-escaping pitfalls; we encode as URI for ParseConfig callers.
	userInfo := cfg.User
	if cfg.Password != "" {
		userInfo += ":" + cfg.Password
	}
	sslmode := "disable"
	if cfg.TLSConfig != nil {
		sslmode = "require"
	}
	return fmt.Sprintf("postgres://%s@%s:%d/%s?sslmode=%s", userInfo, cfg.Host, cfg.Port, dbName, sslmode), nil
}

func (tm *e4TemplateManager) ensureInitialized(baseDSN string) error {
	tm.initOnce.Do(func() {
		start := time.Now()
		maxClones := 4
		if raw := os.Getenv("ONES_TEST_DB_MAX_CLONES"); raw != "" {
			if parsed, err := strconv.Atoi(raw); err == nil && parsed > 0 {
				maxClones = parsed
			}
		}
		tm.sem = make(chan struct{}, maxClones)
		tm.adminDSN = baseDSN

		adminCfg, err := pgx.ParseConfig(baseDSN)
		if err != nil {
			tm.initErr = err
			return
		}
		tm.adminDB = stdlib.OpenDB(*adminCfg)
		tm.adminDB.SetMaxOpenConns(4)

		runID := strings.ReplaceAll(uuid.NewString(), "-", "")[:12]
		tm.templateName = "ones_tpl_" + runID
		tm.schemaName = "ones_app_" + runID

		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()

		tplIdent := pgx.Identifier{tm.templateName}.Sanitize()
		if _, err := tm.adminDB.ExecContext(ctx, "CREATE DATABASE "+tplIdent); err != nil {
			tm.initErr = fmt.Errorf("create template db %s: %w", tm.templateName, err)
			return
		}

		tplDSN, err := rewriteDSNDatabase(baseDSN, tm.templateName)
		if err != nil {
			tm.initErr = err
			return
		}
		tplCfg, err := pgx.ParseConfig(tplDSN)
		if err != nil {
			tm.initErr = err
			return
		}
		tplSetupDB := stdlib.OpenDB(*tplCfg)
		schemaIdent := pgx.Identifier{tm.schemaName}.Sanitize()
		if _, err := tplSetupDB.ExecContext(ctx, "CREATE SCHEMA "+schemaIdent); err != nil {
			_ = tplSetupDB.Close()
			tm.initErr = fmt.Errorf("create template schema %s: %w", tm.schemaName, err)
			return
		}
		if err := tplSetupDB.Close(); err != nil {
			tm.initErr = err
			return
		}

		tplCfg.RuntimeParams["search_path"] = schemaIdent
		tplDB := stdlib.OpenDB(*tplCfg)
		if err := store.Migrate(ctx, tplDB); err != nil {
			_ = tplDB.Close()
			tm.initErr = fmt.Errorf("migrate template db: %w", err)
			return
		}
		if err := store.SeedDemo(ctx, tplDB); err != nil {
			_ = tplDB.Close()
			tm.initErr = fmt.Errorf("seed template db: %w", err)
			return
		}
		if _, err := tplDB.ExecContext(ctx, "ANALYZE"); err != nil {
			_ = tplDB.Close()
			tm.initErr = fmt.Errorf("analyze template db: %w", err)
			return
		}
		var dbSize int64
		_ = tplDB.QueryRowContext(ctx, "SELECT pg_database_size(current_database())").Scan(&dbSize)
		if err := tplDB.Close(); err != nil {
			tm.initErr = err
			return
		}

		// Ensure zero active sessions remain on the template database before CREATE DATABASE ... TEMPLATE.
		_, _ = tm.adminDB.ExecContext(ctx, `SELECT pg_terminate_backend(pid)
			FROM pg_stat_activity WHERE datname = $1 AND pid <> pg_backend_pid()`, tm.templateName)
		if _, err := tm.adminDB.ExecContext(ctx, "ALTER DATABASE "+tplIdent+" IS_TEMPLATE true"); err != nil {
			tm.initErr = fmt.Errorf("mark template db: %w", err)
			return
		}

		e4Profile.mu.Lock()
		e4Profile.templateInit = time.Since(start)
		e4Profile.templateSizeBytes = dbSize
		e4Profile.mu.Unlock()
	})
	return tm.initErr
}

func (tm *e4TemplateManager) teardown() {
	if tm.adminDB == nil {
		return
	}
	if tm.templateName != "" {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		tplIdent := pgx.Identifier{tm.templateName}.Sanitize()
		_, _ = tm.adminDB.ExecContext(ctx, "ALTER DATABASE "+tplIdent+" IS_TEMPLATE false")
		_, _ = tm.adminDB.ExecContext(ctx, "DROP DATABASE IF EXISTS "+tplIdent+" WITH (FORCE)")
	}
	_ = tm.adminDB.Close()
}

func openProjectModelTestDBHarness(t *testing.T, ctx context.Context, tracer pgx.QueryTracer) *sql.DB {
	t.Helper()
	dsn := os.Getenv("ONES_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set ONES_TEST_DATABASE_URL to enable the PostgreSQL integration test")
	}

	mode := currentTestDBMode()
	if mode == testDBModeTemplateWAL || mode == testDBModeTemplateFileCopy {
		return openProjectModelTestDBTemplate(t, ctx, dsn, mode, tracer)
	}
	return openProjectModelTestDBSchema(t, ctx, dsn, mode == testDBModeSchemaOnce, tracer)
}

func openProjectModelTestDBSchema(t *testing.T, ctx context.Context, dsn string, once bool, tracer pgx.QueryTracer) *sql.DB {
	t.Helper()
	cfg, err := pgx.ParseConfig(dsn)
	must(t, err)
	admin := stdlib.OpenDB(*cfg)
	t.Cleanup(func() { must(t, admin.Close()) })

	t0 := time.Now()
	schema := testSchemaIdentifier("ones_test_")
	_, err = admin.ExecContext(ctx, "CREATE SCHEMA "+schema)
	must(t, err)
	createDur := time.Since(t0)

	cfg.RuntimeParams["search_path"] = schema
	cfg.Tracer = tracer
	db := stdlib.OpenDB(*cfg)

	var m1, s1, m2, s2 time.Duration
	t1 := time.Now()
	must(t, store.Migrate(ctx, db))
	m1 = time.Since(t1)

	t2 := time.Now()
	must(t, store.SeedDemo(ctx, db))
	s1 = time.Since(t2)

	if !once {
		t3 := time.Now()
		must(t, store.Migrate(ctx, db))
		m2 = time.Since(t3)

		t4 := time.Now()
		must(t, store.SeedDemo(ctx, db))
		s2 = time.Since(t4)
	}

	e4Profile.mu.Lock()
	e4Profile.calls++
	e4Profile.createTotal += createDur
	e4Profile.migrate1Total += m1
	e4Profile.seed1Total += s1
	e4Profile.migrate2Total += m2
	e4Profile.seed2Total += s2
	e4Profile.mu.Unlock()

	bodyStart := time.Now()
	// Register cleanup in LIFO order: close db first, then drop schema.
	t.Cleanup(func() {
		dropStart := time.Now()
		cleanup, stop := context.WithTimeout(context.Background(), 30*time.Second)
		defer stop()
		if _, err := admin.ExecContext(cleanup, "DROP SCHEMA "+schema+" CASCADE"); err != nil {
			t.Error(err)
		}
		e4Profile.recordDrop(time.Since(dropStart))
	})
	t.Cleanup(func() {
		e4Profile.recordBody(time.Since(bodyStart))
		must(t, db.Close())
	})
	return db
}

func openProjectModelTestDBTemplate(t *testing.T, ctx context.Context, baseDSN string, mode testDBMode, tracer pgx.QueryTracer) *sql.DB {
	t.Helper()
	must(t, e4Template.ensureInitialized(baseDSN))

	e4Template.sem <- struct{}{}
	e4Profile.trackCloneEnter()

	cloneName := "ones_t_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:16]
	cloneIdent := pgx.Identifier{cloneName}.Sanitize()
	tplIdent := pgx.Identifier{e4Template.templateName}.Sanitize()
	strategy := "WAL_LOG"
	if mode == testDBModeTemplateFileCopy {
		strategy = "FILE_COPY"
	}

	t0 := time.Now()
	e4Template.cloneMu.Lock()
	_, err := e4Template.adminDB.ExecContext(ctx,
		fmt.Sprintf("CREATE DATABASE %s WITH TEMPLATE %s STRATEGY %s", cloneIdent, tplIdent, strategy))
	e4Template.cloneMu.Unlock()
	if err != nil {
		e4Profile.trackCloneExit()
		<-e4Template.sem
		must(t, err)
	}
	createDur := time.Since(t0)

	cloneDSN, err := rewriteDSNDatabase(baseDSN, cloneName)
	must(t, err)
	cfg, err := pgx.ParseConfig(cloneDSN)
	must(t, err)
	cfg.RuntimeParams["search_path"] = pgx.Identifier{e4Template.schemaName}.Sanitize()
	cfg.Tracer = tracer
	db := stdlib.OpenDB(*cfg)
	testDBDSNs.Store(db, cloneDSN)

	e4Profile.mu.Lock()
	e4Profile.calls++
	e4Profile.createTotal += createDur
	e4Profile.mu.Unlock()

	bodyStart := time.Now()
	t.Cleanup(func() {
		defer func() {
			e4Profile.trackCloneExit()
			<-e4Template.sem
		}()
		dropStart := time.Now()
		cleanup, stop := context.WithTimeout(context.Background(), 30*time.Second)
		defer stop()
		if _, err := e4Template.adminDB.ExecContext(cleanup, "DROP DATABASE IF EXISTS "+cloneIdent+" WITH (FORCE)"); err != nil {
			t.Error(err)
		}
		e4Profile.recordDrop(time.Since(dropStart))
	})
	t.Cleanup(func() {
		e4Profile.recordBody(time.Since(bodyStart))
		testDBDSNs.Delete(db)
		must(t, db.Close())
	})
	return db
}

// TestBaselineMigrateAndSeedIdempotencyOnPostgres independently verifies that
// running Migrate and SeedDemo twice against an isolated empty schema succeeds
// without mutating checksums or duplicating demo fixtures, regardless of
// ONES_TEST_DB_MODE.
func TestBaselineMigrateAndSeedIdempotencyOnPostgres(t *testing.T) {
	dsn := os.Getenv("ONES_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set ONES_TEST_DATABASE_URL to enable the PostgreSQL integration test")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()

	cfg, err := pgx.ParseConfig(dsn)
	must(t, err)
	admin := stdlib.OpenDB(*cfg)
	t.Cleanup(func() { must(t, admin.Close()) })

	schema := testSchemaIdentifier("ones_idem_")
	_, err = admin.ExecContext(ctx, "CREATE SCHEMA "+schema)
	must(t, err)
	t.Cleanup(func() {
		cleanup, stop := context.WithTimeout(context.Background(), 30*time.Second)
		defer stop()
		if _, err := admin.ExecContext(cleanup, "DROP SCHEMA "+schema+" CASCADE"); err != nil {
			t.Error(err)
		}
	})

	cfg.RuntimeParams["search_path"] = schema
	db := stdlib.OpenDB(*cfg)
	t.Cleanup(func() { must(t, db.Close()) })

	for range 2 {
		must(t, store.Migrate(ctx, db))
		must(t, store.SeedDemo(ctx, db))
	}
	must(t, store.CheckRuntimeSchema(ctx, db))

	var migrationCount, tenantCount, recordCount int
	must(t, db.QueryRowContext(ctx, `SELECT count(*) FROM schema_migrations`).Scan(&migrationCount))
	must(t, db.QueryRowContext(ctx, `SELECT count(*) FROM tenants WHERE id = $1`, store.DemoTenantID).Scan(&tenantCount))
	must(t, db.QueryRowContext(ctx, `SELECT count(*) FROM records WHERE tenant_id = $1`, store.DemoTenantID).Scan(&recordCount))
	if migrationCount != 1 || tenantCount != 1 || recordCount == 0 {
		t.Fatalf("unexpected idempotent counts: migrations=%d tenants=%d records=%d", migrationCount, tenantCount, recordCount)
	}
}
