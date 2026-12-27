package schema

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/stdlib"

	eventbusbiz "github.com/AsterLabsHQ/aster-server/internal/biz/eventbus"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	"github.com/AsterLabsHQ/aster-server/internal/data/jobs"
	"github.com/AsterLabsHQ/aster-server/internal/data/outbox"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema/migrate"
)

const (
	provisionPath = "../../../deploy/postgres/provision-runtime.sql"
	identityRole  = "aster_identity_runtime"
	projectRole   = "aster_project_runtime"
	probeRole     = "aster_probe_runtime"
)

type schemaFixture struct {
	t         *testing.T
	db        *sql.DB
	logins    map[string]*sql.DB
	namespace string
}

// The fixture controls when migrations commit and uses separate login sessions for startup checks.
func openSchemaFixture(t *testing.T, roles []string) schemaFixture {
	t.Helper()
	dsn := os.Getenv("ONES_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set ONES_TEST_DATABASE_URL to enable the PostgreSQL integration test")
	}
	cfg, err := pgx.ParseConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	open := func(cfg *pgx.ConnConfig) *sql.DB {
		db := stdlib.OpenDB(*cfg)
		t.Cleanup(func() {
			if err := db.Close(); err != nil {
				t.Error(err)
			}
		})
		return db
	}
	// The fixed LOGIN names are cluster-wide. Serialize with the server
	// integration tests on the common admin database, even in template mode.
	admin := open(cfg)
	guard, err := admin.BeginTx(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = guard.Rollback() })
	if _, err := guard.ExecContext(t.Context(), "SELECT pg_advisory_xact_lock(49464612283)"); err != nil {
		t.Fatal(err)
	}
	create := func(query, cleanup string) {
		t.Helper()
		if _, err := admin.ExecContext(t.Context(), query); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if _, err := admin.ExecContext(context.Background(), cleanup); err != nil {
				t.Error(err)
			}
		})
	}
	for _, role := range roles {
		create("CREATE ROLE "+role+" LOGIN NOINHERIT", "DROP ROLE "+role)
	}
	namespace := "ones_schema_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	create("CREATE SCHEMA "+namespace, "DROP SCHEMA "+namespace+" CASCADE")
	cfg.RuntimeParams["search_path"] = namespace
	f := schemaFixture{t, open(cfg), make(map[string]*sql.DB), namespace}
	for _, role := range roles {
		login := cfg.Copy()
		login.RuntimeParams["role"] = role
		f.logins[role] = open(login)
	}
	return f
}

func (f schemaFixture) exec(query string, args ...any) {
	f.t.Helper()
	if _, err := f.db.ExecContext(f.t.Context(), query, args...); err != nil {
		f.t.Fatal(err)
	}
}

func (f schemaFixture) assert(query string, args ...any) {
	f.t.Helper()
	var ok bool
	if err := f.db.QueryRowContext(f.t.Context(), query, args...).Scan(&ok); err != nil {
		f.t.Fatal(err)
	}
	if !ok {
		f.t.Fatalf("failed SQL assertion %s (%v)", query, args)
	}
}

func (f schemaFixture) readStatus(role string) runtimeStatus {
	f.t.Helper()
	return f.scanStatus(f.logins[role].QueryRowContext(f.t.Context(), statusSQL))
}

const statusSQL = "SELECT to_jsonb(runtime_schema_status) FROM runtime_schema_status"

func (f schemaFixture) scanStatus(row *sql.Row) runtimeStatus {
	f.t.Helper()
	var raw []byte
	if err := row.Scan(&raw); err != nil {
		f.t.Fatal(err)
	}
	var status runtimeStatus
	if err := json.Unmarshal(raw, &status); err != nil {
		f.t.Fatal(err)
	}
	return status
}

func readFixtureSQL(t *testing.T, path string) string {
	t.Helper()
	script, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(script)
}

// Run the checked-in psql block on its own transaction. beforeCommit can
// restart a service on a separate connection while both changes are pending.
func (f schemaFixture) provision(role string, beforeCommit func()) error {
	f.t.Helper()
	ctx := f.t.Context()
	tx, err := f.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := f.provisionTx(tx, role); err != nil {
		return err
	}
	if beforeCommit != nil {
		beforeCommit()
	}
	return tx.Commit()
}

func (f schemaFixture) provisionTx(tx *sql.Tx, role string) error {
	f.t.Helper()
	ctx := f.t.Context()
	if _, err := tx.ExecContext(ctx, `SELECT set_config('ones.provision_app_schema', $1, true),
		set_config('ones.provision_runtime_role', $2, true)`, f.namespace, role); err != nil {
		return err
	}
	const start, end = "DO $provision$", "$provision$;"
	_, rest, found := strings.Cut(readFixtureSQL(f.t, provisionPath), start)
	body, _, complete := strings.Cut(rest, end)
	if !found || !complete {
		f.t.Fatal("missing provision block in " + provisionPath)
	}
	_, err := tx.ExecContext(ctx, "SET LOCAL search_path = pg_catalog;"+start+body+end)
	return err
}

func (f schemaFixture) activate(roles ...string) {
	f.t.Helper()
	for _, role := range roles {
		if err := f.provision(role, nil); err != nil {
			f.t.Fatalf("provision %s: %v", role, err)
		}
	}
}

func TestEmbeddedBaselineChecksum(t *testing.T) {
	raw, err := files.ReadFile("migrations/" + migrate.Name)
	if err != nil {
		t.Fatal(err)
	}
	want := fmt.Sprintf("%x", sha256.Sum256([]byte(strings.ReplaceAll(string(raw), "\r\n", "\n"))))
	if planError != nil || sharedPlan.Checksum() != want {
		t.Fatalf("embedded baseline checksum = %s, want %s: %v", sharedPlan.Checksum(), want, planError)
	}
}

