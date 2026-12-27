package schema

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"

	"github.com/AsterLabsHQ/aster-server/internal/data/schema/migrate"
)

const (
	grantsV1Path  = "../../../test/testworld/pgfixture/testdata/b2/service_grants.sql"
	provisionPath = "../../../deploy/postgres/provision-runtime.sql"
	identityRole  = "aster_identity_runtime"
	projectRole   = "aster_project_runtime"
	relayRole     = "aster_relay_v2_runtime"
)

var v1Roles = []string{
	"aster_runtime", identityRole, projectRole, "aster_planning_runtime",
	"aster_workitem_runtime", "aster_insights_runtime",
}

type upgradeFixture struct {
	t         *testing.T
	db        *sql.DB
	logins    map[string]*sql.DB
	namespace string
}

// The fixture controls when migrations commit and uses separate login sessions for startup checks.
func openUpgradeFixture(t *testing.T) upgradeFixture {
	t.Helper()
	return openUpgradeFixtureWithRoles(t, append(append([]string{}, v1Roles...), relayRole))
}

func openUpgradeFixtureWithRoles(t *testing.T, roles []string) upgradeFixture {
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
	if _, err := admin.ExecContext(t.Context(), "SELECT pg_advisory_lock(49464612283)"); err != nil {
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
	namespace := "ones_upgrade_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	create("CREATE SCHEMA "+namespace, "DROP SCHEMA "+namespace+" CASCADE")
	cfg.RuntimeParams["search_path"] = namespace
	f := upgradeFixture{t, open(cfg), make(map[string]*sql.DB), namespace}
	for _, role := range roles {
		login := cfg.Copy()
		login.RuntimeParams["role"] = role
		f.logins[role] = open(login)
	}
	return f
}

func (f upgradeFixture) exec(query string, args ...any) {
	f.t.Helper()
	if _, err := f.db.ExecContext(f.t.Context(), query, args...); err != nil {
		f.t.Fatal(err)
	}
}

func (f upgradeFixture) assert(query string, args ...any) {
	f.t.Helper()
	var ok bool
	if err := f.db.QueryRowContext(f.t.Context(), query, args...).Scan(&ok); err != nil {
		f.t.Fatal(err)
	}
	if !ok {
		f.t.Fatalf("failed SQL assertion %s (%v)", query, args)
	}
}

// Start the simulated grant rollout with the first release on the current migration chain.
func (f upgradeFixture) migrateV1() error {
	manifest, versions := frozenV1(f.t)
	return migrateWithGrants(f.t.Context(), f.db, manifest, versions)
}

func (f upgradeFixture) checkV1(want error, roles ...string) {
	f.t.Helper()
	manifest, versions := frozenV1(f.t)
	check := func(status runtimeStatus, role string) error {
		return status.checkGrantRelease(role, versions[grantKey(role)], manifest)
	}
	ctx := f.t.Context()
	for _, role := range roles {
		service := strings.TrimSuffix(strings.TrimPrefix(role, "aster_"), "_runtime")
		if role == "aster_runtime" {
			service = ""
		}
		err := retryRuntimeGrants(ctx, func() (bool, error) {
			return checkRuntimeSnapshot(ctx, f.logins[role], service, check)
		})
		if !errors.Is(err, want) {
			f.t.Fatalf("restart v1 %s: %v, want %v", role, err, want)
		}
	}
}

func (f upgradeFixture) readStatus(role string) runtimeStatus {
	f.t.Helper()
	var raw []byte
	err := f.logins[role].QueryRowContext(f.t.Context(),
		"SELECT to_jsonb(runtime_schema_status) FROM runtime_schema_status").Scan(&raw)
	if err != nil {
		f.t.Fatal(err)
	}
	var status runtimeStatus
	if err := json.Unmarshal(raw, &status); err != nil {
		f.t.Fatal(err)
	}
	return status
}

func frozenV1(t *testing.T) (string, map[string]grantVersion) {
	t.Helper()
	manifest := strings.ReplaceAll(readFixtureSQL(t, grantsV1Path), "\r\n", "\n")
	if fmt.Sprintf("%x", sha256.Sum256([]byte(manifest))) != "2ee6b4a053c53d2938c2ad3f272225cb6ec21acb3f4e25a4a1283e0befbb207e" {
		t.Fatal("unexpected v1 grants fixture digest")
	}
	digests, err := serviceDigests(manifest)
	if err != nil {
		t.Fatal(err)
	}
	versions := map[string]grantVersion{"aster_runtime": {1, 0, knownMigrations[0].Checksum}}
	for role, digest := range digests {
		versions[role] = grantVersion{1, 0, digest}
	}
	return manifest, versions
}

func TestFrozenV1GrantRelease(t *testing.T) {
	manifest, versions := frozenV1(t)
	v1 := versions[identityRole]
	expanded, releases := (upgradeFixture{t: t}).manifest(2)
	v2 := releases[identityRole]
	two, zero := int64(2), int64(0)
	status := runtimeStatus{
		Active:        manifestGrants(expanded, identityRole),
		Checksum:      v2.Checksum,
		GrantsVersion: &two, GrantsMinimum: &zero,
	}
	if err := status.checkGrantRelease(identityRole, v2, expanded); err != nil {
		t.Fatalf("v2 rejected its own rollout manifest: %v", err)
	}
	if err := status.checkGrantRelease(identityRole, v1, manifest); err != nil {
		t.Fatalf("v1 rejected compatible expansion: %v", err)
	}
	status.Active = status.Active[1:]
	if err := status.checkGrantRelease(identityRole, v1, manifest); !errors.Is(err, RuntimeSchemaBehind) {
		t.Fatalf("v1 accepted loss of a required grant: %v", err)
	}
}

// Check the bootstrap migration prefix and the v1 grant requirements independently.
func (f upgradeFixture) checkBootstrapReader(want error, roles ...string) {
	f.t.Helper()
	prefix := knownMigrations[:2]
	manifest, versions := frozenV1(f.t)
	for _, role := range roles {
		status := f.readStatus(role)
		if err := status.checkSchema(prefix); err != nil || !status.PrivilegesReady {
			f.t.Fatalf("bootstrap reader %s: schema %v, ACL ready %t", role, err, status.PrivilegesReady)
		}
		if err := status.checkGrantRelease(role, versions[role], manifest); !errors.Is(err, want) {
			f.t.Fatalf("bootstrap reader %s: grants %v, want %v", role, err, want)
		}
		if role == "aster_runtime" && status.GrantsVersion != nil && *status.GrantsVersion == 1 {
			slices.SortFunc(status.Active, func(a, b runtimeGrant) int { return strings.Compare(a.Object, b.Object) })
			const sharedV1 = "10c658007dd28981890f78e06126815e403660eff88833ad27ee923e4dd3abd8"
			if digest := grantChecksum(status.Active); len(status.Active) != 278 || digest != sharedV1 {
				f.t.Fatalf("shared v1: got %d objects, checksum %s", len(status.Active), digest)
			}
		}
	}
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
func (f upgradeFixture) provision(role string, beforeCommit func()) error {
	f.t.Helper()
	ctx := f.t.Context()
	tx, err := f.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(ctx, `SELECT set_config('ones.provision_app_schema', current_schema(), true),
		set_config('ones.provision_runtime_role', $1, true)`, role); err != nil {
		return err
	}
	const start, end = "DO $provision$", "$provision$;"
	_, rest, found := strings.Cut(readFixtureSQL(f.t, provisionPath), start)
	body, _, complete := strings.Cut(rest, end)
	if !found || !complete {
		f.t.Fatal("missing provision block in " + provisionPath)
	}
	if _, err = tx.ExecContext(ctx, "SET LOCAL search_path = pg_catalog;"+start+body+end); err != nil {
		return err
	}
	if beforeCommit != nil {
		beforeCommit()
	}
	return tx.Commit()
}

func (f upgradeFixture) activate(roles ...string) {
	f.t.Helper()
	for _, role := range roles {
		if err := f.provision(role, nil); err != nil {
			f.t.Fatalf("provision %s: %v", role, err)
		}
	}
}

func TestFreshRuntimeProvisionOnPostgres(t *testing.T) {
	f := openUpgradeFixture(t)
	if err := f.migrateV1(); err != nil {
		t.Fatal(err)
	}
	f.assert("SELECT NOT EXISTS (SELECT FROM runtime_active_grants)")
	f.assert("SELECT count(DISTINCT role_name) >= 6 FROM runtime_service_grants_desired")
	f.exec("CREATE TABLE zz_runtime_probe (id int)")
	f.install(1)
	// Only the new role differs from the old binary. It is still absent
	// from active, so checking active alone would silently discard it.
	if err := f.migrateV1(); !errors.Is(err, RuntimeSchemaBehind) {
		t.Fatalf("stale writer with an unprovisioned role: %v", err)
	}
	f.assert(`SELECT count(*) = 2 AND bool_and(grants_version = 1 AND min_compatible_grants_version = 0)
		FROM runtime_service_grants_desired WHERE role_name = $1`, relayRole)
	f.install(2)
	f.rejectOlderWriter()
	f.assert("SELECT NOT EXISTS (SELECT FROM runtime_active_grants)")
	f.activate(v1Roles...)
	f.checkV1(nil, v1Roles...)
	f.activate(relayRole)
	f.checkV1(nil, relayRole)
	f.assert(`SELECT bool_and(NOT has_table_privilege(role_name::name, 'runtime_active_grants', 'SELECT')
		AND NOT has_table_privilege(role_name::name, 'schema_migrations', 'SELECT')) FROM runtime_active_grants`)
}

func TestSharedBootstrapLockGuardOnPostgres(t *testing.T) {
	f := openUpgradeFixtureWithRoles(t, nil)
	chain := make(fstest.MapFS)
	for _, step := range knownMigrations[:2] {
		path := "migrations/" + step.Name
		data, err := files.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if step.Version == 1 {
			data = append(data, []byte("\nALTER TABLE records RENAME COLUMN runtime_lock TO wrong_lock;")...)
		}
		chain[path] = &fstest.MapFile{Data: data}
	}
	plan, err := migrate.Embedded(chain)
	if err != nil {
		t.Fatal(err)
	}
	if err := plan.Apply(t.Context(), f.db); err == nil || !strings.Contains(err.Error(), "unsafe or missing baseline runtime lock column: records") {
		t.Fatalf("unsafe baseline lock column returned %v", err)
	}
	f.assert(`SELECT to_regclass('schema_migrations') IS NULL AND to_regclass('records') IS NULL
		AND to_regclass('runtime_active_grants') IS NULL`)
}

func TestRuntimeGrantRolloutOnPostgres(t *testing.T) {
	f := openUpgradeFixture(t)
	defaults := "ALTER DEFAULT PRIVILEGES IN SCHEMA " + f.namespace
	f.exec(defaults + " GRANT SELECT ON TABLES TO aster_identity_runtime")
	if err := f.migrateV1(); err == nil || !strings.Contains(err.Error(), "aster_identity_runtime has privileges on internal table") {
		t.Fatalf("unexpected startup with default table grants: %v", err)
	}
	f.assert("SELECT to_regclass('schema_migrations') IS NULL AND to_regclass('runtime_active_grants') IS NULL")
	f.exec(defaults + " REVOKE SELECT ON TABLES FROM aster_identity_runtime")
	if err := f.migrateV1(); err != nil {
		t.Fatal(err)
	}
	f.assert(`SELECT count(*) = 20 AND bool_or(attrelid = 'records'::regclass)
		FROM pg_attribute JOIN pg_class ON attrelid = oid
		WHERE relnamespace = current_schema()::regnamespace AND relkind = 'r'
		AND attname = 'runtime_lock' AND atttypid = 'boolean'::regtype AND NOT attisdropped`)
	f.assert(`SELECT count(*) = $2 AND bool_and(state = 'applied')
		AND bool_or(version = 1 AND checksum = $1)
		AND bool_or(version = 2 AND name = '0002_runtime_grant_state.sql') FROM schema_migrations`, knownMigrations[0].Checksum, len(knownMigrations))

	reject := func(reason string) {
		t.Helper()
		if err := f.migrateV1(); err == nil || !strings.Contains(err.Error(), reason) {
			t.Fatalf("expected migration to fail with %q, got %v", reason, err)
		}
		f.assert("SELECT NOT EXISTS (SELECT FROM runtime_active_grants)")
	}
	f.exec("UPDATE schema_migrations SET checksum = repeat('0',64) WHERE version = 1")
	reject("incompatible migration history")
	f.exec("UPDATE schema_migrations SET checksum = $1 WHERE version = 1", knownMigrations[0].Checksum)
	f.exec("GRANT SELECT(name) ON schema_migrations TO aster_runtime")
	reject("privileges on internal table schema_migrations")
	f.exec("REVOKE SELECT(name) ON schema_migrations FROM aster_runtime")
	f.exec("GRANT SELECT ON runtime_active_grants TO aster_identity_runtime")
	reject("privileges on internal table runtime_active_grants")
	f.exec("REVOKE SELECT ON runtime_active_grants FROM aster_identity_runtime")

	f.activate(v1Roles...)
	f.assert(`SELECT count(DISTINCT role_name) = 6 AND bool_and(grants_version = 1
		AND min_compatible_grants_version = 0) FROM runtime_active_grants`)
	f.checkActiveGrants()
	f.checkBootstrapReader(nil, v1Roles...)
	f.checkV1(nil, v1Roles...)
	f.checkGrantRollout()

	// The in-flight floor fences a bootstrap reader. A current reader still starts.
	f.exec(`INSERT INTO schema_migrations(version, name, checksum, min_compatible_version, state)
		VALUES ($1, $2, repeat('a', 64), 3, 'applying')`, len(knownMigrations)+1, fmt.Sprintf("%04d_future_index.sql", len(knownMigrations)+1))
	if err := f.readStatus(projectRole).checkSchema(knownMigrations[:2]); !errors.Is(err, RuntimeSchemaUpgradeRequired) {
		t.Fatalf("bootstrap reader with applying schema contract: %v", err)
	}
	f.checkV1(nil, projectRole)
}

func (f upgradeFixture) checkActiveGrants() {
	f.t.Helper()
	f.assert(`WITH desired AS (
		SELECT * FROM runtime_service_grants_desired WHERE role_name IN (SELECT role_name FROM runtime_active_grants)
	) SELECT NOT EXISTS (
		(SELECT * FROM desired EXCEPT ALL SELECT * FROM runtime_active_grants)
		UNION ALL (SELECT * FROM runtime_active_grants EXCEPT ALL SELECT * FROM desired)
	)`)
}

// Produce real generated-manifest rows, including their ordered role
// digests. Each simulated expansion starts from v1 (relay v0).
func (f upgradeFixture) manifest(version int64) (string, map[string]grantVersion) {
	f.t.Helper()
	manifest, versions := frozenV1(f.t)
	var rows string
	add := func(role string, v, minimum int64, extra ...runtimeGrant) {
		grants := append(manifestGrants(manifest, role), extra...)
		versions[role] = grantVersion{Version: v, Minimum: minimum, Checksum: grantChecksum(grants)}
		for _, g := range extra {
			rows += fmt.Sprintf(",\n    ('%s', '%s', '', '%s', '', NULL)", role, g.Object, g.Permissions)
		}
	}
	read := runtimeGrant{Object: "zz_runtime_probe", Permissions: "s"}
	add(relayRole, 1, 0, runtimeGrant{Object: "runtime_schema_status", Permissions: "s"}, read)
	if version >= 2 {
		add(projectRole, 2, 0, read)
		var minimum int64
		switch version {
		case 3:
			read.Permissions = "si"
		case 4:
			minimum = 4
		}
		add(identityRole, version, minimum, read)
	}
	checksums := make(map[string]string)
	for role, v := range versions {
		if !sharedRuntime(role) {
			checksums[role] = v.Checksum
		}
	}
	digests, err := json.Marshal(checksums)
	if err != nil {
		f.t.Fatal(err)
	}
	parts := strings.Split(manifest, "$checksums$")
	if len(parts) != 3 || !strings.Contains(parts[2], "\n) AS grants(") {
		f.t.Fatal("unsupported generated manifest format")
	}
	parts[1] = string(digests)
	parts[2] = strings.Replace(parts[2], "\n) AS grants(", rows+"\n) AS grants(", 1)
	return strings.Join(parts, "$checksums$"), versions
}

func (f upgradeFixture) install(version int64) {
	f.t.Helper()
	manifest, versions := f.manifest(version)
	if err := migrateWithGrants(f.t.Context(), f.db, manifest, versions); err != nil {
		f.t.Fatalf("install v%d: %v", version, err)
	}
}

func (f upgradeFixture) rejectOlderWriter() {
	f.t.Helper()
	// The older writer already knows the relay, but is behind desired v2.
	manifest, versions := f.manifest(1)
	if err := migrateWithGrants(f.t.Context(), f.db, manifest, versions); !errors.Is(err, RuntimeSchemaBehind) {
		f.t.Fatalf("older writer with pending grants: %v", err)
	}
	f.assert(`SELECT count(*) = 1 AND min(grants_version) = 2
		FROM runtime_service_grants_desired WHERE role_name = $1 AND object_name = 'zz_runtime_probe'`, identityRole)
}

func (f upgradeFixture) checkGrantRollout() {
	t := f.t
	// Simulate an active-only version lead and a same-version digest drift.
	for _, change := range []string{"grants_version = 2", "role_grants_checksum = 'changed'"} {
		f.exec("UPDATE runtime_active_grants SET "+change+" WHERE role_name = $1", identityRole)
		if err := f.migrateV1(); !errors.Is(err, RuntimeSchemaBehind) {
			t.Fatalf("writer with active %s: %v", change, err)
		}
		f.exec(`UPDATE runtime_active_grants a SET grants_version = 1, role_grants_checksum = g.grants_checksum
			FROM runtime_service_grants g WHERE a.role_name = $1 AND a.role_name = g.role_name
			AND a.object_name = g.object_name`, identityRole)
	}
	f.exec("CREATE TABLE zz_runtime_probe (id int)")
	f.install(2)
	f.rejectOlderWriter()
	f.checkV1(nil, v1Roles...)
	f.activate("aster_runtime")
	f.assert(`SELECT NOT has_table_privilege('aster_runtime', 'zz_runtime_probe', 'SELECT, INSERT, UPDATE, DELETE')
		AND NOT has_any_column_privilege('aster_runtime', 'zz_runtime_probe', 'SELECT, INSERT, UPDATE')`)

	// Restart between the real REVOKE/GRANT + active replacement and commit.
	if err := f.provision(identityRole, func() {
		f.checkV1(nil, identityRole)
		f.assert("SELECT NOT has_table_privilege($1::name, 'zz_runtime_probe', 'SELECT')", identityRole)
	}); err != nil {
		t.Fatal(err)
	}
	f.assert("SELECT has_table_privilege($1::name, 'zz_runtime_probe', 'SELECT')", identityRole)
	f.checkV1(nil, identityRole)

	// The per-login REVOKE cannot remove a PUBLIC column privilege. Fail
	// only at the final comparison against active, after replacing the rows.
	f.exec("GRANT UPDATE(id) ON zz_runtime_probe TO PUBLIC")
	err := f.provision(projectRole, nil)
	f.exec("REVOKE UPDATE(id) ON zz_runtime_probe FROM PUBLIC")
	if err == nil || !strings.Contains(err.Error(), "privileges do not match the manifest: zz_runtime_probe") {
		t.Fatalf("expected post-activation ACL mismatch: %v", err)
	}
	f.assert("SELECT NOT has_table_privilege($1::name, 'zz_runtime_probe', 'SELECT')", projectRole)
	f.assert("SELECT bool_and(grants_version = 1) FROM runtime_active_grants WHERE role_name = $1", projectRole)
	f.checkV1(nil, v1Roles...)
	f.activate(v1Roles...)
	f.activate(relayRole)
	f.assert(`SELECT count(*) = 3 FROM runtime_active_grants WHERE object_name = 'zz_runtime_probe'`)
	f.checkV1(nil, v1Roles...)
	f.checkV1(nil, relayRole)

	// Grant-only expansion and contraction, with no new ledger entries.
	f.install(3)
	f.checkV1(nil, identityRole)
	f.activate(identityRole)
	f.checkV1(nil, identityRole)
	f.checkBootstrapReader(nil, identityRole)
	f.assert("SELECT has_table_privilege($1::name, 'zz_runtime_probe', 'INSERT')", identityRole)
	f.install(4)
	f.checkV1(nil, identityRole)
	f.checkBootstrapReader(nil, identityRole)
	f.activate(identityRole)
	f.checkBootstrapReader(RuntimeSchemaUpgradeRequired, identityRole)
	f.assert("SELECT NOT has_table_privilege($1::name, 'zz_runtime_probe', 'INSERT')", identityRole)
	f.checkV1(RuntimeSchemaUpgradeRequired, identityRole)
	f.assert("SELECT count(*) = $1 FROM schema_migrations", len(knownMigrations))
	f.checkV1(nil, projectRole, relayRole)
}

func migrateWithGrants(ctx context.Context, db *sql.DB, manifest string, versions map[string]grantVersion) error {
	return migrateShared(ctx, db, sharedPlan, indexRecovery{}, versions, func(ctx context.Context, tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, manifest)
		return err
	})
}
