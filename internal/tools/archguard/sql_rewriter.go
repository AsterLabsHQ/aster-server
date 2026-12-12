package archguard

import (
	"fmt"
	"go/ast"
	"go/types"
)

// Look up the method structurally. The package being inspected need not
// import pgx directly (a promoted method or a type alias is sufficient).
func implementsQueryRewriter(t types.Type, addressable bool) bool {
	obj, _, _ := types.LookupFieldOrMethod(t, addressable, nil, "RewriteQuery")
	fn, ok := obj.(*types.Func)
	if !ok {
		return false
	}
	sig := fn.Signature()
	p, r := sig.Params(), sig.Results()
	if sig.Variadic() || p.Len() != 4 || r.Len() != 3 {
		return false
	}
	ctx, ok := types.Unalias(p.At(0).Type()).(*types.Named)
	conn, ptr := types.Unalias(p.At(1).Type()).(*types.Pointer)
	if !ok || !ptr || qualifiedType(ctx) != "context.Context" {
		return false
	}
	elem, named := types.Unalias(conn.Elem()).(*types.Named)
	args := types.NewSlice(types.Universe.Lookup("any").Type())
	return named && qualifiedType(elem) == pgxImport+".Conn" &&
		types.Identical(p.At(2).Type(), types.Typ[types.String]) &&
		types.Identical(p.At(3).Type(), args) &&
		types.Identical(r.At(0).Type(), types.Typ[types.String]) &&
		types.Identical(r.At(1).Type(), args) &&
		types.Identical(r.At(2).Type(), types.Universe.Lookup("error").Type())
}

func checkRewriterDeclaration(info *types.Info, spec *ast.TypeSpec) error {
	// Include methods on *T when declaring T, even if no call uses T yet.
	if implementsQueryRewriter(info.Defs[spec.Name].Type(), true) {
		return fmt.Errorf("type %s implements forbidden pgx.QueryRewriter", spec.Name)
	}
	return nil
}

// database/sql can forward values unchanged to pgx, which then replaces
// the statement after the owner and read-only checks have run.
func checkRewriterArguments(info *types.Info, call *ast.CallExpr) error {
	for i, arg := range call.Args {
		t := info.TypeOf(arg)
		switch qualifiedType(t) {
		case pgxImport + ".NamedArgs", pgxImport + ".StrictNamedArgs":
			return fmt.Errorf("SQL argument %d: forbidden pgx.%s", i+1, namedType(t))
		}
		if implementsQueryRewriter(t, false) {
			return fmt.Errorf("SQL argument %d implements forbidden pgx.QueryRewriter", i+1)
		}
	}
	return nil
}
