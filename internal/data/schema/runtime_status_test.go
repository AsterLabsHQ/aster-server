package schema

import (
	"encoding/json"
	"errors"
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
			if got := status.matchesSchema(known[:tc.head]); got != tc.want {
				t.Fatalf("matchesSchema = %t, want %t", got, tc.want)
			}
		})
	}
}

func TestRuntimeStatusActiveGrants(t *testing.T) {
	const role = "aster_identity_runtime"
	digest, err := serviceChecksum(serviceGrantsSQL, role)
	if err != nil {
		t.Fatal(err)
	}
	zero, one, two := int64(0), int64(1), int64(2)
	for _, tc := range []struct {
		name, login, checksum string
		version, minimum      *int64
		legacy                bool
		want                  error
	}{
		{"legacy service", role, digest, nil, nil, true, nil},
		{"legacy mismatch", role, "old", nil, nil, true, RuntimeSchemaBehind},
		{"legacy shared", "aster_runtime", "", nil, nil, true, nil},
		{"shared", "aster_runtime", baselineChecksum, &one, &one, false, nil},
		{"wrong shared digest", "aster_runtime", digest, &one, &one, false, RuntimeSchemaBehind},
		{"equal", role, digest, &one, &one, false, nil},
		{"mismatch", role, "other", &one, &one, false, RuntimeSchemaBehind},
		{"expand", role, "other", &two, &one, false, nil},
		{"contract", role, digest, &two, &two, false, RuntimeSchemaBehind},
		{"behind", role, digest, &zero, &zero, false, RuntimeSchemaBehind},
		{"desired only", role, digest, nil, nil, false, RuntimeSchemaBehind},
		{"missing floor", role, digest, &two, nil, false, RuntimeSchemaBehind},
		{"missing checksum", role, "", &two, &one, false, RuntimeSchemaBehind},
	} {
		t.Run(tc.name, func(t *testing.T) {
			status := runtimeStatus{Checksum: tc.checksum, GrantsVersion: tc.version, GrantsMinimum: tc.minimum}
			if !tc.legacy {
				status.Migrations = []migration{{1, baselineName, baselineChecksum}}
			}
			if got := status.checkGrants(tc.login); !errors.Is(got, tc.want) {
				t.Fatalf("checkGrants = %v, want %v", got, tc.want)
			}
		})
	}
}
