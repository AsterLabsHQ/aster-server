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
		{"", "ones_rt_fixture", false, true},
		{"", "aster_identity_runtime", true, false},
		{"", "aster_runtime", true, false},
		{"identity", "aster_identity_runtime", true, false},
		{"identity", "aster_identity_api_runtime", true, false},
		{"relay_v2", "aster_relay_v2_runtime", true, false},
		{"identity", "aster_runtime", false, true},
		{"identity", "aster_identity_runtime", false, true},
		{"identity", "aster_identity_api_runtime", false, true},
		{"identity", "aster_identity_worker_runtime", false, true},
		{"identity", "aster_project_api_runtime", false, false},
		{"identity", "aster_identity_other_runtime", false, false},
		{"identity", "aster_relay_v2_runtime", false, false},
		{"relay_v2", "aster_relay_v2_runtime", false, true},
		{"relay_v2", "aster_runtime", false, false},
		{"", "aster_relay_v2_runtime", false, false},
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
		{"permanent schema mismatch", -1, time.Minute, 1, RuntimeSchemaBehind},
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
						return false, RuntimeSchemaBehind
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
