package store_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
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

type testCleanupRegistrar interface {
	Helper()
	Cleanup(func())
	Error(args ...any)
}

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
	e4RunID       = strings.ReplaceAll(uuid.NewString(), "-", "")[:8]
	e4Profile     = &testDBProfile{startWall: time.Now()}
	testDBConfigs sync.Map // map[*sql.DB]*pgx.ConnConfig
	e4Template    = newE4TemplateManager(e4RunID, 0)
	e4LastBaseMu  sync.Mutex
	e4LastBaseCfg *pgx.ConnConfig
)

type e4TemplateManager struct {
	runID        string
	maxClones    int
	initOnce     sync.Once
	initErr      error
	cloneMu      sync.Mutex
	sem          chan struct{}
	adminCfg     *pgx.ConnConfig
	adminDB      *sql.DB
	templateName string
	schemaName   string
	migrateFn    func(context.Context, *sql.DB) error
	seedFn       func(context.Context, *sql.DB) error
	teardownHook func(context.Context, *sql.DB, string) error
}

func newE4TemplateManager(runID string, maxClones int) *e4TemplateManager {
	return &e4TemplateManager{
		runID:     runID,
		maxClones: maxClones,
		migrateFn: func(ctx context.Context, db *sql.DB) error { return store.Migrate(ctx, db) },
		seedFn:    seedDemoForTest,
	}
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
	cleanupErr := finalizeE4PackageResources()
	if os.Getenv("ONES_TEST_DB_PROFILE") == "1" {
		e4Profile.printSummary()
	}
	code = finalizeTestMainExitCode(code, cleanupErr, os.Stderr)
	os.Exit(code)
}

func finalizeTestMainExitCode(code int, cleanupErr error, stderr *os.File) int {
	if cleanupErr != nil {
		if stderr != nil {
			fmt.Fprintf(stderr, "E4_HARNESS_CLEANUP_ERROR: %v\n", cleanupErr)
		}
		if code == 0 {
			return 1
		}
	}
	return code
}

func finalizeE4PackageResources() error {
	var errs []error
	if err := e4Template.teardown(); err != nil {
		errs = append(errs, err)
	}
	e4LastBaseMu.Lock()
	baseCfg := e4LastBaseCfg
	e4LastBaseMu.Unlock()
	if baseCfg != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		if err := checkResidualResourcesForRun(ctx, baseCfg, e4RunID); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func recordBaseConnConfig(cfg *pgx.ConnConfig) {
	e4LastBaseMu.Lock()
	if e4LastBaseCfg == nil && cfg != nil {
		e4LastBaseCfg = cfg.Copy()
	}
	e4LastBaseMu.Unlock()
}

func checkResidualResourcesForRun(ctx context.Context, baseCfg *pgx.ConnConfig, runID string) error {
	adminCfg := cloneConnConfigForDatabase(baseCfg, "", "", nil)
	db := stdlib.OpenDB(*adminCfg)
	defer func() { _ = db.Close() }()

	var residualDBs []string
	rows, err := db.QueryContext(ctx,
		`SELECT datname FROM pg_database WHERE datname LIKE $1 ESCAPE '\' OR datname LIKE $2 ESCAPE '\' ORDER BY datname`,
		`ones\_t\_`+runID+`\_%`, `ones\_tpl\_`+runID+`%`)
	if err != nil {
		return fmt.Errorf("audit residual test databases: %w", err)
	}
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			_ = rows.Close()
			return fmt.Errorf("scan residual test database: %w", err)
		}
		residualDBs = append(residualDBs, name)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return fmt.Errorf("iterate residual test databases: %w", err)
	}
	_ = rows.Close()

	var residualRoles []string
	roleRows, err := db.QueryContext(ctx,
		`SELECT rolname FROM pg_roles WHERE rolname LIKE $1 ESCAPE '\' ORDER BY rolname`,
		`ones\_rt\_`+runID+`\_%`)
	if err != nil {
		return fmt.Errorf("audit residual test roles: %w", err)
	}
	for roleRows.Next() {
		var name string
		if err := roleRows.Scan(&name); err != nil {
			_ = roleRows.Close()
			return fmt.Errorf("scan residual test role: %w", err)
		}
		residualRoles = append(residualRoles, name)
	}
	if err := roleRows.Err(); err != nil {
		_ = roleRows.Close()
		return fmt.Errorf("iterate residual test roles: %w", err)
	}
	_ = roleRows.Close()

	var errs []error
	if len(residualDBs) > 0 {
		errs = append(errs, fmt.Errorf("residual test database(s) leaked for run %s: %s", runID, strings.Join(residualDBs, ", ")))
	}
	if len(residualRoles) > 0 {
		errs = append(errs, fmt.Errorf("residual test role(s) leaked for run %s: %s", runID, strings.Join(residualRoles, ", ")))
	}
	return errors.Join(errs...)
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

