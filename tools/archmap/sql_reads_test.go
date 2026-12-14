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
		{`COPY users(id) TO STDOUT; COPY (SELECT id FROM tenants) TO STDOUT`, []string{"tenants", "users"}},
		{`WITH t AS (TABLE users) SELECT * FROM (TABLE public.records) r UNION ALL TABLE ONLY projects`,
			[]string{"projects", "public.records", "users"}},
		{`DELETE FROM records USING (users u JOIN projects p USING (tenant_id)), ONLY roles r`,
			[]string{"projects", "roles", "users"}},
		{`SELECT * FROM users JOIN projects USING (records, roles) JOIN tenants USING (id)`,
			[]string{"projects", "tenants", "users"}},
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
	for _, sql := range []string{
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
}
