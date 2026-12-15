package archmap

import (
	"slices"
	"testing"
)

func TestRuntimeReadSources(t *testing.T) {
	for _, test := range []struct {
		sql  string
		want []string
	}{
		{`SELECT 'FROM fake', $$JOIN fake$$ FROM ONLY public."records" r,
			tenants t JOIN users u USING (id) WHERE EXISTS (SELECT 1 FROM projects)
			/* JOIN ignored */ -- FROM hidden`, []string{"projects", "public.records", "tenants", "users"}},
		{`SELECT * FROM (records r JOIN projects p ON f(r.id, p.id)),
			LATERAL unnest(array[1,2]) items ORDER BY r.id, users`, []string{"projects", "records"}},
		{`DELETE FROM records USING projects WHERE records.title IS DISTINCT FROM users;
			UPDATE records SET title=u.name FROM users u`, []string{"projects", "users"}},
		{`INSERT INTO users SELECT id FROM tenants UNION SELECT id FROM tenants`, []string{"tenants"}},
		{`INSERT INTO users SELECT * FROM tenants ON CONFLICT (id) DO UPDATE SET name=excluded.name, active=true`, []string{"tenants"}},
		{`COPY users(id) TO STDOUT; COPY (SELECT id FROM tenants) TO STDOUT`, []string{"tenants", "users"}},
		{`COPY users(id) FROM STDIN; COPY records FROM PROGRAM 'input'`, nil},
		{`WITH t AS (TABLE users) SELECT * FROM (TABLE public.records) r UNION ALL TABLE ONLY projects`,
			[]string{"projects", "public.records", "users"}},
		{`DELETE FROM records USING (users u JOIN projects p USING (tenant_id)), ONLY roles r`,
			[]string{"projects", "roles", "users"}},
		{`MERGE INTO records r USING users u JOIN projects p USING (tenant_id)
			ON r.id = u.id WHEN MATCHED THEN DELETE`, []string{"projects", "users"}},
		{`SELECT * FROM users JOIN projects USING (records, roles) JOIN tenants USING (id)`,
			[]string{"projects", "tenants", "users"}},
		{`SELECT id, id AS users FROM records ORDER BY id USING <, users`, []string{"records"}},
		{`SELECT 1 FROM records r JOIN projects p ON p.ids && ARRAY[(SELECT id FROM roles), users], tenants`,
			[]string{"projects", "records", "roles", "tenants"}},
		{`SELECT substring('abc' FROM users), extract(day FROM records), trim('a' FROM roles),
			overlay('abc' placing 'x' FROM tenants), position('a' IN title),
			substring((SELECT title FROM projects LIMIT 1) FROM users) FROM items`,
			[]string{"items", "projects"}},
		{`LOCK TABLE users IN SHARE MODE; TRUNCATE TABLE records`, nil},
	} {
		got, err := InspectRuntimeSQL(test.sql, nil, nil)
		if err != nil || !slices.Equal(got.Reads, test.want) {
			t.Errorf("%s: reads = %v, %v, want %v", test.sql, got.Reads, err, test.want)
		}
	}
}

func TestServiceQualifiedReadNames(t *testing.T) {
	tokens, err := tokenizeSQL(`SELECT * FROM db.public.users, "archive.db"."other"."records", public."a.b", projects`, 1)
	if err != nil {
		t.Fatal(err)
	}
	known := map[string]bool{"users": true, "records": true, `"a.b"`: true, "projects": true}
	if got := serviceSQLReads(tokens, known); !slices.Equal(got, []string{`"a.b"`, "projects", "records", "users"}) {
		t.Fatalf("qualified reads = %v", got)
	}
}

func TestTableReadDoesNotChangeCommandPolicy(t *testing.T) {
	got, err := SQLFragmentReads("TABLE users")
	if err != nil || !slices.Equal(got, []string{"users"}) {
		t.Fatalf("TABLE fragment = %v, %v", got, err)
	}
	if _, err := InspectRuntimeSQL("TABLE users", nil, nil); err == nil {
		t.Fatal("standalone TABLE must still fail the runtime command allowlist")
	}
}