func TestBaselineAndLoginTransactions(t *testing.T) {
	roles := []string{"aster_runtime", identityRole, projectRole, "aster_planning_runtime", "aster_workitem_runtime", "aster_insights_runtime", "aster_relay_runtime"}
	f := openSchemaFixture(t, append(roles, probeRole))
	defaults := "ALTER DEFAULT PRIVILEGES IN SCHEMA " + f.namespace
	f.exec(defaults + " GRANT SELECT ON TABLES TO aster_identity_runtime")
	if err := Migrate(t.Context(), f.db); err == nil || !strings.Contains(err.Error(), "aster_identity_runtime has privileges on internal table") {
		t.Fatalf("default ACL: %v", err)
	}
	f.assert("SELECT to_regclass('schema_migrations') IS NULL AND to_regclass('runtime_grant_checksums') IS NULL")
	f.exec(defaults + " REVOKE SELECT ON TABLES FROM aster_identity_runtime")
	seeds := 0
	seed := func(ctx context.Context, tx *sql.Tx) error {
		seeds++
		var name, checksum string
		if err := tx.QueryRowContext(ctx, "SELECT name, checksum FROM schema_migrations").Scan(&name, &checksum); err != nil {
			return err
		}
		if name != migrate.Name || checksum != sharedPlan.Checksum() {
			return errors.New("seed observed the wrong ledger")
		}
		return nil
	}
	if err := Migrate(t.Context(), f.db, seed); err != nil || seeds != 1 {
		t.Fatalf("installation ran %d seeds: %v", seeds, err)
	}
	f.assert(`SELECT count(*)=1 AND bool_and(name=$1 AND checksum=$2) FROM schema_migrations`, migrate.Name, sharedPlan.Checksum())
	f.assert(`SELECT count(*)=20 FROM pg_attribute a JOIN pg_class c ON c.oid=a.attrelid
 WHERE c.relnamespace=current_schema()::regnamespace AND c.relkind='r' AND a.attname='runtime_lock'
 AND a.atttypid='boolean'::regtype AND NOT a.attisdropped`)
	f.assert(`SELECT NOT EXISTS(SELECT FROM pg_proc p, LATERAL aclexplode(coalesce(p.proacl,acldefault('f',p.proowner))) acl
 WHERE p.pronamespace=current_schema()::regnamespace AND acl.grantee=0)`)
	f.assert("SELECT NOT EXISTS (SELECT FROM runtime_grant_checksums)")
	t.Run("explicit schema", func(t *testing.T) {
		f := f
		f.t = t
		f.checkMigrationTarget()
	})
	if err := f.provision(probeRole, nil); err == nil || !strings.Contains(err.Error(), "unknown service runtime role") {
		t.Fatalf("unknown role: %v", err)
	}
	for _, tc := range []struct{ object, privilege, role string }{
		{"schema_migrations", "SELECT(name)", "aster_runtime"},
		{"schema_migrations", "SELECT(name)", probeRole},
		{"runtime_grant_checksums", "UPDATE(checksum)", identityRole},
		{"runtime_grant_checksums", "SELECT", identityRole},
	} {
		f.exec("GRANT " + tc.privilege + " ON " + tc.object + " TO " + tc.role)
		if err := Migrate(t.Context(), f.db); err == nil || !strings.Contains(err.Error(), "privileges on internal table "+tc.object) {
			t.Fatalf("%s: %v", tc.object, err)
		}
		if err := f.provision(tc.role, nil); err == nil {
			t.Fatal("provisioned with internal access")
		}
		f.exec("REVOKE " + tc.privilege + " ON " + tc.object + " FROM " + tc.role)
	}
	f.activate(roles...)
	f.assert(`SELECT count(*)=$1 AND bool_and(NOT has_any_column_privilege(role_name::name, 'runtime_grant_checksums','SELECT, INSERT, UPDATE, REFERENCES')
  AND NOT has_any_column_privilege(role_name::name,'schema_migrations','SELECT, INSERT, UPDATE, REFERENCES')) FROM runtime_grant_checksums`, len(roles))
	for _, role := range roles {
		status := f.readStatus(role)
		if err := status.checkGrants(role); err != nil || !status.PrivilegesReady {
			t.Fatalf("%s: ACL ready %v, %v", role, status.PrivilegesReady, err)
		}
	}
	f.exec("CREATE TABLE grant_probe(id int)")
	f.activate("aster_runtime")
	f.assert(`SELECT NOT has_table_privilege('aster_runtime','grant_probe','SELECT, INSERT, UPDATE, DELETE')
		AND NOT has_any_column_privilege('aster_runtime','grant_probe','SELECT, INSERT, UPDATE')`)

	t.Run("grant changes", func(t *testing.T) {
		f := f
		f.t = t
		f.checkGrantChanges()
	})
	t.Run("manifest and catalog drift", func(t *testing.T) {
		f := f
		f.t = t
		f.checkGrantDrift()
	})
}

func (f schemaFixture) checkMigrationTarget() {
	t := f.t
	target, missing := f.namespace+"_target", f.namespace+"_missing"
	f.exec("CREATE SCHEMA " + target)
	defer f.exec("DROP SCHEMA " + target + " CASCADE")
	// A missing search-path entry normally resolves to the next installation.
	path := missing + "," + f.namespace
	dsn := os.Getenv("ONES_TEST_DATABASE_URL")
	if strings.HasPrefix(dsn, "postgres://") || strings.HasPrefix(dsn, "postgresql://") {
		u, err := url.Parse(dsn)
		if err != nil {
			t.Fatal("invalid test database URL")
		}
		q := u.Query()
		q.Set("search_path", path)
		u.RawQuery = q.Encode()
		dsn = u.String()
	} else {
		dsn += " search_path=" + path
	}
	open := func(name string) *sql.DB {
		t.Helper()
		db, err := platformdb.Open(dsn, name, platformdb.PoolConfig{MaxIdleConns: 1})
		if err != nil {
			t.Fatal("cannot configure migration pool")
		}
		t.Cleanup(func() { db.Close() })
		return db
	}
	other := schemaFixture{t: t, db: open(target), namespace: target}
	for range 2 {
		if err := Migrate(t.Context(), other.db); err != nil {
			t.Fatal(err)
		}
		other.assert("SELECT current_schema()::text=$1 AND count(*)=1 FROM schema_migrations", target)
	}
	other.activate(identityRole)
	other.assert("SELECT count(*)=1 FROM runtime_grant_checksums WHERE role_name=$1", identityRole)
	f.assert("SELECT NOT EXISTS (SELECT FROM runtime_grant_checksums)")
	for _, db := range []*sql.DB{open(missing), f.logins[probeRole]} {
		if err := Migrate(t.Context(), db); err == nil || !strings.Contains(err.Error(), "migration schema is missing or inaccessible") {
			t.Fatalf("unavailable schema: %v", err)
		}
	}
}

func (f schemaFixture) checkGrantChanges() {
	t := f.t
	ctx := t.Context()
	var applied time.Time
	if err := f.db.QueryRowContext(ctx, "SELECT applied_at FROM schema_migrations").Scan(&applied); err != nil {
		t.Fatal(err)
	}
	// Change one permission in the generated view, keeping the baseline fixed.
	const row = "('aster_identity_runtime', 'record_comments', 'workitem', 's',"
	expanded := strings.Replace(serviceGrantsSQL, row, strings.Replace(row, "'s'", "'si'", 1), 1)
	initial := grantChecksum(embeddedGrants(identityRole))
	added := grantChecksum(manifestGrants(expanded, identityRole))
	if initial == added {
		t.Fatal("missing identity SELECT fixture")
	}
	expanded = strings.Replace(expanded, initial, added, 1)
	assertState := func(digest string, insert bool) {
		t.Helper()
		f.assert(`SELECT checksum=$1 AND has_table_privilege(role_name::name,'record_comments','INSERT')=$2
			AND has_table_privilege(role_name::name,'record_comments','SELECT')
			FROM runtime_grant_checksums WHERE role_name='aster_identity_runtime'`, digest, insert)
		f.assert(`SELECT count(*)=1 AND bool_and(name=$1 AND checksum=$2 AND applied_at=$3)
			FROM schema_migrations`, migrate.Name, sharedPlan.Checksum(), applied)
	}
	// Force the final comparison to fail after both kinds of checksum write.
	rejectPublic := func() {
		t.Helper()
		f.exec("GRANT UPDATE(id) ON grant_probe TO PUBLIC")
		if err := f.provision(identityRole, nil); err == nil || !strings.Contains(err.Error(), "privileges do not match the manifest: grant_probe") {
			t.Fatalf("PUBLIC column: %v", err)
		}
		f.exec("REVOKE UPDATE(id) ON grant_probe FROM PUBLIC")
	}
	f.exec("DELETE FROM runtime_grant_checksums WHERE role_name=$1", identityRole)
	f.exec("GRANT SELECT ON grant_probe TO aster_identity_runtime")
	rejectPublic()
	f.assert(`SELECT NOT EXISTS (SELECT FROM runtime_grant_checksums WHERE role_name=$1)
		AND has_table_privilege($1::name,'grant_probe','SELECT')`, identityRole)
	f.activate(identityRole)
	f.assert("SELECT NOT has_table_privilege('aster_identity_runtime','grant_probe','SELECT')")

	f.exec(expanded)
	rejectPublic()
	assertState(initial, false)

	for _, tc := range []struct {
		before, after string
		add           bool
	}{
		{initial, added, true},
		{added, initial, false},
	} {
		if !tc.add {
			f.exec(serviceGrantsSQL)
		}
		if err := f.provision(identityRole, func() {
			assertState(tc.before, !tc.add)
			if err := CheckServiceRuntimeSchema(ctx, f.logins[projectRole], "project"); err != nil {
				t.Fatal(err)
			}
		}); err != nil {
			t.Fatal(err)
		}
		assertState(tc.after, tc.add)
		if !f.readStatus(identityRole).PrivilegesReady {
			t.Fatal("installed permissions do not match the view")
		}
		var want error
		if tc.add {
			want = RuntimeGrantMismatch
		}
		if err := CheckServiceRuntimeSchema(ctx, f.logins[identityRole], "identity"); !errors.Is(err, want) {
			t.Fatalf("identity startup = %v, want %v", err, want)
		}
		for _, role := range []string{projectRole, "aster_runtime"} {
			status := f.readStatus(role)
			if err := status.checkGrants(role); err != nil || !status.PrivilegesReady {
				t.Fatalf("grant change affected %s: %v", role, err)
			}
		}
	}
	check := func() {
		t.Helper()
		if err := CheckServiceRuntimeSchema(ctx, f.logins[identityRole], "identity"); err != nil {
			t.Fatal(err)
		}
	}
	if err := f.provision(identityRole, check); err != nil {
		t.Fatal(err)
	}
	check()
}

