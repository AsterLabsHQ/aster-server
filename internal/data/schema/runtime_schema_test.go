package schema

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"
)

func TestRuntimeRoleAllowed(t *testing.T) {
	for _, tc := range []struct {
		service, role string
		owner, want   bool
	}{
		{"", "migrator", true, true},
		{"", "migrator", false, false},
		{"", "unregistered", false, false},
		{"", "aster_unregistered_runtime", true, true},
		{"", "aster_identity_runtime", true, false},
		{"", "aster_runtime", true, false},
		{"identity", "aster_identity_runtime", true, false},
		{"identity", "aster_identity_api_runtime", true, false},
		{"relay", "aster_relay_runtime", true, false},
		{"identity", "aster_runtime", false, false},
		{"identity", "aster_identity_runtime", false, true},
		{"identity", "aster_identity_api_runtime", false, false},
		{"identity", "aster_identity_worker_runtime", false, false},
		{"identity", "aster_project_api_runtime", false, false},
		{"identity", "aster_identity_other_runtime", false, false},
		{"identity", "aster_relay_runtime", false, false},
		{"relay", "aster_relay_runtime", false, true},
		{"relay", "aster_runtime", false, false},
		{"", "aster_relay_runtime", false, false},
	} {
		t.Run(tc.service+"/"+tc.role, func(t *testing.T) {
			if got := runtimeRoleAllowed(tc.service, tc.role, tc.owner); got != tc.want {
				t.Fatalf("allowed = %t, want %t", got, tc.want)
			}
		})
	}
}

func TestRuntimeGrantRetries(t *testing.T) {
	for _, tc := range []struct {
		name     string
		failures int
		timeout  time.Duration
		attempts int
		want     error
	}{
		{"ready", 0, time.Minute, 1, nil},
		{"cross commit", 1, time.Minute, 2, nil},
		{"last retry", 3, time.Minute, 4, nil},
		{"exhaustion", 4, time.Minute, 4, RuntimeSchemaInsufficientPrivileges},
		{"deadline", 4, 1500 * time.Millisecond, 2, context.DeadlineExceeded},
		{"permanent schema mismatch", -1, time.Minute, 1, RuntimeSchemaMismatch},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithTimeout(t.Context(), tc.timeout)
				defer cancel()
				start := time.Now()
				attempts := 0
				err := retryRuntimeGrants(ctx, func() (bool, error) {
					if elapsed := time.Since(start); elapsed != time.Duration(attempts)*time.Second {
						t.Fatalf("attempt %d after %v", attempts+1, elapsed)
					}
					attempts++
					if tc.failures < 0 {
						return false, RuntimeSchemaMismatch
					}
					if attempts <= tc.failures {
						return true, RuntimeSchemaInsufficientPrivileges
					}
					return false, nil
				})
				if !errors.Is(err, tc.want) || attempts != tc.attempts {
					t.Fatalf("got %v after %d attempts, want %v after %d", err, attempts, tc.want, tc.attempts)
				}
			})
		})
	}
}

func TestEmbeddedRoleChecksums(t *testing.T) {
	for _, service := range []string{"", "identity", "project", "workitem", "planning", "insights", "relay"} {
		role := "aster_" + service + "_runtime"
		if service == "" {
			role = "aster_runtime"
		}
		if digest, err := serviceChecksum(serviceGrantsSQL, role); err != nil || len(digest) != 64 || grantChecksum(embeddedGrants(role)) != digest {
			t.Errorf("%s: %q, %v", role, digest, err)
		}
	}
	if _, err := serviceChecksum(serviceGrantsSQL, "aster_missing_runtime"); !errors.Is(err, RuntimeSchemaInsufficientPrivileges) {
		t.Errorf("unregistered role: %v", err)
	}
	for _, manifest := range []string{"", `$checksums${"aster_missing_runtime":""}$checksums$`, "$checksums$invalid$checksums$"} {
		if _, err := serviceChecksum(manifest, "aster_missing_runtime"); !errors.Is(err, RuntimeGrantMismatch) {
			t.Errorf("missing role digest: %v", err)
		}
	}
}
