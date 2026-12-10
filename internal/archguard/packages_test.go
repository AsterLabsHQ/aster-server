package archguard

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestArchitecture(t *testing.T) {
	if err := CheckArchitecture(t.Context(), filepath.Join("..", "..")); err != nil {
		t.Fatal(err)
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
				"internal/query/workitems/query.go": "package workitems\nimport _ \"" + fixtureModule + "/internal/store\"\n",
				"internal/store/store.go":           "package store\n",
			},
			reject: "internal/query/workitems (imports) -> internal/store: direct legacy Store import is forbidden",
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
			name: "planningkit contract direct Store import",
			files: map[string]string{
				"internal/planningkit/writer.go": "package planningkit\nimport _ \"" + fixtureModule + "/internal/store\"\n",
				"internal/store/store.go":        "package store\n",
			},
			reject: "internal/planningkit (imports) -> internal/store: direct legacy Store import is forbidden",
		},
		{
			name: "planningkit contract inverted layer import",
			files: map[string]string{
				"internal/planningkit/writer.go":      "package planningkit\nimport _ \"" + fixtureModule + "/internal/domain/planning\"\n",
				"internal/domain/planning/service.go": "package planning\n",
			},
			reject: "internal/planningkit (imports) -> internal/domain/planning: L2 may not depend on L3",
		},
		{
			name: "views query direct Store import",
			files: map[string]string{
				"internal/query/views/service.go": "package views\nimport _ \"" + fixtureModule + "/internal/store\"\n",
				"internal/store/store.go":         "package store\n",
			},
			reject: "internal/query/views (imports) -> internal/store: direct legacy Store import is forbidden",
		},
		{
			name: "views query external test Store import",
			files: map[string]string{
				"internal/query/views/service.go":      "package views\n",
				"internal/query/views/service_test.go": "package views_test\nimport _ \"" + fixtureModule + "/internal/store\"\n",
				"internal/store/store.go":              "package store\n",
			},
			reject: "internal/query/views (external test imports) -> internal/store: direct legacy Store import is forbidden",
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
			name: "viewskit contract direct Store import",
			files: map[string]string{
				"internal/viewskit/writer.go": "package viewskit\nimport _ \"" + fixtureModule + "/internal/store\"\n",
				"internal/store/store.go":     "package store\n",
			},
			reject: "internal/viewskit (imports) -> internal/store: direct legacy Store import is forbidden",
		},
		{
			name: "viewskit contract inverted layer import",
			files: map[string]string{
				"internal/viewskit/writer.go":      "package viewskit\nimport _ \"" + fixtureModule + "/internal/domain/views\"\n",
				"internal/domain/views/service.go": "package views\n",
			},
			reject: "internal/viewskit (imports) -> internal/domain/views: L2 may not depend on L3",
		},
		{
			name: "search query direct Store import",
			files: map[string]string{
				"internal/query/search/service.go": "package search\nimport _ \"" + fixtureModule + "/internal/store\"\n",
				"internal/store/store.go":          "package store\n",
			},
			reject: "internal/query/search (imports) -> internal/store: direct legacy Store import is forbidden",
		},
		{
			name: "search query external test Store import",
			files: map[string]string{
				"internal/query/search/service.go":      "package search\n",
				"internal/query/search/service_test.go": "package search_test\nimport _ \"" + fixtureModule + "/internal/store\"\n",
				"internal/store/store.go":               "package store\n",
			},
			reject: "internal/query/search (external test imports) -> internal/store: direct legacy Store import is forbidden",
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
				"internal/query/schedule/service.go": "package schedule\nimport _ \"" + fixtureModule + "/internal/store\"\n",
				"internal/store/store.go":            "package store\n",
			},
			reject: "internal/query/schedule (imports) -> internal/store: direct legacy Store import is forbidden",
		},
		{
			name: "schedule query external test Store import",
			files: map[string]string{
				"internal/query/schedule/service.go":      "package schedule\n",
				"internal/query/schedule/service_test.go": "package schedule_test\nimport _ \"" + fixtureModule + "/internal/store\"\n",
				"internal/store/store.go":                 "package store\n",
			},
			reject: "internal/query/schedule (external test imports) -> internal/store: direct legacy Store import is forbidden",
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
				"internal/query/views/service.go":    "package views\nimport _ \"" + fixtureModule + "/internal/query/schedule\"\n",
				"internal/query/schedule/service.go": "package schedule\n",
			},
			reject: "internal/query/views (imports) -> internal/query/schedule: same-layer L4 dependency is not registered",
		},
		{
			name: "workitem query production code imports legacy store",
			files: map[string]string{
				"internal/query/workitem/service.go": "package workitem\nimport _ \"" + fixtureModule + "/internal/store\"\n",
				"internal/store/store.go":            "package store\n",
			},
			reject: "internal/query/workitem (imports) -> internal/store: direct legacy Store import is forbidden",
		},
		{
			name: "workitem query external test imports legacy store",
			files: map[string]string{
				"internal/query/workitem/service.go":      "package workitem\n",
				"internal/query/workitem/service_test.go": "package workitem_test\nimport _ \"" + fixtureModule + "/internal/store\"\n",
				"internal/store/store.go":                 "package store\n",
			},
			reject: "internal/query/workitem (external test imports) -> internal/store: direct legacy Store import is forbidden",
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
				"internal/query/views/service.go":    "package views\nimport _ \"" + fixtureModule + "/internal/query/workitem\"\n",
				"internal/query/workitem/service.go": "package workitem\n",
			},
			reject: "internal/query/views (imports) -> internal/query/workitem: same-layer L4 dependency is not registered",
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
			root := t.TempDir()
			writePackageFixture(t, root, "go.mod", "module "+fixtureModule+"\n\ngo 1.25.0\n")
			for path, source := range fixture.files {
				writePackageFixture(t, root, path, source)
			}
			if _, _, err := listPackages(t.Context(), root); err != nil {
				t.Fatalf("fixture must load before applying architecture rules: %v", err)
			}
			if err := CheckArchitecture(t.Context(), root); err == nil || !strings.Contains(err.Error(), fixture.reject) {
				t.Fatalf("wanted guard error %q, got %v", fixture.reject, err)
			}
		})
	}
}

