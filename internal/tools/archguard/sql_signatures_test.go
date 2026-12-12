package archguard

import (
	"errors"
	"fmt"
	"path"
	"strings"
	"testing"
)

// Exercise the same declarations through both policies. Each probe compiles,
// so a missing method or a type error cannot satisfy a rejection assertion.
func TestSQLSignatures(t *testing.T) {
	const module = "ones.local/backend"
	root := fixtureModuleRoot(t, module)
	const (
		forbidden   = "cannot execute SQL directly"
		opaque      = "opaque SQL execution path"
		methodValue = "opaque SQL method value Exec"
	)
	tests := map[string]struct{ body, entry, owner string }{
		"concrete":         {`c.Exec(ctx, "SELECT 1").Close()`, forbidden, ""},
		"structural":       {`q.Exec(ctx, "SEL"+"ECT 1").Close()`, forbidden, ""},
		"expression":       {`reviewExec.Exec(q,ctx, "SELECT 1").Close()`, forbidden, ""},
		"method_value":     {`f:=q.Exec;f(ctx,"SELECT 1").Close()`, methodValue, methodValue},
		"alias":            {`f:=q.Exec;alias:=f;alias(ctx,"SELECT 1").Close()`, methodValue, methodValue},
		"expr_alias":       {`f:=reviewExec.Exec;f(q,ctx,"SELECT 1").Close()`, methodValue, methodValue},
		"status":           {`f:=c.ParameterStatus; alias:=f; _=alias("server_version")`, "", ""},
		"unrelated":        {`var x other; _=x.Exec; x.Exec(ctx,"value");x.ExecParams(1,2,3,4,5);x.Raw(func() {})`, "", ""},
		"unknown":          {`q.Exec(ctx,statement)`, forbidden, "opaque SQL statement"},
		"cross_owner":      {`q.Exec(ctx,"DELETE FROM tenants")`, forbidden, "cannot delete tenants"},
		"prepare":          {`q.Prepare(ctx,"stmt","SELECT 1",nil)`, forbidden, ""},
		"raw":              {`var r interface{Raw(func(any)error)error}=conn;r.Raw(func(any)error{return nil})`, forbidden, opaque},
		"prepared_stmt":    {`var r interface{Exec(...any)(sql.Result,error)}=stmt;r.Exec("SELECT 1")`, forbidden, opaque},
		"exec_statement":   {`q.ExecStatement(ctx,nil,nil,nil,nil)`, forbidden, opaque},
		"batch":            {`q.ExecBatch(ctx,batch)`, forbidden, opaque},
		"batch_params":     {`b.ExecParams("DELETE FROM tenants",nil,nil,nil,nil)`, forbidden, "cannot delete tenants"},
		"batch_prepared":   {`b.ExecPrepared("stmt",nil,nil,nil)`, forbidden, opaque},
		"queue":            {`var r interface{Queue(string,...any)*pgx.QueuedQuery}=queue;r.Queue("SELECT 1")`, forbidden, ""},
		"copy":             {`tx.CopyFrom(ctx,pgx.Identifier{"file_objects"},nil,nil)`, forbidden, ""},
		"copy_cross_owner": {`tx.CopyFrom(ctx,pgx.Identifier{"tenants"},nil,nil)`, forbidden, "cannot CopyFrom tenants"},
		"send_batch":       {`tx.SendBatch(ctx,queue)`, forbidden, opaque},
	}
	const declarations = `
import (
    "context"
    driver "github.com/jackc/pgx/v5/pgconn"
)
type reviewExec interface {
    Exec(context.Context,string)*driver.MultiResultReader
    Prepare(context.Context,string,string,[]uint32)(*driver.StatementDescription,error)
    ExecStatement(context.Context,*driver.StatementDescription,[][]byte,[]int16,[]int16)*driver.ResultReader
    ExecBatch(context.Context,*driver.Batch)*driver.MultiResultReader
}
type reviewBatch interface {
    ExecParams(string,[][]byte,[]uint32,[]int16,[]int16)
    ExecPrepared(string,[][]byte,[]int16,[]int16)
}
type other interface {
    Exec(context.Context,string)string
    ExecParams(int,int,int,int,int)
    Raw(func())error
}
`
	const probe = `package %s
import (
    "context"
    "database/sql"
    "github.com/jackc/pgx/v5"
    driver "github.com/jackc/pgx/v5/pgconn"
)
func test_%s(ctx context.Context,c *driver.PgConn, statement string, conn *sql.Conn, stmt *sql.Stmt,
    batch *driver.Batch,queue *pgx.Batch,tx pgx.Tx) {
    var q reviewExec=c
    var b reviewBatch=batch
    _,_=q,b
    %s
}
`
	const entry = "internal/api"
	const owner = "internal/platform/files"
	for dir, name := range map[string]string{entry: "api", owner: "files"} {
		writePackageFixture(t, root, dir+"/types.go", "package "+name+"\n"+declarations)
		for id, tc := range tests {
			writePackageFixture(t, root, dir+"/"+id+".go", fmt.Sprintf(probe, name, id, tc.body))
		}
	}
	registry := writeRegistry{owners: map[string]string{"tenants": "identity", "file_objects": "platform"}}
	checked := 0
	for _, f := range loadFixtureFiles(t, root, false) {
		dir := path.Dir(f.path)
		id := strings.TrimSuffix(path.Base(f.path), ".go")
		if id == "types" {
			continue
		}
		policy, ok := classifyPackage(dir)
		if !ok {
			t.Fatal(dir)
		}
		unit := ManagedPackage{ImportPath: f.pkg.PkgPath, SQLMode: policy.sql, Owner: policy.owner}
		checked++
		tc := tests[id]
		want := tc.entry
		if dir == owner {
			want = tc.owner
		}
		t.Run(dir+"/"+id, func(t *testing.T) {
			for phase, err := range map[string]error{
				"current": errors.Join(checkSQLFile(root, f.pkg, f.file, unit, registry, nil)...),
				"target":  checkTargetFile(root, module, dir, productionImport, f.pkg, f.file, registry, nil, nil),
			} {
				if want == "" && err != nil || want != "" && (err == nil || !strings.Contains(err.Error(), want)) {
					t.Errorf("%s: expected %q, got %v", phase, want, err)
				}
			}
		})
	}
	if checked != len(tests)*2 {
		t.Fatalf("checked %d files, expected %d", checked, len(tests)*2)
	}
}
