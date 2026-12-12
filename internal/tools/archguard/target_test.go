package archguard

import (
	"fmt"
	"path"
	"slices"
	"strings"
	"testing"
)

func TestTargetClassifier(t *testing.T) {
	expected := []string{
		"agent", "automation", "crossspace", "definition", "events", "identity",
		"importexport", "metrics", "notification", "openplatform", "panorama",
		"planning", "review", "search", "views", "workitem",
	}
	if !slices.Equal(expected, targetModules) {
		t.Fatalf("unexpected target modules: %v", targetModules)
	}
	for _, module := range expected {
		for _, role := range []string{"contract", "app", "domain", "store", "query", "http"} {
			source := "internal/modules/" + module + "/" + role
			got, ok := classifyTarget(source)
			if role == "store" && (module == "metrics" || module == "panorama") {
				if ok {
					t.Errorf("read module classified as writer: %s", source)
				}
				continue
			}
			want := targetPackage{role, module, module + role, map[string]targetSQL{"store": ownedSQL, "query": readSQL}[role]}
			if !ok || got != want {
				t.Errorf("%s classified=%v, got %+v, want %+v", source, ok, got, want)
			}
		}
	}
	for source, want := range map[string]targetPackage{
		"internal/modules/workitem/http/records": {"http", "workitem", "workitemhttp", noExecution},
		"internal/modules/planning/app/schedule": {"app", "planning", "planningapp", noExecution},
		"internal/modules/planning/domain/gantt": {"domain", "planning", "planningdomain", noExecution},
		"internal/flows/create":                  {role: "flow"},
		"internal/ops/backlog":                   {role: "ops/backlog", sql: readSQL},
		"internal/access/scope":                  {role: "access/scope"},
		"internal/access/predicate":              {role: "access/predicate"},
		"internal/access/read":                   {role: "access/read", sql: readSQL},
		"internal/access/lock":                   {role: "access/lock", sql: lockSQL},
		"internal/api":                           {role: "api"},
		"api":                                    {role: "artifact"},
		"internal/wiring":                        {role: "wiring"},
		"internal/kernel/event":                  {role: "kernel"},
		"internal/tools/archguard":               {role: "tool"},
		"internal/tools/testworld":               {role: "fixture"},
		"internal/tools/testworld/pgfixture":     {role: "fixture"},
		"cmd/ones":                               {role: "startup", name: "main"},
		"cmd/bench":                              {role: "tool", name: "main"},
		"cmd/archmap":                            {role: "tool", name: "main"},
		"cmd/permission-docs":                    {role: "tool", name: "main"},
		"internal/platform/schema":               {role: "platform", owner: "platform", sql: maintenanceSQL},
		"internal/platform/db":                   {role: "platform", owner: "platform", sql: transactionSQL},
		"internal/platform/files":                {role: "platform", owner: "platform", sql: ownedSQL},
		"internal/platform/media":                {role: "platform", owner: "platform", sql: ownedSQL},
		"internal/platform/jobs":                 {role: "platform", owner: "platform", sql: ownedSQL},
		"internal/platform/jobs/nested":          {role: "platform", owner: "platform"},
	} {
		if got, ok := classifyTarget(source); !ok || got != want {
			t.Errorf("%s classified=%v, got %+v, want %+v", source, ok, got, want)
		}
	}
	for _, source := range []string{"internal/modules", "internal/modules/missing/store", "internal/domain/workitem",
		"internal/modules/planning/domain/gantt/chart", "internal/modules/workitem/http/a/b", "internal/modules/views/app/a/b",
		"internal/tools/new", "internal/tools/bench/other", "internal/tools/testworld/new",
		"internal/store", "internal/api/workitem", "internal/modules/review", "internal/modules/review/unknown",
		"internal/modules/review/../workitem/store", "internal/access/other", "internal/flows", "cmd/other", "unknown"} {
		if _, ok := classifyTarget(source); ok {
			t.Errorf("unexpected classification: %s", source)
		}
	}
}