func TestPackageGuardKeepsRegisteredCompositionImports(t *testing.T) {
	const fixtureModule = "example.com/archguard-fixture"
	root := t.TempDir()
	files := map[string]string{
		"go.mod":                           "module " + fixtureModule + "\n\ngo 1.25.0\n",
		"cmd/ones/main.go":                 "package main\nimport _ \"" + fixtureModule + "/internal/api\"\nfunc main() {}\n",
		"cmd/permission-docs/main.go":      "package main\nimport _ \"" + fixtureModule + "/internal/api\"\nfunc main() {}\n",
		"internal/api/routes.go":           "package api\nimport _ \"" + fixtureModule + "/internal/domain/planning\"\n",
		"internal/bench/bench.go":          "package bench\nimport _ \"" + fixtureModule + "/internal/api\"\n",
		"internal/platform/db/db.go":       "package db\n",
		"internal/domain/planning/plan.go": "package planning\nimport _ \"" + fixtureModule + "/internal/platform/db\"\n",
		"internal/query/project/query.go":  "package project\nimport _ \"" + fixtureModule + "/internal/domain/planning\"\n",
	}
	for path, source := range files {
		writePackageFixture(t, root, path, source)
	}
	module, packages, err := listPackages(t.Context(), root)
	if err != nil {
		t.Fatal(err)
	}
	managed, err := checkPackageDependencies(module, packages)
	if err != nil {
		t.Fatal(err)
	}
	expected := map[string]struct {
		mode  SQLMode
		owner string
	}{
		"internal/domain/planning": {SQLOwned, "planning"},
		"internal/query/project":   {SQLReadOnly, ""},
		"internal/api":             {SQLUnmanaged, ""},
	}
	for _, pkg := range managed {
		name := strings.TrimPrefix(pkg.ImportPath, module+"/")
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
			root := t.TempDir()
			writePackageFixture(t, root, "go.mod", "module example.com/archguard-fixture\n\ngo 1.25.0\n")
			writePackageFixture(t, root, "internal/authz/authz.go", "package authz\n")
			writePackageFixture(t, root, location+"/go.mod", "module example.com/nested\n\ngo 1.25.0\n")
			writePackageFixture(t, root, location+"/nested.go", "package nested\n")
			want := location + "/go.mod: nested Go modules are forbidden"
			if err := CheckArchitecture(t.Context(), root); err == nil || !strings.Contains(err.Error(), want) {
				t.Fatalf("wanted guard error %q, got %v", want, err)
			}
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
