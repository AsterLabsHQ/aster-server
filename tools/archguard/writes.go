package archguard

import (
	"context"
	"errors"
	"fmt"
	"go/ast"
	"go/types"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"golang.org/x/tools/go/packages"

	"github.com/AsterLabsHQ/aster-server/tools/archmap"
)

type writeRegistry struct {
	owners        map[string]string
	views         map[string][]string
	routines      map[string]bool
	writes        map[string][]string
	recordReads   func(importPath string, sources []string)
	recordEffects func(ast.Node, archmap.RuntimeSQL)
}

func indexSQLRegistry(inventory archmap.SQLInventory) writeRegistry {
	registry := writeRegistry{
		owners:   make(map[string]string, len(inventory.Tables)+1),
		routines: make(map[string]bool, len(inventory.Functions)),
		writes:   make(map[string][]string),
	}
	for _, table := range inventory.Tables {
		registry.owners[table.Name] = table.Owner
	}
	registry.owners[inventory.Ledger.Name] = inventory.Ledger.Owner
	for _, routine := range inventory.Functions {
		registry.routines[routine.Name] = true
		// Names can be overloaded. A call whose argument types are not known
		// statically must respect the writes of every registered overload.
		registry.writes[routine.Name] = append(registry.writes[routine.Name], routine.TransitiveWrites...)
	}
	for name, tables := range registry.writes {
		slices.Sort(tables)
		registry.writes[name] = slices.Compact(tables)
	}
	return registry
}

// CheckWrites verifies the effects of typed database/sql and pgx calls against
// the owners and routine write sets parsed from the working tree.
func CheckWrites(ctx context.Context, root string, managed []ManagedPackage) error {
	inventory, err := archmap.InspectSQLInventory(root)
	if err != nil {
		return err
	}
	registry := indexSQLRegistry(inventory)
	if err := checkOwnership(inventory, registry); err != nil {
		return err
	}
	return checkPackageWrites(ctx, root, managed, registry)
}

func checkPackageWrites(ctx context.Context, root string, managed []ManagedPackage, registry writeRegistry) error {
	var imports []string
	for _, unit := range managed {
		imports = append(imports, unit.ImportPath)
	}
	loaded, loadErr := loadTypedPackages(ctx, root, imports, nil)
	if len(loaded) == 0 {
		return loadErr
	}
	return errors.Join(loadErr, checkLoadedWrites(root, managed, loaded, registry))
}

func loadTypedPackages(ctx context.Context, root string, imports, target []string) ([]*packages.Package, error) {
	if len(imports) == 0 {
		return nil, nil
	}
	loaded, err := packages.Load(&packages.Config{
		Context: ctx, Dir: root, Mode: packages.LoadSyntax, BuildFlags: []string{"-mod=readonly"},
		Env: append(append(os.Environ(), "GOWORK=off", "GOFLAGS=", "GOPACKAGESDRIVER=off"), target...),
	}, imports...)
	if err != nil {
		return nil, fmt.Errorf("load typed production packages: %w", err)
	}
	pending := make(map[string]bool, len(imports))
	for _, path := range imports {
		pending[path] = true
	}
	var errorsFound []error
	for _, pkg := range loaded {
		if !pending[pkg.PkgPath] {
			errorsFound = append(errorsFound, fmt.Errorf("unexpected typed package %s", pkg.PkgPath))
			continue
		}
		delete(pending, pkg.PkgPath)
		for _, issue := range pkg.Errors {
			errorsFound = append(errorsFound, issue)
		}
		if len(pkg.Errors) != 0 {
			continue
		}
		if !hasTypedSyntax(pkg) {
			errorsFound = append(errorsFound, fmt.Errorf("no typed Go syntax for %s", pkg.PkgPath))
		}
	}
	for _, name := range imports {
		if pending[name] {
			errorsFound = append(errorsFound, fmt.Errorf("did not load managed package %s", name))
		}
	}
	return loaded, errors.Join(errorsFound...)
}

