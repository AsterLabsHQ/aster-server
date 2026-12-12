package config

import (
	"strings"
	"testing"
)

func TestFileLimitsByRole(t *testing.T) {
	env := map[string]string{"ONES_DATABASE_URL": "postgres://ones:fixture@127.0.0.1:5432/ones_test"}
	for _, role := range []Role{RoleServe, RoleFileJobs} {
		cfg, err := Load(role, envFromMap(env))
		if err != nil || cfg.FileMaxBytes != 20<<30 || cfg.FileProjectBytes != 100<<30 || cfg.FileDerivedBytes != 50<<30 {
			t.Fatalf("unexpected defaults for %s: %v", role, err)
		}
	}
	env["ONES_FILES_MAX_BYTES"] = "21474836481"
	env["ONES_FILES_PROJECT_BYTES"] = "5497558138880"
	env["ONES_FILES_DERIVED_BYTES"] = "1"
	cfg, err := Load(RoleServe, envFromMap(env))
	if err != nil || cfg.FileMaxBytes != 21474836481 || cfg.FileProjectBytes != 5<<40 || cfg.FileDerivedBytes != 1 {
		t.Fatalf("invalid override: %v", err)
	}
	for _, bad := range []string{"0", "-1", "1GiB", "9223372036854775808"} {
		env["ONES_FILES_PROJECT_BYTES"] = bad
		if _, err = Load(RoleServe, envFromMap(env)); err == nil || !strings.Contains(err.Error(), "ONES_FILES_PROJECT_BYTES") {
			t.Errorf("accepted bad limit %s: %v", bad, err)
		}
	}
	if _, err = Load(RoleWorkflowJobs, envFromMap(env)); err != nil {
		t.Fatal(err)
	}
}
