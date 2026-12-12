package archguard

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
)

// The V0 read and run guards are private to api. Compile a test in that
// package without placing a file there or exporting anything at runtime.
func migrationCatalogs(root string) (map[string]any, error) {
	root, err := filepath.Abs(root)
	if err != nil {
		return nil, err
	}
	work, err := os.MkdirTemp("", "archguard-catalog-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(work)

	overlay, err := json.Marshal(map[string]map[string]string{
		"Replace": {
			filepath.Join(root, "internal/api/v0_catalog_test.go"): filepath.Join(root, "internal/tools/archguard/testdata/catalog_test.go.txt"),
		},
	})
	if err != nil {
		return nil, err
	}
	path := filepath.Join(work, "overlay.json")
	if err := os.WriteFile(path, overlay, 0600); err != nil {
		return nil, err
	}
	output := filepath.Join(work, "catalog.json")
	const tests = "^(TestMigrationCatalog|TestAuthorizationProcessCatalogMatchesCommands|TestAuthorizationWorkflowWorkerCatalogMatchesRunner|TestAgentRuntimeCredentialBoundaries|TestGeneratedPermissionDocumentMatchesCatalog|TestOpenAPIMatchesRegisteredRoutes)$"
	cmd := exec.Command("go", "test", "-mod=readonly", "-count=1", "-overlay", path, "-run", tests, "./internal/api", "./cmd/ones")
	cmd.Dir = root
	cmd.Env = append(os.Environ(), "GOWORK=off", "GOFLAGS=", "ONES_TEST_DATABASE_URL=", "ARCHGUARD_CATALOG="+output)
	if log, err := cmd.CombinedOutput(); err != nil {
		return nil, fmt.Errorf("check API and process catalogs: %w\n%s", err, log)
	}
	data, err := os.ReadFile(output)
	if err != nil {
		return nil, err
	}
	var catalogs map[string]json.RawMessage
	if err := json.Unmarshal(data, &catalogs); err != nil {
		return nil, err
	}
	files := make(map[string]any)
	for _, name := range []string{"routes", "permissions", "processes", "workers"} {
		if len(catalogs[name]) == 0 {
			return nil, fmt.Errorf("missing %s catalog", name)
		}
		files[name+".json"] = catalogs[name]
	}
	return files, nil
}
