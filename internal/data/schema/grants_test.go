package schema

import (
	"crypto/sha256"
	"fmt"
	"strings"
	"testing"
)

func TestInstalledGrantsAreMonotone(t *testing.T) {
	v := grantVersion{2, 1, "abc"}
	for _, test := range []struct {
		installed grantVersion
		ok        bool
	}{
		{v, true}, {grantVersion{1, 0, "older"}, true}, {grantVersion{2, 1, "other"}, false},
		{grantVersion{2, 0, "abc"}, false}, {grantVersion{3, 1, "newer"}, false}, {grantVersion{0, 0, ""}, false},
	} {
		if v.accepts(test.installed) != test.ok {
			t.Errorf("unexpected result for %+v", test.installed)
		}
	}
	if (grantVersion{}).accepts(v) {
		t.Fatal("omitted role accepted")
	}
}

func TestSharedPlan(t *testing.T) {
	if planError != nil || len(knownMigrations) < 2 || knownMigrations[0].Name != "0001_baseline.sql" || knownMigrations[1].Name != "0002_runtime_grant_state.sql" {
		t.Fatalf("invalid shared chain: %v %+v", planError, knownMigrations)
	}
	for _, migration := range knownMigrations {
		data, err := files.ReadFile("migrations/" + migration.Name)
		if err != nil {
			t.Fatal(err)
		}
		digest := fmt.Sprintf("%x", sha256.Sum256([]byte(strings.ReplaceAll(string(data), "\r\n", "\n"))))
		if migration.Checksum != digest {
			t.Fatalf("checksum for %s is %s, want %s", migration.Name, migration.Checksum, digest)
		}
	}
	versions := currentGrantVersions()
	if _, err := grantPayload(versions); err != nil {
		t.Fatal(err)
	}
	// Without a new release, an installed database refuses a changed manifest.
	_, released := frozenV1(t)
	for role, installed := range released {
		if !versions[role].accepts(installed) {
			t.Errorf("the grants of %s changed: add a release in grants.go", role)
		}
	}
	for role := range released {
		for _, grant := range embeddedGrants(role) {
			if !strings.Contains(desiredSQL, "'"+grant.Object+"'") {
				t.Errorf("aster_runtime has no access to %s: list it in desired.sql", grant.Object)
			}
		}
	}
	versions["aster_new_runtime"] = grantVersion{1, 1, knownMigrations[0].Checksum}
	if _, err := grantPayload(versions); err == nil {
		t.Fatal("new role must accept v0")
	}
}
