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
	} {
		got, err := InspectRuntimeSQL(test.sql, nil, nil)
		if err != nil || !slices.Equal(got.Reads, test.want) {
			t.Errorf("%s: reads = %v, %v, want %v", test.sql, got.Reads, err, test.want)
		}
	}
}
