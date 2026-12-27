package schema

import (
	"slices"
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
	if planError != nil || len(knownMigrations) < 2 || knownMigrations[0].Checksum != b2Digest || knownMigrations[1].Name != "0002_runtime_grant_state.sql" {
		t.Fatalf("invalid shared chain: %v %+v", planError, knownMigrations)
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
	versions["aster_new_runtime"] = grantVersion{1, 1, baselineChecksum}
	if _, err := grantPayload(versions); err == nil {
		t.Fatal("new role must accept v0")
	}
}

func TestMessageRelayGrants(t *testing.T) {
	want := []runtimeGrant{
		{Object: "message_outbox", Permissions: "s"},
		{Object: "message_quarantine", Permissions: "s"},
		{Object: "message_relay_queue", Permissions: "sul"},
		{Object: "runtime_schema_status", Permissions: "s"},
	}
	if got := embeddedGrants("aster_relay_runtime"); !slices.Equal(got, want) {
		t.Fatalf("relay manifest = %+v, want %+v", got, want)
	}
	if strings.Contains(desiredSQL, "'message_quarantine'") {
		t.Fatal("shared role must not read quarantined messages")
	}
}
