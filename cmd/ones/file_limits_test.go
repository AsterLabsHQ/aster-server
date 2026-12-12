package main

import (
	"strings"
	"testing"
	"time"

	platformconfig "ones.local/backend/internal/platform/config"
)

func TestFileLimitsAndLifecycleCommand(t *testing.T) {
	t.Setenv("ONES_DATABASE_URL", "")
	t.Setenv("ONES_FILES_UPLOAD_TTL", "169h")
	if err := run([]string{"file-lifecycle"}); err == nil || !strings.Contains(err.Error(), "ONES_FILES_UPLOAD_TTL") {
		t.Fatalf("invalid lifecycle configuration: %v", err)
	}
	if err := run([]string{"file-lifecycle", "extra"}); err == nil || !strings.Contains(err.Error(), "usage") {
		t.Fatalf("unexpected option accepted: %v", err)
	}
	env := map[string]string{"ONES_DATABASE_URL": "postgres://localhost/test", "ONES_FILES_UPLOAD_TTL": "63h", "ONES_FILES_VERIFY_MIN_BYTES_PER_SECOND": "2048"}
	for _, command := range []string{"serve", "run-file-jobs", "file-lifecycle"} {
		role, ok := platformconfig.RoleForCommand(command)
		cfg, err := platformconfig.Load(role, func(k string) string { return env[k] })
		limits := fileLimits(cfg)
		if !ok || err != nil || limits.UploadTTL != 63*time.Hour || limits.VerifyMinBytesPerSecond != 2048 {
			t.Fatalf("%s: %+v, %v", command, limits, err)
		}
	}
}
