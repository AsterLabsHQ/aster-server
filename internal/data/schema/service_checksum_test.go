package schema

import (
	"errors"
	"testing"
)

func TestEmbeddedRoleChecksums(t *testing.T) {
	for _, service := range []string{"identity", "project", "workitem", "planning", "insights", "relay_v2"} {
		role := "aster_" + service + "_runtime"
		if digest, err := serviceChecksum(serviceGrantsSQL, role); err != nil || len(digest) != 64 || grantChecksum(embeddedGrants(role)) != digest {
			t.Errorf("%s: %q, %v", role, digest, err)
		}
	}
	if _, err := serviceChecksum(serviceGrantsSQL, "aster_missing_runtime"); !errors.Is(err, RuntimeSchemaInsufficientPrivileges) {
		t.Errorf("unregistered role: %v", err)
	}
	for _, manifest := range []string{"", `$checksums${"aster_missing_runtime":""}$checksums$`, "$checksums$invalid$checksums$"} {
		if _, err := serviceChecksum(manifest, "aster_missing_runtime"); !errors.Is(err, RuntimeSchemaBehind) {
			t.Errorf("missing role digest: %v", err)
		}
	}
}
