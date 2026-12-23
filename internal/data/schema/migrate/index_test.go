package migrate

import (
	"strings"
	"testing"
)

func TestIndexStatements(t *testing.T) {
	op, err := parseIndex("CREATE UNIQUE INDEX CONCURRENTLY ix\nON logs (tenant_id, sequence);\n", "")
	if err != nil {
		t.Fatal(err)
	}
	const expected = `CREATE UNIQUE INDEX CONCURRENTLY "ix" ON "a""b"."logs" USING btree ("tenant_id", "sequence")`
	if got := op.statement(`a"b`, op.drop); got != expected {
		t.Errorf("create statement = %q", got)
	}
	drop, err := parseIndex("drop index concurrently ix;", "CREATE UNIQUE INDEX ix ON logs USING btree (tenant_id, sequence)")
	if err != nil {
		t.Fatal(err)
	}
	if got := drop.statement(`a"b`, drop.drop); got != `DROP INDEX CONCURRENTLY "a""b"."ix"` {
		t.Errorf("drop statement = %q", got)
	}
	if drop.statement(`a"b`, false) != expected {
		t.Error("DROP did not preserve its pinned definition")
	}
}

func TestRejectAmbiguousIndexStatements(t *testing.T) {
	const create = "CREATE INDEX CONCURRENTLY ix ON logs (seq)"
	const drop = "DROP INDEX CONCURRENTLY ix"
	const definition = "CREATE INDEX ix ON logs (seq)"
	for _, tc := range []struct{ body, definition string }{
		{create + "; SELECT 1;", ""},
		{create + ";;", ""},
		{create + " WHERE seq IS NOT NULL", ""},
		{create, definition},
		{definition, ""},
		{drop, ""},
		{drop, create},
		{drop, definition + "; DROP TABLE logs"},
		{drop, "CREATE INDEX other ON logs (seq)"},
		{drop + ", ix2", definition},
		{drop + " CASCADE", definition},
		{"DROP INDEX CONCURRENTLY other.ix", definition},
		{"CREATE INDEX CONCURRENTLY ix ON other.logs (seq)", ""},
		{"CREATE INDEX CONCURRENTLY ix ON logs (lower(name))", ""},
		{"CREATE INDEX CONCURRENTLY " + strings.Repeat("x", 64) + " ON logs (seq)", ""},
	} {
		if _, err := parseIndex(tc.body, tc.definition); err == nil {
			t.Errorf("accepted body %q with definition %q", tc.body, tc.definition)
		}
	}
}
