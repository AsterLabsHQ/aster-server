package schema

import (
	"errors"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/AsterLabsHQ/aster-server/internal/data/schema/migrate"
)

// Stop before the concurrent index so another session can inspect the real
// bootstrap views. Removing the collision lets the same immutable chain resume.
func mixedUpgradePlan(t *testing.T) migrate.Plan {
	t.Helper()
	chain := fstest.MapFS{
		"migrations/0003_probe.sql": {Data: []byte("CREATE TABLE mixed_probe (id int); CREATE TABLE mixed_idx (id int)")},
		"migrations/0004_index.sql": {Data: []byte("-- aster:no-transaction=true\nCREATE INDEX CONCURRENTLY mixed_idx ON mixed_probe(id)")},
		"migrations/0005_tail.sql":  {Data: []byte("ALTER TABLE mixed_probe ADD COLUMN note text")},
	}
	for _, path := range []string{"migrations/0001_baseline.sql", "migrations/0002_runtime_grant_state.sql"} {
		data, err := files.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		chain[path] = &fstest.MapFile{Data: data}
	}
	plan, err := migrate.Embedded(chain)
	if err != nil {
		t.Fatal(err)
	}
	return plan
}

func TestColdMixedUpgradeOnPostgres(t *testing.T) {
	f := openUpgradeFixture(t)
	f.resumeMixedUpgrade(mixedUpgradePlan(t), 0)
	f.activate(identityRole)
	if err := CheckServiceRuntimeSchema(t.Context(), f.logins[identityRole], "identity"); err != nil {
		t.Fatal(err)
	}
}

func TestRetainedMixedUpgradeOnPostgres(t *testing.T) {
	f := openUpgradeFixture(t)
	if err := f.migrateB2(); err != nil {
		t.Fatal(err)
	}
	for _, role := range []string{identityRole, "aster_runtime"} {
		if err := f.provision(b2Scripts+"provision-runtime.sql", role, nil); err != nil {
			t.Fatal(err)
		}
	}
	plan := mixedUpgradePlan(t)
	reject := func(versions map[string]grantVersion, reason string) {
		t.Helper()
		err := migrateShared(t.Context(), f.db, plan, indexRecovery{}, versions, installServices)
		if !errors.Is(err, RuntimeSchemaBehind) || !strings.Contains(err.Error(), reason) {
			t.Fatalf("expected %q before bootstrap commit, got %v", reason, err)
		}
		f.assert(`SELECT count(*) = 1 AND to_regclass('runtime_active_grants') IS NULL
			AND to_regclass('runtime_service_grants_desired') IS NULL AND to_regclass('mixed_probe') IS NULL
			AND NOT EXISTS (SELECT FROM pg_attribute WHERE attrelid = 'schema_migrations'::regclass AND attname = 'version')
			FROM schema_migrations`)
	}
	// Keep the row counts and declared checksums intact. Check a service
	// without a login grant as well as the provisioned identity service.
	manifest := readFixtureSQL(t, b2Scripts+"service_grants.sql")
	for _, drift := range [][2]string{
		{"'aster_identity_runtime', 'account_contacts'", "'aster_identity_runtime', 'replacement'"},
		{"'account_contacts', 'identity', 'siud'", "'account_contacts', 'identity', 's'"},
		{"'aster_insights_runtime', 'project_members', 'project', 'sl', 'B2-L3', 'runtime_lock'",
			"'aster_insights_runtime', 'project_members', 'project', 'sl', 'B2-L3', 'wrong_lock'"},
	} {
		changed := strings.Replace(manifest, drift[0], drift[1], 1)
		if changed == manifest {
			t.Fatal("missing frozen grant row", drift[0])
		}
		f.exec(changed)
		reject(currentGrantVersions(), "incomplete B2 grant backfill")
	}
	f.exec(manifest)
	// The shared login has no service rows. Only the actual projection
	// reveals a same-size substitution in its implicit object list.
	f.exec("ALTER TABLE account_contacts RENAME TO renamed_contacts")
	reject(currentGrantVersions(), "incomplete B2 grant backfill")
	f.exec("ALTER TABLE renamed_contacts RENAME TO account_contacts")
	versions := currentGrantVersions()
	versions[identityRole] = grantVersion{Version: 1, Checksum: strings.Repeat("0", 64)}
	reject(versions, "installed grants for "+identityRole)
	f.checkB31a(nil, identityRole, "aster_runtime")
	f.resumeMixedUpgrade(plan, 2)
	f.checkB31a(nil, identityRole, "aster_runtime")
	// The current reader may require permissions beyond the v1 backfill.
	f.activate(identityRole, "aster_runtime")
	if err := CheckServiceRuntimeSchema(t.Context(), f.logins[identityRole], "identity"); err != nil {
		t.Fatal(err)
	}
	if err := CheckRuntimeSchema(t.Context(), f.logins["aster_runtime"]); err != nil {
		t.Fatal(err)
	}
}

func (f upgradeFixture) resumeMixedUpgrade(plan migrate.Plan, activeRoles int) {
	f.t.Helper()
	apply := func() error {
		return migrateShared(f.t.Context(), f.db, plan, indexRecovery{}, currentGrantVersions(), installServices)
	}
	if err := apply(); err == nil || !strings.Contains(err.Error(), "mixed_idx") {
		f.t.Fatalf("expected index preflight collision, got %v", err)
	}
	f.assert("SELECT count(*) = 3 AND max(version) = 3 AND bool_and(state = 'applied') FROM schema_migrations")
	f.assert("SELECT count(DISTINCT role_name) = $1 FROM runtime_active_grants", activeRoles)
	f.assert(`SELECT NOT EXISTS (
		(SELECT * FROM runtime_active_grants EXCEPT ALL SELECT * FROM runtime_service_grants_desired)
		UNION ALL (SELECT * FROM runtime_service_grants_desired EXCEPT ALL SELECT * FROM runtime_active_grants)
	)`)
	if activeRoles > 0 {
		f.checkB31a(nil, identityRole, "aster_runtime")
	}
	f.exec("DROP TABLE mixed_idx")
	if err := apply(); err != nil {
		f.t.Fatal(err)
	}
	f.assert("SELECT count(*) = 5 AND max(version) = 5 AND bool_and(state = 'applied') FROM schema_migrations")
	f.assert("SELECT indisvalid FROM pg_index WHERE indexrelid = 'mixed_idx'::regclass")
	f.assert("SELECT EXISTS (SELECT FROM pg_attribute WHERE attrelid = 'mixed_probe'::regclass AND attname = 'note')")
	f.assert("SELECT count(DISTINCT role_name) >= 6 FROM runtime_service_grants_desired")
	f.assert("SELECT count(DISTINCT role_name) = $1 FROM runtime_active_grants", activeRoles)
}
