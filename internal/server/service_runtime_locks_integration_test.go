package server_test

import (
	"database/sql"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// pgfixture already seeds demo tenant, users, memberships, project and space.
// Populate the remaining lock targets as the owner, with all triggers enabled.
func seedRuntimeLockRows(t *testing.T, db *sql.DB) {
	t.Helper()
	ctx := t.Context()
	_, err := db.ExecContext(ctx, `
		INSERT INTO users (id, name) VALUES ('019b76da-a801-7a87-858d-5ed20740ff01', 'Personal');
		INSERT INTO platform_admins (user_id) VALUES ('019b76da-a801-7a87-858d-5ed20740ff01');
		INSERT INTO account_sessions (digest, user_id, method, authenticated_at, expires_at)
			SELECT decode(repeat('01', 32), 'hex'), user_id, 'password', now(), now() + interval '1 hour'
			FROM platform_admins;
		INSERT INTO tenant_permission_groups (tenant_id, id, name) VALUES ('demo', 'group', 'Group');
		INSERT INTO tenant_planning_teams (tenant_id, id, name, visibility)
			VALUES ('demo', gen_random_uuid(), 'Team', 'members');

		INSERT INTO tenant_members (tenant_id, id, kind, name) VALUES ('demo', 'bot', 'agent', 'Bot');
		INSERT INTO agent_limits (tenant_id) VALUES ('demo');
		INSERT INTO agent_runtimes (tenant_id, id, name, key_digest, expires_at, last_seen_at)
			VALUES ('demo', gen_random_uuid(), 'Runtime', decode(repeat('02', 32), 'hex'), now() + interval '1 hour', now());
		INSERT INTO agent_configs (tenant_id, agent_id, runtime_id, profile, model, instructions, skills, mcp, digest, author_id)
			SELECT tenant_id, 'bot', id, 'local', 'editor', 'Review text', '[]', '{}', decode(repeat('03', 32), 'hex'), 'producer'
			FROM agent_runtimes;
		INSERT INTO agents (tenant_id, agent_id) VALUES ('demo', 'bot');

		INSERT INTO applications (tenant_id, id, name, visibility, scopes)
			VALUES ('demo', 'app', 'App', 'private', ARRAY['projects:read']);
		INSERT INTO application_installations (tenant_id, id, application_id, authorized_scopes, secret_digest)
			SELECT tenant_id, 'install', id, scopes, decode(repeat('04', 32), 'hex') FROM applications;
		INSERT INTO application_project_grants (tenant_id, installation_id, project_id, role)
			SELECT tenant_id, 'install', id, 'viewer' FROM projects;
		INSERT INTO file_quotas (tenant_id, project_id, used_bytes) SELECT tenant_id, id, 1 FROM projects;
		INSERT INTO file_uploads (tenant_id, project_id, id, member_id, idempotency_key, original_name,
			object_key, size_bytes, sha256, state, charge, verified_at, expires_at)
			SELECT tenant_id, project_id, gen_random_uuid(), 'producer', 'upload', 'file.txt',
				'file', 1, decode(repeat('05', 32), 'hex'), 'committed', 'used', now(), now() + interval '1 hour'
			FROM file_quotas;
		INSERT INTO file_objects (tenant_id, project_id, id, use_kind)
			SELECT tenant_id, project_id, id, 'attachment' FROM file_uploads;

		INSERT INTO space_business_line_directories (tenant_id, space_id, revision) SELECT tenant_id, id, 1 FROM spaces;
		INSERT INTO spaces (tenant_id, id, name) VALUES ('demo', 'target', 'Target');
		INSERT INTO projects (tenant_id, id, space_id, name) VALUES ('demo', 'target', 'target', 'Target');
		INSERT INTO cross_space_relations (tenant_id, id, name, reverse_name, state, revision,
			source_space_id, source_project_id, source_type_id, target_space_id, target_project_id, target_type_id)
			SELECT tenant_id, 'relation', 'Forward', 'Reverse', 'pending', 1,
				space_id, id, 'shot', 'target', 'target', 'shot' FROM projects WHERE id <> 'target';
	`)
	must(t, err)
	var tables, grants, dedicated int
	must(t, db.QueryRowContext(ctx, `SELECT count(DISTINCT object_name), count(*),
		count(*) FILTER (WHERE lock_column = 'runtime_lock') FROM runtime_service_grants
		WHERE permissions ~ 'l' AND permissions !~ 'u'`).Scan(&tables, &grants, &dedicated))
	if tables != 20 || grants != 58 || dedicated != grants {
		t.Fatalf("expected 20 tables with 58 runtime_lock grants, got %d tables and %d/%d runtime_lock grants", tables, dedicated, grants)
	}
}

func runtimeLockTables(t *testing.T, tx *sql.Tx, role string) map[string][]string {
	t.Helper()
	rows, err := tx.QueryContext(t.Context(), `SELECT g.object_name, a.attname
		FROM runtime_service_grants g
		JOIN pg_class c ON c.relname::text = g.object_name AND c.relnamespace = current_schema()::regnamespace
		JOIN pg_attribute a ON a.attrelid = c.oid
		WHERE g.role_name = $1 AND g.permissions ~ 'l' AND g.permissions !~ 'u'
		AND a.attnum > 0 AND NOT a.attisdropped AND a.attname <> 'runtime_lock'
		ORDER BY g.object_name, a.attnum`, role)
	must(t, err)
	defer rows.Close()
	tables := make(map[string][]string)
	for rows.Next() {
		var table, column string
		must(t, rows.Scan(&table, &column))
		tables[table] = append(tables[table], column)
	}
	must(t, rows.Err())
	if len(tables) == 0 {
		t.Fatalf("no lock-only grants for %s", role)
	}
	return tables
}

func checkRuntimeLockRows(t *testing.T, tx *sql.Tx, table string, columns []string) {
	t.Helper()
	ctx := t.Context()
	relation := pgx.Identifier{table}.Sanitize()
	for _, clause := range []string{" FOR UPDATE", " FOR SHARE"} {
		var null bool
		must(t, tx.QueryRowContext(ctx, "SELECT runtime_lock IS NULL FROM "+relation+" LIMIT 1"+clause).Scan(&null))
		if !null {
			t.Fatalf("non-null lock column on %s", table)
		}
	}

	// Compare entire rows, including revision, timestamps and grant stamps.
	// Order by value because a successful UPDATE can change physical row order.
	snapshot := func() (int64, string) {
		t.Helper()
		var count int64
		var data string
		must(t, tx.QueryRowContext(ctx, "SELECT count(*), jsonb_agg(to_jsonb(r) ORDER BY to_jsonb(r))::text FROM "+relation+" r").Scan(&count, &data))
		return count, data
	}
	count, before := snapshot()
	update := "UPDATE " + relation + " SET "
	result, err := tx.ExecContext(ctx, update+"runtime_lock = NULL")
	must(t, err)
	affected, err := result.RowsAffected()
	must(t, err)
	if _, after := snapshot(); affected != count || before != after {
		t.Fatalf("lock-only UPDATE was suppressed or changed %s data", table)
	}
	for _, value := range []string{"true", "false"} {
		failure := expectRuntimeSQLError(t, tx, update+"runtime_lock = "+value, "23514")
		if failure.ConstraintName != table+"_runtime_lock_check" {
			t.Fatalf("unexpected CHECK violation on %s: %v", table, failure)
		}
	}
	for _, column := range columns {
		// DEFAULT is valid even for identity and stored generated columns.
		expectRuntimeSQLError(t, tx, update+pgx.Identifier{column}.Sanitize()+" = DEFAULT", "42501")
	}
}

func expectRuntimeSQLError(t *testing.T, tx *sql.Tx, query, code string) *pgconn.PgError {
	t.Helper()
	ctx := t.Context()
	_, err := tx.ExecContext(ctx, "SAVEPOINT denied")
	must(t, err)
	_, err = tx.ExecContext(ctx, query)
	var postgres *pgconn.PgError
	if !errors.As(err, &postgres) || postgres.Code != code {
		t.Fatalf("expected PostgreSQL %s for %s, got %v", code, query, err)
	}
	_, err = tx.ExecContext(ctx, "ROLLBACK TO SAVEPOINT denied")
	must(t, err)
	_, err = tx.ExecContext(ctx, "RELEASE SAVEPOINT denied")
	must(t, err)
	return postgres
}