func (f schemaFixture) checkGrantDrift() {
	t := f.t
	var def string
	if err := f.db.QueryRowContext(t.Context(), "SELECT pg_get_viewdef('runtime_service_grants'::regclass)").Scan(&def); err != nil {
		t.Fatal(err)
	}
	def = strings.TrimSuffix(strings.TrimSpace(def), ";")
	for _, tc := range []struct {
		name, role, object, field, value, revoke string
	}{
		{"null digest", identityRole, "record_comments", "role_grants_checksum", "NULL", ""},
		{"conflicting digest", identityRole, "record_comments", "role_grants_checksum", "'other'", ""},
		{"object", identityRole, "account_contacts", "object_name", "'replacement'", ""},
		{"permission", identityRole, "account_contacts", "permissions", "'s'", ""},
		{"lock", identityRole, "projects", "lock_column", "'wrong_lock'", ""},
		{"shared", "aster_runtime", "records", "permissions", "'s'", ""},
		{"matching reduced ACL", identityRole, "account_contacts", "permissions", "'s'", "INSERT, UPDATE, DELETE"},
		{"omit object and ACL", identityRole, "record_comments", "", "", "SELECT"},
		{"omit lock and ACL", identityRole, "projects", "permissions", "'s'", "UPDATE(runtime_lock)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := f
			f.t = t
			ctx := t.Context()
			tx, err := f.db.BeginTx(ctx, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback()
			exec := func(query string) {
				t.Helper()
				if _, err := tx.ExecContext(ctx, query); err != nil {
					t.Fatal(err)
				}
			}
			match := fmt.Sprintf("role_name='%s' AND object_name='%s'", tc.role, tc.object)
			cols := []string{"role_name", "object_name", "owner_service", "permissions", "task", "role_grants_checksum", "lock_column"}
			where := ""
			if tc.field == "" {
				where = " WHERE NOT (" + match + ")"
			} else {
				for i, col := range cols {
					if col == tc.field {
						cols[i] = fmt.Sprintf("CASE WHEN %s THEN %s ELSE %s END AS %s", match, tc.value, col, col)
					} else if col == "lock_column" && tc.revoke == "UPDATE(runtime_lock)" {
						cols[i] = "CASE WHEN " + match + " THEN NULL ELSE lock_column END AS lock_column"
					}
				}
			}
			exec("CREATE OR REPLACE VIEW runtime_service_grants AS SELECT " + strings.Join(cols, ",") + " FROM (" + def + ") g" + where)
			if tc.revoke != "" {
				exec("REVOKE " + tc.revoke + " ON " + tc.object + " FROM " + tc.role)
			}
			exec("SET LOCAL ROLE " + tc.role)
			status := f.scanStatus(tx.QueryRowContext(ctx, statusSQL))
			if status.PrivilegesReady != (tc.revoke != "") {
				t.Errorf("SQL readiness = %v", status.PrivilegesReady)
			}
			if err := status.checkGrants(tc.role); !errors.Is(err, RuntimeGrantMismatch) {
				t.Errorf("Go grant comparison: %v", err)
			}
			exec("RESET ROLE")
			if err := f.provisionTx(tx, tc.role); err == nil || !strings.Contains(err.Error(), "invalid manifest") {
				t.Errorf("provisioning: %v", err)
			}
		})
	}
	f.exec("ALTER TABLE account_contacts RENAME TO renamed_contacts")
	for _, role := range []string{identityRole, "aster_runtime"} {
		if f.readStatus(role).PrivilegesReady || f.provision(role, nil) == nil {
			t.Fatalf("%s accepted a missing object", role)
		}
	}
	f.exec("ALTER TABLE renamed_contacts RENAME TO account_contacts")
	t.Run("outbox update requires the exact write policy", func(t *testing.T) {
		f := f
		f.t = t
		var def string
		if err := f.db.QueryRowContext(t.Context(), "SELECT pg_get_viewdef('runtime_table_write_policy'::regclass)").Scan(&def); err != nil {
			t.Fatal(err)
		}
		restore := "CREATE OR REPLACE VIEW runtime_table_write_policy AS " + def
		f.exec(strings.Replace(restore, "cross_space_authorizations_captured", "payload", 1))
		defer f.exec(restore)
		if f.readStatus("aster_runtime").PrivilegesReady || f.provision("aster_runtime", nil) == nil {
			t.Fatal("accepted a different outbox update column")
		}
	})
	f.exec("ALTER TABLE projects ALTER COLUMN runtime_lock SET DEFAULT false")
	if f.readStatus(identityRole).PrivilegesReady {
		t.Fatal("unsafe physical lock column accepted")
	}
	if err := Migrate(t.Context(), f.db); err == nil || !strings.Contains(err.Error(), "runtime lock column") {
		t.Fatalf("lock check: %v", err)
	}
}

func TestBootstrapValidatesLockBeforeLogin(t *testing.T) {
	f := openSchemaFixture(t, nil)
	raw := readFixtureSQL(t, "migrations/"+migrate.Name)
	plan, err := migrate.Embedded(fstest.MapFS{"migrations/" + migrate.Name: {Data: []byte(raw + "\nALTER TABLE records RENAME COLUMN runtime_lock TO wrong_lock;")}})
	if err != nil {
		t.Fatal(err)
	}
	plan.Refresh = installViews
	if err := plan.Apply(t.Context(), f.db); err == nil || !strings.Contains(err.Error(), "unsafe or missing runtime lock column: records") {
		t.Fatalf("unsafe lock: %v", err)
	}
	f.assert(`SELECT to_regclass('schema_migrations') IS NULL AND to_regclass('records') IS NULL
 AND to_regclass('runtime_grant_checksums') IS NULL`)
}

