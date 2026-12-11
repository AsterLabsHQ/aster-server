package config

import (
	"fmt"
	"strings"
	"testing"
)

func TestFileStoreConfigurationByRole(t *testing.T) {
	env := map[string]string{
		"ONES_DATABASE_URL":                "postgres://ones:fixture@127.0.0.1:5432/ones_test",
		"ONES_FILESTORE_DRIVER":            "local",
		"ONES_FILESTORE_LOCAL_DIRECTORY":   t.TempDir(),
		"ONES_FILESTORE_LOCAL_BASE_URL":    "http://127.0.0.1:8080/internal/filestore/",
		"ONES_FILESTORE_LOCAL_SIGNING_KEY": validTestWebhookKey(),
	}
	for _, role := range []Role{RoleServe, RoleMigrate, RoleWorkflowJobs} {
		cfg, err := Load(role, envFromMap(env))
		if err != nil || cfg.FileStore.Driver != "local" || cfg.FileStore.LocalSigningKey.IsEmpty() {
			t.Fatalf("%s did not load the attachment backend: %v", role, err)
		}
		if strings.Contains(fmt.Sprint(cfg.LogAttrs()), env["ONES_FILESTORE_LOCAL_SIGNING_KEY"]) {
			t.Fatal("filestore signing key leaked to startup logs")
		}
	}

	env["ONES_FILESTORE_LOCAL_BASE_URL"] = "http://files.example.test/internal/filestore/"
	if _, err := Load(RoleServe, envFromMap(env)); err == nil || !strings.Contains(err.Error(), "HTTPS") {
		t.Fatalf("expected insecure external URL to be rejected: %v", err)
	}
	cfg, err := Load(RoleAutomation, envFromMap(env))
	if err != nil || cfg.FileStore.Driver != "" {
		t.Fatalf("an unrelated role used filestore settings: %v", err)
	}

	env["ONES_FILESTORE_DRIVER"] = "s3"
	env["ONES_FILESTORE_S3_REGION"] = "us-east-1"
	env["ONES_FILESTORE_S3_BUCKET"] = "aster-private"
	env["ONES_FILESTORE_S3_ENDPOINT"] = "http://minio:9000"
	if _, err := Load(RoleMigrate, envFromMap(env)); err == nil || !strings.Contains(err.Error(), "public signed URLs") {
		t.Fatalf("expected missing TLS public endpoint error: %v", err)
	}
	env["ONES_FILESTORE_S3_PUBLIC_ENDPOINT"] = "https://files.example.test"
	env["ONES_FILESTORE_S3_PATH_STYLE"] = "true"
	cfg, err = Load(RoleWorkflowJobs, envFromMap(env))
	if err != nil || cfg.FileStore.Driver != "s3" || !cfg.FileStore.S3PathStyle {
		t.Fatalf("worker did not load distinct S3 endpoints and path style: %v", err)
	}
}