// cloneConnConfigForDatabase copies a parsed pgx.ConnConfig while preserving all
// original credentials (including reserved characters), IPv6/Unix socket hosts,
// multi-host fallbacks, TLS configuration, and connection parameters.
func cloneConnConfigForDatabase(base *pgx.ConnConfig, dbName, searchPath string, tracer pgx.QueryTracer) *pgx.ConnConfig {
	cloned := base.Copy()
	if dbName != "" {
		cloned.Database = dbName
	}
	if cloned.RuntimeParams == nil {
		cloned.RuntimeParams = make(map[string]string)
	}
	if searchPath != "" {
		cloned.RuntimeParams["search_path"] = searchPath
	} else {
		delete(cloned.RuntimeParams, "search_path")
	}
	cloned.Tracer = tracer
	return cloned
}

// testDBConfigFor returns a defensive copy of the pgx.ConnConfig bound to db,
// preserving the clone database, TLS settings, credentials, and connection options.
func testDBConfigFor(t *testing.T, db *sql.DB) *pgx.ConnConfig {
	t.Helper()
	if v, ok := testDBConfigs.Load(db); ok {
		if cfg, ok := v.(*pgx.ConnConfig); ok && cfg != nil {
			cloned := cfg.Copy()
			if cloned.RuntimeParams == nil {
				cloned.RuntimeParams = make(map[string]string)
			}
			return cloned
		}
	}
	cfg, err := pgx.ParseConfig(os.Getenv("ONES_TEST_DATABASE_URL"))
	must(t, err)
	if cfg.RuntimeParams == nil {
		cfg.RuntimeParams = make(map[string]string)
	}
	return cfg
}

// testRuntimeRoleName returns a cluster-unique runtime role identifier scoped to
// the current test binary run and individual clone/test call so parallel clones
// sharing the same schema name never collide on global pg_roles names.
func testRuntimeRoleName(t *testing.T) string {
	t.Helper()
	return fmt.Sprintf("ones_rt_%s_%s_runtime", e4RunID, strings.ReplaceAll(uuid.NewString(), "-", "")[:8])
}

func (tm *e4TemplateManager) resolvedMaxClones() int {
	if tm.maxClones > 0 {
		return tm.maxClones
	}
	maxClones := 4
	if raw := os.Getenv("ONES_TEST_DB_MAX_CLONES"); raw != "" {
		if parsed, err := strconv.Atoi(raw); err == nil && parsed > 0 {
			maxClones = parsed
		}
	}
	return maxClones
}

