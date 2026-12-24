package archguard

import (
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"io/fs"
	"maps"
	"net/http"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

const (
	modulePath   = "github.com/AsterLabsHQ/aster-server/"
	errorType    = modulePath + "internal/biz/errs.Error"
	responseType = modulePath + "internal/service/httperr.HTTPResponse"
	bodyType     = modulePath + "internal/service/httperr.ResponseBody"
)

// errorCode is one entry of the published list.
type errorCode struct {
	Code string `json:"code"`
	// Status lists the HTTP statuses that the code is returned with. It is empty
	// for a code that only appears inside an answer, such as an issue of a preview.
	Status []int `json:"status"`
	// Messages lists the fixed texts. A text with variable parts is left out.
	Messages []string `json:"messages"`
}

// ErrorCatalogFile is the published list, relative to the repository.
const ErrorCatalogFile = "api/errors.json"

// ErrorCatalog lists every error code that the server can return, with its HTTP
// statuses and messages. It reads the source without type checking, so the list
// is ready in seconds. A code that is not a constant is an error.
func ErrorCatalog(root string) ([]byte, error) {
	codes, unresolved, err := collect(root)
	if err != nil {
		return nil, err
	}
	if len(unresolved) != 0 {
		return nil, fmt.Errorf("error codes that are not constant:\n%s", strings.Join(unresolved, "\n"))
	}
	// One entry on each line keeps the differences of a change readable.
	var document bytes.Buffer
	encoder := json.NewEncoder(&document)
	encoder.SetEscapeHTML(false)
	document.WriteString("{\"errors\": [\n")
	for i, entry := range codes {
		if err := encoder.Encode(entry); err != nil {
			return nil, err
		}
		if i+1 < len(codes) {
			document.Truncate(document.Len() - 1)
			document.WriteString(",\n")
		}
	}
	document.WriteString("]}\n")
	return document.Bytes(), nil
}

// source is one package: its files, constants, functions and aliases.
type source struct {
	path      string
	files     []*sourceFile
	constants map[string]declared
	aliases   map[string]declared
	functions map[string]*function
	// problems names the structs that have a code and a message, with the
	// prefixes of these fields, such as Error for ErrorCode and ErrorMessage.
	problems map[string][]string
}

type sourceFile struct {
	pkg     *source
	name    string
	imports map[string]string
	syntax  *ast.File
}

// declared is an expression together with the file whose imports it uses.
type declared struct {
	file  *sourceFile
	value ast.Expr
}

type function struct {
	file   *sourceFile
	name   string
	params []string
	body   *ast.BlockStmt
	values locals
	// closures holds the functions that are assigned to variables.
	closures map[*ast.FuncLit]*function
	// builds describes the errors whose code is a parameter, by its position.
	builds map[int]*built
}

// built holds the parameters that become the status and the message of an
// error, or -1, and the fixed values used instead.
type built struct {
	status, text int
	statuses     map[int]bool
	texts        map[string]bool
}

type program struct {
	files    *token.FileSet
	packages map[string]*source
	codes    map[string]*found
	missing  map[string]bool
}

type found struct {
	status   map[int]bool
	messages map[string]bool
}

func collect(root string) ([]errorCode, []string, error) {
	p := &program{files: token.NewFileSet(), packages: map[string]*source{}}
	if err := p.parse(root); err != nil {
		return nil, nil, err
	}
	// A function that passes a parameter on as the code builds errors too. Repeat
	// until no further function is found.
	for changed := true; changed; {
		changed = false
		p.codes, p.missing = map[string]*found{}, map[string]bool{}
		for _, pkg := range p.packages {
			for _, fn := range pkg.functions {
				changed = p.inspect(fn) || changed
				for _, closure := range fn.closures {
					changed = p.inspect(closure) || changed
				}
			}
		}
	}
	result := make([]errorCode, 0, len(p.codes))
	for code, entry := range p.codes {
		// Empty lists are written as [], not as null.
		status := slices.AppendSeq([]int{}, maps.Keys(entry.status))
		messages := slices.AppendSeq([]string{}, maps.Keys(entry.messages))
		slices.Sort(status)
		slices.Sort(messages)
		result = append(result, errorCode{Code: code, Status: status, Messages: messages})
	}
	slices.SortFunc(result, func(a, b errorCode) int { return cmp.Compare(a.Code, b.Code) })
	return result, slices.Sorted(maps.Keys(p.missing)), nil
}

func (p *program) parse(root string) error {
	return filepath.WalkDir(filepath.Join(root, "internal"), func(name string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			return err
		}
		syntax, err := parser.ParseFile(p.files, name, nil, parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		relative, err := filepath.Rel(root, filepath.Dir(name))
		if err != nil {
			return err
		}
		pkg := p.packages[modulePath+filepath.ToSlash(relative)]
		if pkg == nil {
			pkg = &source{path: modulePath + filepath.ToSlash(relative), constants: map[string]declared{}, aliases: map[string]declared{}, functions: map[string]*function{}, problems: map[string][]string{}}
			p.packages[pkg.path] = pkg
		}
		file := &sourceFile{pkg: pkg, name: filepath.ToSlash(filepath.Join(relative, filepath.Base(name))), imports: map[string]string{}, syntax: syntax}
		pkg.files = append(pkg.files, file)
		for _, spec := range syntax.Imports {
			target, err := strconv.Unquote(spec.Path.Value)
			if err != nil {
				return err
			}
			alias := path.Base(target)
			if spec.Name != nil {
				alias = spec.Name.Name
			}
			file.imports[alias] = target
		}
		for _, decl := range syntax.Decls {
			switch decl := decl.(type) {
			case *ast.GenDecl:
				file.declare(decl)
			case *ast.FuncDecl:
				if decl.Body != nil {
					fn := newFunction(file, decl)
					pkg.functions[fn.name] = fn
				}
			}
		}
		return nil
	})
}

// problemPrefixes are the prefixes of the code and message fields. A result
// that can also warn names them ErrorCode and WarningCode.
var problemPrefixes = []string{"", "Error", "Warning"}

// declare records the package constants and the variables and types that only
// rename something.
func (file *sourceFile) declare(decl *ast.GenDecl) {
	for _, spec := range decl.Specs {
		switch spec := spec.(type) {
		case *ast.TypeSpec:
			if spec.Assign.IsValid() {
				file.pkg.aliases[spec.Name.Name] = declared{file, spec.Type}
			}
			if fields, ok := spec.Type.(*ast.StructType); ok {
				texts := map[string]bool{}
				for _, field := range fields.Fields.List {
					if kind, ok := field.Type.(*ast.Ident); ok && kind.Name == "string" {
						for _, name := range field.Names {
							texts[name.Name] = true
						}
					}
				}
				for _, prefix := range problemPrefixes {
					if texts[prefix+"Code"] && texts[prefix+"Message"] {
						file.pkg.problems[spec.Name.Name] = append(file.pkg.problems[spec.Name.Name], prefix)
					}
				}
			}
		case *ast.ValueSpec:
			for i, name := range spec.Names {
				if i >= len(spec.Values) {
					break
				}
				if decl.Tok == token.CONST {
					file.pkg.constants[name.Name] = declared{file, spec.Values[i]}
				} else {
					file.pkg.aliases[name.Name] = declared{file, spec.Values[i]}
				}
			}
		}
	}
}

func newFunction(file *sourceFile, decl *ast.FuncDecl) *function {
	fn := &function{file: file, name: decl.Name.Name, params: parameters(decl.Type), body: decl.Body, closures: map[*ast.FuncLit]*function{},
		builds: map[int]*built{}}
	if decl.Recv != nil && len(decl.Recv.List) == 1 {
		receiver := decl.Recv.List[0].Type
		if star, ok := receiver.(*ast.StarExpr); ok {
			receiver = star.X
		}
		if name, ok := receiver.(*ast.Ident); ok {
			fn.name = name.Name + "." + fn.name
		}
	}
	fn.values = assignments(fn.body)
	for _, values := range fn.values {
		for _, from := range values {
			if literal, ok := from.value.(*ast.FuncLit); ok {
				fn.closures[literal] = &function{file: file, params: parameters(literal.Type), body: literal.Body, values: fn.values, closures: fn.closures,
					builds: map[int]*built{}}
			}
		}
	}
	return fn
}

func parameters(kind *ast.FuncType) (names []string) {
	for _, field := range kind.Params.List {
		if len(field.Names) == 0 {
			names = append(names, "")
		}
		for _, name := range field.Names {
			names = append(names, name.Name)
		}
	}
	return names
}

// locals holds the values that a function assigns to its variables.
type locals map[string][]assigned

// assigned is a value, or one result of a call.
type assigned struct {
	value  ast.Expr
	result int
}

func assignments(body *ast.BlockStmt) locals {
	values := locals{}
	ast.Inspect(body, func(node ast.Node) bool {
		switch node := node.(type) {
		case *ast.AssignStmt:
			for i, target := range node.Lhs {
				if name, ok := target.(*ast.Ident); ok && len(node.Lhs) == len(node.Rhs) {
					values[name.Name] = append(values[name.Name], assigned{node.Rhs[i], 0})
				} else if ok {
					values[name.Name] = append(values[name.Name], assigned{node.Rhs[0], i})
				}
			}
		case *ast.ValueSpec:
			for i, name := range node.Names {
				if i < len(node.Values) {
					values[name.Name] = append(values[name.Name], assigned{node.Values[i], 0})
				}
			}
		}
		return true
	})
	return values
}

// inspect records the errors that a function builds. It reports whether the
// function turned out to build them from its own parameters.
func (p *program) inspect(fn *function) bool {
	changed := false
	record := func(at ast.Node, code, status, text ast.Expr, statuses map[int]bool, texts map[string]bool) {
		scope := scope{p, fn, 0}
		codes, codeParam, known := scope.text(code)
		if !known {
			p.missing[p.files.Position(at.Pos()).String()] = true
		}
		numbers, statusParam := maps.Clone(statuses), -1
		if status != nil {
			numbers, statusParam = scope.number(status)
		}
		messages, textParam := slices.Collect(maps.Keys(texts)), -1
		if text != nil {
			messages, textParam, _ = scope.text(text)
		}
		for _, code := range codes {
			if code == "" {
				continue
			}
			entry := p.codes[code]
			if entry == nil {
				entry = &found{status: map[int]bool{}, messages: map[string]bool{}}
				p.codes[code] = entry
			}
			maps.Copy(entry.status, numbers)
			for _, message := range messages {
				entry.messages[message] = true
			}
		}
		if codeParam < 0 {
			return
		}
		// Every value only grows, so the repetition ends.
		to := fn.builds[codeParam]
		if to == nil {
			to = &built{status: -1, text: -1, statuses: map[int]bool{}, texts: map[string]bool{}}
			fn.builds[codeParam], changed = to, true
		}
		before := [...]int{to.status, to.text, len(to.statuses), len(to.texts)}
		to.status, to.text = max(to.status, statusParam), max(to.text, textParam)
		maps.Copy(to.statuses, numbers)
		for _, message := range messages {
			to.texts[message] = true
		}
		changed = changed || before != [...]int{to.status, to.text, len(to.statuses), len(to.texts)}
	}
	ast.Inspect(fn.body, func(node ast.Node) bool {
		switch node := node.(type) {
		case *ast.FuncLit:
			return fn.closures[node] == nil
		case *ast.CompositeLit:
			if kind, prefixes := p.problem(fn.file, node); kind != "" && kind != bodyType {
				fields := keyed(node)
				status := fields["Status"]
				if kind != errorType && kind != responseType {
					status = nil
				}
				for _, prefix := range prefixes {
					if code := fields[prefix+"Code"]; code != nil {
						record(node, code, status, fields[prefix+"Message"], nil, nil)
					}
				}
			}
		case *ast.AssignStmt:
			if code, messages := assignedProblem(fn, node); code != nil {
				for _, message := range messages {
					record(node, code, nil, message, nil, nil)
				}
			}
		case *ast.CallExpr:
			if selector, ok := node.Fun.(*ast.SelectorExpr); ok && selector.Sel.Name == "JSON" && len(node.Args) == 2 {
				if body, ok := node.Args[1].(*ast.CompositeLit); ok {
					if kind, _ := p.problem(fn.file, body); kind == bodyType {
						fields := keyed(body)
						record(node, fields["Code"], node.Args[0], fields["Message"], nil, nil)
					}
				}
				return true
			}
			for _, target := range p.callees(fn, node.Fun, 0) {
				argument := func(index int) ast.Expr {
					if index < 0 || index >= len(node.Args) {
						return nil
					}
					return node.Args[index]
				}
				for position, from := range target.builds {
					if code := argument(position); code != nil {
						record(node, code, argument(from.status), argument(from.text), from.statuses, from.texts)
					}
				}
			}
		}
		return true
	})
	return changed
}

// problem returns the type of a literal that has a code and a message, and the
// prefixes of these fields.
func (p *program) problem(file *sourceFile, literal *ast.CompositeLit) (string, []string) {
	if literal.Type == nil {
		return "", nil
	}
	kind := p.typeName(file, literal.Type, 0)
	at := strings.LastIndexByte(kind, '.')
	if at < 0 || p.packages[kind[:at]] == nil || len(p.packages[kind[:at]].problems[kind[at+1:]]) == 0 {
		return "", nil
	}
	return kind, p.packages[kind[:at]].problems[kind[at+1:]]
}

// assignedProblem returns the code that a statement assigns to a result, and
// the messages that the function assigns to the same result before its next
// code. Without a message the field belongs to something else, such as a log.
func assignedProblem(fn *function, node *ast.AssignStmt) (code ast.Expr, messages []ast.Expr) {
	field := func(node *ast.AssignStmt) (owner, name string) {
		if len(node.Lhs) == 1 && len(node.Rhs) == 1 && node.Tok == token.ASSIGN {
			if target, ok := node.Lhs[0].(*ast.SelectorExpr); ok {
				return types.ExprString(target.X), target.Sel.Name
			}
		}
		return "", ""
	}
	owner, name := field(node)
	prefix, ok := strings.CutSuffix(name, "Code")
	if !ok || prefix == "" || !slices.Contains(problemPrefixes, prefix) {
		return nil, nil
	}
	next := fn.body.End()
	ast.Inspect(fn.body, func(other ast.Node) bool {
		if other, ok := other.(*ast.AssignStmt); ok && other.Pos() > node.Pos() && other.Pos() < next {
			if target, field := field(other); target == owner && field == name {
				next = other.Pos()
			} else if target == owner && field == prefix+"Message" {
				messages = append(messages, other.Rhs[0])
			}
		}
		return true
	})
	return node.Rhs[0], messages
}

func keyed(literal *ast.CompositeLit) map[string]ast.Expr {
	fields := map[string]ast.Expr{}
	for _, element := range literal.Elts {
		if pair, ok := element.(*ast.KeyValueExpr); ok {
			if key, ok := pair.Key.(*ast.Ident); ok {
				fields[key.Name] = pair.Value
			}
		}
	}
	return fields
}

// typeName resolves a type to its package path and name.
func (p *program) typeName(file *sourceFile, expr ast.Expr, depth int) string {
	if depth > 4 {
		return ""
	}
	switch expr := expr.(type) {
	case *ast.StarExpr:
		return p.typeName(file, expr.X, depth+1)
	case *ast.Ident:
		if alias, ok := file.pkg.aliases[expr.Name]; ok {
			return p.typeName(alias.file, alias.value, depth+1)
		}
		return file.pkg.path + "." + expr.Name
	case *ast.SelectorExpr:
		if name, ok := expr.X.(*ast.Ident); ok && file.imports[name.Name] != "" {
			if pkg := p.packages[file.imports[name.Name]]; pkg != nil {
				if alias, ok := pkg.aliases[expr.Sel.Name]; ok {
					return p.typeName(alias.file, alias.value, depth+1)
				}
			}
			return file.imports[name.Name] + "." + expr.Sel.Name
		}
	}
	return ""
}

// errorHook stands for the WriteError functions that the HTTP handlers receive as
// a field or a parameter. They take the context, the status, the code and the
// message.
var errorHook = &function{builds: map[int]*built{2: {status: 1, text: 3}}}

// callees finds the functions that build errors behind a call. Methods are
// matched by name, because the types of variables are not known.
func (p *program) callees(fn *function, expr ast.Expr, depth int) []*function {
	named := func(pkg *source, name string) []*function {
		if pkg == nil {
			return nil
		}
		if target := pkg.functions[name]; target != nil && len(target.builds) > 0 {
			return []*function{target}
		}
		if alias, ok := pkg.aliases[name]; ok && depth < 4 {
			return p.callees(&function{file: alias.file}, alias.value, depth+1)
		}
		return nil
	}
	switch expr := expr.(type) {
	case *ast.Ident:
		if local := fn.values[expr.Name]; len(local) == 1 && depth < 4 {
			if literal, ok := local[0].value.(*ast.FuncLit); ok {
				if closure := fn.closures[literal]; len(closure.builds) > 0 {
					return []*function{closure}
				}
				return nil
			}
			return p.callees(fn, local[0].value, depth+1)
		} else if local != nil {
			return nil
		} else if slices.Contains(fn.params, expr.Name) {
			if strings.EqualFold(expr.Name, "WriteError") {
				return []*function{errorHook}
			}
			return nil
		}
		return named(fn.file.pkg, expr.Name)
	case *ast.SelectorExpr:
		if expr.Sel.Name == "WriteError" {
			return []*function{errorHook}
		}
		if name, ok := expr.X.(*ast.Ident); ok && fn.values[name.Name] == nil && !slices.Contains(fn.params, name.Name) {
			if target := fn.file.imports[name.Name]; target != "" {
				return named(p.packages[target], expr.Sel.Name)
			}
		}
		var methods []*function
		for name, target := range fn.file.pkg.functions {
			if len(target.builds) > 0 && strings.HasSuffix(name, "."+expr.Sel.Name) {
				methods = append(methods, target)
			}
		}
		return methods
	}
	return nil
}

// scope evaluates expressions inside one function.
type scope struct {
	p     *program
	fn    *function
	depth int
}

// text returns the constant texts of an expression, the parameter that it
// passes on, or -1, and whether nothing else can appear.
func (s scope) text(expr ast.Expr) (values []string, param int, known bool) {
	if s.depth > 8 {
		return nil, -1, false
	}
	s.depth++
	switch expr := expr.(type) {
	case *ast.ParenExpr:
		return s.text(expr.X)
	case *ast.BasicLit:
		value, err := strconv.Unquote(expr.Value)
		return []string{value}, -1, err == nil && expr.Kind == token.STRING
	case *ast.BinaryExpr:
		left, _, leftKnown := s.text(expr.X)
		right, _, rightKnown := s.text(expr.Y)
		if expr.Op != token.ADD || !leftKnown || !rightKnown || len(left) != 1 || len(right) != 1 {
			return nil, -1, false
		}
		return []string{left[0] + right[0]}, -1, true
	case *ast.Ident:
		param := slices.Index(s.fn.params, expr.Name)
		local, known := s.fn.values[expr.Name], true
		for _, from := range local {
			found, _, ok := s.text(from.value)
			if call, isCall := from.value.(*ast.CallExpr); isCall {
				found, ok = s.results(call, from.result)
			}
			values, known = append(values, found...), known && ok
		}
		if param >= 0 || local != nil {
			return values, param, known
		}
		if constant, ok := s.fn.file.pkg.constants[expr.Name]; ok {
			return scope{s.p, &function{file: constant.file}, s.depth}.text(constant.value)
		}
	case *ast.CallExpr:
		values, known := s.results(expr, 0)
		return values, -1, known
	case *ast.SelectorExpr:
		if expr.Sel.Name == "Code" {
			// The code of another problem was recorded where that problem was built.
			return nil, -1, true
		}
		if name, ok := expr.X.(*ast.Ident); ok {
			if pkg := s.p.packages[s.fn.file.imports[name.Name]]; pkg != nil {
				if constant, ok := pkg.constants[expr.Sel.Name]; ok {
					return scope{s.p, &function{file: constant.file}, s.depth}.text(constant.value)
				}
			}
		}
	}
	return nil, -1, false
}

// results returns the constant texts that a function of this module returns at
// one position.
func (s scope) results(call *ast.CallExpr, position int) (values []string, known bool) {
	var target *function
	switch callee := call.Fun.(type) {
	case *ast.Ident:
		target = s.fn.file.pkg.functions[callee.Name]
	case *ast.SelectorExpr:
		if name, ok := callee.X.(*ast.Ident); ok {
			if pkg := s.p.packages[s.fn.file.imports[name.Name]]; pkg != nil {
				target = pkg.functions[callee.Sel.Name]
			}
		}
	}
	if target == nil {
		return nil, false
	}
	known = true
	ast.Inspect(target.body, func(node ast.Node) bool {
		switch node := node.(type) {
		case *ast.FuncLit:
			return false
		case *ast.ReturnStmt:
			if position >= len(node.Results) {
				known = false
				return false
			}
			found, param, ok := scope{s.p, target, s.depth}.text(node.Results[position])
			values, known = append(values, found...), known && ok && param < 0
		}
		return true
	})
	return values, known
}

// number returns the constant HTTP statuses of an expression and the parameter
// that it passes on, or -1.
func (s scope) number(expr ast.Expr) (map[int]bool, int) {
	values := map[int]bool{}
	if s.depth > 8 {
		return values, -1
	}
	s.depth++
	switch expr := expr.(type) {
	case *ast.BasicLit:
		if value, err := strconv.Atoi(expr.Value); err == nil {
			values[value] = true
		}
	case *ast.Ident:
		for _, from := range s.fn.values[expr.Name] {
			found, _ := s.number(from.value)
			maps.Copy(values, found)
		}
		if constant, ok := s.fn.file.pkg.constants[expr.Name]; ok && len(values) == 0 {
			return scope{s.p, &function{file: constant.file}, s.depth}.number(constant.value)
		}
		return values, slices.Index(s.fn.params, expr.Name)
	case *ast.SelectorExpr:
		name, ok := expr.X.(*ast.Ident)
		if !ok {
			break
		}
		if s.fn.file.imports[name.Name] == "net/http" {
			if value, ok := httpStatuses[expr.Sel.Name]; ok {
				values[value] = true
			}
		} else if pkg := s.p.packages[s.fn.file.imports[name.Name]]; pkg != nil {
			if constant, ok := pkg.constants[expr.Sel.Name]; ok {
				return scope{s.p, &function{file: constant.file}, s.depth}.number(constant.value)
			}
		}
	}
	return values, -1
}

// httpStatuses maps the names of the constants in net/http to their values.
var httpStatuses = map[string]int{
	"StatusBadRequest": http.StatusBadRequest, "StatusUnauthorized": http.StatusUnauthorized, "StatusForbidden": http.StatusForbidden,
	"StatusNotFound": http.StatusNotFound, "StatusMethodNotAllowed": http.StatusMethodNotAllowed, "StatusConflict": http.StatusConflict,
	"StatusGone": http.StatusGone, "StatusPreconditionFailed": http.StatusPreconditionFailed, "StatusRequestEntityTooLarge": http.StatusRequestEntityTooLarge,
	"StatusUnsupportedMediaType": http.StatusUnsupportedMediaType, "StatusRequestedRangeNotSatisfiable": http.StatusRequestedRangeNotSatisfiable,
	"StatusUnprocessableEntity": http.StatusUnprocessableEntity, "StatusTooManyRequests": http.StatusTooManyRequests,
	"StatusInternalServerError": http.StatusInternalServerError, "StatusBadGateway": http.StatusBadGateway,
	"StatusServiceUnavailable": http.StatusServiceUnavailable, "StatusGatewayTimeout": http.StatusGatewayTimeout,
}