func TestInternalACLBeforeRuntimeProvisionOnPostgres(t *testing.T) {
	f := openSchemaFixture(t, nil)
	reject := func(table string) {
		t.Helper()
		err := Migrate(t.Context(), f.db)
		if err == nil || !strings.Contains(err.Error(), "PUBLIC has privileges on internal table "+table) {
			t.Fatalf("expected PUBLIC access to %s to block migration, got %v", table, err)
		}
	}

	// The deployment creates the runtime logins only after migrating.
	defaults := "ALTER DEFAULT PRIVILEGES IN SCHEMA " + f.namespace
	f.exec(defaults + " GRANT SELECT ON TABLES TO PUBLIC")
	reject("schema_migrations")
	f.assert(`SELECT to_regclass('schema_migrations') IS NULL AND to_regclass('runtime_grant_checksums') IS NULL`)
	f.exec(defaults + " REVOKE SELECT ON TABLES FROM PUBLIC")
	if err := Migrate(t.Context(), f.db); err != nil {
		t.Fatal(err)
	}

	f.exec("GRANT SELECT(name) ON schema_migrations TO PUBLIC")
	reject("schema_migrations")
	f.exec("REVOKE SELECT(name) ON schema_migrations FROM PUBLIC")
	f.exec("GRANT UPDATE(checksum) ON runtime_grant_checksums TO PUBLIC")
	reject("runtime_grant_checksums")
}

const sampleRole = "aster_sample_runtime"

// Keep cluster-wide logins under the schema fixture's lock. A separate
// database from template0 rules out accidental reads from the shared schema.
func openTemplateDatabase(t *testing.T, shared schemaFixture) (schemaFixture, string) {
	t.Helper()
	cfg, err := pgx.ParseConfig(os.Getenv("ONES_TEST_DATABASE_URL"))
	if err != nil {
		t.Fatal(err)
	}
	name := shared.namespace
	shared.exec("CREATE DATABASE " + name + " TEMPLATE template0")
	t.Cleanup(func() {
		if _, err := shared.db.ExecContext(context.Background(), "DROP DATABASE IF EXISTS "+name+" WITH (FORCE)"); err != nil {
			t.Error(err)
		}
	})
	shared.exec("GRANT CONNECT ON DATABASE " + name + " TO " + sampleRole)
	cfg.Database = name
	cfg.RuntimeParams["search_path"] = name
	db := stdlib.OpenDB(*cfg)
	cfg = cfg.Copy()
	cfg.RuntimeParams["role"] = sampleRole
	login := stdlib.OpenDB(*cfg)
	t.Cleanup(func() { login.Close(); db.Close() })
	f := schemaFixture{t, db, map[string]*sql.DB{sampleRole: login}, name}
	f.exec("CREATE SCHEMA " + name)
	raw := readFixtureSQL(t, "template/0001_infra.sql")
	plan, err := migrate.Embedded(fstest.MapFS{
		"migrations/" + migrate.Name: {Data: []byte(raw + "\nCREATE TABLE sample_items(id text PRIMARY KEY);")},
	})
	if err != nil {
		t.Fatal(err)
	}
	plan.Refresh = func(ctx context.Context, tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, templateGrants(t)); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, runtimeStatusSQL)
		return err
	}
	if err := plan.Apply(t.Context(), db); err != nil {
		t.Fatal(err)
	}
	f.assert("SELECT NOT EXISTS (SELECT FROM runtime_grant_checksums)")
	f.assert("SELECT count(*)=1 AND bool_and(name=$1 AND checksum=$2) FROM schema_migrations", migrate.Name, plan.Checksum())
	if err := plan.Apply(t.Context(), db); err != nil {
		t.Fatal(err)
	}
	return f, plan.Checksum()
}

// Request full DML on the two logs to exercise the policy projection even
// when the manifest itself would allow updates.
func templateManifest() []runtimeGrant {
	grants := []runtimeGrant{
		{Object: "audit_events", Permissions: "siud"},
		{Object: "background_job_leases", Permissions: "siud"},
		{Object: "idempotency_keys", Permissions: "si"},
		{Object: "job_delivery_scopes", Permissions: "siu"},
		{Object: "message_outbox", Permissions: "siud"},
		{Object: "message_relay_queue", Permissions: "siu"},
		{Object: "message_relay_streams", Permissions: "siu"},
		{Object: "runtime_schema_status", Permissions: "s"},
		{Object: "sample_items", Permissions: "i"},
	}
	return grants
}

func templateGrants(t *testing.T) string {
	t.Helper()
	grants := templateManifest()
	data, err := json.Marshal(grants)
	if err != nil {
		t.Fatal(err)
	}
	return fmt.Sprintf(`CREATE OR REPLACE VIEW runtime_service_grants AS
        SELECT '%s'::text AS role_name, object AS object_name, 'sample'::text AS owner_service,
            permissions, ''::text AS task, '%s'::text AS role_grants_checksum, NULL::text AS lock_column
        FROM jsonb_to_recordset($grants$%s$grants$) AS g(object text, permissions text)`,
		sampleRole, grantChecksum(grants), data)
}

func checkTemplateStatus(t *testing.T, status runtimeStatus, checksum string) {
	t.Helper()
	if err := status.checkSchema(checksum); err != nil {
		t.Fatal(err)
	}
	if !status.PrivilegesReady || status.Checksum != grantChecksum(templateManifest()) || !slices.Equal(status.Grants, templateManifest()) {
		t.Fatal("template grants do not match")
	}
}

func TestInfrastructureTemplateOnPostgres(t *testing.T) {
	shared := openSchemaFixture(t, []string{"aster_runtime", "aster_relay_runtime", sampleRole})
	if err := Migrate(t.Context(), shared.db); err != nil {
		t.Fatal(err)
	}
	if err := SeedDemo(t.Context(), shared.db); err != nil {
		t.Fatal(err)
	}
	local, checksum := openTemplateDatabase(t, shared)
	compareTemplateCatalog(t, shared, local)
	checkTemplateAuditConstraints(t, local)
	for _, side := range []struct {
		name, role string
		f          schemaFixture
	}{
		{"shared", "aster_runtime", shared}, {"standalone", sampleRole, local},
	} {
		t.Run(side.name, func(t *testing.T) {
			f := side.f
			f.t = t
			f.activate(side.role)
			status := f.readStatus(side.role)
			if side.role == sampleRole {
				checkTemplateStatus(t, status, checksum)
			} else if !status.PrivilegesReady {
				t.Fatal("runtime ACL not ready")
			}
			f.assert(`SELECT count(*)=CASE WHEN $1='aster_runtime' THEN 3 ELSE 2 END
                AND bool_and(append_only AND can_insert AND NOT can_delete
                AND NOT can_update AND privileges_match AND
                (update_column IS NOT DISTINCT FROM CASE WHEN $1='aster_runtime' AND object_name='event_outbox'
                THEN 'cross_space_authorizations_captured'::name END))
                FROM runtime_object_privileges WHERE role_name=$1 AND object_name IN ('audit_events','event_outbox','message_outbox')`, side.role)
			f.assert(`SELECT NOT has_table_privilege($1::name,'runtime_grant_checksums','SELECT')
                AND NOT has_table_privilege($1::name,'schema_migrations','SELECT')`, side.role)
			f.exec(`CREATE TABLE clock_probe(created_at timestamptz, updated_at timestamptz);
				CREATE TRIGGER touch BEFORE UPDATE ON clock_probe FOR EACH ROW EXECUTE FUNCTION set_core_entity_updated_at();
				INSERT INTO clock_probe VALUES ('epoch','epoch'),('epoch','infinity'),('infinity','epoch')`)
			f.assert(`WITH touched AS (
				UPDATE clock_probe SET updated_at='-infinity' RETURNING created_at, updated_at
			) SELECT count(*) FILTER (WHERE updated_at=statement_timestamp())=1
				AND count(*) FILTER (WHERE updated_at='infinity')=2
				AND bool_and(updated_at >= created_at) FROM touched`)
			checkTemplateLeases(t, f, side.role)
			checkTemplateEvents(t, f, side.role)
		})
	}
}

