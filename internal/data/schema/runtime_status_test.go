package schema

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
)

func TestRuntimeStatusSchemaPrefix(t *testing.T) {
	known := []migration{{1, "0001_baseline.sql", "a"}, {2, "0002_expand.sql", "b"}}
	const first = `{"version":1,"name":"0001_baseline.sql","checksum":"a"}`
	const second = `{"version":2,"name":"0002_expand.sql","checksum":"b"}`
	for _, tc := range []struct {
		name string
		head int
		row  string
		want bool
	}{
		{"legacy baseline", 1, `{"baseline_checksum":"a"}`, true},
		{"legacy wrong digest", 1, `{"baseline_checksum":"b"}`, false},
		{"legacy behind", 2, `{"baseline_checksum":"a"}`, false},
		{"legacy empty or extra rows", 1, `{"baseline_checksum":null}`, false},
		{"matching head", 2, `{"migrations":[` + first + "," + second + `],"min_compatible_version":2}`, true},
		{"compatible future", 1, `{"migrations":[` + first + "," + second + `],"min_compatible_version":1}`, true},
		{"future contract", 1, `{"migrations":[` + first + "," + second + `],"min_compatible_version":2}`, false},
		{"applying expand", 1, `{"migrations":[` + first + `],"min_compatible_version":0}`, true},
		{"applying contract", 1, `{"migrations":[` + first + `],"min_compatible_version":2}`, false},
		{"known migration not applied", 2, `{"migrations":[` + first + `],"min_compatible_version":0}`, false},
		{"wrong version", 1, `{"migrations":[{"version":2,"name":"0001_baseline.sql","checksum":"a"}],"min_compatible_version":0}`, false},
		{"renamed", 1, `{"migrations":[{"version":1,"name":"0001_other.sql","checksum":"a"}],"min_compatible_version":0}`, false},
		{"different digest", 1, `{"migrations":[{"version":1,"name":"0001_baseline.sql","checksum":"b"}],"min_compatible_version":0}`, false},
		{"missing floor", 1, `{"baseline_checksum":"a","migrations":[` + first + `]}`, false},
		{"missing prefix", 1, `{"baseline_checksum":"a","min_compatible_version":0}`, false},
		{"invalid floor", 1, `{"migrations":[` + first + `],"min_compatible_version":-1}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var status runtimeStatus
			if err := json.Unmarshal([]byte(tc.row), &status); err != nil {
				t.Fatal(err)
			}
			if err := status.checkSchema(known[:tc.head]); (err == nil) != tc.want {
				t.Fatalf("checkSchema = %v, want match %t", err, tc.want)
			}
		})
	}
}

func TestRuntimeSchemaContractHint(t *testing.T) {
	floor := int64(2)
	status := runtimeStatus{Minimum: &floor}
	err := status.checkSchema([]migration{{1, baselineName, baselineChecksum}})
	if err != RuntimeSchemaUpgradeRequired || RuntimeSchemaUpgradeRequired.StartupHint() != "Please upgrade the binary." ||
		strings.Contains(err.Error(), "migrate") || strings.Contains(err.Error(), "rebuild") {
		t.Fatalf("unexpected Contract hint: %v", err)
	}
	if !strings.Contains(RuntimeSchemaBehind.StartupHint(), "rebuild") {
		t.Fatal("missing baseline recovery hint")
	}
}

func TestRuntimeStatusActiveGrants(t *testing.T) {
	const role = "aster_identity_runtime"
	digest, err := serviceChecksum(serviceGrantsSQL, role)
	if err != nil {
		t.Fatal(err)
	}
	releases := currentGrantVersions()
	zero, one, two := int64(0), int64(1), int64(2)
	own, shared := releases[role].Version, releases["aster_runtime"].Version
	ownNext, sharedNext := own+1, shared+1
	for _, tc := range []struct {
		name, login, checksum string
		version, minimum      *int64
		legacy                bool
		want                  error
	}{
		{"legacy service", role, digest, nil, nil, true, nil},
		{"legacy mismatch", role, "old", nil, nil, true, RuntimeSchemaBehind},
		{"legacy shared", "aster_runtime", "", nil, nil, true, nil},
		{"shared", "aster_runtime", releases["aster_runtime"].Checksum, &shared, &shared, false, nil},
		{"wrong shared digest", "aster_runtime", digest, &shared, &shared, false, RuntimeSchemaBehind},
		{"equal", role, digest, &own, &own, false, nil},
		{"mismatch", role, "other", &own, &own, false, RuntimeSchemaBehind},
		{"expand", role, "other", &ownNext, &own, false, nil},
		{"grants floor", role, digest, &ownNext, &ownNext, false, RuntimeSchemaUpgradeRequired},
		{"shared grants floor", "aster_runtime", releases["aster_runtime"].Checksum, &sharedNext, &sharedNext, false, RuntimeSchemaUpgradeRequired},
		{"floor above installed version", role, digest, &own, &ownNext, false, RuntimeSchemaBehind},
		{"behind", role, digest, &zero, &zero, false, RuntimeSchemaBehind},
		{"desired only", role, digest, nil, nil, false, RuntimeSchemaBehind},
		{"missing floor", role, digest, &ownNext, nil, false, RuntimeSchemaBehind},
		{"missing checksum", role, "", &ownNext, &own, false, RuntimeSchemaBehind},
		{"missing checksum before grants floor", role, "", &ownNext, &ownNext, false, RuntimeSchemaBehind},
		{"shared missing checksum before grants floor", "aster_runtime", "", &sharedNext, &sharedNext, false, RuntimeSchemaBehind},
		{"new role missing checksum before grants floor", "aster_identity_api_runtime", "", &two, &one, false, RuntimeSchemaBehind},
		{"new role v1", "aster_identity_api_runtime", "new", &one, &zero, false, nil},
		{"new role ahead", "aster_identity_worker_runtime", "new", &two, &zero, false, nil},
		{"new role requires v1", "aster_identity_api_runtime", "new", &two, &one, false, RuntimeSchemaUpgradeRequired},
		{"new role not installed", "aster_identity_api_runtime", "new", &zero, &zero, false, RuntimeSchemaBehind},
		{"new role on B2", "aster_identity_api_runtime", "new", nil, nil, true, RuntimeSchemaBehind},
	} {
		t.Run(tc.name, func(t *testing.T) {
			status := runtimeStatus{Checksum: tc.checksum, GrantsVersion: tc.version, GrantsMinimum: tc.minimum}
			if !tc.legacy {
				status.Migrations = []migration{{1, baselineName, baselineChecksum}}
				status.Active = embeddedGrants(role)
			}
			if got := status.checkGrants(tc.login); !errors.Is(got, tc.want) {
				t.Fatalf("checkGrants = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestGrantVersionBehindBinary(t *testing.T) {
	one := int64(1)
	status := runtimeStatus{GrantsVersion: &one, GrantsMinimum: &one}
	if err := status.checkGrantVersions(2); !errors.Is(err, RuntimeSchemaBehind) {
		t.Fatalf("v2 binary with v1 grants: %v", err)
	}
}

func TestRequiredActiveGrants(t *testing.T) {
	const role = "aster_identity_runtime"
	required := embeddedGrants(role)
	lock := slices.IndexFunc(required, func(g runtimeGrant) bool { return g.LockColumn != "" })
	if lock < 0 {
		t.Fatal("fixture needs a lock-only update grant")
	}
	digest, err := serviceChecksum(serviceGrantsSQL, role)
	if err != nil {
		t.Fatal(err)
	}
	one := int64(1)
	own := currentGrantVersions()[role].Version
	for _, version := range []int64{own, own + 1} {
		s := runtimeStatus{Migrations: []migration{}, GrantsVersion: &version, GrantsMinimum: &one, Checksum: digest}
		for _, change := range []func([]runtimeGrant) []runtimeGrant{
			func(g []runtimeGrant) []runtimeGrant { return g[1:] },
			func(g []runtimeGrant) []runtimeGrant { g[0].Permissions = "s"; return g },
			func(g []runtimeGrant) []runtimeGrant { g[lock].LockColumn = ""; return g },
			func(g []runtimeGrant) []runtimeGrant { g[lock].LockColumn = "other"; return g },
			func(g []runtimeGrant) []runtimeGrant { return append(g, g[0]) },
		} {
			s.Active = change(slices.Clone(required))
			if err := s.checkGrants(role); !errors.Is(err, RuntimeSchemaBehind) {
				t.Fatalf("v%d accepted incomplete or ambiguous grants: %v", version, err)
			}
		}
		s.Active = slices.Clone(required)
		s.Active[lock].Permissions = "su"
		s.Active[lock].LockColumn = ""
		if err := s.checkGrants(role); (err == nil) != (version > own) {
			t.Fatalf("v%d table UPDATE replacing lock grant: %v", version, err)
		}
		s.Active = append(slices.Clone(required), runtimeGrant{"new_table", "s", ""})
		slices.Reverse(s.Active)
		if err := s.checkGrants(role); (err == nil) != (version > own) {
			t.Fatalf("v%d expanded grants: %v", version, err)
		}
	}
}

func TestGrantExpansion(t *testing.T) {
	for _, tc := range []struct {
		want, active, lock string
		allowed            bool
	}{
		{"x", "xs", "", false},
		{"s", "si", "", true},
		{"sl", "sil", "runtime_lock", true},
		{"sl", "sul", "", true},
		{"sl", "su", "", true},
		{"sul", "su", "", true},
		{"siudl", "siud", "", true},
		{"sl", "u", "", false},
		{"sul", "sl", "runtime_lock", false},
		{"sl", "su", "runtime_lock", false},
		{"sl", "sul", "runtime_lock", false},
		{"sl", "sl", "", false},
		{"sl", "s", "runtime_lock", false},
	} {
		required := runtimeGrant{Permissions: tc.want}
		if tc.want == "sl" {
			required.LockColumn = "runtime_lock"
		}
		active := runtimeGrant{Permissions: tc.active, LockColumn: tc.lock}
		if active.covers(required) != tc.allowed {
			t.Errorf("%+v covers %+v: want %t", active, required, tc.allowed)
		}
	}
}