func hasTypedSyntax(pkg *packages.Package) bool {
	return pkg.Types != nil && pkg.TypesInfo != nil && len(pkg.Syntax) != 0
}

func checkLoadedWrites(root string, managed []ManagedPackage, loaded []*packages.Package, registry writeRegistry) error {
	policy := make(map[string]ManagedPackage)
	for _, unit := range managed {
		if unit.SQLMode != SQLUnmanaged {
			policy[unit.ImportPath] = unit
		}
	}
	var errorsFound []error
	for _, pkg := range loaded {
		if pkg.PkgPath != modulePath+"internal/data/db" && hasTypedSyntax(pkg) {
			errorsFound = append(errorsFound, checkSavepoints(root, pkg)...)
		}
		unit, ok := policy[pkg.PkgPath]
		if !ok {
			continue
		}
		delete(policy, pkg.PkgPath)
		// loadTypedPackages already reported these failures. Other packages
		// can still provide independent ownership diagnostics in this run.
		if len(pkg.Errors) != 0 || !hasTypedSyntax(pkg) {
			continue
		}
		var constants map[*types.Const]ast.Expr
		if registry.recordReads != nil && pkg.Imports[authzSQLImport] != nil {
			constants = packageSQLConstants(pkg)
		}
		if registry.recordReads != nil && pkg.PkgPath == authzSQLImport {
			errorsFound = append(errorsFound, recordAuthzReads(root, pkg, registry)...)
		}
		for _, file := range pkg.Syntax {
			errorsFound = append(errorsFound, checkSQLFile(root, pkg, file, unit, registry, constants)...)
		}
	}
	for name := range policy {
		errorsFound = append(errorsFound, fmt.Errorf("SQL scan did not load managed package %s", name))
	}
	return errors.Join(errorsFound...)
}

const sqlGap = `(?:\s|--[^\n]*\n|/\*.*?\*/)`

var savepointSQL = regexp.MustCompile(`(?is)^` + sqlGap + `*(?:` +
	`savepoint(?:` + sqlGap + `|")` +
	`|rollback` + sqlGap + `+to\b` +
	`|release` + sqlGap + `+savepoint\b)`)

func checkSavepoints(root string, pkg *packages.Package) []error {
	var problems []error
	for _, file := range pkg.Syntax {
		ast.Inspect(file, func(node ast.Node) bool {
			expr, ok := node.(ast.Expr)
			if !ok {
				return true
			}
			sql, ok := constantSQLString(pkg.TypesInfo, expr)
			if !ok {
				return true
			}
			if savepointSQL.MatchString(sql) {
				problems = append(problems, fmt.Errorf("%s: use db.WithSavepoint for savepoint SQL", sqlCallLocation(root, pkg, expr)))
			}
			return false
		})
	}
	return problems
}

