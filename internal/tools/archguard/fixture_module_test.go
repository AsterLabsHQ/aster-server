package archguard

import (
	"go/ast"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/tools/go/packages"
)

func fixtureModuleRoot(t *testing.T, module string) string {
	t.Helper()
	root := packageFixtureRoot(t)
	for _, name := range []string{"go.mod", "go.sum"} {
		data, err := os.ReadFile(filepath.Join("../../..", name))
		if err != nil {
			t.Fatal(err)
		}
		source := string(data)
		if name == "go.mod" {
			source = strings.Replace(source, "module ones.local/backend", "module "+module, 1)
		}
		writePackageFixture(t, root, name, source)
	}
	return root
}

type typedFixtureFile struct {
	pkg  *packages.Package
	file *ast.File
	path string // module-relative physical path, independent of //line directives
}

// Type-check each module in one load. A compiler error cannot satisfy a
// negative assertion, and a package's test variant cannot count a file twice.
func loadFixtureFiles(t *testing.T, root string, tests bool) []typedFixtureFile {
	t.Helper()
	loaded, err := packages.Load(&packages.Config{
		Context: t.Context(), Dir: root, Mode: packages.LoadSyntax, Tests: tests,
		Env: append(os.Environ(), "GOWORK=off", "GOFLAGS=", "GOPACKAGESDRIVER=off"),
	}, "./...")
	if err != nil {
		t.Fatal(err)
	}
	var files []typedFixtureFile
	seen := map[string]bool{}
	for _, pkg := range loaded {
		if len(pkg.Errors) != 0 {
			t.Fatal(pkg.Errors)
		}
		if strings.HasSuffix(pkg.PkgPath, ".test") {
			continue
		}
		for _, file := range pkg.Syntax {
			name := pkg.Fset.PositionFor(file.Pos(), false).Filename
			rel, err := filepath.Rel(root, name)
			if err != nil || !filepath.IsLocal(rel) {
				t.Fatalf("invalid fixture path %q relative to %q: %v", name, root, err)
			}
			if !seen[rel] {
				seen[rel] = true
				files = append(files, typedFixtureFile{pkg, file, filepath.ToSlash(rel)})
			}
		}
	}
	return files
}
