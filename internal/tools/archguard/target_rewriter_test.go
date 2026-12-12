package archguard

import (
	"errors"
	"path"
	"strings"
	"testing"
)

func TestTargetQueryRewriterAndToolSQL(t *testing.T) {
	const module = "ones.local/backend"
	root := fixtureModuleRoot(t, module)
	const (
		current = "internal/app/query/search"
		target  = "internal/modules/search/query"
		tool    = "internal/tools/bench"
		imports = `import ("context"; "database/sql"; "github.com/jackc/pgx/v5")
`
	)
	type sample struct{ body, want string }
	query := map[string]sample{
		"probe": {imports + `
type probeRewriter struct{}
func (probeRewriter) RewriteQuery(context.Context, *pgx.Conn, string, []any) (string, []any, error) {
	return "DELETE FROM records", nil, nil
}
func probeRewrite(ctx context.Context, tx *sql.Tx) {
	tx.QueryContext(ctx, "SELECT 1", probeRewriter{})
}`, "type probeRewriter implements forbidden pgx.QueryRewriter\nSQL argument 3 implements forbidden pgx.QueryRewriter"},
		"pointer": {`import ("context"; "github.com/jackc/pgx/v5")
type ptr struct{}
func (*ptr) RewriteQuery(context.Context, *pgx.Conn, string, []any) (string, []any, error) {return "",nil,nil}`, "type ptr implements forbidden"},
		"embedded": {`import "github.com/jackc/pgx/v5"
type wrapper struct{ pgx.NamedArgs }`, "type wrapper implements forbidden"},
		"named": {imports + `func named(ctx context.Context, tx *sql.Tx) { tx.QueryContext(ctx,"SELECT 1",pgx.NamedArgs{}) }`, "SQL argument 3: forbidden pgx.NamedArgs"},
		"strict": {`import "github.com/jackc/pgx/v5"
func strict(b *pgx.Batch) { b.Queue("SELECT 1",pgx.StrictNamedArgs{}) }`, "SQL argument 2: forbidden pgx.StrictNamedArgs"},
		"interface": {imports + `func apply(ctx context.Context, tx *sql.Tx, r pgx.QueryRewriter) { tx.QueryContext(ctx,"SELECT 1",r) }`, "SQL argument 3 implements forbidden"},
		"unrelated": {imports + `type other struct{}
func (other) RewriteQuery(context.Context, *pgx.Conn, string, []string) (string, []any, error) {return "",nil,nil}
func normal(ctx context.Context, tx *sql.Tx) { tx.QueryContext(ctx,"SELECT $1",other{}) }`, ""},
		"double_pointer": {imports + `type double struct{}
func (double) RewriteQuery(context.Context, **pgx.Conn, string, []any) (string, []any, error) {return "",nil,nil}
func pass(ctx context.Context, tx *sql.Tx) { tx.QueryContext(ctx,"SELECT $1",double{}) }`, ""},
	}
	tools := map[string]sample{
		"direct": {`import "database/sql"
func direct(db *sql.DB, q string){ db.Query(q) }`, ""},
		"value": {`import "database/sql"
func value(db *sql.DB, q string){ run:=db.Query; run(q) }`, ""},
	}
	for dir, name := range map[string]string{current: "search", target: "searchquery", tool: "bench"} {
		cases := query
		if dir == tool {
			cases = tools
		}
		for id, tc := range cases {
			writePackageFixture(t, root, dir+"/"+id+".go", "package "+name+"\n"+tc.body)
		}
	}
	checked := 0
	for _, f := range loadFixtureFiles(t, root, false) {
		dir := path.Dir(f.path)
		id := strings.TrimSuffix(path.Base(f.path), ".go")
		tc := query[id]
		if dir == tool {
			tc = tools[id]
		}
		check := func(phase string, err error) {
			checked++
			t.Run(phase+"/"+dir+"/"+id, func(t *testing.T) {
				if tc.want == "" {
					if err != nil {
						t.Fatal(err)
					}
					return
				}
				for _, want := range strings.Split(tc.want, "\n") {
					if err == nil || !strings.Contains(err.Error(), want) {
						t.Fatalf("want %q, got %v", want, err)
					}
				}
				t.Log(err)
			})
		}
		if dir == current || dir == tool {
			policy, ok := classifyPackage(dir)
			if !ok {
				t.Fatal(dir)
			}
			unit := ManagedPackage{ImportPath: f.pkg.PkgPath, SQLMode: policy.sql, Owner: policy.owner}
			check("current", errors.Join(checkSQLFile(root, f.pkg, f.file, unit, writeRegistry{}, nil)...))
		}
		if dir == target || dir == tool {
			check("target", checkTargetFile(root, module, dir, productionImport, f.pkg, f.file, writeRegistry{}, nil, nil))
		}
	}
	if checked != 2*(len(query)+len(tools)) {
		t.Fatalf("incomplete scan: %d checks", checked)
	}
}