func checkSQLFile(root string, pkg *packages.Package, file *ast.File, unit ManagedPackage, registry writeRegistry, constants map[*types.Const]ast.Expr) []error {
	var problems []error
	called := make(map[*ast.SelectorExpr]bool)
	expressions := localSQLExpressions(pkg.Types, pkg.TypesInfo, file)
	ast.Inspect(file, func(node ast.Node) bool {
		call, ok := node.(*ast.CallExpr)
		if !ok {
			return true
		}
		selector, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr)
		if !ok {
			return true
		}
		selected := pkg.TypesInfo.Selections[selector]
		sink := resolveSQLSink(selected)
		if sink.kind == noSQLSink {
			return true
		}
		called[selector] = true
		if selected.Kind() == types.MethodExpr {
			sink.argument++ // Method expressions take the receiver as their first argument.
		}
		if approvedSchemaSQL(root, pkg, file, expressions, call, selector, unit, sink) {
			// An approved bootstrap write can still read another service's table.
			if registry.recordReads != nil {
				if sql, ok := constantSQLString(pkg.TypesInfo, call.Args[sink.argument]); ok {
					reads, err := archmap.SQLFragmentReads(sql)
					if err != nil {
						problems = append(problems, fmt.Errorf("%s: %w", sqlCallLocation(root, pkg, selector), err))
					} else {
						registry.recordReads(unit.ImportPath, reads)
					}
				}
			}
			return true
		}
		if err := checkSQLCall(expressions, call, unit, sink, registry); err != nil {
			problems = append(problems, fmt.Errorf("%s: %s: %w", sqlCallLocation(root, pkg, selector), selector.Sel.Name, err))
		} else if constants != nil && sink.kind == sqlTextSink {
			if err := expressions.recordAuthzConstants(call.Args[sink.argument], constants, registry.recordReads); err != nil {
				problems = append(problems, fmt.Errorf("%s: authzsql template: %w", sqlCallLocation(root, pkg, selector), err))
			}
		}
		return true
	})
	ast.Inspect(file, func(node ast.Node) bool {
		selector, ok := node.(*ast.SelectorExpr)
		if ok && !called[selector] && resolveSQLSink(pkg.TypesInfo.Selections[selector]).kind != noSQLSink {
			problems = append(problems, fmt.Errorf("%s: opaque SQL method value %s", sqlCallLocation(root, pkg, selector), selector.Sel.Name))
		}
		return true
	})
	return problems
}

func sqlCallLocation(root string, pkg *packages.Package, node ast.Node) string {
	position := pkg.Fset.Position(node.Pos())
	path, err := filepath.Rel(root, position.Filename)
	if err != nil {
		path = position.Filename
	}
	return fmt.Sprintf("%s:%d", filepath.ToSlash(path), position.Line)
}

type sqlSinkKind uint8

const (
	noSQLSink sqlSinkKind = iota
	sqlTextSink
	sqlCopyTargetSink
	opaqueSQLSink
)

type sqlSink struct {
	kind     sqlSinkKind
	argument int
}

const pgxImport = "github.com/jackc/pgx/v5"

func resolveSQLSink(selection *types.Selection) sqlSink {
	if selection == nil {
		return sqlSink{}
	}
	method, ok := selection.Obj().(*types.Func)
	if !ok || method.Pkg() == nil {
		return sqlSink{}
	}
	switch method.Pkg().Path() {
	case "database/sql", "database/sql/driver", pgxImport + "/stdlib":
		signature := method.Type().(*types.Signature)
		switch method.Name() {
		case "Raw", "Stmt", "StmtContext":
			return sqlSink{kind: opaqueSQLSink}
		case "Exec", "Query", "QueryRow", "Prepare", "ExecContext", "QueryContext", "QueryRowContext", "PrepareContext":
			return textParameter(signature, statementArgument(method.Name()))
		}
	case pgxImport, pgxImport + "/pgxpool":
		switch method.Name() {
		case "Exec", "Query", "QueryRow":
			return sqlSink{kind: sqlTextSink, argument: 1}
		case "Prepare":
			return sqlSink{kind: sqlTextSink, argument: 2}
		case "Queue":
			return sqlSink{kind: sqlTextSink, argument: 0}
		case "CopyFrom":
			return sqlSink{kind: sqlCopyTargetSink, argument: 1}
		case "SendBatch", "ExecPrepared":
			return sqlSink{kind: opaqueSQLSink}
		}
	case pgxImport + "/pgconn":
		switch method.Name() {
		case "Exec", "ExecParams":
			signature := method.Type().(*types.Signature)
			argument := 1
			if name := namedType(signature.Recv().Type()); name == "Batch" {
				argument = 0
			}
			return sqlSink{kind: sqlTextSink, argument: argument}
		case "Prepare", "CopyFrom", "CopyTo":
			return sqlSink{kind: sqlTextSink, argument: 2}
		case "ExecPrepared", "ExecBatch", "Frontend", "Hijack":
			return sqlSink{kind: opaqueSQLSink}
		case "StartPipeline", "SendPrepare", "SendQueryParams", "SendQueryPrepared", "Conn":
			return sqlSink{kind: opaqueSQLSink}
		}
	default:
		return resolveSQLInterface(method)
	}
	return sqlSink{}
}