func checkTemplateLeases(t *testing.T, f schemaFixture, role string) {
	t.Helper()
	ctx, login := t.Context(), f.logins[role]
	queue := jobs.WebhookDeliveryQueue
	if role == sampleRole {
		queue = "sample_delivery"
	}
	store := jobs.NewStore(login, jobs.Policy{})
	key := jobs.Key{Queue: string(queue), TenantID: DemoTenantID, ScopeID: "route", ID: "job"}
	claim := func() *jobs.Lease {
		t.Helper()
		lease, err := store.Claim(ctx, key)
		if err != nil || lease == nil {
			t.Fatalf("claim: %+v, %v", lease, err)
		}
		return lease
	}
	first := claim()
	if other, err := store.Claim(ctx, key); err != nil || other != nil {
		t.Fatalf("claimed busy lease: %+v, %v", other, err)
	}
	f.exec("UPDATE background_job_leases SET leased_until = '-infinity' WHERE job_key = 'job'")
	current := claim()
	if err := store.Release(ctx, first); !errors.Is(err, jobs.ErrLeaseLost) {
		t.Fatalf("stale release: %v", err)
	}
	if failure, err := store.Fail(ctx, current, "timeout"); err != nil || failure.Attempt != 1 || failure.NextAttemptAt == nil {
		t.Fatalf("retry: %+v, %v", failure, err)
	}
	f.exec("UPDATE background_job_leases SET available_at = '-infinity' WHERE job_key = 'job'")
	retry := claim()
	if retry.Attempts != 1 {
		t.Fatalf("lost attempt count: %+v", retry)
	}
	err := platformdb.NewTxManager(login).ReadWrite(ctx, func(tx *sql.Tx) error {
		if err := jobs.TouchDeliveryScopeTx(ctx, tx, queue, key.TenantID, key.ScopeID); err != nil {
			return err
		}
		if err := jobs.RecordDeliveryOutcomeTx(ctx, tx, queue, key.TenantID, key.ScopeID, false); err != nil {
			return err
		}
		return store.Complete(ctx, tx, retry)
	})
	if err != nil {
		t.Fatal(err)
	}
	f.assert(`SELECT count(*) = 2 AND NOT EXISTS (SELECT FROM background_job_leases WHERE job_key = 'job')
        FROM job_delivery_scopes WHERE queue_kind = $1 AND tenant_id = $2 AND route_key IN ('', 'route')`, queue, key.TenantID)
}

func checkTemplateAuditConstraints(t *testing.T, f schemaFixture) {
	t.Helper()
	f.exec(`INSERT INTO audit_events (id, tenant_id, scope_kind, scope_id, actor_kind, actor_id,
		origin_kind, origin_id, caused_by_automation_project_id, caused_by_automation_run_id,
		request_id, event_type, resource_type, resource_id, resource_revision, details, private_changes)
		VALUES ('probe','tenant','sample','item','member','actor','timer','source','project','run',
			'request','sample.created','item','item',1,'{}','[]')`)
	for _, change := range []string{
		"actor_kind='Automation'", "actor_kind=''", "actor_id=''",
		"origin_kind='Automation'", "origin_kind=''", "origin_id=''",
		"origin_kind=NULL", "origin_id=NULL",
		"caused_by_automation_project_id=''", "caused_by_automation_run_id=''",
		"caused_by_automation_project_id=NULL", "caused_by_automation_run_id=NULL",
		"resource_revision=-1", "private_changes='{}'", "scope_kind=''", "scope_id=''",
	} {
		_, err := f.db.ExecContext(t.Context(), "UPDATE audit_events SET "+change+" WHERE id='probe'")
		var pgErr *pgconn.PgError
		if !errors.As(err, &pgErr) || pgErr.Code != "23514" {
			t.Fatalf("expected CHECK violation for %s, got %v", change, err)
		}
	}
	f.exec("DELETE FROM audit_events WHERE id='probe'")
}