func TestSQLTemplateReads(t *testing.T) {
	reads, err := SQLFragmentReads("SELECT id FROM records WHERE name = '")
	if err == nil || !slices.Equal(reads, []string{"records"}) {
		t.Fatalf("incomplete literal = %v, %v", reads, err)
	}
	for _, sql := range []string{
		SQLTemplateOperand, "SELECT 1 FROM tenant_" + SQLTemplateOperand,
		"SELECT 1 WHERE '" + SQLTemplateOperand + "'", "SELECT 1 -- " + SQLTemplateOperand,
		"SELECT 1 FROM %s", "SELECT 1 FROM public.%[1]s", `SELECT 1 FROM "tenant_%s"`,
		"SELECT 1 FROM records JOIN ONLY table_%s ON true", "SELECT 1 FROM records, LATERAL (",
		"SELECT 1 FROM ", "TABLE %s",
	} {
		if _, err := SQLTemplateReads(sql); err == nil {
			t.Errorf("accepted dynamic template %q", sql)
		}
	}
	got, err := SQLTemplateReads("SELECT %s FROM users JOIN projects USING (id) WHERE id = %[1]s")
	if err != nil || !slices.Equal(got, []string{"projects", "users"}) {
		t.Fatalf("static template = %v, %v", got, err)
	}
	got, err = SQLTemplateReads(`SELECT 1 FROM records r JOIN projects p ON p.tags && ARRAY['a', 'b']
		ORDER BY r.id USING <, users`)
	if err != nil || !slices.Equal(got, []string{"projects", "records"}) {
		t.Fatalf("array and ordering template = %v, %v", got, err)
	}
}

func TestSQLTemplateEmptyRelation(t *testing.T) {
	const empty = SQLTemplateEmpty
	for _, name := range []string{empty, "\"" + empty + "\""} {
		sql := "SELECT r.id FROM " + name + " AS r JOIN projects p ON true WHERE EXISTS (SELECT 1 FROM users)"
		got, err := InspectSQLTemplate(sql, true)
		if err != nil || !slices.Equal(got.Reads, []string{"projects", "users"}) || !slices.Contains(got.Aliases, "r") {
			t.Errorf("empty relation %q = %+v, %v", sql, got, err)
		}
		if _, err := SQLTemplateReads("SELECT 1 FROM " + name + " AS r JOIN " + SQLTemplateOperand + " ON true"); err == nil {
			t.Errorf("accepted dynamic join after %q", name)
		}
	}
	for _, name := range []string{empty + "records", "\"" + empty + "records\"", "rec" + empty + "ords"} {
		got, err := SQLTemplateReads("SELECT r.id FROM " + name + " AS r")
		if err != nil || !slices.Equal(got, []string{"records"}) {
			t.Errorf("partial name %q = %v, %v", name, got, err)
		}
	}
}

func TestSQLTemplatePredicateGroups(t *testing.T) {
	const arg = SQLTemplateOperand
	for _, sql := range []string{
		"(" + arg + ") AND (" + arg + ")",
		"((" + arg + ")) AND b",
		"NOT (" + arg + ") AND b",
		"(" + arg + ")",
		"(" + arg + ") OR EXISTS (SELECT 1 FROM records)",
	} {
		if _, err := SQLTemplateReads(sql); err != nil {
			t.Errorf("rejected predicate %q: %v", sql, err)
		}
	}
	for _, sql := range []string{
		arg, "(" + arg, arg + ")", "(" + arg + ") suffix",
		"SELECT 1 FROM (" + arg + ")", "(" + arg + ") OR EXISTS (SELECT 1 FROM " + arg + ")",
	} {
		if _, err := SQLTemplateReads(sql); err == nil {
			t.Errorf("accepted unplaced operand %q", sql)
		}
	}
}

