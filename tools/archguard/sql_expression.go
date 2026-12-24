package archguard

import (
	"go/ast"
	"go/constant"
	"go/token"
	"go/types"

	"github.com/AsterLabsHQ/aster-server/tools/archmap"
)

const authzSQLImport = "github.com/AsterLabsHQ/aster-server/internal/data/authzsql"

// These functions produce expressions using validated aliases, typed operand
// constructors and a closed set of read predicates. They cannot supply a SQL verb
// or a write target. The gate substitutes TRUE to inspect the containing SQL.
var authzPredicates = map[string]bool{
	"RowVisible": true, "FieldReadable": true, "RecordLifecycle": true,
	"TypeVisible": true, "TypeAudience": true, "PublicRowVisible": true, "PublicAudience": true,
	"ActivePermissionGroup": true, "ActionRoleGrant": true, "ExportAllowed": true,
}

func constantSQLString(info *types.Info, expression ast.Expr) (string, bool) {
	value := info.Types[expression].Value
	if value == nil || value.Kind() != constant.String {
		return "", false
	}
	return constant.StringVal(value), true
}

type sqlExpressions struct {
	info   *types.Info
	values map[*types.Var]ast.Expr
}

type resolvedSQL struct {
	text       string
	predicates []int
}

func (resolver sqlExpressions) resolve(expression ast.Expr) (resolvedSQL, bool) {
	return resolver.resolveExpression(expression, make(map[*types.Var]bool))
}

func (resolver sqlExpressions) resolveExpression(expression ast.Expr, seen map[*types.Var]bool) (resolvedSQL, bool) {
	if text, ok := constantSQLString(resolver.info, expression); ok {
		return resolvedSQL{text: text}, true
	}
	switch expression := ast.Unparen(expression).(type) {
	case *ast.BinaryExpr:
		if expression.Op != token.ADD {
			break
		}
		left, leftKnown := resolver.resolveExpression(expression.X, seen)
		right, rightKnown := resolver.resolveExpression(expression.Y, seen)
		offset := len(left.text)
		left.text += right.text
		for _, position := range right.predicates {
			left.predicates = append(left.predicates, offset+position)
		}
		return left, leftKnown && rightKnown
	case *ast.CallExpr:
		if trustedAuthzPredicate(resolver.info, expression.Fun) {
			return resolvedSQL{text: archmap.AuthorizationPredicateMarker, predicates: []int{0}}, true
		}
	case *ast.Ident:
		variable, ok := resolver.info.ObjectOf(expression).(*types.Var)
		value, known := resolver.values[variable]
		if !ok || !known || seen[variable] {
			break
		}
		seen[variable] = true
		text, known := resolver.resolveExpression(value, seen)
		delete(seen, variable)
		return text, known
	}
	return resolvedSQL{}, false
}

func trustedAuthzPredicate(info *types.Info, callee ast.Expr) bool {
	var object types.Object
	switch function := ast.Unparen(callee).(type) {
	case *ast.SelectorExpr:
		object = info.ObjectOf(function.Sel)
	case *ast.Ident:
		object = info.ObjectOf(function)
	}
	function, ok := object.(*types.Func)
	return ok && function.Pkg() != nil && function.Pkg().Path() == authzSQLImport && authzPredicates[function.Name()]
}

// Only initializers of local variables with no later assignment or address
// escape are eligible. The type checker gives distinct identities to shadows.
func localSQLExpressions(pkg *types.Package, info *types.Info, file *ast.File) sqlExpressions {
	values := make(map[*types.Var]ast.Expr)
	invalid := make(map[*types.Var]bool)
	ast.Inspect(file, func(node ast.Node) bool {
		switch node := node.(type) {
		case *ast.ValueSpec:
			if len(node.Names) == len(node.Values) {
				for index, name := range node.Names {
					if variable, ok := info.Defs[name].(*types.Var); ok && variable.Parent() != pkg.Scope() {
						values[variable] = node.Values[index]
					}
				}
			}
		case *ast.AssignStmt:
			for index, operand := range node.Lhs {
				if identifier, ok := ast.Unparen(operand).(*ast.Ident); ok {
					recordSQLAssignment(info, node, identifier, index, values, invalid)
				}
			}
		case *ast.RangeStmt:
			if node.Tok == token.ASSIGN {
				invalidateSQLVariable(info, node.Key, invalid)
				invalidateSQLVariable(info, node.Value, invalid)
			}
		case *ast.UnaryExpr:
			if node.Op == token.AND {
				invalidateSQLVariable(info, node.X, invalid)
			}
		}
		return true
	})
	for variable := range invalid {
		delete(values, variable)
	}
	return sqlExpressions{info: info, values: values}
}

func recordSQLAssignment(info *types.Info, statement *ast.AssignStmt, identifier *ast.Ident, index int,
	values map[*types.Var]ast.Expr, invalid map[*types.Var]bool,
) {
	if variable, ok := info.Defs[identifier].(*types.Var); ok && len(statement.Lhs) == len(statement.Rhs) {
		values[variable] = statement.Rhs[index]
		return
	}
	invalidateSQLVariable(info, identifier, invalid)
}

func invalidateSQLVariable(info *types.Info, expression ast.Expr, invalid map[*types.Var]bool) {
	if expression == nil {
		return
	}
	if identifier, ok := ast.Unparen(expression).(*ast.Ident); ok {
		if variable, ok := info.ObjectOf(identifier).(*types.Var); ok {
			invalid[variable] = true
		}
	}
}
