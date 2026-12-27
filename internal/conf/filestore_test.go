package conf

import (
	"fmt"
	"strings"
	"testing"
)

func TestFileStoreConfigurationByRole(t *testing.T) {
	env := map[string]string{
		"ONES_DATABASE_URL":     "postgres://ones:fixture@127.0.0.1:5432/ones_test",
		"ONES_FILESTORE_DRIVER": "unsupported",
	}
	for _, role := range []Role{RoleServe, RoleWorkflowJobs} {
		if _, err := Load(role, envFromMap(env)); err == nil || !strings.Contains(err.Error(), "must be s3 or unset") {
			t.Fatalf("%s did not reject an unsupported backend: %v", role, err)
		}
	}
	if cfg, err := Load(RoleAutomation, envFromMap(env)); err != nil || cfg.FileStore.Driver != "" {
		t.Fatalf("an unrelated role used filestore settings: %v", err)
	}

	env["ONES_FILESTORE_DRIVER"] = "s3"
	env["ONES_FILESTORE_S3_REGION"] = "us-east-1"
	env["ONES_FILESTORE_S3_BUCKET"] = "aster-private"
	env["ONES_FILESTORE_S3_ENDPOINT"] = "http://minio:9000"
	if _, err := Load(RoleServe, envFromMap(env)); err == nil || !strings.Contains(err.Error(), "public signed URLs") {
		t.Fatalf("expected missing TLS public endpoint error: %v", err)
	}
	env["ONES_FILESTORE_S3_PUBLIC_ENDPOINT"] = "https://files.example.test"
	env["ONES_FILESTORE_S3_PATH_STYLE"] = "true"
	env["ONES_FILESTORE_S3_ACCESS_KEY_ID"] = "test-id"
	env["ONES_FILESTORE_S3_SECRET_ACCESS_KEY"] = "this-must-not-be-logged"
	for _, role := range []Role{RoleServe, RoleWorkflowJobs, RoleFileJobs} {
		cfg, err := Load(role, envFromMap(env))
		if err != nil || cfg.FileStore.Driver != "s3" || !cfg.FileStore.S3PathStyle {
			t.Fatalf("%s did not load distinct S3 endpoints and path style: %v", role, err)
		}
		if strings.Contains(fmt.Sprint(cfg.LogAttrs()), env["ONES_FILESTORE_S3_SECRET_ACCESS_KEY"]) {
			t.Fatal("S3 secret leaked to startup logs")
		}
	}
}
