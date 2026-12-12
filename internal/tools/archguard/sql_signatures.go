package archguard

import "go/types"

const (
	pgxImport    = "github.com/jackc/pgx/v5"
	pgconnImport = pgxImport + "/pgconn"
)

// A method keeps its signature when selected through a structural interface.
// Key on the method and first result, never on the spelling of the receiver.
// Driver operations with no database-specific result carry a parameter check
// instead. A prepared statement or a batch executor cannot prove a SQL string
// at the call site and must fail closed.
type sqlSignature struct {
	result string
	sink   sqlSink
	match  func(*types.Signature) bool
}

var sqlSignatures = map[string][]sqlSignature{
	"Exec": {
		{"database/sql.Result", sqlSink{sqlTextSink, 0}, nil},
		{"database/sql/driver.Result", sqlSink{sqlTextSink, 0}, nil},
		{pgconnImport + ".CommandTag", sqlSink{sqlTextSink, 1}, nil},
		{pgconnImport + ".MultiResultReader", sqlSink{sqlTextSink, 1}, nil},
	},
	"ExecContext": {
		{"database/sql.Result", sqlSink{sqlTextSink, 1}, nil},
		{"database/sql/driver.Result", sqlSink{sqlTextSink, 1}, nil},
	},
	"Query": {
		{"database/sql.Rows", sqlSink{sqlTextSink, 0}, nil},
		{"database/sql/driver.Rows", sqlSink{sqlTextSink, 0}, nil},
		{pgxImport + ".Rows", sqlSink{sqlTextSink, 1}, nil},
	},
	"QueryContext": {
		{"database/sql.Rows", sqlSink{sqlTextSink, 1}, nil},
		{"database/sql/driver.Rows", sqlSink{sqlTextSink, 1}, nil},
	},
	"QueryRow": {
		{"database/sql.Row", sqlSink{sqlTextSink, 0}, nil},
		{pgxImport + ".Row", sqlSink{sqlTextSink, 1}, nil},
	},
	"QueryRowContext": {{"database/sql.Row", sqlSink{sqlTextSink, 1}, nil}},
	"Prepare": {
		{"database/sql.Stmt", sqlSink{sqlTextSink, 0}, nil},
		{"database/sql/driver.Stmt", sqlSink{sqlTextSink, 0}, nil},
		{pgconnImport + ".StatementDescription", sqlSink{sqlTextSink, 2}, nil},
	},
	"PrepareContext": {
		{"database/sql.Stmt", sqlSink{sqlTextSink, 1}, nil},
		{"database/sql/driver.Stmt", sqlSink{sqlTextSink, 1}, nil},
	},
	"Stmt":        {{"database/sql.Stmt", sqlSink{opaqueSQLSink, 0}, nil}},
	"StmtContext": {{"database/sql.Stmt", sqlSink{opaqueSQLSink, 0}, nil}},
	"Raw":         {{"", sqlSink{opaqueSQLSink, 0}, rawConnectionCallback}},
	"Queue":       {{pgxImport + ".QueuedQuery", sqlSink{sqlTextSink, 0}, nil}},
	"SendBatch":   {{pgxImport + ".BatchResults", sqlSink{opaqueSQLSink, 0}, nil}},
	"CopyFrom": {
		{"", sqlSink{sqlCopyTargetSink, 1}, func(s *types.Signature) bool {
			return s.Params().Len() > 1 && qualifiedType(s.Params().At(1).Type()) == pgxImport+".Identifier"
		}},
		{pgconnImport + ".CommandTag", sqlSink{sqlTextSink, 2}, nil},
	},
	"CopyTo": {{pgconnImport + ".CommandTag", sqlSink{sqlTextSink, 2}, nil}},
	"ExecParams": {
		{pgconnImport + ".ResultReader", sqlSink{sqlTextSink, 1}, nil},
		{"", sqlSink{sqlTextSink, 0}, batchParams},
	},
	"ExecPrepared": {
		{pgconnImport + ".ResultReader", sqlSink{opaqueSQLSink, 0}, nil},
		{"", sqlSink{opaqueSQLSink, 0}, batchPrepared},
	},
	"ExecStatement": {
		{pgconnImport + ".ResultReader", sqlSink{opaqueSQLSink, 0}, nil},
		{"", sqlSink{opaqueSQLSink, 0}, batchStatement},
	},
	"ExecBatch":          {{pgconnImport + ".MultiResultReader", sqlSink{opaqueSQLSink, 0}, nil}},
	"StartPipeline":      {{pgconnImport + ".Pipeline", sqlSink{opaqueSQLSink, 0}, nil}},
	"SendPrepare":        {{"", sqlSink{opaqueSQLSink, 0}, pipelinePrepare}},
	"SendQueryParams":    {{"", sqlSink{opaqueSQLSink, 0}, batchParams}},
	"SendQueryPrepared":  {{"", sqlSink{opaqueSQLSink, 0}, batchPrepared}},
	"SendQueryStatement": {{"", sqlSink{opaqueSQLSink, 0}, batchStatement}},
	"Frontend":           {{pgxImport + "/pgproto3.Frontend", sqlSink{opaqueSQLSink, 0}, nil}},
	"Hijack":             {{pgconnImport + ".HijackedConn", sqlSink{opaqueSQLSink, 0}, nil}},
	"Conn":               {{"net.Conn", sqlSink{opaqueSQLSink, 0}, nil}},
}

