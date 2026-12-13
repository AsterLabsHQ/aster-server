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

// Keep the executable entry point small. Tests belong to the packages under test.
func TestServerEntryPointLayout(t *testing.T) {
	dir := filepath.Join("..", "..", "cmd", "server")
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]bool{"main.go": true, "wire.go": true, "wire_gen.go": true}
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".go") {
			continue
		}
		if !want[name] {
			t.Errorf("unexpected file cmd/server/%s, keep command and worker logic in their packages", name)
		}
		delete(want, name)
	}
	for name := range want {
		t.Errorf("missing cmd/server/%s", name)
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
			name: "cmd/server to tools/bench",
			files: map[string]string{
				"cmd/server/a.go":  "package probe\nimport _ \"" + fixtureModule + "/tools/bench\"\n",
				"tools/bench/b.go": "package dependency\n",
			}, reject: "cmd/server (imports) -> tools/bench: main may not depend on bench",
		},
		{
			name: "cmd/internal/cli to internal/service/planning",
			files: map[string]string{
				"cmd/internal/cli/a.go":          "package probe\nimport _ \"" + fixtureModule + "/internal/service/planning\"\n",
				"internal/service/planning/b.go": "package dependency\n",
			}, reject: "cmd/internal/cli (imports) -> internal/service/planning: cli may not depend on service",
		},
		{
			name: "internal/server/worker to internal/data/jobs",
			files: map[string]string{
				"internal/server/worker/a.go": "package probe\nimport _ \"" + fixtureModule + "/internal/data/jobs\"\n",
				"internal/data/jobs/b.go":     "package dependency\n",
			}, reject: "internal/server/worker (imports) -> internal/data/jobs: server may not depend on data",
		},
		{
			name: "internal/biz/identity to internal/data/identity",
			files: map[string]string{
				"internal/biz/identity/a.go":  "package probe\nimport _ \"" + fixtureModule + "/internal/data/identity\"\n",
				"internal/data/identity/b.go": "package dependency\n",
			}, reject: "internal/biz/identity (imports) -> internal/data/identity: biz may not depend on data",
		},
		{
			name: "internal/biz/identity to internal/service/identity",
			files: map[string]string{
				"internal/biz/identity/a.go":     "package probe\nimport _ \"" + fixtureModule + "/internal/service/identity\"\n",
				"internal/service/identity/b.go": "package dependency\n",
			}, reject: "internal/biz/identity (imports) -> internal/service/identity: biz may not depend on service",
		},
		{
			name: "internal/biz/planning to internal/biz/workitem",
			files: map[string]string{
				"internal/biz/planning/a.go": "package probe\nimport _ \"" + fixtureModule + "/internal/biz/workitem\"\n",
				"internal/biz/workitem/b.go": "package dependency\n",
			}, reject: "internal/biz/planning (imports) -> internal/biz/workitem: unregistered biz dependency",
		},
		{
			name: "internal/server to internal/data/planning",
			files: map[string]string{
				"internal/server/a.go":        "package probe\nimport _ \"" + fixtureModule + "/internal/data/planning\"\n",
				"internal/data/planning/b.go": "package dependency\n",
			}, reject: "internal/server (imports) -> internal/data/planning: server may not depend on data",
		},
		{
			name: "internal/service/planning to internal/data/db",
			files: map[string]string{
				"internal/service/planning/a.go": "package probe\nimport _ \"" + fixtureModule + "/internal/data/db\"\n",
				"internal/data/db/b.go":          "package dependency\n",
			}, reject: "internal/service/planning (imports) -> internal/data/db: service may not depend on data",
		},
		{
			name: "internal/data/identity to internal/service/identity",
			files: map[string]string{
				"internal/data/identity/a.go":    "package probe\nimport _ \"" + fixtureModule + "/internal/service/identity\"\n",
				"internal/service/identity/b.go": "package dependency\n",
			}, reject: "internal/data/identity (imports) -> internal/service/identity: data may not depend on service",
		},
		{
			name: "internal/service/planning to internal/server",
			files: map[string]string{
				"internal/service/planning/a.go": "package probe\nimport _ \"" + fixtureModule + "/internal/server\"\n",
				"internal/server/b.go":           "package dependency\n",
			}, reject: "internal/service/planning (imports) -> internal/server: service may not depend on server",
		},
		{
			name: "internal/data/query/views to internal/data/workitem",
			files: map[string]string{
				"internal/data/query/views/a.go": "package probe\nimport _ \"" + fixtureModule + "/internal/data/workitem\"\n",
				"internal/data/workitem/b.go":    "package dependency\n",
			}, reject: "internal/data/query/views (imports) -> internal/data/workitem: unregistered data dependency",
		},
		{
			name: "internal/biz/planning to database/sql",
			files: map[string]string{
				"internal/biz/planning/a.go": "package probe\nimport _ \"database/sql\"\n",
			}, reject: "internal/biz/planning (imports) -> database/sql: external dependency is forbidden in biz",
		},
		{
			name: "internal/biz/planning to net/http",
			files: map[string]string{
				"internal/biz/planning/a.go": "package probe\nimport _ \"net/http\"\n",
			}, reject: "internal/biz/planning (imports) -> net/http: external dependency is forbidden in biz",
		},
		{
			name: "internal/service/planning to database/sql",
			files: map[string]string{
				"internal/service/planning/a.go": "package probe\nimport _ \"database/sql\"\n",
			}, reject: "internal/service/planning (imports) -> database/sql: external dependency is forbidden in service",
		},
		{
			name: "internal/server to database/sql",
			files: map[string]string{
				"internal/server/a.go": "package probe\nimport _ \"database/sql\"\n",
			}, reject: "internal/server (imports) -> database/sql: external dependency is forbidden in server",
		},
		{
			name: "database infrastructure depends on a repository",
			files: map[string]string{
				"internal/data/db/db.go":         "package db\nimport _ \"" + fixtureModule + "/internal/data/workitem\"\n",
				"internal/data/workitem/item.go": "package workitem\n",
			},
			reject: "internal/data/db (imports) -> internal/data/workitem: unregistered data dependency",
		},
		{
			name: "unregistered peer",
			files: map[string]string{
				"internal/data/planning/planning.go": "package planning\nimport _ \"" + fixtureModule + "/internal/data/workitem\"\n",
				"internal/data/workitem/item.go":     "package workitem\n",
			},
			reject: "internal/data/planning (imports) -> internal/data/workitem: unregistered data dependency",
		},
		{
			name: "external test inversion",
			files: map[string]string{
				"internal/data/db/db.go":         "package db\n",
				"internal/data/db/db_test.go":    "package db_test\nimport _ \"" + fixtureModule + "/internal/data/workitem\"\n",
				"internal/data/workitem/item.go": "package workitem\n",
			},
			reject: "internal/data/db (external test imports) -> internal/data/workitem: unregistered data dependency",
		},
		{
			name: "direct Store import",
			files: map[string]string{
				"internal/data/query/workitems/query.go": "package workitems\nimport _ \"" + fixtureModule + "/internal/store\"\n",
				"internal/store/store.go":                "package store\n",
			},
			reject: "internal/data/query/workitems (imports) -> internal/store: direct legacy Store import is forbidden",
		},
		{
			name: "composition root cannot import retired Store",
			files: map[string]string{
				"cmd/server/main.go":      "package main\nimport _ \"" + fixtureModule + "/internal/store\"\n",
				"internal/store/store.go": "package store\n",
			},
			reject: "cmd/server (imports) -> internal/store: direct legacy Store import is forbidden",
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
				"internal/service/planning/handler.go": "package planning\nimport _ \"" + fixtureModule + "/internal/store\"\n",
				"internal/store/store.go":              "package store\n",
			},
			reject: "internal/service/planning (imports) -> internal/store: direct legacy Store import is forbidden",
		},
		{
			name: "planning domain external test Store import",
			files: map[string]string{
				"internal/data/planning/plan.go":      "package planning\n",
				"internal/data/planning/plan_test.go": "package planning_test\nimport _ \"" + fixtureModule + "/internal/store\"\n",
				"internal/store/store.go":             "package store\n",
			},
			reject: "internal/data/planning (external test imports) -> internal/store: direct legacy Store import is forbidden",
		},
		{
			name: "planning model direct Store import",
			files: map[string]string{
				"internal/biz/planning/model/writer.go": "package planningkit\nimport _ \"" + fixtureModule + "/internal/store\"\n",
				"internal/store/store.go":               "package store\n",
			},
			reject: "internal/biz/planning/model (imports) -> internal/store: direct legacy Store import is forbidden",
		},
		{
			name: "planning model inverted layer import",
			files: map[string]string{
				"internal/biz/planning/model/writer.go": "package planningkit\nimport _ \"" + fixtureModule + "/internal/data/planning\"\n",
				"internal/data/planning/service.go":     "package planning\n",
			},
			reject: "internal/biz/planning/model (imports) -> internal/data/planning: biz may not depend on data",
		},
		{
			name: "views query direct Store import",
			files: map[string]string{
				"internal/data/query/views/service.go": "package views\nimport _ \"" + fixtureModule + "/internal/store\"\n",
				"internal/store/store.go":              "package store\n",
			},
			reject: "internal/data/query/views (imports) -> internal/store: direct legacy Store import is forbidden",
		},
		{
			name: "views query external test Store import",
			files: map[string]string{
				"internal/data/query/views/service.go":      "package views\n",
				"internal/data/query/views/service_test.go": "package views_test\nimport _ \"" + fixtureModule + "/internal/store\"\n",
				"internal/store/store.go":                   "package store\n",
			},
			reject: "internal/data/query/views (external test imports) -> internal/store: direct legacy Store import is forbidden",
		},
		{
			name: "views HTTP adapter direct Store import",
			files: map[string]string{
				"internal/service/views/views.go": "package views\nimport _ \"" + fixtureModule + "/internal/store\"\n",
				"internal/store/store.go":         "package store\n",
			},
			reject: "internal/service/views (imports) -> internal/store: direct legacy Store import is forbidden",
		},
		{
			name: "views domain direct Store import",
			files: map[string]string{
				"internal/data/views/service.go": "package views\nimport _ \"" + fixtureModule + "/internal/store\"\n",
				"internal/store/store.go":        "package store\n",
			},
			reject: "internal/data/views (imports) -> internal/store: direct legacy Store import is forbidden",
		},
		{
			name: "views domain external test Store import",
			files: map[string]string{
				"internal/data/views/service.go":      "package views\n",
				"internal/data/views/service_test.go": "package views_test\nimport _ \"" + fixtureModule + "/internal/store\"\n",
				"internal/store/store.go":             "package store\n",
			},
			reject: "internal/data/views (external test imports) -> internal/store: direct legacy Store import is forbidden",
		},
		{
			name: "views model direct Store import",
			files: map[string]string{
				"internal/biz/views/model/writer.go": "package viewskit\nimport _ \"" + fixtureModule + "/internal/store\"\n",
				"internal/store/store.go":            "package store\n",
			},
			reject: "internal/biz/views/model (imports) -> internal/store: direct legacy Store import is forbidden",
		},
		{
			name: "views model inverted layer import",
			files: map[string]string{
				"internal/biz/views/model/writer.go": "package viewskit\nimport _ \"" + fixtureModule + "/internal/data/views\"\n",
				"internal/data/views/service.go":     "package views\n",
			},
			reject: "internal/biz/views/model (imports) -> internal/data/views: biz may not depend on data",
		},
		{
			name: "search query direct Store import",
			files: map[string]string{
				"internal/data/query/search/service.go": "package search\nimport _ \"" + fixtureModule + "/internal/store\"\n",
				"internal/store/store.go":               "package store\n",
			},
			reject: "internal/data/query/search (imports) -> internal/store: direct legacy Store import is forbidden",
		},
		{
			name: "search query external test Store import",
			files: map[string]string{
				"internal/data/query/search/service.go":      "package search\n",
				"internal/data/query/search/service_test.go": "package search_test\nimport _ \"" + fixtureModule + "/internal/store\"\n",
				"internal/store/store.go":                    "package store\n",
			},
			reject: "internal/data/query/search (external test imports) -> internal/store: direct legacy Store import is forbidden",
		},
		{
			name: "search HTTP adapter direct Store import",
			files: map[string]string{
				"internal/service/search/search.go": "package search\nimport _ \"" + fixtureModule + "/internal/store\"\n",
				"internal/store/store.go":           "package store\n",
			},
			reject: "internal/service/search (imports) -> internal/store: direct legacy Store import is forbidden",
		},
		{
			name: "schedule query direct Store import",
			files: map[string]string{
				"internal/data/query/schedule/service.go": "package schedule\nimport _ \"" + fixtureModule + "/internal/store\"\n",
				"internal/store/store.go":                 "package store\n",
			},
			reject: "internal/data/query/schedule (imports) -> internal/store: direct legacy Store import is forbidden",
		},
		{
			name: "schedule query external test Store import",
			files: map[string]string{
				"internal/data/query/schedule/service.go":      "package schedule\n",
				"internal/data/query/schedule/service_test.go": "package schedule_test\nimport _ \"" + fixtureModule + "/internal/store\"\n",
				"internal/store/store.go":                      "package store\n",
			},
			reject: "internal/data/query/schedule (external test imports) -> internal/store: direct legacy Store import is forbidden",
		},
		{
			name: "schedule HTTP adapter direct Store import",
			files: map[string]string{
				"internal/service/schedule/schedule.go": "package schedule\nimport _ \"" + fixtureModule + "/internal/store\"\n",
				"internal/store/store.go":               "package store\n",
			},
			reject: "internal/service/schedule (imports) -> internal/store: direct legacy Store import is forbidden",
		},
		{
			name: "views query reverse edge to schedule query",
			files: map[string]string{
				"internal/data/query/views/service.go":    "package views\nimport _ \"" + fixtureModule + "/internal/data/query/schedule\"\n",
				"internal/data/query/schedule/service.go": "package schedule\n",
			},
			reject: "internal/data/query/views (imports) -> internal/data/query/schedule: unregistered data dependency",
		},
		{
			name: "workitem query production code imports legacy store",
			files: map[string]string{
				"internal/data/query/workitem/service.go": "package workitem\nimport _ \"" + fixtureModule + "/internal/store\"\n",
				"internal/store/store.go":                 "package store\n",
			},
			reject: "internal/data/query/workitem (imports) -> internal/store: direct legacy Store import is forbidden",
		},
		{
			name: "workitem query external test imports legacy store",
			files: map[string]string{
				"internal/data/query/workitem/service.go":      "package workitem\n",
				"internal/data/query/workitem/service_test.go": "package workitem_test\nimport _ \"" + fixtureModule + "/internal/store\"\n",
				"internal/store/store.go":                      "package store\n",
			},
			reject: "internal/data/query/workitem (external test imports) -> internal/store: direct legacy Store import is forbidden",
		},
		{
			name: "workitemquery HTTP adapter imports legacy store",
			files: map[string]string{
				"internal/service/workitemquery/handler.go": "package workitemquery\nimport _ \"" + fixtureModule + "/internal/store\"\n",
				"internal/store/store.go":                   "package store\n",
			},
			reject: "internal/service/workitemquery (imports) -> internal/store: direct legacy Store import is forbidden",
		},
		{
			name: "reverse query import from views to workitem",
			files: map[string]string{
				"internal/data/query/views/service.go":    "package views\nimport _ \"" + fixtureModule + "/internal/data/query/workitem\"\n",
				"internal/data/query/workitem/service.go": "package workitem\n",
			},
			reject: "internal/data/query/views (imports) -> internal/data/query/workitem: unregistered data dependency",
		},
		{
			name: "transitive Store import via unclassified wrapper",
			files: map[string]string{
				"internal/data/workitem/item.go": "package workitem\nimport _ \"" + fixtureModule + "/internal/bridge\"\n",
				"internal/bridge/bridge.go":      "package bridge\nimport _ \"" + fixtureModule + "/internal/store\"\n",
				"internal/store/store.go":        "package store\n",
			},
			reject: "transitive legacy Store dependency: internal/data/workitem -> internal/bridge -> internal/store",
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
		"go.mod":                               "module " + fixtureModule + "\n\ngo 1.25.0\n",
		"cmd/internal/cli/run.go":              "package cli\nimport _ \"" + fixtureModule + "/tools/bench\"\n",
		"cmd/server/main.go":                   "package main\nimport ( _ \"" + fixtureModule + "/cmd/internal/cli\"; _ \"" + fixtureModule + "/internal/server\"; _ \"" + fixtureModule + "/internal/data/planning\" )\nfunc main() {}\n",
		"cmd/permission-docs/main.go":          "package main\nimport _ \"" + fixtureModule + "/internal/server\"\nfunc main() {}\n",
		"internal/server/routes.go":            "package server\nimport _ \"" + fixtureModule + "/internal/service/planning\"\n",
		"internal/service/planning/adapter.go": "package planning\nimport _ \"" + fixtureModule + "/internal/biz/planning\"\n",
		"internal/biz/planning/repo.go":        "package planning\n",
		"tools/bench/bench.go":                 "package bench\nimport _ \"" + fixtureModule + "/internal/server\"\n",
		"internal/data/db/db.go":               "package db\n",
		"internal/data/planning/plan.go":       "package planning\nimport ( _ \"" + fixtureModule + "/internal/data/db\"; _ \"" + fixtureModule + "/internal/biz/planning\" )\n",
		"internal/data/query/project/query.go": "package project\nimport _ \"" + fixtureModule + "/internal/data/db\"\n",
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
		"internal/data/planning":      {SQLOwned, "planning"},
		"internal/data/query/project": {SQLReadOnly, ""},
		"internal/server":             {SQLForbidden, ""},
		"cmd/internal/cli":            {SQLForbidden, ""},
		"internal/biz/planning":       {SQLForbidden, ""},
		"internal/service/planning":   {SQLForbidden, ""},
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
	for _, location := range []string{"internal/data/planning", "cmd/extra", "api/tools", "pkg/extra", "test/extra", "tools/extra"} {
		t.Run(location, func(t *testing.T) {
			root := t.TempDir()
			writePackageFixture(t, root, "go.mod", "module example.com/archguard-fixture\n\ngo 1.25.0\n")
			writePackageFixture(t, root, "internal/biz/authz/authz.go", "package authz\n")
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