// Compare catalog definitions, including column defaults, collations, identity,
// unique indexes, partial predicates and CHECK expressions.
func compareTemplateCatalog(t *testing.T, shared, local schemaFixture) {
	t.Helper()
	local.assert(`SELECT count(*)=12 AND bool_and(relname NOT IN ('event_outbox','space_event_outbox','event_log_positions','event_log_streams'))
		FROM pg_class WHERE relnamespace=current_schema()::regnamespace AND relkind='r'
		AND relname NOT IN ('schema_migrations','sample_items')`)
	local.assert(`SELECT count(*)=3
		AND count(*) FILTER (WHERE conrelid='message_relay_queue'::regclass AND confrelid='message_relay_streams'::regclass)=1
		AND count(*) FILTER (WHERE conrelid='message_relay_queue'::regclass AND confrelid='message_outbox'::regclass)=1
		AND count(*) FILTER (WHERE conrelid='message_quarantine'::regclass AND confrelid='message_offsets'::regclass)=1
		FROM pg_constraint WHERE connamespace=current_schema()::regnamespace AND contype='f'`)
	local.exec(`INSERT INTO message_offsets (consumer, cluster_id, topic_id, group_id, partition, next_offset)
		VALUES ('sample', 'cluster', gen_random_uuid(), 'group', 0, 1);
		INSERT INTO message_quarantine (consumer, cluster_id, topic_id, group_id, partition, offset_id,
			topic, reason, failures, raw_headers, digest)
		SELECT consumer, cluster_id, topic_id, group_id, partition, next_offset,
			'aster.sample.v1', 'sample_error', 1, '', decode(repeat('00',32),'hex') FROM message_offsets`)
	const columns = `SELECT attname || ' ' || format_type(atttypid,atttypmod) || ' ' || attnotnull::text || ' ' ||
            attidentity::text || ' ' || attcollation::regcollation::text || ' ' || coalesce(pg_get_expr(adbin,adrelid),'')
        FROM pg_attribute LEFT JOIN pg_attrdef ON adrelid=attrelid AND adnum=attnum
        WHERE attrelid=$1::regclass AND attnum>0 AND NOT attisdropped`
	const indexes = `SELECT CASE WHEN indisprimary THEN 'pk ' WHEN indisunique THEN 'unique ' ELSE '' END ||
        split_part(pg_get_indexdef(indexrelid),' USING ',2) FROM pg_index WHERE indrelid=$1::regclass AND indisvalid`
	const checks = `SELECT pg_get_constraintdef(oid) FROM pg_constraint
		WHERE conrelid=$1::regclass AND contype='c'`
	// Drop only the shared checks tied to removed columns or relaxed enums.
	// Keep all local definitions, including the replacements, in the comparison.
	const sharedChecks = checks + ` AND (conrelid, conname) NOT IN (
		('audit_events'::regclass, 'audit_events_actor_identity'),
		('audit_events'::regclass, 'audit_events_automation_causation_scope'),
		('audit_events'::regclass, 'audit_events_check'),
		('audit_events'::regclass, 'audit_events_cross_space_sync_record_canonical'),
		('idempotency_keys'::regclass, 'idempotency_keys_actor_identity'),
		('idempotency_keys'::regclass, 'idempotency_keys_record_scope'),
		('job_delivery_scopes'::regclass, 'job_delivery_scopes_queue_kind_check'))`
	read := func(f schemaFixture, query, table string) []string {
		t.Helper()
		rows, err := f.db.QueryContext(t.Context(), query, table)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var values []string
		for rows.Next() {
			var v string
			if err := rows.Scan(&v); err != nil {
				t.Fatal(err)
			}
			values = append(values, v)
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		return values
	}
	shared.exec("CREATE TABLE check_name_probe (id integer CONSTRAINT audit_events_check CHECK (id > 0))")
	if len(read(shared, sharedChecks, "check_name_probe")) != 1 {
		t.Fatal("audit_events_check on another table was excluded from the comparison")
	}
	shared.exec("DROP TABLE check_name_probe")
	for _, table := range []string{"audit_events", "message_outbox", "message_inbox", "message_inbox_streams",
		"message_offsets", "message_quarantine", "message_relay_streams", "message_relay_queue",
		"background_job_leases", "job_delivery_scopes", "idempotency_keys", "runtime_grant_checksums"} {
		want := read(shared, columns, table)
		keys := read(shared, indexes, table)
		rules := read(shared, sharedChecks, table)
		switch table {
		case "job_delivery_scopes":
			rules = append(rules, "CHECK ((queue_kind <> ''::text))")
		case "audit_events", "idempotency_keys":
			rules = append(rules, "CHECK ((scope_kind <> ''::text))", "CHECK ((scope_id <> ''::text))")
			want = slices.DeleteFunc(want, func(v string) bool {
				col, _, _ := strings.Cut(v, " ")
				return strings.HasPrefix(col, "actor_") || strings.HasPrefix(col, "cross_space_") ||
					slices.Contains([]string{"project_id", "customer_visible", "customer_payload", "member_id", "installation_id", "record_id"}, col)
			})
			want = append(want, "scope_kind text true  \"default\" ", "scope_id text true  \"default\" ")
			switch table {
			case "audit_events":
				rules = append(rules,
					`CHECK (((actor_kind COLLATE "C") ~ '^[a-z][a-z0-9_]{0,79}$'::text))`,
					`CHECK (((origin_kind COLLATE "C") ~ '^[a-z][a-z0-9_]{0,79}$'::text))`,
					"CHECK ((actor_id <> ''::text))", "CHECK ((origin_id <> ''::text))",
					"CHECK (((origin_kind IS NULL) = (origin_id IS NULL)))",
					"CHECK ((caused_by_automation_project_id <> ''::text))",
					"CHECK ((caused_by_automation_run_id <> ''::text))")
				want = append(want, "actor_kind text true  \"default\" ", "actor_id text false  \"default\" ",
					"origin_kind text false  \"default\" ", "origin_id text false  \"default\" ")
				keys = slices.DeleteFunc(keys, func(v string) bool {
					return !strings.HasPrefix(v, "pk ") && !strings.HasPrefix(v, "unique btree (tenant_id, project_id, id)") &&
						!strings.Contains(v, "caused_by_automation_project_id") && !strings.HasSuffix(v, "resource_type, resource_id, occurred_at)")
				})
			case "idempotency_keys":
				rules = append(rules, "CHECK ((actor_kind <> ''::text))", "CHECK ((actor_id <> ''::text))")
				want = append(want, "actor_kind text true  \"default\" ", "actor_id text true  \"default\" ",
					"expires_at timestamp with time zone false  - ")
				keys = []string{"pk btree (tenant_id, scope_kind, scope_id, actor_kind, actor_id, operation, key)",
					"btree (expires_at) WHERE (expires_at IS NOT NULL)"}
			}
			for i, key := range keys {
				keys[i] = strings.Replace(key, "tenant_id, project_id, ", "tenant_id, scope_kind, scope_id, ", 1)
			}
		}
		compare := func(kind string, want, got []string) {
			t.Helper()
			slices.Sort(want)
			slices.Sort(got)
			if len(want) == 0 || !slices.Equal(want, got) {
				t.Errorf("%s %s\nwant %q\n got %q", table, kind, want, got)
			}
		}
		compare("columns", want, read(local, columns, table))
		compare("indexes", keys, read(local, indexes, table))
		compare("checks", rules, read(local, checks, table))
	}
}

func TestTemplateProvisionOnPostgres(t *testing.T) {
	shared := openSchemaFixture(t, []string{sampleRole})
	f, checksum := openTemplateDatabase(t, shared)
	reject := func() {
		t.Helper()
		if err := f.provision(sampleRole, nil); err == nil || !strings.Contains(err.Error(), "effective migration owner") {
			t.Fatalf("expected migration owner guard, got %v", err)
		}
		f.assert("SELECT NOT EXISTS (SELECT FROM runtime_grant_checksums)")
	}
	f.exec("ALTER TABLE message_outbox OWNER TO " + sampleRole)
	reject()
	f.exec("ALTER TABLE message_outbox OWNER TO CURRENT_USER; ALTER TABLE message_outbox RENAME TO missing")
	reject()
	f.exec("CREATE VIEW message_outbox AS SELECT * FROM missing")
	reject()
	f.exec("DROP VIEW message_outbox; CREATE TABLE event_outbox (event_id text PRIMARY KEY)")
	reject()
	f.exec("ALTER TABLE missing RENAME TO message_outbox; ALTER TABLE event_outbox OWNER TO " + sampleRole)
	reject()
	f.exec("DROP TABLE event_outbox; CREATE VIEW event_outbox AS SELECT event_id FROM message_outbox")
	reject()
	f.exec("DROP VIEW event_outbox")
	f.activate(sampleRole)
	checkTemplateStatus(t, f.readStatus(sampleRole), checksum)
	f.assert(`SELECT has_table_privilege($1::name,'message_outbox','INSERT')
        AND NOT has_any_column_privilege($1::name,'message_outbox','UPDATE')
        AND NOT has_table_privilege($1::name,'message_outbox','DELETE')`, sampleRole)
}

func sampleMessage(id string) eventbusbiz.Message {
	return eventbusbiz.Message{
		ID: id, TenantID: DemoTenantID, Source: "urn:aster:sample",
		Type: "io.aster.sample.item.created.v1", Destination: "aster.sample.v1",
		Subject: "item/1", DataSchema: "urn:aster:schema:sample:ItemCreated:1.0.0",
	}
}

func checkTemplateEvents(t *testing.T, f schemaFixture, role string) {
	t.Helper()
	ctx, login := t.Context(), f.logins[role]
	standalone := role == sampleRole
	publisher := login
	if standalone {
		checkTemplateOrigins(t, login)
	} else {
		f.activate("aster_relay_runtime")
		publisher = f.logins["aster_relay_runtime"]
	}
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	begin := func() *platformdb.ManagedTx {
		t.Helper()
		tx, err := platformdb.BeginManaged(ctx, login, nil)
		must(err)
		t.Cleanup(func() { tx.Rollback() })
		return tx
	}
	// Use a historical instant so defaulting the outbox to now() cannot pass.
	occurredAt := time.Date(2025, 1, 2, 3, 4, 5, 123456789, time.UTC)
	appendEvent := func(tx *platformdb.ManagedTx, id string) {
		t.Helper()
		message := sampleMessage(id)
		if !standalone {
			must(outbox.AppendProjectAuditAndOutboxTx(ctx, tx.Tx, outbox.ProjectAuditAndOutboxEntry{
				EventID: id, TenantID: DemoTenantID, ProjectID: DemoProjectID,
				ActorMemberID: DemoMemberID, RequestID: id, EventType: "work_item.updated",
				ResourceType: "work_item", ResourceID: "log-test", SchemaVersion: 1,
				Details: []byte(`{}`), Payload: []byte(`{}`), OccurredAt: occurredAt,
			}))
			message.OccurredAt = occurredAt.Truncate(time.Microsecond)
			must(outbox.AppendMessageTx(tx.Tx, message))
			return
		}
		response, conflict, err := sampleReceipt(ctx, tx.Tx, message.Subject, id, id)
		must(err)
		if response != "" || conflict {
			t.Fatalf("unexpected existing receipt for %s", id)
		}
		_, err = tx.ExecContext(ctx, "INSERT INTO sample_items VALUES ($1)", id)
		must(err)
		must(outbox.AppendAuditTx(ctx, tx.Tx, outbox.AuditEntry{
			EventID: id, TenantID: DemoTenantID, ScopeKind: "sample", ScopeID: message.Subject,
			ActorKind: "member", ActorID: DemoMemberID, RequestID: id, EventType: message.Type,
			ResourceType: "item", ResourceID: id, ResourceRevision: 1,
			Details: []byte(`{}`), PrivateChanges: []byte(`[]`), OccurredAt: occurredAt,
		}))
		must(outbox.AppendAuditMessageTx(ctx, tx.Tx, "sample", message))
	}

	// The earlier insert commits second. Its batch must ignore the row
	// rolled back to the savepoint without leaving a gap in the stream.
	early, discard, next, late, retry := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	first := begin()
	appendEvent(first, early)
	var queued bool
	must(first.QueryRowContext(ctx, `SELECT EXISTS (SELECT FROM message_relay_queue WHERE event_id=$1)
		OR EXISTS (SELECT FROM message_outbox WHERE event_id=$1)`, early).Scan(&queued))
	if queued {
		t.Fatal("message enqueued before commit tail")
	}
	if !standalone {
		must(first.QueryRowContext(ctx, "SELECT EXISTS (SELECT FROM event_log_positions WHERE event_id=$1)", early).Scan(&queued))
		if queued {
			t.Fatal("log position allocated before commit tail")
		}
	}
	must(platformdb.WithSavepoint(ctx, first.Tx, func() error {
		appendEvent(first, discard)
		return platformdb.ErrRollbackSavepoint
	}))
	appendEvent(first, next)
	second := begin()
	appendEvent(second, late)
	must(second.Commit())
	must(first.Commit())
	if !standalone {
		f.assert(`SELECT a.position < b.position FROM event_outbox a, event_outbox b
			WHERE a.event_id = $1 AND b.event_id = $2`, early, late)
	}

	// Fail after allocation, then retry the identical command and receipt.
	f.exec("ALTER TABLE message_relay_queue ADD CONSTRAINT reject_retry CHECK (stream_sequence <> 4)")
	failed := begin()
	appendEvent(failed, retry)
	if err := failed.Commit(); err == nil || !strings.Contains(err.Error(), "reject_retry") {
		t.Fatalf("expected commit-tail constraint failure, got %v", err)
	}
	f.assert(`SELECT NOT EXISTS (SELECT FROM audit_events WHERE id IN ($1,$2))
		AND NOT EXISTS (SELECT FROM message_outbox WHERE event_id::text IN ($1,$2))
		AND NOT EXISTS (SELECT FROM message_relay_queue WHERE event_id::text IN ($1,$2))
		AND last_sequence = 3 FROM message_relay_streams
		WHERE (tenant_id,source,destination,partition_key) = ($3,'urn:aster:sample','aster.sample.v1',$4)`,
		retry, discard, DemoTenantID, sampleMessage(early).Key())
	if standalone {
		f.assert(`SELECT NOT EXISTS (SELECT FROM sample_items WHERE id IN ($1,$2))
			AND NOT EXISTS (SELECT FROM idempotency_keys WHERE key IN ($1,$2))`, retry, discard)
	} else {
		f.assert(`SELECT NOT EXISTS (SELECT FROM event_outbox WHERE event_id IN ($1,$2))
			AND NOT EXISTS (SELECT FROM event_log_positions WHERE event_id IN ($1,$2))
			AND last_sequence = 3 FROM event_log_streams WHERE (tenant_id,scope_kind,scope_id) = ($3,'project',$4)`,
			retry, discard, DemoTenantID, DemoProjectID)
	}
	f.exec("ALTER TABLE message_relay_queue DROP CONSTRAINT reject_retry")
	retried := begin()
	appendEvent(retried, retry)
	must(retried.Commit())
	if standalone {
		t.Run("receipts", func(t *testing.T) { checkConcurrentReceipts(t, login) })
		f.assert(`SELECT count(*) = 4 FROM sample_items i JOIN idempotency_keys k ON k.key = i.id
			JOIN audit_events a ON a.id = i.id JOIN message_outbox o ON o.event_id::text = a.id
			WHERE k.expires_at IS NULL AND a.scope_kind = 'sample' AND a.scope_id = o.headers->>'ce_subject'
			AND a.private_changes = '[]' AND a.resource_revision = 1 AND (o.headers->>'ce_time')::timestamptz = a.occurred_at`)
	}

	relay := outbox.NewService(platformdb.NewTxManager(publisher))
	stale, err := relay.LeaseMessageRelay(ctx)
	must(err)
	if stale == nil || stale.EventID != late {
		t.Fatalf("first lease = %+v", stale)
	}
	if other, err := relay.LeaseMessageRelay(ctx); err != nil || other != nil {
		t.Fatalf("leased past pending head: %+v, %v", other, err)
	}
	f.exec("UPDATE message_relay_queue SET available_at = '-infinity' WHERE event_id = $1", late)
	for i, id := range []string{late, early, next, retry} {
		if !standalone {
			f.assert(`SELECT p.stream_sequence=$1 AND p.occurred_at=a.occurred_at AND p.outbox_position=o.position
				FROM event_log_positions p JOIN event_outbox o USING (tenant_id,event_id)
				JOIN audit_events a ON a.id=p.event_id
				WHERE p.tenant_id=$2 AND p.scope_kind='project' AND p.scope_id=$3 AND p.event_id=$4`,
				i+1, DemoTenantID, DemoProjectID, id)
		}
		lease, err := relay.LeaseMessageRelay(ctx)
		must(err)
		if lease == nil || lease.EventID != id || lease.StreamSequence != int64(i+1) || lease.PartitionKey != sampleMessage(id).Key() {
			t.Fatalf("expected %s at %d, got %+v", id, i+1, lease)
		}
		must(lease.Validate())
		message, err := eventbusbiz.ParseRecord(lease.Destination, lease.Record)
		must(err)
		if message.Sequence != int64(i+1) || !message.OccurredAt.Equal(occurredAt.Truncate(time.Microsecond)) {
			t.Fatalf("unexpected order or time for %s: %+v", id, message)
		}
		if i == 0 {
			if ok, err := relay.CompleteMessageRelay(ctx, *stale); err != nil || ok || lease.Attempt != 2 {
				t.Fatalf("stale completion = %v, %v, new attempt = %d", ok, err, lease.Attempt)
			}
		}
		if ok, err := relay.CompleteMessageRelay(ctx, *lease); err != nil || !ok {
			t.Fatalf("complete %s: %v, %v", id, ok, err)
		}
	}
}

// Serialize before looking up the receipt so READ COMMITTED sees the
// winner's response. The scope ID contains the complete resource path.
func sampleReceipt(ctx context.Context, tx *sql.Tx, scope, id, request string) (response string, conflict bool, err error) {
	args := []any{DemoTenantID, "sample", scope, DemoMemberID, id}
	_, err = tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtextextended(
		jsonb_build_array($1::text,$2::text,$3::text,'member',$4::text,'sample.create',$5::text)::text,0))`, args...)
	if err != nil {
		return "", false, err
	}
	hash := sha256.Sum256([]byte(request))
	args = append(args, hash[:])
	err = tx.QueryRowContext(ctx, `SELECT response->>'id', request_hash <> $6 FROM idempotency_keys
		WHERE (tenant_id,scope_kind,scope_id,actor_kind,actor_id,operation,key)
		= ($1,$2,$3,'member',$4,'sample.create',$5)`, args...).Scan(&response, &conflict)
	if errors.Is(err, sql.ErrNoRows) {
		_, err = tx.ExecContext(ctx, `INSERT INTO idempotency_keys
			(tenant_id,scope_kind,scope_id,actor_kind,actor_id,operation,key,request_hash,response)
			VALUES ($1,$2,$3,'member',$4,'sample.create',$5,$6,jsonb_build_object('id',$5::text))`, args...)
	}
	return response, conflict, err
}

func checkConcurrentReceipts(t *testing.T, login *sql.DB) {
	for _, tc := range []struct {
		key, request string
		conflict     bool
	}{
		{"replay", "original", false},
		{"conflict", "changed", true},
	} {
		t.Run(tc.key, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			begin := func() *sql.Tx {
				t.Helper()
				tx, err := login.BeginTx(ctx, nil)
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { tx.Rollback() })
				return tx
			}
			winner, waiter := begin(), begin()
			if id, conflict, err := sampleReceipt(ctx, winner, "item/1", tc.key, "original"); err != nil || id != "" || conflict {
				t.Fatalf("first receipt: %q, %t, %v", id, conflict, err)
			}
			// Change only scope_id. This must finish before the winner commits.
			if id, conflict, err := sampleReceipt(ctx, waiter, "item/2", tc.key, tc.request); err != nil || id != "" || conflict {
				t.Fatalf("independent scope: %q, %t, %v", id, conflict, err)
			}
			var pid int
			if err := waiter.QueryRowContext(ctx, "SELECT pg_backend_pid()").Scan(&pid); err != nil {
				t.Fatal(err)
			}
			done := make(chan error, 1)
			var id string
			var conflict bool
			go func() {
				var err error
				id, conflict, err = sampleReceipt(ctx, waiter, "item/1", tc.key, tc.request)
				done <- err
			}()
			// A unique-index wait without the advisory lock must not pass.
			for {
				var lock string
				err := winner.QueryRowContext(ctx, `SELECT locktype FROM pg_locks
					WHERE pid=$1 AND NOT granted AND pg_backend_pid()=ANY(pg_blocking_pids(pid))`, pid).Scan(&lock)
				if errors.Is(err, sql.ErrNoRows) {
					select {
					case err := <-done:
						t.Fatalf("receipt returned before winner committed: %v", err)
					case <-time.After(10 * time.Millisecond):
						continue
					}
				}
				if err != nil || lock != "advisory" {
					t.Fatalf("expected advisory lock wait, got %q, %v", lock, err)
				}
				break
			}
			if err := winner.Commit(); err != nil {
				t.Fatal(err)
			}
			if err := <-done; err != nil || id != tc.key || conflict != tc.conflict {
				t.Fatalf("receipt after commit: %q, conflict=%t, %v", id, conflict, err)
			}
		})
	}
}

func checkTemplateOrigins(t *testing.T, login *sql.DB) {
	t.Helper()
	ctx := t.Context()
	tx, err := platformdb.BeginManaged(ctx, login, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	user := uuid.NewString()
	for _, tc := range []struct {
		id, actor, origin, run string
		eligible               bool
	}{
		{user, "member", "", "", true},
		{"independent", "system", "timer", "", true},
		{"direct", "automation_run", "", "", false},
		{"derived", "system", "automation", "", false},
		{"cause", "system", "", "run", false},
		{"sync", "cross_space_sync_job", "", "", false},
		{"derived-sync", "system", "cross_space", "", false},
	} {
		entry := outbox.AuditEntry{
			EventID: tc.id, TenantID: DemoTenantID, ScopeKind: "sample", ScopeID: "item/2",
			ActorKind: tc.actor, ActorID: "actor", OriginKind: tc.origin, RequestID: tc.id,
			EventType: sampleMessage(tc.id).Type, ResourceType: "item", ResourceID: tc.id,
			Details: []byte(`{}`), OccurredAt: time.Now(),
		}
		if tc.origin != "" {
			entry.OriginID = "source"
		}
		if tc.run != "" {
			entry.CausedByAutomationProjectID, entry.CausedByAutomationRunID = "upstream", tc.run
		}
		if err := outbox.AppendAuditTx(ctx, tx.Tx, entry); err != nil {
			t.Fatal(err)
		}
		var eligible bool
		err := tx.QueryRowContext(ctx, "SELECT "+outbox.GenericEventOriginSQL+" FROM audit_events audit WHERE id=$1", tc.id).Scan(&eligible)
		if err != nil || eligible != tc.eligible {
			t.Fatalf("%s eligible = %v, %v", tc.id, eligible, err)
		}
	}
	// A directly inserted audit must not let Go's zero time reach the relay.
	zero := sampleMessage(uuid.NewString())
	_, err = tx.ExecContext(ctx, `INSERT INTO audit_events
		(id, tenant_id, scope_kind, scope_id, actor_kind, request_id, event_type, resource_type, resource_id, details, occurred_at)
		VALUES ($1, $2, 'sample', $3, 'system', 'zero', $4, 'item', 'zero', '{}', $5)`,
		zero.ID, zero.TenantID, zero.Subject, zero.Type, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{uuid.NewString(), user, zero.ID} {
		err := outbox.AppendAuditMessageTx(ctx, tx.Tx, "sample", sampleMessage(id))
		if !errors.Is(err, sql.ErrNoRows) {
			t.Fatalf("message without matching audit %s: %v", id, err)
		}
	}
}
