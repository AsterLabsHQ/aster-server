package server_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"

	eventbusbiz "github.com/AsterLabsHQ/aster-server/internal/biz/eventbus"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	"github.com/AsterLabsHQ/aster-server/internal/data/outbox"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
)

func checkVersionedRuntime(t *testing.T, db, shared, identity, insights, relay *sql.DB, openRole func(*testing.T, string) *sql.DB) {
	ctx := t.Context()
	exec := func(query string, args ...any) {
		t.Helper()
		_, err := db.ExecContext(ctx, query, args...)
		must(t, err)
	}
	check := func(want error) {
		t.Helper()
		if err := schema.CheckServiceRuntimeSchema(ctx, identity, "identity"); !errors.Is(err, want) {
			t.Fatalf("identity startup: %v, want %v", err, want)
		}
	}
	check(nil)
	var future int
	must(t, db.QueryRowContext(ctx, "SELECT max(version) + 1 FROM schema_migrations").Scan(&future))
	exec("INSERT INTO schema_migrations(version,name,checksum,state) VALUES($1,$2,'future','applying')", future, fmt.Sprintf("%04d_index.sql", future))
	// Allow deliberate corruption to exercise the reader independently of
	// NOT NULL constraints installed by the real writer.
	exec("ALTER TABLE runtime_active_grants ALTER grants_version DROP NOT NULL, ALTER role_grants_checksum DROP NOT NULL, ALTER min_compatible_grants_version DROP NOT NULL")
	checkVersions := func(wantDesired int64, wantActive sql.NullInt64) {
		t.Helper()
		var desired int64
		var active sql.NullInt64
		must(t, identity.QueryRowContext(ctx, `SELECT desired_grants_version, grants_version
			FROM runtime_schema_status`).Scan(&desired, &active))
		if desired != wantDesired || active != wantActive {
			t.Fatalf("identity grants: desired=%d active=%v, want %d and %v", desired, active, wantDesired, wantActive)
		}
	}
	var release, floor int64
	must(t, db.QueryRowContext(ctx, `SELECT DISTINCT grants_version, min_compatible_grants_version
		FROM runtime_service_grants_desired WHERE role_name = 'aster_identity_runtime'`).Scan(&release, &floor))
	checkVersions(release, sql.NullInt64{Int64: release, Valid: true})
	check(nil)
	checkIncompleteGrants(t, db, identity, release, floor)
	must(t, schema.CheckRuntimeSchema(ctx, shared))
	if err := schema.CheckServiceRuntimeSchema(ctx, shared, "relay"); !errors.Is(err, schema.RuntimeSchemaInsufficientPrivileges) {
		t.Fatalf("relay accepted shared credentials: %v", err)
	}
	assertRuntimeMutationDenied(t, shared, "SELECT * FROM runtime_active_grants")
	// B1b grants insights only UPDATE(runtime_lock) on records.
	must(t, schema.CheckServiceRuntimeSchema(ctx, insights, "insights"))
	exec("GRANT UPDATE ON records TO aster_insights_runtime")
	if err := schema.CheckServiceRuntimeSchema(ctx, insights, "insights"); !errors.Is(err, schema.RuntimeSchemaInsufficientPrivileges) {
		t.Fatalf("unexpected whole-table UPDATE on records: %v", err)
	}
	exec(`REVOKE UPDATE ON records FROM aster_insights_runtime;
		GRANT UPDATE(runtime_lock) ON records TO aster_insights_runtime`)
	must(t, schema.CheckServiceRuntimeSchema(ctx, insights, "insights"))
	for _, table := range []string{"schema_migrations", "runtime_active_grants"} {
		assertRuntimeMutationDenied(t, identity, "SELECT * FROM "+table)
	}
	exec("UPDATE schema_migrations SET min_compatible_version = version WHERE version = $1", future)
	check(schema.RuntimeSchemaUpgradeRequired)
	exec("UPDATE schema_migrations SET state = 'applied' WHERE version = $1", future)
	check(schema.RuntimeSchemaUpgradeRequired)
	exec("UPDATE schema_migrations SET min_compatible_version = 1 WHERE version = $1", future)
	check(nil)
	exec("UPDATE schema_migrations SET state = 'applying' WHERE version = 1")
	check(schema.RuntimeSchemaBehind)
	exec("UPDATE schema_migrations SET state = 'applied' WHERE version = 1")
	var original string
	must(t, db.QueryRowContext(ctx, "SELECT checksum FROM schema_migrations WHERE version = 1").Scan(&original))
	exec("UPDATE schema_migrations SET name = '0001_renamed.sql' WHERE version = 1")
	check(schema.RuntimeSchemaBehind)
	exec("UPDATE schema_migrations SET name = '0001_baseline.sql', checksum = 'changed' WHERE version = 1")
	check(schema.RuntimeSchemaBehind)
	exec("UPDATE schema_migrations SET checksum = $1 WHERE version = 1", original)
	check(nil)

	for _, tc := range []struct{ service, role string }{
		{"identity", "aster_identity_api_runtime"},
		{"identity", "aster_identity_worker_runtime"},
	} {
		t.Run(tc.role, func(t *testing.T) {
			// Extend desired only. The real script must bootstrap the new login.
			var definition string
			must(t, db.QueryRowContext(ctx, "SELECT pg_get_viewdef('runtime_service_grants_desired'::regclass)").Scan(&definition))
			exec("CREATE OR REPLACE VIEW runtime_service_grants_desired AS " + strings.TrimSuffix(strings.TrimSpace(definition), ";") +
				" UNION ALL SELECT '" + tc.role + "', object_name, owner_service, permissions, task, 'initial', lock_column, 1::bigint, 0::bigint FROM runtime_service_grants WHERE role_name='aster_identity_runtime'")
			pool := openRole(t, tc.role)
			must(t, schema.CheckServiceRuntimeSchema(t.Context(), pool, tc.service))
			if err := schema.CheckRuntimeSchema(t.Context(), pool); !errors.Is(err, schema.RuntimeSchemaInsufficientPrivileges) {
				t.Fatalf("shared startup accepted %s: %v", tc.role, err)
			}
			if err := schema.CheckServiceRuntimeSchema(t.Context(), pool, "project"); !errors.Is(err, schema.RuntimeSchemaInsufficientPrivileges) {
				t.Fatalf("other service accepted %s: %v", tc.role, err)
			}
			exec("UPDATE runtime_active_grants SET grants_version = 2, role_grants_checksum = 'expanded' WHERE role_name = $1", tc.role)
			must(t, schema.CheckServiceRuntimeSchema(t.Context(), pool, tc.service))
			exec("UPDATE runtime_active_grants SET min_compatible_grants_version = 1 WHERE role_name = $1", tc.role)
			if err := schema.CheckServiceRuntimeSchema(t.Context(), pool, tc.service); !errors.Is(err, schema.RuntimeSchemaUpgradeRequired) {
				t.Fatalf("v0 binary with min=1 for %s: %v", tc.role, err)
			}
		})
	}

	t.Run("message relay account", func(t *testing.T) {
		must(t, schema.CheckServiceRuntimeSchema(t.Context(), relay, "relay"))
		tx, err := platformdb.BeginManaged(t.Context(), shared, nil)
		must(t, err)
		defer tx.Rollback()
		must(t, outbox.AppendMessageTx(tx.Tx, eventbusbiz.Message{
			Destination: "aster.workitem.v1", ID: "0190b6a0-0000-7000-8000-000000000001", Source: "urn:aster:workitem",
			Type: "io.aster.workitem.updated.v1", DataSchema: "urn:aster:schema:workitem:WorkItemUpdatedV1:1.0.0",
			Subject: "work_item/item", TenantID: "tenant", OccurredAt: time.Unix(1, 0),
		}))
		must(t, tx.Commit())
		queue := outbox.NewService(platformdb.NewTxManager(relay))
		lease, err := queue.LeaseMessageRelay(t.Context())
		must(t, err)
		if lease == nil {
			t.Fatal("the relay account sees no message")
		}
		settled, err := queue.CompleteMessageRelay(t.Context(), *lease)
		must(t, err)
		if !settled {
			t.Fatal("the relay account did not settle its lease")
		}
		assertRuntimeMutationDenied(t, relay, "UPDATE message_outbox SET payload = ''")
		assertRuntimeMutationDenied(t, relay, "DELETE FROM message_relay_queue")
		assertRuntimeMutationDenied(t, relay, "SELECT * FROM message_relay_streams")
		assertRuntimeMutationDenied(t, relay, "SELECT * FROM records")
		assertRuntimeMutationDenied(t, relay, "SELECT * FROM event_log_positions")
		assertRuntimeMutationDenied(t, relay, "UPDATE message_quarantine SET paused = false")
		if _, err := queue.EventBacklogSnapshot(ctx); err != nil {
			t.Fatalf("relay backlog collection: %v", err)
		}
		assertRuntimeMutationDenied(t, shared, "UPDATE message_relay_queue SET published_at = NULL")
		assertRuntimeMutationDenied(t, shared, "UPDATE message_outbox SET payload = ''")
	})

	// The first query has already acquired its repeatable-read snapshot. Commit
	// the active manifest and an additional real ACL before the status query.
	exec("CREATE TABLE grant_probe (id int)")
	must(t, schema.CheckRuntimeSchema(ctx, shared))
	assertRuntimeMutationDenied(t, shared, "SELECT * FROM grant_probe")
	var namespace string
	must(t, db.QueryRowContext(ctx, "SELECT current_schema()").Scan(&namespace))
	// Publish the pending release before startup. Commit the real deployment
	// block in between the reader's login and status queries.
	var originalView string
	must(t, db.QueryRowContext(ctx, "SELECT pg_get_viewdef('runtime_service_grants_desired'::regclass)").Scan(&originalView))
	exec(fmt.Sprintf(`CREATE OR REPLACE VIEW runtime_service_grants_desired AS
 WITH previous AS (%[1]s)
 SELECT * FROM previous WHERE role_name <> 'aster_identity_runtime'
 UNION ALL
 SELECT role_name, object_name, owner_service, permissions, task, 'expanded', lock_column, %[2]d::bigint, %[3]d::bigint
 FROM previous WHERE role_name = 'aster_identity_runtime'
 UNION ALL
 SELECT 'aster_identity_runtime', 'grant_probe', 'identity', 's', '', 'expanded', NULL, %[2]d::bigint, %[3]d::bigint`,
		strings.TrimSuffix(strings.TrimSpace(originalView), ";"), release+1, floor))
	checkVersions(release+1, sql.NullInt64{Int64: release, Valid: true})
	check(nil)
	tracer := &grantCommitTracer{commit: func() {
		grantRuntimeFixtureAccess(t, db, "aster_identity_runtime")
	}}
	config := pgfixture.ConnectionConfig(t, db)
	config.RuntimeParams["role"] = "aster_identity_runtime"
	config.RuntimeParams["search_path"] = pgx.Identifier{namespace}.Sanitize()
	config.Tracer = tracer
	pool := stdlib.OpenDB(*config)
	defer pool.Close()
	must(t, schema.CheckServiceRuntimeSchema(ctx, pool, "identity"))
	tracer.assertAttempts(t, 2)
	checkVersions(release+1, sql.NullInt64{Int64: release + 1, Valid: true})
	exec("REVOKE SELECT ON grant_probe FROM aster_identity_runtime")
	tracer.times = nil
	if err := schema.CheckServiceRuntimeSchema(ctx, pool, "identity"); !errors.Is(err, schema.RuntimeSchemaInsufficientPrivileges) {
		t.Fatalf("persistent ACL drift: %v", err)
	}
	tracer.assertAttempts(t, 4)
	exec("GRANT SELECT ON grant_probe TO aster_identity_runtime")
	exec("UPDATE runtime_active_grants SET min_compatible_grants_version = $1 WHERE role_name = 'aster_identity_runtime'", release+1)
	tracer.times = nil
	if err := schema.CheckServiceRuntimeSchema(ctx, pool, "identity"); !errors.Is(err, schema.RuntimeSchemaUpgradeRequired) {
		t.Fatalf("grants contract: %v", err)
	}
	tracer.assertAttempts(t, 1)
	exec("DELETE FROM runtime_active_grants WHERE role_name = 'aster_identity_runtime'")
	checkVersions(release+1, sql.NullInt64{})
	check(schema.RuntimeSchemaBehind)
}

