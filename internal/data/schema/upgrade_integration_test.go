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

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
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
	relayRole     = "aster_relay_v2_runtime"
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
	return openUpgradeFixtureWithRoles(t, append(append([]string{}, b2Roles...), relayRole))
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

// The rollout starts with #111 grants on schema head 2. Pin both ends of
// the initial release so future grants cannot change the simulated rollout.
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
	expanded, releases := (upgradeFixture{t: t}).manifest(2)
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
func (f upgradeFixture) checkB31a(want error, roles ...string) {
	f.t.Helper()
	prefix := []migration{{1, "0001_baseline.sql", b2Digest}}
	manifest, versions := frozenV1(f.t)
	for _, role := range roles {
		status := f.readStatus(role)
		if err := status.checkSchema(prefix); err != nil || !status.PrivilegesReady {
			f.t.Fatalf("B3-1a %s: schema %v, ACL ready %t", role, err, status.PrivilegesReady)
		}
		if err := status.checkGrantRelease(role, versions[role], manifest); !errors.Is(err, want) {
			f.t.Fatalf("B3-1a %s: grants %v, want %v", role, err, want)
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
	f.activate(b2Roles...)
	f.checkV1(nil, b2Roles...)
	f.activate(relayRole)
	f.checkV1(nil, relayRole)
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
	if err := f.migrateV1(); !errors.Is(err, RuntimeSchemaBehind) {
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
	f.checkB31a(nil, b2Roles...)
	f.exec("INSERT INTO tenants(id, name, slug) VALUES ('retained', 'Before migration', 'retained')")
	f.assert(`SELECT count(*) = 20 AND bool_or(attrelid = 'records'::regclass)
		FROM pg_attribute JOIN pg_class ON attrelid = oid
		WHERE relnamespace = current_schema()::regnamespace AND relkind = 'r'
		AND attname = 'runtime_lock' AND atttypid = 'boolean'::regtype AND NOT attisdropped`)

	// Reject an older digest. Then fail *inside* 0002: the ledger upgrade
	// and active grants must roll back together, preserving the B2 volume.
	reject := func(reason string) {
		t.Helper()
		if err := f.migrateV1(); err == nil || !strings.Contains(err.Error(), reason) {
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
	if err := f.migrateV1(); err != nil {
		t.Fatal(err)
	}
	f.assert(`SELECT count(*) = $2 AND bool_and(state = 'applied')
		AND bool_or(version = 1 AND checksum = $1)
		AND bool_or(version = 2 AND name = '0002_runtime_grant_state.sql') FROM schema_migrations`, b2Digest, len(knownMigrations))
	f.assert("SELECT name = 'Before migration' FROM tenants WHERE id = 'retained'")
	f.assert(`SELECT count(DISTINCT role_name) = 6 AND bool_and(grants_version = 1
		AND min_compatible_grants_version = 0) FROM runtime_active_grants`)
	f.checkBackfill(before)
	f.checkB31a(nil, b2Roles...)
	f.checkV1(nil, b2Roles...)
	f.checkGrantRollout()

	// A future in-flight schema Contract fences head 1 independently of
	// the identity grant Contract. The current reader still starts.
	f.exec(`INSERT INTO schema_migrations(version, name, checksum, min_compatible_version, state)
		VALUES ($1, $2, repeat('a', 64), 2, 'applying')`, len(knownMigrations)+1, fmt.Sprintf("%04d_future_index.sql", len(knownMigrations)+1))
	if err := f.readStatus(projectRole).checkSchema(knownMigrations[:1]); !errors.Is(err, RuntimeSchemaUpgradeRequired) {
		t.Fatalf("B3-1a with applying schema Contract: %v", err)
	}
	f.checkV1(nil, projectRole)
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

// The target release is frozen at v1, so both active and desired must
// reproduce the B2 snapshot exactly, before the first simulated expansion.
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
	// The old digest still matches. Only the second row fences B2.
	if err := f.migrateB2(); !errors.Is(err, RuntimeSchemaBehind) {
		t.Fatalf("B2 pre-refresh guard: %v", err)
	}
	f.rejectOlderWriter()
	f.checkV1(nil, b2Roles...)
	f.activate("aster_runtime")
	f.assert(`SELECT NOT has_table_privilege('aster_runtime', 'zz_runtime_probe', 'SELECT, INSERT, UPDATE, DELETE')
		AND NOT has_any_column_privilege('aster_runtime', 'zz_runtime_probe', 'SELECT, INSERT, UPDATE')`)

	// Restart between the real REVOKE/GRANT + active replacement and commit.
	if err := f.provision(provisionPath, identityRole, func() {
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
	err := f.provision(provisionPath, projectRole, nil)
	f.exec("REVOKE UPDATE(id) ON zz_runtime_probe FROM PUBLIC")
	if err == nil || !strings.Contains(err.Error(), "privileges do not match the manifest: zz_runtime_probe") {
		t.Fatalf("expected post-activation ACL mismatch: %v", err)
	}
	f.assert("SELECT NOT has_table_privilege($1::name, 'zz_runtime_probe', 'SELECT')", projectRole)
	f.assert("SELECT bool_and(grants_version = 1) FROM runtime_active_grants WHERE role_name = $1", projectRole)
	f.checkV1(nil, b2Roles...)
	f.activate(b2Roles...)
	f.activate(relayRole)
	f.assert(`SELECT count(*) = 3 FROM runtime_active_grants WHERE object_name = 'zz_runtime_probe'`)
	f.checkV1(nil, b2Roles...)
	f.checkV1(nil, relayRole)

	// Grant-only expansion and contraction, with no new ledger entries.
	f.install(3)
	f.checkV1(nil, identityRole)
	f.activate(identityRole)
	f.checkV1(nil, identityRole)
	f.checkB31a(nil, identityRole)
	f.assert("SELECT has_table_privilege($1::name, 'zz_runtime_probe', 'INSERT')", identityRole)
	f.install(4)
	f.checkV1(nil, identityRole)
	f.checkB31a(nil, identityRole)
	f.activate(identityRole)
	f.checkB31a(RuntimeSchemaUpgradeRequired, identityRole)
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
