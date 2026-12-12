package archguard

import (
	"context"
	"fmt"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

type packageImports struct {
	Imports []string `json:"imports"`
	Test    []string `json:"test"`
	XTest   []string `json:"xtest"`
}

const migrationTestTags = "-tags=integration,minio,media_sandbox"

// A test import cannot keep a production exception alive. Check the actual
// kind of each registration as well as the directed package pair.
func checkRegistrations(graph map[string]packageImports) error {
	var failures []string
	for category, entries := range map[string]map[packagePair]string{
		"same-layer": sameLayerEdges, "tool": buildToolEdges, "xtest": externalTestEdges,
	} {
		for pair, reason := range entries {
			p := graph[pair.source]
			imports := p.Imports
			if category == "xtest" {
				imports = p.XTest
			}
			if !slices.Contains(imports, pair.target) || strings.TrimSpace(reason) == "" {
				failures = append(failures, fmt.Sprintf("unused or unexplained %s permission: %s -> %s", category, pair.source, pair.target))
			}
		}
	}
	if len(failures) > 0 {
		slices.Sort(failures)
		return fmt.Errorf("%s", strings.Join(failures, "\n"))
	}
	return nil
}

func localImports(module string, imports []string) []string {
	local := []string{}
	for _, name := range imports {
		if path, ok := strings.CutPrefix(name, module+"/"); ok {
			local = append(local, path)
		}
	}
	slices.Sort(local)
	return local
}

func debtClass(source, target, kind string) string {
	if source == target {
		return ""
	}
	switch {
	case packageBelow(source, "internal/kernel") && packageBelow(target, "internal/contracts"):
		return "kernel-contract"
	case packageBelow(source, "internal/contracts") && packageBelow(target, "internal/contracts"):
		return "contract-contract"
	case packageBelow(source, "internal/app/query") && packageBelow(target, "internal/app/query"):
		return "query-query"
	case kind == "xtest" && packageBelow(source, "internal/domain") && packageBelow(target, "internal/domain"):
		return "external-direct"
	case target == "internal/tools/bench" && kind == "imports" && !packageBelow(source, "internal/tools"):
		return "production-bench"
	}
	return ""
}

// Count import declarations, not just distinct package pairs. Copying an
// existing exception into a second file consumes a new (forbidden) site.
func importDebt(root, module, source, kind string, files []string, seen map[string]bool) ([]string, error) {
	var sites []string
	for _, file := range files {
		rel := source + "/" + file
		if seen[rel] {
			continue
		}
		seen[rel] = true
		tree, err := parser.ParseFile(token.NewFileSet(), filepath.Join(root, rel), nil, parser.ImportsOnly)
		if err != nil {
			return nil, err
		}
		for _, spec := range tree.Imports {
			name, err := strconv.Unquote(spec.Path.Value)
			if err != nil {
				return nil, err
			}
			target, local := strings.CutPrefix(name, module+"/")
			if class := debtClass(source, target, kind); local && class != "" {
				sites = append(sites, strings.Join([]string{class, kind, rel, target}, " "))
			}
		}
	}
	return sites, nil
}

// The filesystem is an independent coverage oracle. In particular go list
// silently omits _directories, testdata, and inactive build constraints.
func checkSourceCoverage(root string, seen map[string]bool) error {
	for _, dir := range []string{"cmd", "api", "internal"} {
		err := fs.WalkDir(os.DirFS(root), dir, func(path string, entry fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if !entry.IsDir() && strings.HasSuffix(path, ".go") && !seen[path] {
				return fmt.Errorf("Go file omitted from architecture scan: %s", path)
			}
			return nil
		})
		if err != nil {
			return err
		}
	}
	return nil
}

func migrationGraph(ctx context.Context, root string) (map[string]packageImports, []string, []ManagedPackage, error) {
	module, pkgs, err := listPackages(ctx, root)
	if err != nil {
		return nil, nil, nil, err
	}
	managed, err := checkPackageDependencies(module, pkgs)
	if err != nil {
		return nil, nil, nil, err
	}
	graph := map[string]packageImports{}
	seen := map[string]bool{}
	for _, p := range pkgs {
		src := strings.TrimPrefix(p.ImportPath, module+"/")
		graph[src] = packageImports{localImports(module, p.Imports), localImports(module, p.TestImports), localImports(module, p.XTestImports)}
	}
	if err := checkRegistrations(graph); err != nil {
		return nil, nil, nil, err
	}

	// The extra tags currently enable only tests. Never count a tagged-only
	// production file as covered by the default typed SQL scan.
	_, tagged, err := listPackages(ctx, root, migrationTestTags)
	if err != nil {
		return nil, nil, nil, err
	}
	if _, err := checkPackageDependencies(module, tagged); err != nil {
		return nil, nil, nil, err
	}
	var sites []string
	for i, p := range slices.Concat(pkgs, tagged) {
		src := strings.TrimPrefix(p.ImportPath, module+"/")
		for kind, files := range map[string][]string{"imports": slices.Concat(p.GoFiles, p.CgoFiles), "test": p.TestGoFiles, "xtest": p.XTestGoFiles} {
			if i >= len(pkgs) && kind == "imports" {
				for _, file := range files {
					if !seen[src+"/"+file] {
						return nil, nil, nil, fmt.Errorf("tagged file omitted from typed SQL scan: %s/%s", src, file)
					}
				}
			}
			found, err := importDebt(root, module, src, kind, files, seen)
			if err != nil {
				return nil, nil, nil, err
			}
			sites = append(sites, found...)
		}
	}
	if err := checkSourceCoverage(root, seen); err != nil {
		return nil, nil, nil, err
	}
	if err := checkTestRewriters(ctx, root, module, pkgs, tagged); err != nil {
		return nil, nil, nil, err
	}
	slices.Sort(sites)
	return graph, sites, managed, nil
}
