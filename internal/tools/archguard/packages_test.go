package archguard

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestArchitecture(t *testing.T) {
	root, err := filepath.Abs("../../..")
	if err != nil {
		t.Fatal(err)
	}
	if err := checkMigration(t.Context(), root); err != nil {
		t.Fatal(err)
	}
}

func TestPackagePoliciesByPath(t *testing.T) {
	for path, want := range map[string]packagePolicy{
		"api":                                {layer: 2, sql: SQLForbidden},
		"internal/platform/new":              {layer: 1, sql: SQLOwned, owner: "platform"},
		"internal/kernel/new":                {layer: 2, sql: SQLForbidden},
		"internal/kernel/events":             {layer: 2, sql: SQLOwned, owner: "eventkit"},
		"internal/kernel/events/nested":      {layer: 2, sql: SQLForbidden},
		"internal/kernel/authzread":          {layer: 2, sql: SQLReadOnly},
		"internal/kernel/authzread/nested":   {layer: 2, sql: SQLForbidden},
		"internal/contracts/new":             {layer: 2, sql: SQLForbidden},
		"internal/domain/new/nested":         {layer: 3, sql: SQLOwned, owner: "new"},
		"internal/app/command/new":           {layer: 4, sql: SQLForbidden},
		"internal/app/query/new":             {layer: 4, sql: SQLReadOnly},
		"internal/api/new":                   {layer: 5, sql: SQLForbidden},
		"internal/wiring":                    {layer: 5, sql: SQLForbidden},
		"cmd/ones":                           {layer: 5, sql: SQLForbidden},
		"internal/tools/bench":               {role: buildToolPackage, sql: SQLUnmanaged},
		"internal/tools/testworld/pgfixture": {role: testSupportPackage, sql: SQLUnmanaged},
	} {
		if got, ok := classifyPackage(path); !ok || got != want {
			t.Errorf("%s: got %+v (classified=%v), want %+v", path, got, ok, want)
		}
	}
	for _, path := range []string{"internal/tools", "internal/tools/new", "internal/tools/bench/new", "internal/tools/testworld/new"} {
		if _, ok := classifyPackage(path); ok {
			t.Errorf("unregistered tool accepted: %s", path)
		}
	}
}