func TestTargetRules(t *testing.T) {
	const module = "example.com/target"
	importing := func(path string) string { return fmt.Sprintf("import _ %q", module+"/internal/"+path) }
	sql := func(query string) string {
		return fmt.Sprintf(`import "database/sql"
func run(tx *sql.Tx) { tx.Exec(%q) }`, query)
	}
	type sample struct{ rule, file, name, good, bad, diagnostic string }
	cases := []sample{
		{"coverage", "modules/events/contract/generated.go", "eventscontract", "", "", "expected package eventscontract"},
		{"foundation", "platform/media/media.go", "media", importing("platform/jobs"), importing("modules/workitem/domain"), "may not import"},
		{"kernel", "kernel/value/value.go", "value", `import _ "math"`, `import _ "os"`, "may not import os"},
		{"access", "access/lock/lock.go", "lock", sql("SELECT id FROM records FOR UPDATE"), sql("DELETE FROM records"), "read-only package"},
		{"contract", "modules/review/contract/dto.go", "reviewcontract", importing("kernel/value"), importing("modules/workitem/contract"), "may not import"},
		{"contract SQL", "modules/review/contract/query.go", "reviewcontract",
			`const Label = "Please SELECT one item"`, `const Label = "SELECT id FROM records"`, "contract publishes SQL"},
		{"contract concatenation", "modules/review/contract/fragment.go", "reviewcontract",
			`const Fragment = "review"+" ready"`,
			`const prefix = "COALE" + "SCE((SEL"
const Fragment = prefix + "ECT 1 FROM records),0)"`, "contract publishes SQL"},
		{"contract predicate", "modules/review/contract/predicate.go", "reviewcontract",
			`func Key(alias string) string {return alias + ".name"}`,
			`func Key(alias string) string {return alias + ".tenant_id=$1"}`, "contract publishes SQL"},
		{"predicate owner", "access/predicate/predicate.go", "predicate",
			`const Visible = "tenant_id=$1"`, sql("SELECT 1"), "cannot execute SQL directly"},
		{"shared predicate", "kernel/value/visibility.go", "value",
			`const Visibility = "public"`, `const Visibility = "tenant_id=$1"`, "shared predicate outside access/predicate"},
		{"contract Tx parameters", "modules/workitem/contract/tx.go", "workitemcontract",
			`import "database/sql"
type Port interface { Write(*sql.Tx) error }`,
			`import "database/sql"
type Port struct { Tx *sql.Tx }`, "only in *sql.Tx parameters"},
		{"domain", "modules/workitem/domain/rule.go", "workitemdomain", importing("kernel/value"), `import _ "database/sql"`, "may not import database/sql"},
		{"app", "modules/workitem/app/write.go", "workitemapp", importing("modules/workitem/domain"), sql("SELECT 1"), "cannot execute SQL directly"},
		{"app store inversion", "modules/workitem/app/ports.go", "workitemapp", importing("modules/workitem/contract"), importing("modules/workitem/store"), "may not import"},
		{"store", "modules/workitem/store/store.go", "workitemstore", sql("DELETE FROM records"), sql("DELETE FROM tenants"), "table write ownership violation"},
		{"query", "modules/workitem/query/list.go", "workitemquery", sql("SELECT id FROM records"), sql("SELECT id FROM records FOR SHARE"), "row lock outside access/lock"},
		{"query package closure", "modules/workitem/query/closure.go", "workitemquery",
			`import "database/sql"
var project = func(tx *sql.Tx) {tx.Exec("SELECT id FROM records")}`,
			`import "database/sql"
var project = func(tx *sql.Tx) {tx.Exec("SELECT id FROM records FOR SHARE")}`, "row lock outside access/lock"},
		{"backlog", "ops/backlog/poll.go", "backlog", sql("SELECT count(*) FROM records"), sql("SELECT nextval('id')"), "unapproved projection function"},
		{"flows", "flows/create/create.go", "create", importing("access/lock"), importing("modules/workitem/app"), "may not import"},
		{"http", "modules/workitem/http/api.go", "workitemhttp", importing("api"), importing("modules/workitem/store"), "may not import"},
		{"http app", "modules/workitem/http/service.go", "workitemhttp", importing("modules/workitem/app"), importing("modules/planning/app"), "may not import"},
		{"http domain", "modules/workitem/http/types.go", "workitemhttp",
			`import "example.com/target/internal/modules/workitem/domain"
type Request struct { Key workitemdomain.Key }`, importing("modules/planning/domain"), "may not import"},
		{"http domain values", "modules/workitem/http/values.go", "workitemhttp",
			`import "example.com/target/internal/modules/workitem/domain"
func key() workitemdomain.Key {return workitemdomain.Key{}}`,
			`import "example.com/target/internal/modules/workitem/domain"
func key() workitemdomain.Key {return workitemdomain.Decide()}`, "HTTP may only consume domain values"},
		{"wiring", "wiring/root.go", "wiring", importing("modules/workitem/store"), sql("SELECT 1"), "cannot execute SQL directly"},
		{"tools", "modules/review/app/service_test.go", "reviewapp_test", importing("tools/testworld"), importing("modules/workitem/store"), "may not import"},
		{"technical SQL", "platform/files/file.go", "files", sql("DELETE FROM file_objects"), sql("DELETE FROM job_delivery_scopes"), "unregistered table"},
		{"transaction control", "platform/db/savepoint.go", "db", sql("SAVEPOINT ones_tx_savepoint"), sql("SELECT 1"), "limited to transaction control"},
		{"SQL resolution", "modules/review/store/cte.go", "reviewstore",
			`import "database/sql"
func run(tx *sql.Tx){ const table="reviews"; tx.Exec("DELETE FROM "+table) }`,
			sql("WITH d AS (DELETE FROM records RETURNING *) SELECT * FROM d"), "table write ownership violation"},
		{"transactions", "modules/planning/app/borrow.go", "planningapp",
			`import "database/sql"
func apply(tx *sql.Tx) bool {return tx != nil}`,
			`import "database/sql"
func apply(tx *sql.Tx) error {return tx.Commit()}`, "transaction control Commit"},
		{"borrowed method value", "modules/planning/app/finish.go", "planningapp",
			`import "database/sql"
func save(tx *sql.Tx) bool {active:=func()bool{return tx!=nil};return active()}`,
			`import "database/sql"
func save(tx *sql.Tx) error {finish:=tx.Commit;return finish()}`, "opaque transaction method value Commit"},
		{"borrowed interface", "modules/planning/app/port.go", "planningapp",
			`import "database/sql"
func use(tx *sql.Tx) {var r interface{Commit(string) error}; _=r.Commit}`,
			`import "database/sql"
func use(tx *sql.Tx) {var r interface{Commit() error}=tx; finish:=r.Commit; _=finish()}`, "transaction interface Commit"},
		{"captured transaction", "modules/planning/app/close.go", "planningapp",
			`import "database/sql"
func closeTx(tx *sql.Tx) bool {return func()bool{return tx!=nil}()}`,
			`import "database/sql"
func closeTx(tx *sql.Tx) error {return func()error{return tx.Rollback()}()}`, "transaction control Rollback"},
		{"opaque transaction", "modules/planning/app/global.go", "planningapp",
			`import "database/sql"
var active = func(tx *sql.Tx) bool {return tx!=nil}`,
			`import "database/sql"
var finish = (*sql.Tx).Commit`, "opaque transaction method value"},
		{"N2 local interface", "modules/planning/app/local.go", "planningapp",
			`import "database/sql"
func local(tx *sql.Tx) {var r interface{Commit(string) error}; _=r}`,
			`import "database/sql"
func local(tx *sql.Tx) error {var r interface{Commit() error}=tx; return r.Commit()}`, "transaction interface Commit"},
		{"N2 helper", "modules/planning/app/helper.go", "planningapp",
			`func helper(t interface{Commit(string) error}) error {return t.Commit("ok")}`,
			`import "database/sql"
func helper(t interface{Commit() error}) error {return t.Commit()}
func delegate(tx *sql.Tx) error {return helper(tx)}`, "transaction interface Commit"},
		{"N2 field", "modules/planning/app/field.go", "planningapp",
			`import "database/sql"
type holder struct{tx *sql.Tx}
func (h holder) ready() bool {return h.tx!=nil}`,
			`import "database/sql"
type holder struct{tx *sql.Tx}
func (h holder) done() error {return h.tx.Commit()}`, "transaction control Commit"},
		{"N2 generic", "modules/planning/app/generic.go", "planningapp",
			`func done[T interface{Commit(string) error}](t T) error {return t.Commit("ok")}`,
			`import "database/sql"
func done[T interface{Commit() error}](t T) error {return t.Commit()}
func generic(tx *sql.Tx) error {return done(tx)}`, "transaction interface Commit"},
		{"N2 pgx Tx", "modules/planning/app/pgx.go", "planningapp",
			`import "github.com/jackc/pgx/v5"
func pgxTx(tx pgx.Tx) bool {return tx!=nil}`,
			`import ("context"; "github.com/jackc/pgx/v5")
func pgxTx(ctx context.Context, tx pgx.Tx) error {return tx.Commit(ctx)}`, "transaction control Commit"},
		{"transaction alias", "modules/planning/app/alias.go", "planningapp",
			`type Surface = interface{Commit() bool}`,
			`import "github.com/jackc/pgx/v5"
type Surface = pgx.Tx`, "transaction interface"},
		{"transaction constraint", "modules/planning/app/constraint.go", "planningapp",
			`func check[T interface{Rollback() bool}](t T) {}`,
			`import "github.com/jackc/pgx/v5"
func check[T pgx.Tx](t T) {}`, "transaction interface"},
		{"transaction context", "modules/planning/app/context.go", "planningapp",
			`type Pending interface{Rollback(string) error}`,
			`import "context"
type Pending interface{Rollback(context.Context) error}`, "transaction interface Rollback"},
		{"application Begin", "modules/planning/app/open.go", "planningapp",
			`import "database/sql"
func open(tx *sql.Tx) bool {return tx != nil}`,
			`import "database/sql"
func open(db *sql.DB) error {tx,err:=db.Begin(); if err!=nil{return err}; return tx.Commit()}`, "transaction control Begin"},
		{"pgx BeginFunc", "modules/planning/app/begin.go", "planningapp",
			`import "github.com/jackc/pgx/v5"
func begin(tx pgx.Tx) error {return nil}`,
			`import ("context"; "github.com/jackc/pgx/v5")
func begin(ctx context.Context, conn *pgx.Conn) error {return pgx.BeginFunc(ctx,conn,func(pgx.Tx)error{return nil})}`, "transaction control BeginFunc"},
		{"platform DB boundary", "platform/db/begin.go", "db",
			`import "database/sql"
type End interface{Commit() error}
func open(db *sql.DB) error {tx,err:=db.Begin(); if err!=nil{return err}; defer tx.Rollback(); return tx.Commit()}`,
			`import "database/sql"
func read(tx *sql.Tx){tx.Exec("SELECT 1")}`, "limited to transaction control"},
		{"store SET LOCAL", "modules/planning/store/settings.go", "planningstore",
			`import "database/sql"
func settings(tx *sql.Tx){ tx.Exec("SELECT 'SET LOCAL jit=off'") }`,
			`import "database/sql"
func settings(tx *sql.Tx){ tx.Exec("SET /*note*/ LOCAL jit=off") }`, "transaction control Exec:SET_LOCAL"},
		{"store set_config", "modules/planning/store/config.go", "planningstore",
			`import "database/sql"
func configure(tx *sql.Tx){ tx.QueryRow("SELECT 'set_config('") }`,
			`import "database/sql"
func configure(tx *sql.Tx){ tx.QueryRow("SELECT pg_catalog.set_config('jit','off',true)") }`, "transaction control QueryRow:set_config"},
		{"store savepoint", "modules/planning/store/savepoint.go", "planningstore",
			`import "database/sql"
func checkpoint(tx *sql.Tx){ tx.Exec("SELECT 1") }`,
			`import "database/sql"
func checkpoint(tx *sql.Tx){ tx.Exec("SAVEPOINT item") }`, "transaction control Exec:SAVEPOINT"},
		{"routes", "modules/planning/http/http.go", "planninghttp",
			`import "net/http"
func handler() http.Handler {return http.NotFoundHandler()}`,
			`import "net/http"
func bypass(){ http.Handle("/", http.NotFoundHandler()) }`, "route registration outside"},
		{"route alias", "modules/planning/http/register.go", "planninghttp",
			`import "net/http"
func route() http.Handler { makeHandler:=http.NotFoundHandler; return makeHandler() }`,
			`import "net/http"
func route(){ reg:=http.Handle; reg("/",http.NotFoundHandler()) }`, "route registration outside"},
		{"regression", "modules/review/app/service.go", "reviewapp",
			`import "example.com/target/internal/modules/workitem/contract"
type Command struct { Input workitemcontract.Input }`, "", "unused contract grant"},
	}
	// Two small, type-checked modules amortize the Go loader. Each sample
	// must be visited in both; a compiler error cannot satisfy a negative.
	for _, negative := range []bool{false, true} {
		root := fixtureModuleRoot(t, module)
		for file, body := range map[string]string{
			"api/api.go":                        "package api",
			"platform/jobs/jobs.go":             "package jobs",
			"tools/testworld/fixture.go":        "package testworld",
			"modules/workitem/contract/port.go": "package workitemcontract\ntype Input struct{}",
			"modules/workitem/domain/key.go":    "package workitemdomain\ntype Key struct{}\nfunc Decide() Key {return Key{}}",
			"modules/planning/domain/key.go":    "package planningdomain\ntype Key struct{}",
		} {
			writePackageFixture(t, root, "internal/"+file, body)
		}
		for _, c := range cases {
			body, name := c.good, c.name
			if negative {
				body = c.bad
				if c.rule == "coverage" {
					name = "contract"
				}
			}
			writePackageFixture(t, root, "internal/"+c.file, "package "+name+"\n"+body+"\n")
		}
		if err := rejectNestedGoModules(root); err != nil {
			t.Fatal(err)
		}
		registry := writeRegistry{owners: map[string]string{"reviews": "review", "records": "workitem", "tenants": "identity", "file_objects": "platform", "job_delivery_scopes": "platform"}}
		contracts := map[packagePair]string{{"internal/modules/review/app", "internal/modules/workitem/contract"}: "review"}
		used := map[packagePair]bool{}
		observed := map[string]error{}
		for _, f := range loadFixtureFiles(t, root, true) {
			kind := productionImport
			if strings.HasSuffix(f.path, "_test.go") {
				kind = internalTestImport
				if strings.HasSuffix(f.file.Name.Name, "_test") {
					kind = externalTestImport
				}
			}
			observed[strings.TrimPrefix(f.path, "internal/")] = checkTargetFile(root, module, path.Dir(f.path), kind, f.pkg, f.file, registry, contracts, used)
		}
		for _, c := range cases {
			t.Run(fmt.Sprintf("%s/reject=%t", c.rule, negative), func(t *testing.T) {
				err, ok := observed[c.file]
				if !ok {
					t.Fatal("file missed by target scan")
				}
				if c.rule == "regression" && err == nil {
					err = checkTargetGrants(contracts, used)
				}
				if negative {
					if err == nil || !strings.Contains(err.Error(), c.diagnostic) {
						t.Fatalf("want %q, got %v", c.diagnostic, err)
					}
					t.Logf("rejected %s: %v", c.file, err)
				} else if err != nil {
					t.Fatal(err)
				}
			})
			delete(observed, c.file)
		}
		for file, err := range observed {
			if err != nil {
				t.Fatalf("support file %s: %v", file, err)
			}
		}
	}
}