func (tm *e4TemplateManager) ensureInitialized(baseCfg *pgx.ConnConfig) error {
	tm.initOnce.Do(func() {
		start := time.Now()
		tm.sem = make(chan struct{}, tm.resolvedMaxClones())
		tm.adminCfg = cloneConnConfigForDatabase(baseCfg, "", "", nil)
		tm.adminDB = stdlib.OpenDB(*tm.adminCfg)
		tm.adminDB.SetMaxOpenConns(4)

		uniq := strings.ReplaceAll(uuid.NewString(), "-", "")[:8]
		tplName := fmt.Sprintf("ones_tpl_%s_%s", tm.runID, uniq)
		schemaName := fmt.Sprintf("ones_app_%s_%s", tm.runID, uniq)
		tplIdent := pgx.Identifier{tplName}.Sanitize()
		schemaIdent := pgx.Identifier{schemaName}.Sanitize()

		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()

		// Build from template0 so template1 customizations never leak into tests.
		if _, err := tm.adminDB.ExecContext(ctx, "CREATE DATABASE "+tplIdent+" WITH TEMPLATE template0"); err != nil {
			tm.initErr = fmt.Errorf("create template db %s from template0: %w", tplName, err)
			return
		}
		// Record templateName immediately so failure in any later phase still drops it.
		tm.templateName = tplName
		tm.schemaName = schemaName

		cleanupFailedInit := func(cause error) {
			dropCtx, stop := context.WithTimeout(context.Background(), 30*time.Second)
			defer stop()
			if dropErr := tm.dropTemplateDB(dropCtx); dropErr != nil {
				tm.initErr = errors.Join(cause, fmt.Errorf("cleanup failed template %s: %w", tplName, dropErr))
				return
			}
			tm.initErr = cause
		}

		tplSetupCfg := cloneConnConfigForDatabase(tm.adminCfg, tplName, "", nil)
		tplSetupDB := stdlib.OpenDB(*tplSetupCfg)
		_, err := tplSetupDB.ExecContext(ctx, "CREATE SCHEMA "+schemaIdent)
		closeErr := tplSetupDB.Close()
		if err != nil {
			cleanupFailedInit(fmt.Errorf("create template schema %s: %w", schemaName, errors.Join(err, closeErr)))
			return
		}
		if closeErr != nil {
			cleanupFailedInit(fmt.Errorf("close template schema setup connection: %w", closeErr))
			return
		}

		tplCfg := cloneConnConfigForDatabase(tm.adminCfg, tplName, schemaIdent, nil)
		tplDB := stdlib.OpenDB(*tplCfg)
		if err := tm.migrateFn(ctx, tplDB); err != nil {
			_ = tplDB.Close()
			cleanupFailedInit(fmt.Errorf("migrate template db: %w", err))
			return
		}
		if err := tm.seedFn(ctx, tplDB); err != nil {
			_ = tplDB.Close()
			cleanupFailedInit(fmt.Errorf("seed template db: %w", err))
			return
		}
		if _, err := tplDB.ExecContext(ctx, "ANALYZE"); err != nil {
			_ = tplDB.Close()
			cleanupFailedInit(fmt.Errorf("analyze template db: %w", err))
			return
		}
		var dbSize int64
		_ = tplDB.QueryRowContext(ctx, "SELECT pg_database_size(current_database())").Scan(&dbSize)
		if err := tplDB.Close(); err != nil {
			cleanupFailedInit(fmt.Errorf("close template db: %w", err))
			return
		}

		// Seal the template: disallow new connections and keep IS_TEMPLATE false so
		// only the owner (or superuser) can clone it, then terminate straggler sessions.
		if _, err := tm.adminDB.ExecContext(ctx, "ALTER DATABASE "+tplIdent+" ALLOW_CONNECTIONS false IS_TEMPLATE false"); err != nil {
			cleanupFailedInit(fmt.Errorf("seal template db connections: %w", err))
			return
		}
		if _, err := tm.adminDB.ExecContext(ctx, `SELECT pg_terminate_backend(pid)
			FROM pg_stat_activity WHERE datname = $1 AND pid <> pg_backend_pid()`, tplName); err != nil {
			cleanupFailedInit(fmt.Errorf("terminate template db sessions: %w", err))
			return
		}
		if err := waitZeroActiveSessions(ctx, tm.adminDB, tplName); err != nil {
			cleanupFailedInit(err)
			return
		}

		e4Profile.mu.Lock()
		e4Profile.templateInit = time.Since(start)
		e4Profile.templateSizeBytes = dbSize
		e4Profile.mu.Unlock()
	})
	return tm.initErr
}

func waitZeroActiveSessions(ctx context.Context, adminDB *sql.DB, dbName string) error {
	deadline := time.Now().Add(5 * time.Second)
	for {
		var count int
		if err := adminDB.QueryRowContext(ctx,
			`SELECT count(*) FROM pg_stat_activity WHERE datname = $1 AND pid <> pg_backend_pid()`,
			dbName).Scan(&count); err != nil {
			return fmt.Errorf("check active sessions on %s: %w", dbName, err)
		}
		if count == 0 {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("timed out waiting for %d active session(s) on %s to terminate", count, dbName)
		}
		time.Sleep(25 * time.Millisecond)
	}
}

func (tm *e4TemplateManager) dropTemplateDB(ctx context.Context) error {
	if tm.adminDB == nil || tm.templateName == "" {
		return nil
	}
	name := tm.templateName
	tm.templateName = ""
	if tm.teardownHook != nil {
		return tm.teardownHook(ctx, tm.adminDB, name)
	}
	tplIdent := pgx.Identifier{name}.Sanitize()
	if _, err := tm.adminDB.ExecContext(ctx, "DROP DATABASE IF EXISTS "+tplIdent+" WITH (FORCE)"); err != nil {
		return fmt.Errorf("drop template db %s: %w", name, err)
	}
	return nil
}

func (tm *e4TemplateManager) teardown() error {
	if tm.adminDB == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	dropErr := tm.dropTemplateDB(ctx)
	closeErr := tm.adminDB.Close()
	tm.adminDB = nil
	return errors.Join(dropErr, closeErr)
}

