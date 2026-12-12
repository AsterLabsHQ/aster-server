package archmap

import "testing"

func TestTargetSQLFragments(t *testing.T) {
	for _, text := range []string{
		"SELECT 1", "SELECT CURRENT_DATE + 1", "SELECT CURRENT_TIMESTAMP", "SELECT price * amount",
		"SELECT /*projection*/ name FROM records", "WITH keys AS (SELECT k FROM records)",
		"COALESCE((SELECT 1 FROM records),0)", "r.tenant_id=$1 AND r.archived_at IS NULL",
		"AND id IN ($1,$2)", "FOR /*lock*/ KEY SHARE", "pg_advisory_xact_lock($1)",
		"UPDATE records SET title=$1", "DELETE FROM tenants", "INSERT INTO records VALUES ($1)",
	} {
		if !IsSQLFragment(text) {
			t.Errorf("SQL escaped contract check: %q", text)
		}
	}
	for _, text := range []string{"SELECT", "Please select one", "Please select an item", "Review updated", "'SELECT 1'", "/* SELECT 1 */", "selection"} {
		if IsSQLFragment(text) {
			t.Errorf("message treated as SQL: %q", text)
		}
	}
}
