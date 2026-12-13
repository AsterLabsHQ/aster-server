package archguard

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestDuplicateHelperDriftGuard prevents re-introducing duplicated formula
// evaluators, rollup traversals, field validators, or project-role / retired
// field SQL queries inside data repositories or queries once centralized in
// internal/biz/validate, internal/biz/formula, internal/data/authzsql, and
// internal/data/authzread.
func TestDuplicateHelperDriftGuard(t *testing.T) {
	root := filepath.Join("..", "..")
	forbiddenFuncs := map[string]string{
		"evaluateFormulaExpression":    "internal/biz/formula",
		"compareFormulaValues":         "internal/biz/formula",
		"evaluateFormulaNumbers":       "internal/biz/formula",
		"decodeFormulaValue":           "internal/biz/formula",
		"runRollupHop":                 "internal/data/authzread",
		"aggregateRollupTerminals":     "internal/data/authzread",
		"validFieldJSONEscapes":        "internal/biz/validate",
		"validFieldDecimal":            "internal/biz/validate",
		"validFieldURL":                "internal/biz/validate",
		"decodeCanonicalJSON":          "internal/biz/validate",
		"jsonCanonicalEqual":           "internal/biz/validate",
		"normalizeCanonicalJSONNumber": "internal/biz/validate",
	}
	forbiddenConsts := map[string]string{
		"effectiveRecordFieldAccessQuery":  "internal/data/authzsql + internal/data/authzread",
		"effectiveFieldAccessQuery":        "internal/data/authzsql + internal/data/authzread",
		"previewEffectiveFieldAccessQuery": "internal/data/authzsql + internal/data/authzread",
		"projectRoleAccessLockSQL":         "internal/data/authzsql + internal/data/authzread",
		"projectRoleAccessReadSQL":         "internal/data/authzsql + internal/data/authzread",
		"projectRoleAccessBaseSQL":         "internal/data/authzsql + internal/data/authzread",
		"projectRoleAccessQueryBase":       "internal/data/authzsql + internal/data/authzread",
		"matchPermissionGroupsSQL":         "internal/data/authzread",
	}
	var violations []string
	for _, tree := range []string{"internal/data", "internal/biz"} {
		base := filepath.Join(root, filepath.FromSlash(tree))
		err := filepath.WalkDir(base, func(path string, entry fs.DirEntry, err error) error {
			if err != nil || entry.IsDir() || !strings.HasSuffix(entry.Name(), ".go") || strings.HasSuffix(entry.Name(), "_test.go") {
				return err
			}
			rel, _ := filepath.Rel(root, path)
			rel = filepath.ToSlash(rel)
			dir := filepath.ToSlash(filepath.Dir(rel))
			if dir == "internal/data/authzread" || dir == "internal/data/authzsql" || dir == "internal/biz/formula" || dir == "internal/biz/validate" {
				return nil
			}
			src, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			if strings.Contains(string(src), "FOR UPDATE OF p, m") {
				violations = append(violations, rel+": inline 'FOR UPDATE OF p, m' must use internal/data/authzread")
			}
			fset := token.NewFileSet()
			file, err := parser.ParseFile(fset, path, src, 0)
			if err != nil {
				return err
			}
			ast.Inspect(file, func(node ast.Node) bool {
				if ident, ok := node.(*ast.Ident); ok {
					switch ident.Name {
					case "ConfigRuntime", "DefinitionConfigRuntime", "WithConfigRuntime", "definitionConfigRuntime", "requireConfigRuntime":
						violations = append(violations, rel+": retired configuration runtime bridge "+ident.Name)
					}
				}
				return true
			})
			for _, decl := range file.Decls {
				switch d := decl.(type) {
				case *ast.FuncDecl:
					if d.Recv == nil {
						if home, bad := forbiddenFuncs[d.Name.Name]; bad {
							violations = append(violations, rel+": duplicated function "+d.Name.Name+" belongs in "+home)
						}
					}
				case *ast.GenDecl:
					if d.Tok != token.CONST {
						continue
					}
					for _, spec := range d.Specs {
						vs, ok := spec.(*ast.ValueSpec)
						if !ok {
							continue
						}
						for _, ident := range vs.Names {
							if home, bad := forbiddenConsts[ident.Name]; bad {
								violations = append(violations, rel+": duplicated SQL constant "+ident.Name+" belongs in "+home)
							}
						}
					}
				}
			}
			return nil
		})
		if err != nil {
			t.Fatalf("walk %s: %v", tree, err)
		}
	}
	if len(violations) > 0 {
		t.Fatalf("duplicate helper drift detected:\n- %s", strings.Join(violations, "\n- "))
	}
}
