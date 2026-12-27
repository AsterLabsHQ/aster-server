package schema

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/AsterLabsHQ/aster-server/internal/data/schema/migrate"
)

// Stop before the concurrent index so another session can inspect the real
// bootstrap views. Removing the collision lets the same immutable chain resume.
func mixedUpgradePlan(t *testing.T) migrate.Plan {
	t.Helper()
	chain := make(fstest.MapFS)
	for _, known := range knownMigrations {
		path := "migrations/" + known.Name
		data, err := files.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		chain[path] = &fstest.MapFile{Data: data}
	}
	for i, probe := range [][2]string{
		{"probe", "CREATE TABLE mixed_probe (id int); CREATE TABLE mixed_idx (id int)"},
		{"index", "-- aster:no-transaction=true\nCREATE INDEX CONCURRENTLY mixed_idx ON mixed_probe(id)"},
		{"tail", "ALTER TABLE mixed_probe ADD COLUMN note text"},
	} {
		chain[fmt.Sprintf("migrations/%04d_%s.sql", len(knownMigrations)+i+1, probe[0])] = &fstest.MapFile{Data: []byte(probe[1])}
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

func TestProvisionedMixedUpgradeOnPostgres(t *testing.T) {
	f := openUpgradeFixture(t)
	if err := f.migrateV1(); err != nil {
		t.Fatal(err)
	}
	f.activate(identityRole, "aster_runtime")
	f.checkBootstrapReader(nil, identityRole, "aster_runtime")

	// Keep row counts and declared checksums intact while altering a required object, permission or lock.
	manifest, versions := firstGrants(t)
	for _, drift := range []struct{ object, change, restore string }{
		{"account_contacts", "object_name = 'replacement'", "object_name = 'account_contacts'"},
		{"account_contacts", "permissions = 's'", "permissions = 'siud'"},
		{"project_members", "lock_column = 'wrong_lock'", "lock_column = 'runtime_lock'"},
	} {
		f.exec("UPDATE runtime_active_grants SET "+drift.change+" WHERE role_name = $1 AND object_name = $2", identityRole, drift.object)
		status := f.readStatus(identityRole)
		if err := status.checkGrantRelease(identityRole, versions[identityRole], manifest); !errors.Is(err, RuntimeSchemaBehind) || status.PrivilegesReady {
			t.Fatalf("grant drift %s: grants %v, ACL ready %t", drift.change, err, status.PrivilegesReady)
		}
		f.exec("UPDATE runtime_active_grants SET "+drift.restore+" WHERE role_name = $1 AND object_name IN ($2, 'replacement')", identityRole, drift.object)
	}
	f.exec("ALTER TABLE account_contacts RENAME TO renamed_contacts")
	if f.readStatus("aster_runtime").PrivilegesReady {
		t.Fatal("shared role accepted a missing grant object")
	}
	f.exec("ALTER TABLE renamed_contacts RENAME TO account_contacts")
	plan := mixedUpgradePlan(t)
	versions[identityRole] = grantVersion{Version: 1, Checksum: strings.Repeat("0", 64)}
	err := migrateShared(t.Context(), f.db, plan, indexRecovery{}, versions, installServices)
	if !errors.Is(err, RuntimeSchemaBehind) || !strings.Contains(err.Error(), "installed grants for "+identityRole) {
		t.Fatalf("expected a mismatched grant release to block migration, got %v", err)
	}
	f.assert(`SELECT count(*) = $1 AND to_regclass('mixed_probe') IS NULL FROM schema_migrations`, len(knownMigrations))
	f.checkBootstrapReader(nil, identityRole, "aster_runtime")
	f.resumeMixedUpgrade(plan, 2)
	f.checkBootstrapReader(nil, identityRole, "aster_runtime")
	f.activate(identityRole, "aster_runtime")
	f.checkActiveGrants()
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
	f.assert("SELECT count(*) = $1 AND max(version) = $1 AND bool_and(state = 'applied') FROM schema_migrations", len(knownMigrations)+1)
	f.assert("SELECT count(DISTINCT role_name) = $1 FROM runtime_active_grants", activeRoles)
	if activeRoles == 0 {
		f.assert("SELECT NOT EXISTS (SELECT FROM runtime_service_grants_desired)")
	} else {
		f.checkActiveGrants()
		f.assert("SELECT count(DISTINCT role_name) >= 6 AND bool_and(grants_version=1) FROM runtime_service_grants_desired")
		f.checkBootstrapReader(nil, identityRole, "aster_runtime")
	}
	f.exec("DROP TABLE mixed_idx")
	if err := apply(); err != nil {
		f.t.Fatal(err)
	}
	f.assert("SELECT count(*) = $1 AND max(version) = $1 AND bool_and(state = 'applied') FROM schema_migrations", len(knownMigrations)+3)
	f.assert("SELECT indisvalid FROM pg_index WHERE indexrelid = 'mixed_idx'::regclass")
	f.assert("SELECT EXISTS (SELECT FROM pg_attribute WHERE attrelid = 'mixed_probe'::regclass AND attname = 'note')")
	f.assert("SELECT count(DISTINCT role_name) >= 6 FROM runtime_service_grants_desired")
	f.assert("SELECT count(DISTINCT role_name) = $1 FROM runtime_active_grants", activeRoles)
}