// pgconn.Batch and pgconn.Pipeline mutators return nothing. Compare their
// parameter types, including aliases, so unrelated methods stay unclassified.
var (
	bindValues      = types.NewSlice(types.NewSlice(types.Typ[types.Byte]))
	bindFormats     = types.NewSlice(types.Typ[types.Int16])
	bindOIDs        = types.NewSlice(types.Typ[types.Uint32])
	batchParams     = voidMethod(types.Typ[types.String], bindValues, bindOIDs, bindFormats, bindFormats)
	batchPrepared   = voidMethod(types.Typ[types.String], bindValues, bindFormats, bindFormats)
	pipelinePrepare = voidMethod(types.Typ[types.String], types.Typ[types.String], bindOIDs)
)

func voidMethod(params ...types.Type) func(*types.Signature) bool {
	return func(s *types.Signature) bool {
		if s.Results().Len() != 0 || s.Params().Len() != len(params) || s.Variadic() {
			return false
		}
		for i, t := range params {
			if !types.Identical(t, s.Params().At(i).Type()) {
				return false
			}
		}
		return true
	}
}

func batchStatement(s *types.Signature) bool {
	if s.Params().Len() != 4 {
		return false
	}
	stmt := s.Params().At(0).Type()
	return qualifiedType(stmt) == pgconnImport+".StatementDescription" &&
		voidMethod(stmt, bindValues, bindFormats, bindFormats)(s)
}

func rawConnectionCallback(s *types.Signature) bool {
	if s.Params().Len() != 1 || s.Results().Len() != 1 || !types.Identical(s.Results().At(0).Type(), types.Universe.Lookup("error").Type()) {
		return false
	}
	callback, ok := s.Params().At(0).Type().Underlying().(*types.Signature)
	return ok && callback.Params().Len() == 1 && callback.Results().Len() == 1 &&
		types.Identical(callback.Params().At(0).Type(), types.Universe.Lookup("any").Type()) &&
		types.Identical(callback.Results().At(0).Type(), types.Universe.Lookup("error").Type())
}

func resolveSQLSink(selection *types.Selection) sqlSink {
	if selection == nil {
		return sqlSink{}
	}
	method, ok := selection.Obj().(*types.Func)
	if !ok {
		return sqlSink{}
	}
	signatures := sqlSignatures[method.Name()]
	if len(signatures) == 0 {
		return sqlSink{}
	}
	sig := method.Signature()
	var result string
	if sig.Results().Len() > 0 {
		result = qualifiedType(sig.Results().At(0).Type())
	}
	for _, model := range signatures {
		if model.result != result || model.match != nil && !model.match(sig) {
			continue
		}
		sink := model.sink
		if sink.kind == sqlTextSink && (sink.argument >= sig.Params().Len() || !types.Identical(sig.Params().At(sink.argument).Type(), types.Typ[types.String])) {
			return sqlSink{kind: opaqueSQLSink}
		}
		if selection.Kind() == types.MethodExpr {
			sink.argument++
		}
		return sink
	}
	return sqlSink{}
}
