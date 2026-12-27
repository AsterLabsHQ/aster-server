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

// #111, c5c738fccf6bcedc780a2833bdc63b17de97b71b. Reuse the immutable
// migrations/0001_baseline.sql bytes and the v1 generated grants snapshot.
// The superseded deployment scripts are snapshots from the same commit.
const (
	b2Digest      = "f44273ef255ec9ae2519d64a2f817d42d36b14689dc618f1195fb148c12431ef"
	b2Scripts     = "../../../test/testworld/pgfixture/testdata/b2/"
	provisionPath = "../../../deploy/postgres/provision-runtime.sql"
	identityRole  = "aster_identity_runtime"
	projectRole   = "aster_project_runtime"
	relayRole     = "aster_relay_runtime"
	probeRole     = "aster_probe_runtime"
)

var b2Roles = []string{
	"aster_runtime", identityRole, projectRole, "aster_planning_runtime",
	"aster_workitem_runtime", "aster_insights_runtime",
}

type upgradeFixture struct {
	t         *testing.T
	db        *sql.DB
	logins    map[string]*sql.DB
	namespace string
}

// pgfixture.Open always migrates a fresh schema. We need the unmodified B2
// ledger, and independent committed sessions for actual startup checks.
func openUpgradeFixture(t *testing.T) upgradeFixture {
	t.Helper()
	return openUpgradeFixtureWithRoles(t, append(append([]string{}, b2Roles...), relayRole, probeRole))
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

// Inspect the frozen grant backfill at its own schema head. The current
// schema no longer contains every object in that manifest.
func (f upgradeFixture) bootstrap() error {
	chain := make(fstest.MapFS)
	for _, migration := range knownMigrations[:2] {
		path := "migrations/" + migration.Name
		raw, err := files.ReadFile(path)
		if err != nil {
			return err
		}
		chain[path] = &fstest.MapFile{Data: raw}
	}
	plan, err := migrate.Embedded(chain)
	if err != nil {
		return err
	}
	plan.Refresh = initializeViews
	return plan.Apply(f.t.Context(), f.db)
}

func (f upgradeFixture) checkCurrent(want error, roles ...string) {
	f.t.Helper()
	for _, role := range roles {
		service := strings.TrimSuffix(strings.TrimPrefix(role, "aster_"), "_runtime")
		if role == "aster_runtime" {
			service = ""
		}
		err := CheckServiceRuntimeSchema(f.t.Context(), f.logins[role], service)
		if !errors.Is(err, want) {
			f.t.Fatalf("restart %s: %v, want %v", role, err, want)
		}
	}
}

// A binary built against the preceding schema must refuse both an
// interrupted chain and the finished migration, even before provisioning.
func (f upgradeFixture) checkContract(roles ...string) {
	f.t.Helper()
	for _, role := range roles {
		status := f.readStatus(role)
		if err := status.checkSchema(knownMigrations[:36]); !errors.Is(err, RuntimeSchemaUpgradeRequired) {
			f.t.Fatalf("%s accepted the pre-contract schema: %v", role, err)
		}
	}
}

// Read the whole row as the actual login, including on B2 where B3 columns
// are absent.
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
	manifest := readFixtureSQL(t, b2Scripts+"service_grants.sql")
	digests, err := serviceDigests(manifest)
	if err != nil {
		t.Fatal(err)
	}
	versions := map[string]grantVersion{"aster_runtime": {1, 0, b2Digest}}
	for role, digest := range digests {
		versions[role] = grantVersion{1, 0, digest}
	}
	return manifest, versions
}