func openProjectModelTestDBHarness(t *testing.T, ctx context.Context, tracer pgx.QueryTracer) *sql.DB {
	t.Helper()
	dsn := os.Getenv("ONES_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set ONES_TEST_DATABASE_URL to enable the PostgreSQL integration test")
	}
	baseCfg, err := pgx.ParseConfig(dsn)
	must(t, err)
	recordBaseConnConfig(baseCfg)

	mode := currentTestDBMode()
	if mode == testDBModeTemplateWAL || mode == testDBModeTemplateFileCopy {
		db, _, err := openProjectModelTestDBTemplateCore(t, ctx, e4Template, baseCfg, mode, tracer, nil)
		must(t, err)
		return db
	}
	migrateFn := func(ctx context.Context, db *sql.DB) error {
		return store.Migrate(ctx, db)
	}
	db, _, err := openProjectModelTestDBSchemaCore(t, ctx, baseCfg, mode == testDBModeSchemaOnce, tracer, migrateFn, seedDemoForTest)
	must(t, err)
	return db
}

func openProjectModelTestDBSchemaCore(
	t testCleanupRegistrar,
	ctx context.Context,
	baseCfg *pgx.ConnConfig,
	once bool,
	tracer pgx.QueryTracer,
	migrateFn func(context.Context, *sql.DB) error,
	seedFn func(context.Context, *sql.DB) error,
) (*sql.DB, string, error) {
	t.Helper()
	adminCfg := cloneConnConfigForDatabase(baseCfg, "", "", nil)
	admin := stdlib.OpenDB(*adminCfg)
	t.Cleanup(func() {
		if err := admin.Close(); err != nil {
			t.Error(err)
		}
	})

	t0 := time.Now()
	schema := testSchemaIdentifier("ones_test_")
	if _, err := admin.ExecContext(ctx, "CREATE SCHEMA "+schema); err != nil {
		return nil, "", err
	}
	createDur := time.Since(t0)

	// Register schema drop immediately upon CREATE SCHEMA so Migrate/SeedDemo failures still clean up.
	t.Cleanup(func() {
		dropStart := time.Now()
		cleanup, stop := context.WithTimeout(context.Background(), 30*time.Second)
		defer stop()
		if _, err := admin.ExecContext(cleanup, "DROP SCHEMA IF EXISTS "+schema+" CASCADE"); err != nil {
			t.Error(fmt.Errorf("drop test schema %s: %w", schema, err))
		}
		e4Profile.recordDrop(time.Since(dropStart))
	})

	storedCfg := cloneConnConfigForDatabase(baseCfg, "", schema, nil)
	dbCfg := cloneConnConfigForDatabase(baseCfg, "", schema, tracer)
	db := stdlib.OpenDB(*dbCfg)
	testDBConfigs.Store(db, storedCfg)

	var bodyStart time.Time
	// Registered after schema drop (LIFO): closes db before DROP SCHEMA runs.
	t.Cleanup(func() {
		if !bodyStart.IsZero() {
			e4Profile.recordBody(time.Since(bodyStart))
		}
		testDBConfigs.Delete(db)
		if err := db.Close(); err != nil {
			t.Error(err)
		}
	})

	var m1, s1, m2, s2 time.Duration
	t1 := time.Now()
	if err := migrateFn(ctx, db); err != nil {
		return nil, schema, err
	}
	m1 = time.Since(t1)

	t2 := time.Now()
	if err := seedFn(ctx, db); err != nil {
		return nil, schema, err
	}
	s1 = time.Since(t2)

	if !once {
		t3 := time.Now()
		if err := migrateFn(ctx, db); err != nil {
			return nil, schema, err
		}
		m2 = time.Since(t3)

		t4 := time.Now()
		if err := seedFn(ctx, db); err != nil {
			return nil, schema, err
		}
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

	bodyStart = time.Now()
	return db, schema, nil
}

func openProjectModelTestDBTemplateCore(
	t testCleanupRegistrar,
	ctx context.Context,
	tm *e4TemplateManager,
	baseCfg *pgx.ConnConfig,
	mode testDBMode,
	tracer pgx.QueryTracer,
	postCreateHook func(context.Context, *sql.DB, string) error,
) (*sql.DB, string, error) {
	t.Helper()
	if err := tm.ensureInitialized(baseCfg); err != nil {
		return nil, "", err
	}

	// 1. Acquire concurrency slot and register release immediately (runs LAST via LIFO).
	tm.sem <- struct{}{}
	e4Profile.trackCloneEnter()
	t.Cleanup(func() {
		e4Profile.trackCloneExit()
		<-tm.sem
	})

	cloneName := fmt.Sprintf("ones_t_%s_%s", tm.runID, strings.ReplaceAll(uuid.NewString(), "-", "")[:12])
	cloneIdent := pgx.Identifier{cloneName}.Sanitize()
	tplIdent := pgx.Identifier{tm.templateName}.Sanitize()
	strategy := "WAL_LOG"
	if mode == testDBModeTemplateFileCopy {
		strategy = "FILE_COPY"
	}

	t0 := time.Now()
	tm.cloneMu.Lock()
	_, err := tm.adminDB.ExecContext(ctx,
		fmt.Sprintf("CREATE DATABASE %s WITH TEMPLATE %s STRATEGY %s", cloneIdent, tplIdent, strategy))
	tm.cloneMu.Unlock()
	if err != nil {
		return nil, "", err
	}
	createDur := time.Since(t0)

	// 2. Register clone DB drop immediately after CREATE DATABASE succeeds (runs SECOND via LIFO).
	t.Cleanup(func() {
		dropStart := time.Now()
		cleanup, stop := context.WithTimeout(context.Background(), 30*time.Second)
		defer stop()
		if _, err := tm.adminDB.ExecContext(cleanup, "DROP DATABASE IF EXISTS "+cloneIdent+" WITH (FORCE)"); err != nil {
			t.Error(fmt.Errorf("drop cloned test db %s: %w", cloneName, err))
		}
		e4Profile.recordDrop(time.Since(dropStart))
	})

	schemaIdent := pgx.Identifier{tm.schemaName}.Sanitize()
	storedCfg := cloneConnConfigForDatabase(tm.adminCfg, cloneName, schemaIdent, nil)
	cloneCfg := cloneConnConfigForDatabase(tm.adminCfg, cloneName, schemaIdent, tracer)
	db := stdlib.OpenDB(*cloneCfg)
	testDBConfigs.Store(db, storedCfg)

	var bodyStart time.Time
	// 3. Register DB close immediately after OpenDB (runs FIRST via LIFO: close -> drop -> release slot).
	t.Cleanup(func() {
		if !bodyStart.IsZero() {
			e4Profile.recordBody(time.Since(bodyStart))
		}
		testDBConfigs.Delete(db)
		if err := db.Close(); err != nil {
			t.Error(err)
		}
	})

	if postCreateHook != nil {
		if err := postCreateHook(ctx, db, cloneName); err != nil {
			return nil, cloneName, err
		}
	}

	e4Profile.mu.Lock()
	e4Profile.calls++
	e4Profile.createTotal += createDur
	e4Profile.mu.Unlock()

	bodyStart = time.Now()
	return db, cloneName, nil
}

type recordedCleanupT struct {
	cleanups []func()
	errs     []string
}

func (*recordedCleanupT) Helper() {}
func (r *recordedCleanupT) Cleanup(fn func()) {
	r.cleanups = append(r.cleanups, fn)
}
func (r *recordedCleanupT) Error(args ...any) {
	r.errs = append(r.errs, fmt.Sprint(args...))
}
func (r *recordedCleanupT) runLIFO() {
	for i := len(r.cleanups) - 1; i >= 0; i-- {
		r.cleanups[i]()
	}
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
	recordBaseConnConfig(cfg)
	admin := stdlib.OpenDB(*cloneConnConfigForDatabase(cfg, "", "", nil))
	t.Cleanup(func() { must(t, admin.Close()) })

	schema := testSchemaIdentifier("ones_idem_")
	_, err = admin.ExecContext(ctx, "CREATE SCHEMA "+schema)
	must(t, err)
	t.Cleanup(func() {
		cleanup, stop := context.WithTimeout(context.Background(), 30*time.Second)
		defer stop()
		if _, err := admin.ExecContext(cleanup, "DROP SCHEMA IF EXISTS "+schema+" CASCADE"); err != nil {
			t.Error(err)
		}
	})

	db := stdlib.OpenDB(*cloneConnConfigForDatabase(cfg, "", schema, nil))
	t.Cleanup(func() { must(t, db.Close()) })

	for range 2 {
		must(t, store.Migrate(ctx, db))
		must(t, seedDemoForTest(ctx, db))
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

// TestSchemaHarnessLifecycleAndResidualAuditOnPostgres verifies schema-mode LIFO
// cleanup and residual role auditing without triggering CREATE DATABASE / FILE_COPY,
// so external PostgreSQL runs using the default schema mode never incur instance-wide
// FILE_COPY checkpoints.
func TestSchemaHarnessLifecycleAndResidualAuditOnPostgres(t *testing.T) {
	dsn := os.Getenv("ONES_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set ONES_TEST_DATABASE_URL to enable the PostgreSQL integration test")
	}
	baseCfg, err := pgx.ParseConfig(dsn)
	must(t, err)
	recordBaseConnConfig(baseCfg)

	t.Run("schema harness cleans up on migrate or seed failure", func(t *testing.T) {
		ctx := t.Context()
		admin := stdlib.OpenDB(*cloneConnConfigForDatabase(baseCfg, "", "", nil))
		t.Cleanup(func() { must(t, admin.Close()) })

		for _, stage := range []string{"migrate", "seed"} {
			t.Run(stage, func(t *testing.T) {
				injected := errors.New("injected " + stage + " failure")
				migrateFn := func(context.Context, *sql.DB) error { return nil }
				seedFn := func(context.Context, *sql.DB) error { return nil }
				if stage == "migrate" {
					migrateFn = func(context.Context, *sql.DB) error { return injected }
				} else {
					seedFn = func(context.Context, *sql.DB) error { return injected }
				}
				fakeT := &recordedCleanupT{}
				_, schema, err := openProjectModelTestDBSchemaCore(fakeT, ctx, baseCfg, true, nil, migrateFn, seedFn)
				if !errors.Is(err, injected) {
					t.Fatalf("expected injected %s error, got %v", stage, err)
				}
				fakeT.runLIFO()
				if len(fakeT.errs) > 0 {
					t.Fatalf("unexpected schema cleanup errors: %v", fakeT.errs)
				}
				var exists bool
				must(t, admin.QueryRowContext(ctx,
					`SELECT EXISTS(SELECT 1 FROM information_schema.schemata WHERE schema_name = $1)`,
					strings.Trim(schema, `"`)).Scan(&exists))
				if exists {
					t.Fatalf("schema %s leaked after %s failure", schema, stage)
				}
			})
		}
	})

	t.Run("residual role audit detects leaked runtime role", func(t *testing.T) {
		ctx := t.Context()
		subRunID := "r" + strings.ReplaceAll(uuid.NewString(), "-", "")[:7]
		admin := stdlib.OpenDB(*cloneConnConfigForDatabase(baseCfg, "", "", nil))
		t.Cleanup(func() { must(t, admin.Close()) })

		var superuser bool
		must(t, admin.QueryRowContext(ctx, `SELECT rolsuper FROM pg_roles WHERE rolname = CURRENT_USER`).Scan(&superuser))
		if !superuser {
			t.Fatalf("expected isolated test server superuser for residual role audit")
		}
		leakedRole := fmt.Sprintf("ones_rt_%s_leak_runtime", subRunID)
		roleIdent := pgx.Identifier{leakedRole}.Sanitize()
		_, err := admin.ExecContext(ctx, "CREATE ROLE "+roleIdent+" NOLOGIN")
		must(t, err)
		t.Cleanup(func() {
			_, _ = admin.ExecContext(context.Background(), "DROP ROLE IF EXISTS "+roleIdent)
		})
		auditErr := checkResidualResourcesForRun(ctx, baseCfg, subRunID)
		if auditErr == nil || !strings.Contains(auditErr.Error(), leakedRole) {
			t.Fatalf("expected residual role audit to report %s, got %v", leakedRole, auditErr)
		}
		if code := finalizeTestMainExitCode(0, auditErr, nil); code == 0 {
			t.Fatal("expected non-zero exit code when residual audit returns an error")
		}
		_, err = admin.ExecContext(ctx, "DROP ROLE "+roleIdent)
		must(t, err)
		must(t, checkResidualResourcesForRun(ctx, baseCfg, subRunID))
	})
}

// TestTemplateHarnessLifecycleAndConcurrencyOnPostgres verifies template0 creation,
// owner-only sealing (ALLOW_CONNECTIONS false, IS_TEMPLATE false), LIFO cleanup on
// failure, teardown error propagation, and parallel clone isolation. It runs ONLY
// when an exclusive template mode (template-filecopy / template-wal) is explicitly
// enabled via ONES_TEST_DB_MODE so external shared databases using schema mode never
// execute CREATE DATABASE / FILE_COPY checkpoints.
func TestTemplateHarnessLifecycleAndConcurrencyOnPostgres(t *testing.T) {
	dsn := os.Getenv("ONES_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set ONES_TEST_DATABASE_URL to enable the PostgreSQL integration test")
	}
	mode := currentTestDBMode()
	if mode != testDBModeTemplateFileCopy && mode != testDBModeTemplateWAL {
		t.Skip("template clone lifecycle tests require ONES_TEST_DB_MODE=template-filecopy (or template-wal) on an exclusive PostgreSQL instance")
	}
	baseCfg, err := pgx.ParseConfig(dsn)
	must(t, err)
	recordBaseConnConfig(baseCfg)

	t.Run("template init cleans up on migrate or seed failure", func(t *testing.T) {
		for _, stage := range []string{"migrate", "seed"} {
			t.Run(stage, func(t *testing.T) {
				subRunID := "f" + strings.ReplaceAll(uuid.NewString(), "-", "")[:7]
				tm := newE4TemplateManager(subRunID, 2)
				injected := errors.New("injected " + stage + " failure")
				if stage == "migrate" {
					tm.migrateFn = func(context.Context, *sql.DB) error { return injected }
				} else {
					tm.seedFn = func(context.Context, *sql.DB) error { return injected }
				}
				err := tm.ensureInitialized(baseCfg)
				if !errors.Is(err, injected) {
					t.Fatalf("expected injected %s failure, got %v", stage, err)
				}
				must(t, tm.teardown())
				must(t, checkResidualResourcesForRun(t.Context(), baseCfg, subRunID))
			})
		}
	})

	t.Run("template post-create failure drops clone and releases concurrency slot", func(t *testing.T) {
		ctx := t.Context()
		subRunID := "p" + strings.ReplaceAll(uuid.NewString(), "-", "")[:7]
		tm := newE4TemplateManager(subRunID, 1)
		t.Cleanup(func() {
			must(t, tm.teardown())
			must(t, checkResidualResourcesForRun(context.Background(), baseCfg, subRunID))
		})
		must(t, tm.ensureInitialized(baseCfg))

		injected := errors.New("injected post-create failure")
		fakeT := &recordedCleanupT{}
		_, cloneName, err := openProjectModelTestDBTemplateCore(fakeT, ctx, tm, baseCfg, mode, nil,
			func(context.Context, *sql.DB, string) error { return injected })
		if !errors.Is(err, injected) {
			t.Fatalf("expected injected post-create error, got %v", err)
		}
		fakeT.runLIFO()
		if len(fakeT.errs) > 0 {
			t.Fatalf("unexpected template cleanup errors: %v", fakeT.errs)
		}
		// Capacity-1 semaphore must be immediately acquirable after LIFO cleanup.
		select {
		case tm.sem <- struct{}{}:
			<-tm.sem
		default:
			t.Fatal("semaphore slot leaked after post-create failure")
		}
		var exists bool
		must(t, tm.adminDB.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM pg_database WHERE datname = $1)`, cloneName).Scan(&exists))
		if exists {
			t.Fatalf("cloned database %s leaked after post-create failure", cloneName)
		}
	})

	t.Run("teardown failure propagates to non-zero exit code", func(t *testing.T) {
		subRunID := "e" + strings.ReplaceAll(uuid.NewString(), "-", "")[:7]
		tm := newE4TemplateManager(subRunID, 1)
		must(t, tm.ensureInitialized(baseCfg))
		injected := errors.New("injected template drop failure")
		tm.teardownHook = func(ctx context.Context, adminDB *sql.DB, name string) error {
			ident := pgx.Identifier{name}.Sanitize()
			_, _ = adminDB.ExecContext(ctx, "DROP DATABASE IF EXISTS "+ident+" WITH (FORCE)")
			return injected
		}
		err := tm.teardown()
		if !errors.Is(err, injected) {
			t.Fatalf("expected teardown error %v, got %v", injected, err)
		}
		if code := finalizeTestMainExitCode(0, err, nil); code == 0 {
			t.Fatal("expected non-zero exit code when teardown returns an error")
		}
		must(t, checkResidualResourcesForRun(t.Context(), baseCfg, subRunID))
	})

	t.Run("concurrent template clones are isolated and use unique roles", func(t *testing.T) {
		ctx := t.Context()
		subRunID := "c" + strings.ReplaceAll(uuid.NewString(), "-", "")[:7]
		tm := newE4TemplateManager(subRunID, 2)
		t.Cleanup(func() {
			must(t, tm.teardown())
			must(t, checkResidualResourcesForRun(context.Background(), baseCfg, subRunID))
		})
		must(t, tm.ensureInitialized(baseCfg))

		// Verify sealed template database has ALLOW_CONNECTIONS false AND IS_TEMPLATE false,
		// refuses direct connections, and rejects cloning by a non-owner CREATEDB role.
		var allowConn, isTemplate bool
		must(t, tm.adminDB.QueryRowContext(ctx,
			`SELECT datallowconn, datistemplate FROM pg_database WHERE datname = $1`,
			tm.templateName).Scan(&allowConn, &isTemplate))
		if allowConn || isTemplate {
			t.Fatalf("expected sealed owner-only template (allowconn=false, istemplate=false), got allowconn=%v istemplate=%v", allowConn, isTemplate)
		}
		sealedDB := stdlib.OpenDB(*cloneConnConfigForDatabase(tm.adminCfg, tm.templateName, "", nil))
		t.Cleanup(func() { must(t, sealedDB.Close()) })
		if err := sealedDB.PingContext(ctx); err == nil {
			t.Fatal("expected sealed template database to refuse direct connections")
		}

		nonOwnerRole := fmt.Sprintf("ones_rt_%s_nonowner", subRunID)
		nonOwnerPass := "nonowner_pass_" + subRunID
		nonOwnerIdent := pgx.Identifier{nonOwnerRole}.Sanitize()
		_, err := tm.adminDB.ExecContext(ctx,
			"CREATE ROLE "+nonOwnerIdent+" LOGIN CREATEDB PASSWORD '"+nonOwnerPass+"'")
		must(t, err)
		t.Cleanup(func() {
			_, _ = tm.adminDB.ExecContext(context.Background(), "DROP ROLE IF EXISTS "+nonOwnerIdent)
		})
		nonOwnerCfg := cloneConnConfigForDatabase(tm.adminCfg, "", "", nil)
		nonOwnerCfg.User = nonOwnerRole
		nonOwnerCfg.Password = nonOwnerPass
		nonOwnerDB := stdlib.OpenDB(*nonOwnerCfg)
		t.Cleanup(func() { must(t, nonOwnerDB.Close()) })
		forbiddenClone := fmt.Sprintf("ones_t_%s_forbid", subRunID)
		forbiddenIdent := pgx.Identifier{forbiddenClone}.Sanitize()
		tplIdent := pgx.Identifier{tm.templateName}.Sanitize()
		if _, err := nonOwnerDB.ExecContext(ctx, "CREATE DATABASE "+forbiddenIdent+" WITH TEMPLATE "+tplIdent); err == nil {
			_, _ = tm.adminDB.ExecContext(context.Background(), "DROP DATABASE IF EXISTS "+forbiddenIdent+" WITH (FORCE)")
			t.Fatal("expected non-owner CREATEDB role to be denied cloning IS_TEMPLATE=false template")
		}

		var mu sync.Mutex
		seenDBs := make(map[string]bool)
		seenRoles := make(map[string]bool)
		t.Run("workers", func(t *testing.T) {
			for idx := range 3 {
				worker := idx
				t.Run(fmt.Sprintf("clone_%d", worker), func(t *testing.T) {
					t.Parallel()
					wctx := t.Context()
					db, cloneName, err := openProjectModelTestDBTemplateCore(t, wctx, tm, baseCfg, mode, nil, nil)
					must(t, err)
					var dbName string
					must(t, db.QueryRowContext(wctx, `SELECT current_database()`).Scan(&dbName))
					if dbName != cloneName {
						t.Fatalf("connected to %q, want %q", dbName, cloneName)
					}
					marker := fmt.Sprintf("clone-isolation-%d", worker)
					_, err = db.ExecContext(wctx, `INSERT INTO search_documents
						(tenant_id, project_id, object_kind, object_id, fragment_kind, content)
						VALUES ($1, $2, 'view', $3, 'title', $3)`,
						store.DemoTenantID, store.DemoProjectID, marker)
					must(t, err)
					var otherCount int
					must(t, db.QueryRowContext(wctx, `SELECT count(*) FROM search_documents WHERE object_id LIKE 'clone-isolation-%'`).Scan(&otherCount))
					if otherCount != 1 {
						t.Fatalf("worker %d saw %d clone-isolation markers; expected strict isolation (1)", worker, otherCount)
					}
					reconn := stdlib.OpenDB(*testDBConfigFor(t, db))
					t.Cleanup(func() { must(t, reconn.Close()) })
					var reconnDB string
					must(t, reconn.QueryRowContext(wctx, `SELECT current_database()`).Scan(&reconnDB))
					if reconnDB != dbName {
						t.Fatalf("reconnect landed on %q instead of clone %q", reconnDB, dbName)
					}
					role := testRuntimeRoleName(t)
					mu.Lock()
					seenDBs[dbName] = true
					seenRoles[role] = true
					mu.Unlock()
				})
			}
		})
		if len(seenDBs) != 3 {
			t.Fatalf("expected 3 distinct clone databases, got %d", len(seenDBs))
		}
		if len(seenRoles) != 3 {
			t.Fatalf("expected 3 distinct runtime role names, got %d", len(seenRoles))
		}
	})
}
