// Package pgfixture manages isolated PostgreSQL integration test databases.
package pgfixture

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

	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld/searchfixture"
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
	harnessActive atomic.Bool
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
		migrateFn: func(ctx context.Context, db *sql.DB) error { return schema.Migrate(ctx, db) },
		seedFn:    SeedDemo,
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

// Run wraps a package's TestMain with template teardown and resource auditing.
func Run(m *testing.M) int {
	harnessActive.Store(true)
	e4Profile.startWall = time.Now()
	e4Profile.mode = currentTestDBMode()
	code := m.Run()
	cleanupErr := finalizeE4PackageResources()
	if os.Getenv("ONES_TEST_DB_PROFILE") == "1" {
		e4Profile.printSummary()
	}
	return finalizeTestMainExitCode(code, cleanupErr, os.Stderr)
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

// ConnectionConfig returns a defensive copy of the pgx.ConnConfig bound to db,
// preserving the clone database, TLS settings, credentials, and connection options.
func ConnectionConfig(t *testing.T, db *sql.DB) *pgx.ConnConfig {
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

// RuntimeRoleName returns a cluster-unique runtime role identifier scoped to
// the current test binary run and individual clone/test call so parallel clones
// sharing the same schema name never collide on global pg_roles names.
func RuntimeRoleName(t *testing.T) string {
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

// OpenWithTracer opens an isolated, migrated and seeded database with optional SQL tracing.
func OpenWithTracer(t *testing.T, ctx context.Context, tracer pgx.QueryTracer) *sql.DB {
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
		if !harnessActive.Load() {
			t.Fatal("pgfixture.Run must wrap TestMain in template mode so the package template is removed")
		}
		db, _, err := openProjectModelTestDBTemplateCore(t, ctx, e4Template, baseCfg, mode, tracer, nil)
		must(t, err)
		return db
	}
	migrateFn := func(ctx context.Context, db *sql.DB) error {
		return schema.Migrate(ctx, db)
	}
	db, _, err := openProjectModelTestDBSchemaCore(t, ctx, baseCfg, mode == testDBModeSchemaOnce, tracer, migrateFn, SeedDemo)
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
	schema := Identifier("ones_test_")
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

// Open opens an isolated database using the configured PostgreSQL test fixture.
func Open(t *testing.T, ctx context.Context) *sql.DB {
	t.Helper()
	return OpenWithTracer(t, ctx, nil)
}

// Identifier quotes a schema name unique across concurrent test packages.
func Identifier(prefix string) string {
	return pgx.Identifier{prefix + strings.ReplaceAll(uuid.NewString(), "-", "")}.Sanitize()
}

// SeedDemo seeds the demo records and their search documents in one transaction.
func SeedDemo(ctx context.Context, db *sql.DB) error {
	return schema.SeedDemo(ctx, db,
		searchfixture.SeedDemoRecordDocuments(schema.DemoTenantID, schema.DemoProjectID),
		searchfixture.SeedDemoCatalogDocuments(schema.DemoTenantID, schema.DemoProjectID),
	)
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}
