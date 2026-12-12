package archguard

import (
	"context"
	"errors"
	"fmt"
	"go/ast"
	"go/token"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"golang.org/x/tools/go/packages"
)

// Test variants can add methods to a type declared in another file, and a
// build tag in any dependency can change a promoted method set. Recheck every
// tagged test package, but report each physical declaration only once. This
// pass never visits SQL calls or adds entries to the production budget.
func checkTestRewriters(ctx context.Context, root, module string, defaults, tagged []listedPackage) error {
	reported := make(map[token.Position]bool)
	return errors.Join(
		checkTestVariant(ctx, root, module, defaults, reported),
		checkTestVariant(ctx, root, module, tagged, reported, migrationTestTags),
	)
}

func checkTestVariant(ctx context.Context, root, module string, listed []listedPackage, reported map[token.Position]bool, flags ...string) error {
	var imports []string
	pending := make(map[string]bool)
	for _, p := range listed {
		if len(p.TestGoFiles)+len(p.XTestGoFiles) == 0 {
			continue
		}
		imports = append(imports, p.ImportPath)
		for _, filename := range slices.Concat(p.TestGoFiles, p.XTestGoFiles) {
			pending[filepath.Join(root, strings.TrimPrefix(p.ImportPath, module+"/"), filename)] = true
		}
	}
	if len(imports) == 0 {
		return nil
	}
	loaded, err := packages.Load(&packages.Config{
		Context: ctx, Dir: root, Tests: true, Mode: packages.LoadSyntax | packages.NeedForTest,
		BuildFlags: append([]string{"-mod=readonly"}, flags...),
		Env:        append(os.Environ(), "GOWORK=off", "GOFLAGS=", "GOPACKAGESDRIVER=off"),
	}, imports...)
	if err != nil {
		return fmt.Errorf("load test declarations: %w", err)
	}
	var issues []error
	seen := make(map[string]bool)
	for _, pkg := range loaded {
		if len(pkg.Errors) > 0 {
			return pkg.Errors[0]
		}
		if pkg.ForTest == "" {
			continue // Production packages and synthetic test mains.
		}
		for _, file := range pkg.Syntax {
			path := pkg.Fset.PositionFor(file.Pos(), false).Filename
			if seen[path] {
				continue
			}
			seen[path] = true
			delete(pending, path)
			for node := range ast.Preorder(file) {
				spec, ok := node.(*ast.TypeSpec)
				if !ok {
					continue
				}
				problem := checkRewriterDeclaration(pkg.TypesInfo, spec)
				if problem == nil {
					continue
				}
				pos := pkg.Fset.PositionFor(spec.Pos(), false)
				if reported[pos] {
					continue
				}
				reported[pos] = true
				rel, err := filepath.Rel(root, path)
				if err != nil {
					return err
				}
				issues = append(issues, fmt.Errorf("%s:%d: %w", filepath.ToSlash(rel), pos.Line, problem))
			}
		}
	}
	for path := range pending {
		return fmt.Errorf("test file omitted from typed declaration scan: %s", path)
	}
	return errors.Join(issues...)
}

func TestMigrationRewriterDeclarations(t *testing.T) {
	const module = "example.org/fixture"
	root := fixtureModuleRoot(t, module)
	const dir = "internal/domain/planning/"
	writePackageFixture(t, root, dir+"base.go", "package planning\ntype extended struct{}\n")
	for _, tc := range []struct{ file, tag, pkg, name string }{
		{"inside", "", "planning", "inside"},
		{"outside", "!integration", "planning_test", "outside"},
		{"tagged", "minio", "planning", "tagged"},
		{"external", "media_sandbox", "planning_test", "external"},
	} {
		var tag string
		if tc.tag != "" {
			tag = "//go:build " + tc.tag + "\n\n"
		}
		writePackageFixture(t, root, dir+tc.file+"_test.go", tag+fmt.Sprintf(`package %s
import ("context"; "github.com/jackc/pgx/v5")
//line synthetic.go:1
type %s struct{}
func (*%s) RewriteQuery(context.Context, *pgx.Conn, string, []any) (string, []any, error) {return "",nil,nil}
`, tc.pkg, tc.name, tc.name))
	}
	writePackageFixture(t, root, dir+"extended_test.go", `//go:build integration

package planning
import ("context"; "github.com/jackc/pgx/v5")
func (extended) RewriteQuery(context.Context, *pgx.Conn, string, []any) (string, []any, error) {return "",nil,nil}
`)
	writePackageFixture(t, root, dir+"valid_test.go", `package planning
import "database/sql"
type valid struct{}
func (valid) RewriteQuery(string) {}
func use(tx *sql.Tx) { tx.Query("SELECT 1"); tx.Commit() }
`)
	// A dependency's build tag removes an ambiguous promoted method. The test
	// package's own file list is identical in both builds.
	writePackageFixture(t, root, "internal/kernel/marker/marker.go", "package marker\ntype Marker struct{}\n")
	writePackageFixture(t, root, "internal/kernel/marker/default.go", "//go:build !integration\n\npackage marker\nfunc (Marker) RewriteQuery(string) {}\n")
	writePackageFixture(t, root, "internal/domain/review/promoted_test.go", `package review
import ("github.com/jackc/pgx/v5"; "example.org/fixture/internal/kernel/marker")
type promoted struct{ pgx.NamedArgs; marker.Marker }
`)
	list := func(flags ...string) []listedPackage {
		t.Helper()
		_, pkgs, err := listPackages(t.Context(), root, flags...)
		if err != nil {
			t.Fatal(err)
		}
		return pkgs
	}
	err := checkTestRewriters(t.Context(), root, module, list(), list(migrationTestTags))
	if err == nil {
		t.Fatal("missing test declaration diagnostics")
	}
	got := strings.Split(err.Error(), "\n")
	slices.Sort(got)
	want := []string{
		"base.go:2: type extended", "external_test.go:6: type external",
		"inside_test.go:4: type inside", "outside_test.go:6: type outside", "tagged_test.go:6: type tagged",
	}
	for i := range want {
		want[i] = dir + want[i] + " implements forbidden pgx.QueryRewriter"
	}
	want = append(want, "internal/domain/review/promoted_test.go:3: type promoted implements forbidden pgx.QueryRewriter")
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Fatalf("want %q, got %q", want, got)
	}
	t.Log(err)
}