func TestPackageGuardRejectsInvalidImports(t *testing.T) {
	const fixtureModule = "example.com/archguard-fixture"
	for _, fixture := range []struct {
		name   string
		files  map[string]string
		reject string
	}{
		{
			name: "inverted layer",
			files: map[string]string{
				"internal/platform/db/db.go":       "package db\nimport _ \"" + fixtureModule + "/internal/domain/workitem\"\n",
				"internal/domain/workitem/item.go": "package workitem\n",
			},
			reject: "internal/platform/db (imports) -> internal/domain/workitem: L1 may not depend on L3",
		},
		{
			name: "unregistered peer",
			files: map[string]string{
				"internal/domain/planning/planning.go": "package planning\nimport _ \"" + fixtureModule + "/internal/domain/workitem\"\n",
				"internal/domain/workitem/item.go":     "package workitem\n",
			},
			reject: "internal/domain/planning (imports) -> internal/domain/workitem: same-layer L3 dependency is not registered",
		},
		{
			name: "external test inversion",
			files: map[string]string{
				"internal/platform/db/db.go":       "package db\n",
				"internal/platform/db/db_test.go":  "package db_test\nimport _ \"" + fixtureModule + "/internal/domain/workitem\"\n",
				"internal/domain/workitem/item.go": "package workitem\n",
			},
			reject: "internal/platform/db (external test imports) -> internal/domain/workitem: L1 may not depend on L3",
		},
		{
			name: "direct Store import",
			files: map[string]string{
				"internal/app/query/workitems/query.go": "package workitems\nimport _ \"" + fixtureModule + "/internal/store\"\n",
				"internal/store/store.go":               "package store\n",
			},
			reject: "internal/app/query/workitems (imports) -> internal/store: direct legacy Store import is forbidden",
		},
		{
			name: "composition root cannot import retired Store",
			files: map[string]string{
				"cmd/ones/main.go":        "package main\nimport _ \"" + fixtureModule + "/internal/store\"\n",
				"internal/store/store.go": "package store\n",
			},
			reject: "cmd/ones (imports) -> internal/store: direct legacy Store import is forbidden",
		},
		{
			name: "unreferenced Store must remain absent",
			files: map[string]string{
				"internal/store/store.go": "package store\n",
			},
			reject: "internal/store: retired Store package must remain absent",
		},
		{
			name: "planning HTTP adapter direct Store import",
			files: map[string]string{
				"internal/api/planning/handler.go": "package planning\nimport _ \"" + fixtureModule + "/internal/store\"\n",
				"internal/store/store.go":          "package store\n",
			},
			reject: "internal/api/planning (imports) -> internal/store: direct legacy Store import is forbidden",
		},
		{
			name: "planning domain external test Store import",
			files: map[string]string{
				"internal/domain/planning/plan.go":      "package planning\n",
				"internal/domain/planning/plan_test.go": "package planning_test\nimport _ \"" + fixtureModule + "/internal/store\"\n",
				"internal/store/store.go":               "package store\n",
			},
			reject: "internal/domain/planning (external test imports) -> internal/store: direct legacy Store import is forbidden",
		},
		{
			name: "planningcontract contract direct Store import",
			files: map[string]string{
				"internal/contracts/planningcontract/writer.go": "package planningcontract\nimport _ \"" + fixtureModule + "/internal/store\"\n",
				"internal/store/store.go":                       "package store\n",
			},
			reject: "internal/contracts/planningcontract (imports) -> internal/store: direct legacy Store import is forbidden",
		},
		{
			name: "planningcontract contract inverted layer import",
			files: map[string]string{
				"internal/contracts/planningcontract/writer.go": "package planningcontract\nimport _ \"" + fixtureModule + "/internal/domain/planning\"\n",
				"internal/domain/planning/service.go":           "package planning\n",
			},
			reject: "internal/contracts/planningcontract (imports) -> internal/domain/planning: L2 may not depend on L3",
		},
		{
			name: "views query direct Store import",
			files: map[string]string{
				"internal/app/query/views/service.go": "package views\nimport _ \"" + fixtureModule + "/internal/store\"\n",
				"internal/store/store.go":             "package store\n",
			},
			reject: "internal/app/query/views (imports) -> internal/store: direct legacy Store import is forbidden",
		},
		{
			name: "views query external test Store import",
			files: map[string]string{
				"internal/app/query/views/service.go":      "package views\n",
				"internal/app/query/views/service_test.go": "package views_test\nimport _ \"" + fixtureModule + "/internal/store\"\n",
				"internal/store/store.go":                  "package store\n",
			},
			reject: "internal/app/query/views (external test imports) -> internal/store: direct legacy Store import is forbidden",
		},
		{
			name: "views HTTP adapter direct Store import",
			files: map[string]string{
				"internal/api/views/views.go": "package views\nimport _ \"" + fixtureModule + "/internal/store\"\n",
				"internal/store/store.go":     "package store\n",
			},
			reject: "internal/api/views (imports) -> internal/store: direct legacy Store import is forbidden",
		},
		{
			name: "views domain direct Store import",
			files: map[string]string{
				"internal/domain/views/service.go": "package views\nimport _ \"" + fixtureModule + "/internal/store\"\n",
				"internal/store/store.go":          "package store\n",
			},
			reject: "internal/domain/views (imports) -> internal/store: direct legacy Store import is forbidden",
		},
		{
			name: "views domain external test Store import",
			files: map[string]string{
				"internal/domain/views/service.go":      "package views\n",
				"internal/domain/views/service_test.go": "package views_test\nimport _ \"" + fixtureModule + "/internal/store\"\n",
				"internal/store/store.go":               "package store\n",
			},
			reject: "internal/domain/views (external test imports) -> internal/store: direct legacy Store import is forbidden",
		},
		{
			name: "viewscontract contract direct Store import",
			files: map[string]string{
				"internal/contracts/viewscontract/writer.go": "package viewscontract\nimport _ \"" + fixtureModule + "/internal/store\"\n",
				"internal/store/store.go":                    "package store\n",
			},
			reject: "internal/contracts/viewscontract (imports) -> internal/store: direct legacy Store import is forbidden",
		},
		{
			name: "viewscontract contract inverted layer import",
			files: map[string]string{
				"internal/contracts/viewscontract/writer.go": "package viewscontract\nimport _ \"" + fixtureModule + "/internal/domain/views\"\n",
				"internal/domain/views/service.go":           "package views\n",
			},
			reject: "internal/contracts/viewscontract (imports) -> internal/domain/views: L2 may not depend on L3",
		},
		{
			name: "search query direct Store import",
			files: map[string]string{
				"internal/app/query/search/service.go": "package search\nimport _ \"" + fixtureModule + "/internal/store\"\n",
				"internal/store/store.go":              "package store\n",
			},
			reject: "internal/app/query/search (imports) -> internal/store: direct legacy Store import is forbidden",
		},
		{
			name: "search query external test Store import",
			files: map[string]string{
				"internal/app/query/search/service.go":      "package search\n",
				"internal/app/query/search/service_test.go": "package search_test\nimport _ \"" + fixtureModule + "/internal/store\"\n",
				"internal/store/store.go":                   "package store\n",
			},
			reject: "internal/app/query/search (external test imports) -> internal/store: direct legacy Store import is forbidden",
		},
		{
			name: "search HTTP adapter direct Store import",
			files: map[string]string{
				"internal/api/search/search.go": "package search\nimport _ \"" + fixtureModule + "/internal/store\"\n",
				"internal/store/store.go":       "package store\n",
			},
			reject: "internal/api/search (imports) -> internal/store: direct legacy Store import is forbidden",
		},
		{
			name: "schedule query direct Store import",
			files: map[string]string{
				"internal/app/query/schedule/service.go": "package schedule\nimport _ \"" + fixtureModule + "/internal/store\"\n",
				"internal/store/store.go":                "package store\n",
			},
			reject: "internal/app/query/schedule (imports) -> internal/store: direct legacy Store import is forbidden",
		},
		{
			name: "schedule query external test Store import",
			files: map[string]string{
				"internal/app/query/schedule/service.go":      "package schedule\n",
				"internal/app/query/schedule/service_test.go": "package schedule_test\nimport _ \"" + fixtureModule + "/internal/store\"\n",
				"internal/store/store.go":                     "package store\n",
			},
			reject: "internal/app/query/schedule (external test imports) -> internal/store: direct legacy Store import is forbidden",
		},
		{
			name: "schedule HTTP adapter direct Store import",
			files: map[string]string{
				"internal/api/schedule/schedule.go": "package schedule\nimport _ \"" + fixtureModule + "/internal/store\"\n",
				"internal/store/store.go":           "package store\n",
			},
			reject: "internal/api/schedule (imports) -> internal/store: direct legacy Store import is forbidden",
		},
		{
			name: "views query reverse edge to schedule query",
			files: map[string]string{
				"internal/app/query/views/service.go":    "package views\nimport _ \"" + fixtureModule + "/internal/app/query/schedule\"\n",
				"internal/app/query/schedule/service.go": "package schedule\n",
			},
			reject: "internal/app/query/views (imports) -> internal/app/query/schedule: same-layer L4 dependency is not registered",
		},
		{
			name: "workitem query production code imports legacy store",
			files: map[string]string{
				"internal/app/query/workitem/service.go": "package workitem\nimport _ \"" + fixtureModule + "/internal/store\"\n",
				"internal/store/store.go":                "package store\n",
			},
			reject: "internal/app/query/workitem (imports) -> internal/store: direct legacy Store import is forbidden",
		},
		{
			name: "workitem query external test imports legacy store",
			files: map[string]string{
				"internal/app/query/workitem/service.go":      "package workitem\n",
				"internal/app/query/workitem/service_test.go": "package workitem_test\nimport _ \"" + fixtureModule + "/internal/store\"\n",
				"internal/store/store.go":                     "package store\n",
			},
			reject: "internal/app/query/workitem (external test imports) -> internal/store: direct legacy Store import is forbidden",
		},
		{
			name: "workitemquery HTTP adapter imports legacy store",
			files: map[string]string{
				"internal/api/workitemquery/handler.go": "package workitemquery\nimport _ \"" + fixtureModule + "/internal/store\"\n",
				"internal/store/store.go":               "package store\n",
			},
			reject: "internal/api/workitemquery (imports) -> internal/store: direct legacy Store import is forbidden",
		},
		{
			name: "reverse L4 import from views to workitem",
			files: map[string]string{
				"internal/app/query/views/service.go":    "package views\nimport _ \"" + fixtureModule + "/internal/app/query/workitem\"\n",
				"internal/app/query/workitem/service.go": "package workitem\n",
			},
			reject: "internal/app/query/views (imports) -> internal/app/query/workitem: same-layer L4 dependency is not registered",
		},
		{
			name: "transitive Store import via unclassified wrapper",
			files: map[string]string{
				"internal/domain/workitem/item.go": "package workitem\nimport _ \"" + fixtureModule + "/internal/bridge\"\n",
				"internal/bridge/bridge.go":        "package bridge\nimport _ \"" + fixtureModule + "/internal/store\"\n",
				"internal/store/store.go":          "package store\n",
			},
			reject: "transitive legacy Store dependency: internal/domain/workitem -> internal/bridge -> internal/store",
		},
	} {
		t.Run(fixture.name, func(t *testing.T) {
			root := packageFixtureRoot(t)
			writePackageFixture(t, root, "go.mod", "module "+fixtureModule+"\n\ngo 1.25.0\n")
			for path, source := range fixture.files {
				writePackageFixture(t, root, path, source)
			}
			if _, err := fixtureDependencies(t, root); err == nil || !strings.Contains(err.Error(), fixture.reject) {
				t.Fatalf("wanted guard error %q, got %v", fixture.reject, err)
			}
		})
	}
}