func TestSQLTemplateFragments(t *testing.T) {
	for _, fragment := range []string{
		"FROM /* relation */ " + SQLTemplateOperand,
		"public." + SQLTemplateOperand,
		"WHERE id = tenant$" + SQLTemplateOperand,
		SQLTemplateOperand + "$suffix",
		"TRUNCATE TABLE records, ONLY " + SQLTemplateOperand,
	} {
		if _, err := InspectSQLTemplate(fragment, false); err == nil {
			t.Errorf("accepted dynamic fragment %q", fragment)
		}
	}
	for _, fragment := range []string{"$" + SQLTemplateScalar, SQLTemplateScalar + "." + SQLTemplateScalar, "WHERE " + SQLTemplateOperand} {
		if _, err := InspectSQLTemplate(fragment, true); err != nil {
			t.Errorf("rejected operand %q: %v", fragment, err)
		}
	}
}

func TestSQLTemplateExpressionFrom(t *testing.T) {
	for _, expr := range []string{
		"r.id IS DISTINCT FROM " + SQLTemplateScalar,
		"r.id is not distinct /* comparison */ from " + SQLTemplateScalar,
		"r.id IS NOT DISTINCT FROM " + SQLTemplateOperand,
		"extract(day FROM " + SQLTemplateScalar + ")",
		"substring(r.name FROM " + SQLTemplateScalar + " FOR 2)",
		"trim(BOTH 'x' FROM " + SQLTemplateScalar + ")",
		"overlay(r.name PLACING 'x' FROM " + SQLTemplateScalar + ")",
		"position('x' IN " + SQLTemplateScalar + ")",
	} {
		for _, complete := range []bool{false, true} {
			got, err := InspectSQLTemplate("SELECT "+expr+" FROM records r", complete)
			if err != nil || !slices.Equal(got.Reads, []string{"records"}) {
				t.Errorf("%q (complete=%t): reads = %v, %v", expr, complete, got.Reads, err)
			}
		}
	}
	for _, sql := range []string{
		"SELECT 1 FROM " + SQLTemplateScalar,
		"SELECT 1 AS distinct FROM " + SQLTemplateScalar,
		"DELETE FROM " + SQLTemplateScalar,
		"COPY " + SQLTemplateScalar + " FROM STDIN",
		"SELECT r.id IS DISTINCT FROM (SELECT id FROM " + SQLTemplateOperand + ")",
		"SELECT trim('x' FROM (SELECT name FROM " + SQLTemplateScalar + "))",
		"SELECT extract(day FROM " + SQLTemplateScalar + ") FROM " + SQLTemplateOperand,
	} {
		for _, complete := range []bool{false, true} {
			if _, err := InspectSQLTemplate(sql, complete); err == nil {
				t.Errorf("accepted dynamic source %q (complete=%t)", sql, complete)
			}
		}
	}
}

func TestSQLTemplateRelations(t *testing.T) {
	got, err := InspectSQLTemplate(`WITH active(id) AS NOT MATERIALIZED (SELECT id FROM records)
		SELECT * FROM active a JOIN LATERAL account_scope(a.id) u ON true;
		LOCK TABLE ONLY public.users, roles IN SHARE MODE; TRUNCATE TABLE grants;
		COPY tenants(id) FROM STDIN`, true)
	if err != nil || !slices.Equal(got.Reads, []string{"active", "records"}) ||
		!slices.Equal(got.Targets, []string{"public.users", "roles", "grants", "tenants"}) ||
		!slices.Equal(got.Functions, []string{"account_scope"}) ||
		!slices.Equal(got.CTEs, []string{"active"}) || !slices.Equal(got.Aliases, []string{"a", "u"}) {
		t.Fatalf("template relations = %+v, %v", got, err)
	}
}