func checkIncompleteGrants(t *testing.T, db, identity *sql.DB, release, floor int64) {
	t.Helper()
	ctx := t.Context()
	exec := func(query string) {
		t.Helper()
		_, err := db.ExecContext(ctx, query)
		must(t, err)
	}
	reject := func(change string, want error) {
		t.Helper()
		if err := schema.CheckServiceRuntimeSchema(ctx, identity, "identity"); !errors.Is(err, want) {
			t.Fatalf("%s: got %v, want %v", change, err, want)
		}
	}
	const role = " WHERE role_name = 'aster_identity_runtime'"
	const oneObject = role + " AND object_name = 'record_comments'"
	reset := fmt.Sprintf(`UPDATE runtime_active_grants a SET grants_version = %d,
		min_compatible_grants_version = %d, role_grants_checksum = g.grants_checksum
		FROM runtime_service_grants g WHERE a.role_name = 'aster_identity_runtime'
		AND g.role_name = a.role_name AND g.object_name = a.object_name`, release, floor)
	next := fmt.Sprintf("grants_version = %d", release+1)
	otherFloor := int64(0) // a valid floor that differs from the others
	if floor == 0 {
		otherFloor = 1
	}
	for _, field := range []string{
		next, "grants_version = NULL",
		"role_grants_checksum = 'other'", "role_grants_checksum = NULL",
		fmt.Sprintf("min_compatible_grants_version = %d", otherFloor), "min_compatible_grants_version = NULL",
	} {
		exec("UPDATE runtime_active_grants SET " + field + oneObject)
		reject(field, schema.RuntimeSchemaBehind)
		exec(reset)
	}
	exec("UPDATE runtime_active_grants SET role_grants_checksum = 'wrong'" + role)
	reject("wrong digest", schema.RuntimeSchemaBehind)
	exec(reset)

	// A matching ACL for the remaining rows cannot prove completeness.
	exec("DELETE FROM runtime_active_grants" + oneObject)
	exec("REVOKE SELECT ON record_comments FROM aster_identity_runtime")
	reject("missing object and ACL", schema.RuntimeSchemaBehind)
	exec("UPDATE runtime_active_grants SET " + next + ", role_grants_checksum = 'expanded'" + role)
	reject("missing required object and ACL in the next release", schema.RuntimeSchemaBehind)
	exec(reset)
	exec(fmt.Sprintf(`INSERT INTO runtime_active_grants SELECT role_name, object_name, owner_service,
		permissions, task, grants_checksum, lock_column, %d, %d FROM runtime_service_grants`, release, floor) + oneObject)
	exec("GRANT SELECT ON record_comments TO aster_identity_runtime")

	const lock = role + " AND object_name = 'projects'"
	exec("UPDATE runtime_active_grants SET lock_column = NULL" + lock)
	exec("REVOKE UPDATE(runtime_lock) ON projects FROM aster_identity_runtime")
	reject("missing lock grant and ACL", schema.RuntimeSchemaBehind)
	exec("UPDATE runtime_active_grants SET lock_column = 'runtime_lock'" + lock)
	exec("GRANT UPDATE(runtime_lock) ON projects TO aster_identity_runtime")
	exec("ALTER TABLE projects RENAME COLUMN runtime_lock TO missing_lock")
	reject("missing physical lock column", schema.RuntimeSchemaInsufficientPrivileges)
	exec("ALTER TABLE projects RENAME COLUMN missing_lock TO runtime_lock")
	must(t, schema.CheckServiceRuntimeSchema(ctx, identity, "identity"))
}

type grantCommitTracer struct {
	commit func()
	times  []time.Time
}

func (tr *grantCommitTracer) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if strings.Contains(data.SQL, "runtime_schema_status") {
		tr.times = append(tr.times, time.Now())
		if tr.commit != nil {
			tr.commit()
			tr.commit = nil
		}
	}
	return ctx
}

func (*grantCommitTracer) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (tr *grantCommitTracer) assertAttempts(t *testing.T, want int) {
	t.Helper()
	if len(tr.times) != want {
		t.Fatalf("got %d status reads, want %d", len(tr.times), want)
	}
	for i := 1; i < want; i++ {
		if elapsed := tr.times[i].Sub(tr.times[i-1]); elapsed < time.Second {
			t.Fatalf("retry %d after %v, want at least 1s", i, elapsed)
		}
	}
}