// A structural executor interface still has the same database result type.
// Recognize those interface methods even where their declaration is local.
func resolveSQLInterface(method *types.Func) sqlSink {
	signature := method.Type().(*types.Signature)
	if signature.Recv() == nil {
		return sqlSink{}
	}
	if _, ok := signature.Recv().Type().Underlying().(*types.Interface); !ok || signature.Results().Len() == 0 {
		return sqlSink{}
	}
	result := signature.Results().At(0).Type()
	switch qualifiedType(result) {
	case "database/sql.Result", "database/sql.Rows", "database/sql.Row", "database/sql.Stmt":
		switch method.Name() {
		case "Exec", "Query", "QueryRow", "Prepare", "ExecContext", "QueryContext", "QueryRowContext", "PrepareContext":
			return textParameter(signature, statementArgument(method.Name()))
		}
	case pgxImport + ".Rows", pgxImport + ".Row", pgxImport + "/pgconn.CommandTag":
		switch method.Name() {
		case "Exec", "Query", "QueryRow":
			return textParameter(signature, 1)
		}
	}
	if method.Name() == "CopyFrom" && signature.Params().Len() > 1 &&
		qualifiedType(signature.Params().At(1).Type()) == pgxImport+".Identifier" {
		return sqlSink{kind: sqlCopyTargetSink, argument: 1}
	}
	return sqlSink{}
}

func statementArgument(name string) int {
	if strings.HasSuffix(name, "Context") {
		return 1
	}
	return 0
}

func textParameter(signature *types.Signature, argument int) sqlSink {
	params := signature.Params()
	if argument >= params.Len() || params.At(argument).Type() != types.Typ[types.String] {
		return sqlSink{kind: opaqueSQLSink}
	}
	if receiver := signature.Recv(); receiver != nil && namedType(receiver.Type()) == "Stmt" {
		return sqlSink{kind: opaqueSQLSink}
	}
	return sqlSink{kind: sqlTextSink, argument: argument}
}

func namedType(value types.Type) string {
	if named := unwrapNamedType(value); named != nil {
		return named.Obj().Name()
	}
	return ""
}

func qualifiedType(value types.Type) string {
	if named := unwrapNamedType(value); named != nil && named.Obj().Pkg() != nil {
		return named.Obj().Pkg().Path() + "." + named.Obj().Name()
	}
	return ""
}

func unwrapNamedType(value types.Type) *types.Named {
	value = types.Unalias(value)
	if pointer, ok := value.(*types.Pointer); ok {
		value = types.Unalias(pointer.Elem())
	}
	named, _ := value.(*types.Named)
	return named
}

func checkSQLCall(expressions sqlExpressions, call *ast.CallExpr, unit ManagedPackage, sink sqlSink, registry writeRegistry) error {
	if unit.SQLMode == SQLForbidden {
		return fmt.Errorf("package %s cannot execute SQL directly", unit.ImportPath)
	}
	if sink.kind == opaqueSQLSink || sink.argument >= len(call.Args) {
		return fmt.Errorf("opaque SQL execution path")
	}
	statement := call.Args[sink.argument]
	if sink.kind == sqlCopyTargetSink {
		target, err := resolveCopyTarget(expressions.info, statement)
		if err != nil {
			return err
		}
		if registry.recordEffects != nil {
			registry.recordEffects(call, archmap.RuntimeSQL{Writes: []archmap.SQLWrite{{Table: target, Operation: "copy"}}})
		}
		return registry.verifyWrite(unit, "CopyFrom", target)
	}
	source, ok := expressions.resolve(statement)
	if !ok {
		return fmt.Errorf("opaque SQL statement; a statically resolved statement is required")
	}
	effects, err := archmap.InspectRuntimeSQL(source.text, registry.routines, source.predicates)
	if err != nil {
		return err
	}
	if registry.recordReads != nil {
		registry.recordReads(unit.ImportPath, effects.Reads)
	}
	if registry.recordEffects != nil {
		registry.recordEffects(call, effects)
	}
	if unit.SQLMode == SQLAuthorizationSnapshot {
		return registry.checkAuthorizationSnapshot(source.text, effects)
	}
	var problems []error
	for _, write := range effects.Writes {
		problems = append(problems, registry.verifyWrite(unit, write.Operation, write.Table))
	}
	for _, routine := range effects.Routines {
		for _, table := range registry.writes[routine] {
			problems = append(problems, registry.verifyWrite(unit, "routine "+routine, table))
		}
	}
	return errors.Join(problems...)
}

