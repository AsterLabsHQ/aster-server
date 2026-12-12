package archmap

import "testing"

func TestQueryDebtEffects(t *testing.T) {
	for query, want := range map[string]bool{
		"SELECT 'FOR UPDATE', count(*) FROM records /* FOR SHARE */":  false,
		"SELECT 1; SELECT * FROM t FOR NO KEY UPDATE":                 true,
		"SELECT * FROM t FOR /* comment */ SHARE":                     true,
		"SELECT pg_catalog.pg_try_advisory_xact_lock(1)":              true,
		"SELECT nextval('s')":                                         true,
		"WITH d AS (DELETE FROM records RETURNING *) SELECT * FROM d": true,
	} {
		if got, err := QueryWriteOrLock(query); err != nil || got != want {
			t.Errorf("QueryWriteOrLock(%q) = %t, %v, want %t", query, got, err, want)
		}
	}
}

func TestTargetProjectionSQL(t *testing.T) {
	for _, query := range []string{
		"SELECT 'FOR UPDATE', $$pg_advisory_lock(1)$$, count(*) FROM records",
		"WITH t AS (SELECT 1) SELECT * FROM t /* FOR UPDATE */; SELECT 2",
	} {
		if err := CheckProjectionSQL(query, false); err != nil {
			t.Errorf("%s: %v", query, err)
		}
	}
	for _, lock := range []string{"FOR UPDATE", "for share", "FOR KEY SHARE", "FOR NO /*x*/ KEY UPDATE"} {
		query := "SELECT id FROM records " + lock
		if CheckProjectionSQL(query, false) == nil || CheckProjectionSQL(query, true) != nil {
			t.Errorf("wrong row lock policy: %s", query)
		}
	}
	for _, query := range []string{
		"SELECT 1; DELETE FROM records", "WITH t AS (DELETE FROM records RETURNING *) SELECT * FROM t",
		"SELECT nextval('s')", "SELECT setval('s', 10)", "SELECT pg_advisory_xact_lock(1)",
		"SELECT public.unknown()", "SELECT public.count(*)", "SELECT \"write\"()", "SELECT 1 INTO t",
	} {
		if CheckProjectionSQL(query, true) == nil {
			t.Errorf("unapproved projection: %s", query)
		}
	}
}