func fixtureDependencies(t *testing.T, root string) ([]ManagedPackage, error) {
	t.Helper()
	module, packages, err := listPackages(t.Context(), root)
	if err != nil {
		t.Fatalf("fixture must load before applying architecture rules: %v", err)
	}
	return checkPackageDependencies(module, packages)
}

func TestPackageGuardKeepsRegisteredCompositionImports(t *testing.T) {
	const fixtureModule = "example.com/archguard-fixture"
	root := packageFixtureRoot(t)
	files := map[string]string{
		"go.mod":                              "module " + fixtureModule + "\n\ngo 1.25.0\n",
		"cmd/ones/main.go":                    "package main\nimport _ \"" + fixtureModule + "/internal/api\"\nfunc main() {}\n",
		"cmd/permission-docs/main.go":         "package main\nimport _ \"" + fixtureModule + "/internal/api\"\nfunc main() {}\n",
		"internal/api/routes.go":              "package api\nimport _ \"" + fixtureModule + "/internal/domain/planning\"\n",
		"internal/tools/bench/bench.go":       "package bench\nimport _ \"" + fixtureModule + "/internal/api\"\n",
		"internal/platform/db/db.go":          "package db\n",
		"internal/domain/planning/plan.go":    "package planning\nimport _ \"" + fixtureModule + "/internal/platform/db\"\n",
		"internal/app/query/project/query.go": "package project\nimport _ \"" + fixtureModule + "/internal/domain/planning\"\n",
	}
	for path, source := range files {
		writePackageFixture(t, root, path, source)
	}
	managed, err := fixtureDependencies(t, root)
	if err != nil {
		t.Fatal(err)
	}
	expected := map[string]struct {
		mode  SQLMode
		owner string
	}{
		"internal/domain/planning":   {SQLOwned, "planning"},
		"internal/app/query/project": {SQLReadOnly, ""},
		"internal/api":               {SQLForbidden, ""},
	}
	for _, pkg := range managed {
		name := strings.TrimPrefix(pkg.ImportPath, fixtureModule+"/")
		want, ok := expected[name]
		if !ok {
			continue
		}
		if pkg.SQLMode != want.mode || pkg.Owner != want.owner {
			t.Fatalf("SQL policy mismatch for %s: mode=%d owner=%q", name, pkg.SQLMode, pkg.Owner)
		}
		delete(expected, name)
	}
	if len(expected) != 0 {
		t.Fatalf("package inventory omitted %v", expected)
	}
}

