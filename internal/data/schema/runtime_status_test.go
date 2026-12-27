package schema

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/data/schema/migrate"
)

func TestRuntimeBaseline(t *testing.T) {
	if planError != nil {
		t.Fatal(planError)
	}
	digest := sharedPlan.Checksum()
	status := runtimeStatus{BaselineName: migrate.Name, BaselineChecksum: digest}
	if err := status.checkSchema(digest); err != nil {
		t.Fatal(err)
	}
	for _, s := range []runtimeStatus{{}, {BaselineName: "unexpected.sql", BaselineChecksum: digest}, {BaselineName: migrate.Name, BaselineChecksum: "wrong"}} {
		if err := s.checkSchema(digest); !errors.Is(err, RuntimeSchemaMismatch) || !strings.Contains(err.Error(), "database must be rebuilt") {
			t.Fatalf("baseline mismatch: %v", err)
		}
	}
}

func TestExactRuntimeGrants(t *testing.T) {
	for _, role := range []string{"aster_runtime", identityRole, "aster_relay_runtime"} {
		t.Run(role, func(t *testing.T) {
			rows := embeddedGrants(role)
			s := runtimeStatus{Checksum: grantChecksum(rows), Grants: rows}
			if err := s.checkGrants(role); err != nil {
				t.Fatal(err)
			}
			reject := func(bad runtimeStatus) {
				t.Helper()
				if err := bad.checkGrants(role); !errors.Is(err, RuntimeGrantMismatch) {
					t.Fatalf("expected grant mismatch, got %v", err)
				}
			}
			reject(runtimeStatus{Grants: rows})
			reject(runtimeStatus{Grants: rows, Checksum: "wrong"})
			reject(runtimeStatus{Grants: rows[1:], Checksum: s.Checksum})
			reject(runtimeStatus{Grants: append(slices.Clone(rows), rows[0]), Checksum: s.Checksum})
			for _, change := range []func(*runtimeGrant){
				func(g *runtimeGrant) { g.Object = "other" },
				func(g *runtimeGrant) { g.Permissions += "d" },
				func(g *runtimeGrant) { g.LockColumn = "wrong_lock" },
			} {
				bad := s
				bad.Grants = slices.Clone(rows)
				change(&bad.Grants[0])
				reject(bad)
				bad.Checksum = grantChecksum(bad.Grants)
				reject(bad)
			}
			for i, g := range rows {
				if g.LockColumn != "" {
					bad := s
					bad.Grants = slices.Clone(rows)
					bad.Grants[i] = runtimeGrant{Object: g.Object, Permissions: "su"}
					reject(bad)
					break
				}
			}
		})
	}
	if err := (runtimeStatus{}).checkGrants("aster_unknown_runtime"); !errors.Is(err, RuntimeSchemaInsufficientPrivileges) {
		t.Fatalf("unknown role: %v", err)
	}
}
