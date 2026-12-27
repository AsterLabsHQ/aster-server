package pgfixture

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"

	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
)

func TestCloneConnConfigPreservesCredentialsTLSAndParams(t *testing.T) {
	t.Run("reserved characters in user and password with TLS and runtime params", func(t *testing.T) {
		rawPass := `p@ss:w/rd?a=1#b%20&c!`
		rawUser := `ones+admin@test`
		dsn := "postgres://" + url.UserPassword(rawUser, rawPass).String() +
			"@db.internal.test:5433/orig_db?sslmode=verify-full&application_name=ones_probe&connect_timeout=7&statement_timeout=15000"
		base, err := pgx.ParseConfig(dsn)
		if err != nil {
			t.Fatalf("parse complex DSN: %v", err)
		}
		cloned := cloneConnConfigForDatabase(base, "ones_t_clone_1", `"ones_app_1"`, nil)

		if cloned.Database != "ones_t_clone_1" {
			t.Fatalf("database = %q, want ones_t_clone_1", cloned.Database)
		}
		if base.Database != "orig_db" {
			t.Fatalf("base config mutated: database = %q", base.Database)
		}
		if cloned.User != rawUser || cloned.Password != rawPass {
			t.Fatalf("credentials corrupted: user=%q password=%q", cloned.User, cloned.Password)
		}
		if cloned.Host != "db.internal.test" || cloned.Port != 5433 {
			t.Fatalf("host/port corrupted: %s:%d", cloned.Host, cloned.Port)
		}
		if cloned.TLSConfig == nil || cloned.TLSConfig.ServerName != "db.internal.test" {
			t.Fatalf("TLS verify-full config lost: %+v", cloned.TLSConfig)
		}
		if cloned.ConnectTimeout != 7*time.Second {
			t.Fatalf("connect_timeout lost: %v", cloned.ConnectTimeout)
		}
		if cloned.RuntimeParams["application_name"] != "ones_probe" || cloned.RuntimeParams["statement_timeout"] != "15000" {
			t.Fatalf("runtime params lost: %+v", cloned.RuntimeParams)
		}
		if cloned.RuntimeParams["search_path"] != `"ones_app_1"` {
			t.Fatalf("search_path = %q", cloned.RuntimeParams["search_path"])
		}
		if _, leaked := base.RuntimeParams["search_path"]; leaked {
			t.Fatalf("base RuntimeParams mutated with search_path")
		}
	})

	t.Run("IPv6 and multi-host fallbacks preserved", func(t *testing.T) {
		dsn := "postgres://ones:secret@[::1]:5432,[::1]:5433/orig_db?sslmode=disable&target_session_attrs=read-write"
		base, err := pgx.ParseConfig(dsn)
		if err != nil {
			t.Fatalf("parse IPv6 multi-host DSN: %v", err)
		}
		cloned := cloneConnConfigForDatabase(base, "ones_t_clone_2", `"ones_app_2"`, nil)
		if cloned.Host != "::1" || cloned.Port != 5432 || cloned.Database != "ones_t_clone_2" {
			t.Fatalf("IPv6 primary corrupted: host=%q port=%d db=%q", cloned.Host, cloned.Port, cloned.Database)
		}
		if len(cloned.Fallbacks) == 0 || cloned.Fallbacks[0].Host != "::1" || cloned.Fallbacks[0].Port != 5433 {
			t.Fatalf("multi-host fallbacks lost: %+v", cloned.Fallbacks)
		}
	})

	t.Run("Unix socket host preserved", func(t *testing.T) {
		dsn := "host=/var/run/postgresql user=ones password='a b=c' dbname=orig_db sslmode=disable"
		base, err := pgx.ParseConfig(dsn)
		if err != nil {
			t.Fatalf("parse unix socket DSN: %v", err)
		}
		cloned := cloneConnConfigForDatabase(base, "ones_t_clone_3", "", nil)
		if cloned.Host != "/var/run/postgresql" || cloned.Password != "a b=c" || cloned.Database != "ones_t_clone_3" {
			t.Fatalf("unix socket config corrupted: host=%q pass=%q db=%q", cloned.Host, cloned.Password, cloned.Database)
		}
		if _, has := cloned.RuntimeParams["search_path"]; has {
			t.Fatalf("expected empty search_path to clear search_path param")
		}
	})
}

func TestFinalizeTestMainExitCodeReflectsCleanupFailure(t *testing.T) {
	if got := finalizeTestMainExitCode(0, nil, nil); got != 0 {
		t.Fatalf("got %d, want 0", got)
	}
	if got := finalizeTestMainExitCode(0, errors.New("drop failed"), nil); got != 1 {
		t.Fatalf("got %d, want 1 when cleanup fails", got)
	}
	if got := finalizeTestMainExitCode(2, errors.New("drop failed"), nil); got != 2 {
		t.Fatalf("got %d, want original non-zero exit code 2 preserved", got)
	}
}

func TestMain(m *testing.M) {
	os.Exit(Run(m))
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

	schemaName := Identifier("ones_idem_")
	_, err = admin.ExecContext(ctx, "CREATE SCHEMA "+schemaName)
	must(t, err)
	t.Cleanup(func() {
		cleanup, stop := context.WithTimeout(context.Background(), 30*time.Second)
		defer stop()
		if _, err := admin.ExecContext(cleanup, "DROP SCHEMA IF EXISTS "+schemaName+" CASCADE"); err != nil {
			t.Error(err)
		}
	})

	db := stdlib.OpenDB(*cloneConnConfigForDatabase(cfg, "", schemaName, nil))
	t.Cleanup(func() { must(t, db.Close()) })

	for range 2 {
		must(t, schema.Migrate(ctx, db))
		must(t, SeedDemo(ctx, db))
	}
	must(t, schema.CheckRuntimeSchema(ctx, db))

	var migrationCount, tenantCount, recordCount int
	must(t, db.QueryRowContext(ctx, `SELECT CASE WHEN bool_and(name='0001_baseline.sql'
 AND checksum ~ '^[a-f0-9]{64}$') THEN count(*) ELSE 0 END FROM schema_migrations`).Scan(&migrationCount))
	must(t, db.QueryRowContext(ctx, `SELECT count(*) FROM tenants WHERE id = $1`, schema.DemoTenantID).Scan(&tenantCount))
	must(t, db.QueryRowContext(ctx, `SELECT count(*) FROM records WHERE tenant_id = $1`, schema.DemoTenantID).Scan(&recordCount))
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
						schema.DemoTenantID, schema.DemoProjectID, marker)
					must(t, err)
					var otherCount int
					must(t, db.QueryRowContext(wctx, `SELECT count(*) FROM search_documents WHERE object_id LIKE 'clone-isolation-%'`).Scan(&otherCount))
					if otherCount != 1 {
						t.Fatalf("worker %d saw %d clone-isolation markers; expected strict isolation (1)", worker, otherCount)
					}
					reconn := stdlib.OpenDB(*ConnectionConfig(t, db))
					t.Cleanup(func() { must(t, reconn.Close()) })
					var reconnDB string
					must(t, reconn.QueryRowContext(wctx, `SELECT current_database()`).Scan(&reconnDB))
					if reconnDB != dbName {
						t.Fatalf("reconnect landed on %q instead of clone %q", reconnDB, dbName)
					}
					role := RuntimeRoleName(t)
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