func TestPackageGuardRejectsNestedGoModules(t *testing.T) {
	for _, location := range []string{"internal/domain/planning", "cmd/extra", "api/tools"} {
		t.Run(location, func(t *testing.T) {
			root := packageFixtureRoot(t)
			writePackageFixture(t, root, "go.mod", "module example.com/archguard-fixture\n\ngo 1.25.0\n")
			writePackageFixture(t, root, "internal/kernel/authz/authz.go", "package authz\n")
			writePackageFixture(t, root, location+"/go.mod", "module example.com/nested\n\ngo 1.25.0\n")
			writePackageFixture(t, root, location+"/nested.go", "package nested\n")
			want := location + "/go.mod: nested Go modules are forbidden"
			if _, _, err := listPackages(t.Context(), root); err == nil || !strings.Contains(err.Error(), want) {
				t.Fatalf("wanted guard error %q, got %v", want, err)
			}
		})
	}
}

func packageFixtureRoot(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	for _, dir := range []string{"internal", "cmd", "api"} {
		if err := os.Mkdir(filepath.Join(root, dir), 0755); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

func TestRequiredPackageRoots(t *testing.T) {
	for _, dir := range []string{"internal", "cmd", "api"} {
		t.Run(dir, func(t *testing.T) {
			root := packageFixtureRoot(t)
			path := filepath.Join(root, dir)
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
			err := rejectNestedGoModules(root)
			if !os.IsNotExist(err) || !strings.Contains(err.Error(), path) {
				t.Fatalf("expected missing %s, got %v", path, err)
			}
			t.Log(err)
		})
	}
}

func writePackageFixture(t *testing.T, root, path, source string) {
	t.Helper()
	filename := filepath.Join(root, filepath.FromSlash(path))
	if err := os.MkdirAll(filepath.Dir(filename), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filename, []byte(source), 0644); err != nil {
		t.Fatal(err)
	}
}
