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
// field SQL queries inside domain/* or query/* packages once centralized in
// internal/platform/validate, internal/formulakit, internal/authzsql, and
// internal/authzread.
func TestDuplicateHelperDriftGuard(t *testing.T) {
	root := filepath.Join("..", "..")
	forbiddenFuncs := map[string]string{
		"evaluateFormulaExpression":    "internal/formulakit",
		"compareFormulaValues":         "internal/formulakit",
		"evaluateFormulaNumbers":       "internal/formulakit",
		"decodeFormulaValue":           "internal/formulakit",
		"runRollupHop":                 "internal/authzread",
		"aggregateRollupTerminals":     "internal/authzread",
		"validFieldJSONEscapes":        "internal/platform/validate",
		"validFieldDecimal":            "internal/platform/validate",
		"validFieldURL":                "internal/platform/validate",
		"decodeCanonicalJSON":          "internal/platform/validate",
		"jsonCanonicalEqual":           "internal/platform/validate",
		"normalizeCanonicalJSONNumber": "internal/platform/validate",
	}
	forbiddenConsts := map[string]string{
		"effectiveRecordFieldAccessQuery":  "internal/authzsql + internal/authzread",
		"effectiveFieldAccessQuery":        "internal/authzsql + internal/authzread",
		"previewEffectiveFieldAccessQuery": "internal/authzsql + internal/authzread",
		"projectRoleAccessLockSQL":         "internal/authzsql + internal/authzread",
		"projectRoleAccessReadSQL":         "internal/authzsql + internal/authzread",
		"projectRoleAccessBaseSQL":         "internal/authzsql + internal/authzread",
		"projectRoleAccessQueryBase":       "internal/authzsql + internal/authzread",
		"matchPermissionGroupsSQL":         "internal/authzread",
	}
	var violations []string
	for _, tree := range []string{"internal/domain", "internal/query"} {
		base := filepath.Join(root, filepath.FromSlash(tree))
		err := filepath.WalkDir(base, func(path string, entry fs.DirEntry, err error) error {
			if err != nil || entry.IsDir() || !strings.HasSuffix(entry.Name(), ".go") || strings.HasSuffix(entry.Name(), "_test.go") {
				return err
			}
			rel, _ := filepath.Rel(root, path)
			rel = filepath.ToSlash(rel)
			src, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			if strings.Contains(string(src), "FOR UPDATE OF p, m") {
				violations = append(violations, rel+": inline 'FOR UPDATE OF p, m' must use internal/authzread")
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