func resolveCopyTarget(info *types.Info, expression ast.Expr) (string, error) {
	target, ok := ast.Unparen(expression).(*ast.CompositeLit)
	if !ok || len(target.Elts) < 1 || len(target.Elts) > 2 {
		return "", fmt.Errorf("opaque CopyFrom table identifier")
	}
	var names []string
	for _, part := range target.Elts {
		name, ok := constantSQLString(info, part)
		if !ok || name == "" || strings.ContainsAny(name, ".\"") {
			return "", fmt.Errorf("opaque CopyFrom table identifier")
		}
		names = append(names, name)
	}
	return strings.Join(names, "."), nil
}

func (registry writeRegistry) verifyWrite(unit ManagedPackage, operation, target string) error {
	if target == "" {
		return fmt.Errorf("%s has an unresolved target table", operation)
	}
	table := strings.TrimPrefix(target, "public.")
	owner := registry.owners[table]
	if owner == "" {
		return fmt.Errorf("%s targets an unregistered table %q", operation, target)
	}
	if unit.SQLMode == SQLReadOnly {
		return fmt.Errorf("read-only package %s cannot %s owned table %s (%s)", unit.ImportPath, operation, table, owner)
	}
	// The sole ledger insert is checked at install's typed call site.
	// Only the external provisioner writes account checksums.
	if table == "schema_migrations" || table == "runtime_grant_checksums" {
		return fmt.Errorf("unregistered internal write: %s cannot %s %s", unit.ImportPath, operation, table)
	}
	if unit.SQLMode != SQLOwned || owner != unit.Owner {
		return fmt.Errorf("table write ownership violation: %s cannot %s %s (owner %s, package owner %s)",
			unit.ImportPath, operation, table, owner, unit.Owner)
	}
	// Embedded bootstrap statements pass through approvedSchemaSQL at their
	// registered call sites. Sharing the platform owner grants no other DML.
	if unit.ImportPath == schemaImport || unit.ImportPath == schemaImport+"/migrate" {
		return fmt.Errorf("unregistered schema write: %s cannot %s %s", unit.ImportPath, operation, table)
	}
	return nil
}

// The snapshot routine records both the outbox and cross-space grants.
// Constrain its adapter to this exact invocation instead of granting it either
// owner's general write rights.
func (registry writeRegistry) checkAuthorizationSnapshot(statement string, effects archmap.RuntimeSQL) error {
	const routine = "capture_cross_space_event_authorizations"
	const expected = `SELECT capture_cross_space_event_authorizations($1, $2,
    $3::jsonb #>> '{data,sourceProjectId}', $3::jsonb #>> '{data,targetProjectId}')`
	if statement != expected || len(effects.Writes) != 0 || len(effects.Routines) != 1 || effects.Routines[0] != routine ||
		!slices.Equal(registry.writes[routine], []string{"cross_space_event_authorizations", "event_outbox"}) ||
		registry.owners["cross_space_event_authorizations"] != "crossspace" || registry.owners["event_outbox"] != "eventkit" {
		return errors.New("only the registered cross-space authorization snapshot is permitted")
	}
	return nil
}