func TestFrozenV1GrantRelease(t *testing.T) {
	manifest, versions := frozenV1(t)
	v1 := versions[identityRole]
	expanded, releases := expandManifest(t, manifest, versions, 2)
	v2 := releases[identityRole]
	two, zero := int64(2), int64(0)
	status := runtimeStatus{
		Migrations:    []migration{{1, "0001_baseline.sql", b2Digest}},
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

// B3-1a (a434c7da) knew only 0001 and the #111 v1 grants.
func (f upgradeFixture) checkB31a(roles ...string) {
	f.t.Helper()
	prefix := []migration{{1, "0001_baseline.sql", b2Digest}}
	manifest, versions := frozenV1(f.t)
	for _, role := range roles {
		status := f.readStatus(role)
		if err := status.checkSchema(prefix); err != nil || !status.PrivilegesReady {
			f.t.Fatalf("B3-1a %s: schema %v, ACL ready %t", role, err, status.PrivilegesReady)
		}
		if err := status.checkGrantRelease(role, versions[role], manifest); err != nil {
			f.t.Fatalf("B3-1a %s: grants %v", role, err)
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
func (f upgradeFixture) provision(path, role string, beforeCommit func()) error {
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
	_, rest, found := strings.Cut(readFixtureSQL(f.t, path), start)
	body, _, complete := strings.Cut(rest, end)
	if !found || !complete {
		f.t.Fatal("missing provision block in " + path)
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
		if err := f.provision(provisionPath, role, nil); err != nil {
			f.t.Fatalf("provision %s: %v", role, err)
		}
	}
}

// Run the #111 migration protocol twice, first to build the volume and
// then to prove an accidental B2 redeployment fails before refreshing views.
func (f upgradeFixture) migrateB2() error {
	ctx := f.t.Context()
	tx, err := f.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(49464612282);
		CREATE TABLE IF NOT EXISTS schema_migrations (
			name text PRIMARY KEY, checksum text NOT NULL, applied_at timestamptz NOT NULL DEFAULT now()
		)`); err != nil {
		return err
	}
	var entries int
	var applied sql.NullString
	if err := tx.QueryRowContext(ctx, `SELECT count(*), max(checksum) FILTER (WHERE name = $1)
		FROM schema_migrations`, "0001_baseline.sql").Scan(&entries, &applied); err != nil {
		return err
	}
	grants := readFixtureSQL(f.t, b2Scripts+"service_grants.sql")
	if entries == 0 {
		baseline := readFixtureSQL(f.t, "migrations/0001_baseline.sql")
		if fmt.Sprintf("%x", sha256.Sum256([]byte(baseline))) != b2Digest ||
			fmt.Sprintf("%x", sha256.Sum256([]byte(grants))) != "2ee6b4a053c53d2938c2ad3f272225cb6ec21acb3f4e25a4a1283e0befbb207e" {
			f.t.Fatal("fixture requires #111 baseline and v1 service grants")
		}
		if _, err := tx.ExecContext(ctx, baseline); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "INSERT INTO schema_migrations(name, checksum) VALUES ('0001_baseline.sql', $1)", b2Digest); err != nil {
			return err
		}
	} else if entries != 1 || applied.String != b2Digest {
		return RuntimeSchemaBehind
	}
	if _, err := tx.ExecContext(ctx, grants); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, readFixtureSQL(f.t, b2Scripts+"runtime_status.sql")); err != nil {
		return err
	}
	return tx.Commit()
}

func TestFreshRuntimeProvisionOnPostgres(t *testing.T) {
	f := openUpgradeFixture(t)
	if err := Migrate(t.Context(), f.db); err != nil {
		t.Fatal(err)
	}
	f.assert("SELECT NOT EXISTS (SELECT FROM runtime_active_grants)")
	f.assert("SELECT count(DISTINCT role_name) >= 7 FROM runtime_service_grants_desired")
	f.exec("CREATE TABLE zz_runtime_probe (id int)")
	f.install(1)
	// Only the new role differs from the old binary. It is still absent
	// from active, so checking active alone would silently discard it.
	if err := Migrate(t.Context(), f.db); !errors.Is(err, RuntimeSchemaBehind) {
		t.Fatalf("stale writer with an unprovisioned role: %v", err)
	}
	f.assert(`SELECT count(*) = 2 AND bool_and(grants_version = 1 AND min_compatible_grants_version = 0)
		FROM runtime_service_grants_desired WHERE role_name = $1`, probeRole)
	f.install(2)
	f.rejectOlderWriter()
	f.assert("SELECT NOT EXISTS (SELECT FROM runtime_active_grants)")
	f.activate(b2Roles...)
	f.checkCurrent(nil, b2Roles...)
	f.activate(relayRole, probeRole)
	f.checkCurrent(nil, relayRole, probeRole)
	f.assert(`SELECT bool_and(NOT has_table_privilege(role_name::name, 'runtime_active_grants', 'SELECT')
		AND NOT has_table_privilege(role_name::name, 'schema_migrations', 'SELECT')) FROM runtime_active_grants`)
}

func TestRetainedRuntimeUpgradeOnPostgres(t *testing.T) {
	f := openUpgradeFixture(t)
	if err := f.migrateB2(); err != nil {
		t.Fatal(err)
	}
	// An existing B2 ledger must never take the cold-install path, even
	// when all four views exist but no login has been provisioned.
	if err := Migrate(t.Context(), f.db); !errors.Is(err, RuntimeSchemaBehind) {
		t.Fatalf("expected empty B2 backfill to fail, got %v", err)
	}
	f.assert(`SELECT count(*) = 1 AND to_regclass('runtime_active_grants') IS NULL
		AND NOT EXISTS (SELECT FROM pg_attribute WHERE attrelid = 'schema_migrations'::regclass
			AND attname = 'version') FROM schema_migrations`)
	for _, role := range b2Roles {
		if err := f.provision(b2Scripts+"provision-runtime.sql", role, nil); err != nil {
			t.Fatalf("B2 provision %s: %v", role, err)
		}
	}
	f.checkB31a(b2Roles...)
	f.exec("INSERT INTO tenants(id, name, slug) VALUES ('retained', 'Before migration', 'retained')")
	f.assert(`SELECT count(*) = 20 AND bool_or(attrelid = 'records'::regclass)
		FROM pg_attribute JOIN pg_class ON attrelid = oid
		WHERE relnamespace = current_schema()::regnamespace AND relkind = 'r'
		AND attname = 'runtime_lock' AND atttypid = 'boolean'::regtype AND NOT attisdropped`)

	// Reject an older digest. Then fail *inside* 0002: the ledger upgrade
	// and active grants must roll back together, preserving the B2 volume.
	reject := func(reason string) {
		t.Helper()
		if err := Migrate(t.Context(), f.db); err == nil || !strings.Contains(err.Error(), reason) {
			t.Fatalf("expected upgrade to fail with %q, got %v", reason, err)
		}
		f.assert(`SELECT count(*) = 1 AND to_regclass('runtime_active_grants') IS NULL
			AND to_regclass('runtime_service_grants_desired') IS NULL AND NOT EXISTS (
			SELECT FROM pg_attribute WHERE attrelid = 'schema_migrations'::regclass AND attname = 'version'
		) FROM schema_migrations`)
	}
	f.exec("UPDATE schema_migrations SET checksum = repeat('0',64)")
	reject("incompatible migration history")
	f.exec("UPDATE schema_migrations SET checksum = $1", b2Digest)
	f.exec("ALTER TABLE records RENAME COLUMN runtime_lock TO wrong_lock")
	reject("unsafe or missing baseline runtime lock column")
	f.exec("ALTER TABLE records RENAME COLUMN wrong_lock TO runtime_lock")
	f.exec("ALTER VIEW runtime_service_grants RENAME TO missing_service_grants")
	reject("incomplete B2 grant views")
	f.exec("ALTER VIEW missing_service_grants RENAME TO runtime_service_grants")
	f.exec("GRANT SELECT(name) ON schema_migrations TO aster_runtime")
	reject("privileges on internal table schema_migrations")
	f.exec("REVOKE SELECT(name) ON schema_migrations FROM aster_runtime")
	defaults := "ALTER DEFAULT PRIVILEGES IN SCHEMA " + f.namespace
	f.exec(defaults + " GRANT SELECT ON TABLES TO aster_identity_runtime")
	reject("privileges on internal table runtime_active_grants")
	f.exec(defaults + " REVOKE SELECT ON TABLES FROM aster_identity_runtime")
	before := f.b2Manifest()
	if err := f.bootstrap(); err != nil {
		t.Fatal(err)
	}
	f.assert(`SELECT count(*) = $2 AND bool_and(state = 'applied')
		AND bool_or(version = 1 AND checksum = $1)
		AND bool_or(version = 2 AND name = '0002_runtime_grant_state.sql') FROM schema_migrations`, b2Digest, 2)
	f.assert("SELECT name = 'Before migration' FROM tenants WHERE id = 'retained'")
	f.assert(`SELECT count(DISTINCT role_name) = 6 AND bool_and(grants_version = 1
		AND min_compatible_grants_version = 0) FROM runtime_active_grants`)
	f.checkBackfill(before)
	f.checkB31a(b2Roles...)
	if err := Migrate(t.Context(), f.db); err != nil {
		t.Fatal(err)
	}
	f.assert("SELECT count(*) = $1 AND bool_and(state = 'applied') FROM schema_migrations", len(knownMigrations))
	f.assert("SELECT name = 'Before migration' FROM tenants WHERE id = 'retained'")
	f.checkContract(b2Roles...)
	f.activate(b2Roles...)
	f.checkCurrent(nil, b2Roles...)
	f.checkGrantRollout()

	// An in-flight contract fences the current schema independently of grants.
	future := len(knownMigrations) + 1
	f.exec(`INSERT INTO schema_migrations(version, name, checksum, min_compatible_version, state)
		VALUES ($1, $2, repeat('a', 64), $1, 'applying')`, future, fmt.Sprintf("%04d_future_index.sql", future))
	f.checkCurrent(RuntimeSchemaUpgradeRequired, projectRole)
	f.exec("UPDATE schema_migrations SET min_compatible_version = $1 WHERE version = $2", len(knownMigrations), future)
	f.checkCurrent(nil, projectRole)
}

// Snapshot B2 before 0002 creates any internal objects. The shared account
// had implicit grants, so take its objects from the frozen B2 projection.
func (f upgradeFixture) b2Manifest() []byte {
	f.t.Helper()
	var snapshot []byte
	err := f.db.QueryRowContext(f.t.Context(), `SELECT jsonb_agg(g) FROM (
		SELECT role_name, object_name, owner_service, permissions, task,
			grants_checksum AS role_grants_checksum, lock_column,
			1 AS grants_version, 0 AS min_compatible_grants_version
		FROM runtime_service_grants
		UNION ALL
		SELECT role_name, object_name, '',
			CASE kind WHEN 'routine' THEN 'x' WHEN 'S' THEN 'USAGE' WHEN 'v' THEN 's' ELSE 'siud' END,
			'', $1::text, NULL, 1, 0
		FROM runtime_object_privileges
		WHERE role_name = 'aster_runtime' AND object_name <> 'schema_migrations'
	) g`, b2Digest).Scan(&snapshot)
	if err != nil {
		f.t.Fatal(err)
	}
	return snapshot
}

// Before subsequent migrations, both active and desired must reproduce
// the B2 snapshot exactly.
func (f upgradeFixture) checkBackfill(before []byte) {
	f.t.Helper()
	var mismatch sql.NullString
	err := f.db.QueryRowContext(f.t.Context(), `WITH original AS (
		SELECT * FROM jsonb_populate_recordset(NULL::runtime_active_grants, $1::jsonb)
	), desired AS (
		SELECT * FROM runtime_service_grants_desired WHERE role_name IN (SELECT role_name FROM original)
	), diff AS (
		(SELECT * FROM original EXCEPT ALL SELECT * FROM runtime_active_grants)
		UNION ALL (SELECT * FROM runtime_active_grants EXCEPT ALL SELECT * FROM original)
		UNION ALL (SELECT * FROM original EXCEPT ALL SELECT * FROM desired)
		UNION ALL (SELECT * FROM desired EXCEPT ALL SELECT * FROM original)
	)
	SELECT (SELECT to_jsonb(diff)::text FROM diff LIMIT 1)`, before).Scan(&mismatch)
	if err != nil {
		f.t.Fatal(err)
	}
	if mismatch.Valid {
		f.t.Fatalf("B2 grant differs from active or desired: %s", mismatch.String)
	}
}

// Start from a real manifest. The probe role is initially absent and each
// later stage changes the grant version only for the affected services.
func expandManifest(t *testing.T, manifest string, versions map[string]grantVersion, stage int64) (string, map[string]grantVersion) {
	t.Helper()
	var rows string
	add := func(role string, v, minimum int64, extra ...runtimeGrant) {
		grants := append(manifestGrants(manifest, role), extra...)
		versions[role] = grantVersion{Version: v, Minimum: minimum, Checksum: grantChecksum(grants)}
		for _, g := range extra {
			rows += fmt.Sprintf(",\n    ('%s', '%s', '', '%s', '', NULL)", role, g.Object, g.Permissions)
		}
	}
	read := runtimeGrant{Object: "zz_runtime_probe", Permissions: "s"}
	add(probeRole, 1, 0, runtimeGrant{Object: "runtime_schema_status", Permissions: "s"}, read)
	if stage >= 2 {
		project := versions[projectRole]
		add(projectRole, project.Version+1, project.Minimum, read)
		identity := versions[identityRole]
		identity.Version += stage - 1
		switch stage {
		case 3:
			read.Permissions = "si"
		case 4:
			identity.Minimum = identity.Version
		}
		add(identityRole, identity.Version, identity.Minimum, read)
	}
	checksums := make(map[string]string)
	for role, v := range versions {
		if !sharedRuntime(role) {
			checksums[role] = v.Checksum
		}
	}
	digests, err := json.Marshal(checksums)
	if err != nil {
		t.Fatal(err)
	}
	parts := strings.Split(manifest, "$checksums$")
	if len(parts) != 3 || !strings.Contains(parts[2], "\n) AS grants(") {
		t.Fatal("unsupported generated manifest format")
	}
	parts[1] = string(digests)
	parts[2] = strings.Replace(parts[2], "\n) AS grants(", rows+"\n) AS grants(", 1)
	return strings.Join(parts, "$checksums$"), versions
}

func (f upgradeFixture) install(version int64) {
	f.t.Helper()
	manifest, versions := expandManifest(f.t, serviceGrantsSQL, currentGrantVersions(), version)
	if err := migrateWithGrants(f.t.Context(), f.db, manifest, versions); err != nil {
		f.t.Fatalf("install v%d: %v", version, err)
	}
}

func (f upgradeFixture) rejectOlderWriter() {
	f.t.Helper()
	// The writer knows the probe role but lacks the pending identity grant.
	manifest, versions := expandManifest(f.t, serviceGrantsSQL, currentGrantVersions(), 1)
	if err := migrateWithGrants(f.t.Context(), f.db, manifest, versions); !errors.Is(err, RuntimeSchemaBehind) {
		f.t.Fatalf("older writer with pending grants: %v", err)
	}
	f.assert(`SELECT count(*) = 1 AND min(grants_version) = $2
		FROM runtime_service_grants_desired WHERE role_name = $1 AND object_name = 'zz_runtime_probe'`, identityRole, versions[identityRole].Version+1)
}

func (f upgradeFixture) checkGrantRollout() {
	t := f.t
	// Simulate an active-only version lead and a same-version digest drift.
	versions := currentGrantVersions()
	for _, change := range []string{"grants_version = grants_version + 1", "role_grants_checksum = 'changed'"} {
		f.exec("UPDATE runtime_active_grants SET "+change+" WHERE role_name = $1", identityRole)
		if err := Migrate(t.Context(), f.db); !errors.Is(err, RuntimeSchemaBehind) {
			t.Fatalf("writer with active %s: %v", change, err)
		}
		f.exec(`UPDATE runtime_active_grants a SET grants_version = $2, role_grants_checksum = g.grants_checksum
			FROM runtime_service_grants g WHERE a.role_name = $1 AND a.role_name = g.role_name
			AND a.object_name = g.object_name`, identityRole, versions[identityRole].Version)
	}
	f.exec("CREATE TABLE zz_runtime_probe (id int)")
	f.install(2)
	// The old digest still matches. Only the second row fences B2.
	if err := f.migrateB2(); !errors.Is(err, RuntimeSchemaBehind) {
		t.Fatalf("B2 pre-refresh guard: %v", err)
	}
	f.rejectOlderWriter()
	f.checkCurrent(nil, b2Roles...)
	f.activate("aster_runtime")
	f.assert(`SELECT NOT has_table_privilege('aster_runtime', 'zz_runtime_probe', 'SELECT, INSERT, UPDATE, DELETE')
		AND NOT has_any_column_privilege('aster_runtime', 'zz_runtime_probe', 'SELECT, INSERT, UPDATE')`)

	// Restart between the real REVOKE/GRANT + active replacement and commit.
	if err := f.provision(provisionPath, identityRole, func() {
		f.checkCurrent(nil, identityRole)
		f.assert("SELECT NOT has_table_privilege($1::name, 'zz_runtime_probe', 'SELECT')", identityRole)
	}); err != nil {
		t.Fatal(err)
	}
	f.assert("SELECT has_table_privilege($1::name, 'zz_runtime_probe', 'SELECT')", identityRole)
	f.checkCurrent(nil, identityRole)

	// The per-login REVOKE cannot remove a PUBLIC column privilege. Fail
	// only at the final comparison against active, after replacing the rows.
	f.exec("GRANT UPDATE(id) ON zz_runtime_probe TO PUBLIC")
	err := f.provision(provisionPath, projectRole, nil)
	f.exec("REVOKE UPDATE(id) ON zz_runtime_probe FROM PUBLIC")
	if err == nil || !strings.Contains(err.Error(), "privileges do not match the manifest: zz_runtime_probe") {
		t.Fatalf("expected post-activation ACL mismatch: %v", err)
	}
	f.assert("SELECT NOT has_table_privilege($1::name, 'zz_runtime_probe', 'SELECT')", projectRole)
	f.assert("SELECT bool_and(grants_version = $2) FROM runtime_active_grants WHERE role_name = $1", projectRole, versions[projectRole].Version)
	f.checkCurrent(nil, b2Roles...)
	f.activate(b2Roles...)
	f.activate(relayRole, probeRole)
	f.assert(`SELECT count(*) = 3 FROM runtime_active_grants WHERE object_name = 'zz_runtime_probe'`)
	f.checkCurrent(nil, b2Roles...)
	f.checkCurrent(nil, relayRole, probeRole)

	// Check a reader that already needs the probe, as well as the current
	// binary. Both can read the expansion and must reject the contraction.
	expanded, releases := expandManifest(t, serviceGrantsSQL, currentGrantVersions(), 2)
	checkExpanded := func(want error) {
		t.Helper()
		status := f.readStatus(identityRole)
		if err := status.checkSchema(knownMigrations); err != nil || !status.PrivilegesReady {
			t.Fatalf("expanded reader: schema %v, ACL ready %t", err, status.PrivilegesReady)
		}
		if err := status.checkGrantRelease(identityRole, releases[identityRole], expanded); !errors.Is(err, want) {
			t.Fatalf("expanded reader: grants %v, want %v", err, want)
		}
	}
	f.install(3)
	f.checkCurrent(nil, identityRole)
	f.activate(identityRole)
	f.checkCurrent(nil, identityRole)
	checkExpanded(nil)
	f.assert("SELECT has_table_privilege($1::name, 'zz_runtime_probe', 'INSERT')", identityRole)
	f.install(4)
	f.checkCurrent(nil, identityRole)
	checkExpanded(nil)
	f.activate(identityRole)
	checkExpanded(RuntimeSchemaUpgradeRequired)
	f.assert("SELECT NOT has_table_privilege($1::name, 'zz_runtime_probe', 'INSERT')", identityRole)
	f.checkCurrent(RuntimeSchemaUpgradeRequired, identityRole)
	f.assert("SELECT count(*) = $1 FROM schema_migrations", len(knownMigrations))
	f.checkCurrent(nil, projectRole, relayRole, probeRole)
}

func migrateWithGrants(ctx context.Context, db *sql.DB, manifest string, versions map[string]grantVersion) error {
	return migrateShared(ctx, db, sharedPlan, indexRecovery{}, versions, func(ctx context.Context, tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, manifest)
		return err
	})
}
