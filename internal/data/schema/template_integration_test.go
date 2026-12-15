package schema

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/stdlib"

	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	"github.com/AsterLabsHQ/aster-server/internal/data/jobs"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema/migrate"
)

const sampleRole = "aster_sample_runtime"

// Keep cluster-wide logins under the upgrade fixture's lock. A separate
// database from template0 rules out accidental reads from the shared schema.
func openTemplateDatabase(t *testing.T, shared upgradeFixture) (upgradeFixture, []migration) {
	t.Helper()
	cfg, err := pgx.ParseConfig(os.Getenv("ONES_TEST_DATABASE_URL"))
	if err != nil {
		t.Fatal(err)
	}
	name := shared.namespace
	shared.exec("CREATE DATABASE " + name + " TEMPLATE template0")
	t.Cleanup(func() {
		if _, err := shared.db.ExecContext(context.Background(), "DROP DATABASE IF EXISTS "+name+" WITH (FORCE)"); err != nil {
			t.Error(err)
		}
	})
	shared.exec("GRANT CONNECT ON DATABASE " + name + " TO " + sampleRole)
	cfg.Database = name
	cfg.RuntimeParams["search_path"] = name
	db := stdlib.OpenDB(*cfg)
	cfg = cfg.Copy()
	cfg.RuntimeParams["role"] = sampleRole
	login := stdlib.OpenDB(*cfg)
	t.Cleanup(func() { login.Close(); db.Close() })
	f := upgradeFixture{t, db, map[string]*sql.DB{sampleRole: login}, name}
	f.exec("CREATE SCHEMA " + name)
	raw := readFixtureSQL(t, "template/0001_infra.sql")
	plan, err := migrate.Embedded(fstest.MapFS{
		"migrations/0001_infra.sql":           {Data: []byte(raw)},
		"migrations/0002_domain_baseline.sql": {Data: []byte("CREATE TABLE sample_items(id text PRIMARY KEY)")},
	})
	if err != nil {
		t.Fatal(err)
	}
	plan.Refresh = func(ctx context.Context, tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, templateGrants(t, 1, "event_outbox")); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, runtimeStatusSQL)
		return err
	}
	if err := plan.Apply(t.Context(), db); err != nil {
		t.Fatal(err)
	}
	f.assert("SELECT NOT EXISTS (SELECT FROM runtime_active_grants)")
	f.assert("SELECT count(*)=2 AND bool_and(state='applied') FROM schema_migrations")
	var history []migration
	for _, e := range plan.History() {
		history = append(history, migration{e.Version, e.Name, e.Checksum})
	}
	return f, history
}

// Request full DML on the two logs to exercise the policy projection even
// when the manifest itself would allow updates.
func templateManifest(outboxes ...string) []runtimeGrant {
	grants := []runtimeGrant{
		{Object: "audit_events", Permissions: "siud"},
		{Object: "background_job_leases", Permissions: "siud"},
		{Object: "event_relay_queue", Permissions: "siu"},
		{Object: "event_relay_streams", Permissions: "siu"},
		{Object: "idempotency_keys", Permissions: "si"},
		{Object: "job_delivery_scopes", Permissions: "siu"},
		{Object: "runtime_schema_status", Permissions: "s"},
		{Object: "sample_items", Permissions: "i"},
	}
	for _, name := range outboxes {
		grants = append(grants, runtimeGrant{Object: name, Permissions: "siud"})
	}
	slices.SortFunc(grants, func(a, b runtimeGrant) int { return strings.Compare(a.Object, b.Object) })
	return grants
}

func templateGrants(t *testing.T, version int, outboxes ...string) string {
	t.Helper()
	grants := templateManifest(outboxes...)
	data, err := json.Marshal(grants)
	if err != nil {
		t.Fatal(err)
	}
	return fmt.Sprintf(`CREATE OR REPLACE VIEW runtime_service_grants_desired AS
        SELECT '%s'::text AS role_name, object AS object_name, 'sample'::text AS owner_service,
            permissions, ''::text AS task, '%s'::text AS role_grants_checksum, NULL::text AS lock_column,
            %d::bigint AS grants_version, 0::bigint AS min_compatible_grants_version
        FROM jsonb_to_recordset($grants$%s$grants$) AS g(object text, permissions text)`,
		sampleRole, grantChecksum(grants), version, data)
}

func checkTemplateStatus(t *testing.T, status runtimeStatus, history []migration, outboxes ...string) {
	t.Helper()
	if len(history) != 2 || len(status.Migrations) != len(history) {
		t.Fatalf("expected two migrations, got plan %v and ledger %v", history, status.Migrations)
	}
	for i := range history {
		if err := status.checkSchema(history[:i+1]); err != nil {
			t.Fatalf("template migration prefix %d: %v, ledger %+v", i+1, err, status.Migrations)
		}
	}
	if !status.PrivilegesReady || !status.coversGrants(templateManifest(outboxes...), status.Checksum, true) {
		t.Fatalf("unexpected active template grants: %+v", status)
	}
}

func TestInfrastructureTemplateOnPostgres(t *testing.T) {
	shared := openUpgradeFixtureWithRoles(t, []string{"aster_runtime", sampleRole})
	if err := shared.migrateV1(); err != nil {
		t.Fatal(err)
	}
	if err := SeedDemo(t.Context(), shared.db); err != nil {
		t.Fatal(err)
	}
	local, history := openTemplateDatabase(t, shared)
	compareTemplateCatalog(t, shared, local)
	checkTemplateAuditConstraints(t, local)
	for _, side := range []struct {
		name, role string
		f          upgradeFixture
	}{
		{"shared", "aster_runtime", shared}, {"standalone", sampleRole, local},
	} {
		t.Run(side.name, func(t *testing.T) {
			f := side.f
			f.t = t
			f.activate(side.role)
			status := f.readStatus(side.role)
			if side.role == sampleRole {
				checkTemplateStatus(t, status, history, "event_outbox")
			} else if !status.PrivilegesReady {
				t.Fatal("runtime ACL not ready")
			}
			f.assert(`SELECT count(*)=2 AND bool_and(append_only AND can_insert AND NOT can_delete
                AND NOT can_update AND privileges_match AND
                (update_column IS NOT DISTINCT FROM CASE WHEN $1='aster_runtime' AND object_name='event_outbox'
                THEN 'cross_space_authorizations_captured'::name END))
                FROM runtime_object_privileges WHERE role_name=$1 AND object_name IN ('audit_events','event_outbox')`, side.role)
			f.assert(`SELECT NOT has_table_privilege($1::name,'runtime_active_grants','SELECT')
                AND NOT has_table_privilege($1::name,'schema_migrations','SELECT')`, side.role)
			f.exec(`CREATE TABLE clock_probe(created_at timestamptz, updated_at timestamptz);
				CREATE TRIGGER touch BEFORE UPDATE ON clock_probe FOR EACH ROW EXECUTE FUNCTION set_core_entity_updated_at();
				INSERT INTO clock_probe VALUES ('epoch','epoch'),('epoch','infinity'),('infinity','epoch')`)
			f.assert(`WITH touched AS (
				UPDATE clock_probe SET updated_at='-infinity' RETURNING created_at, updated_at
			) SELECT count(*) FILTER (WHERE updated_at=statement_timestamp())=1
				AND count(*) FILTER (WHERE updated_at='infinity')=2
				AND bool_and(updated_at >= created_at) FROM touched`)
			checkTemplateLeases(t, f, side.role)
			checkTemplateEvents(t, f, side.role)
		})
	}
}

func checkTemplateLeases(t *testing.T, f upgradeFixture, role string) {
	t.Helper()
	ctx, login := t.Context(), f.logins[role]
	queue := jobs.WebhookDeliveryQueue
	if role == sampleRole {
		queue = "sample_delivery"
	}
	store := jobs.NewStore(login, jobs.Policy{})
	key := jobs.Key{Queue: string(queue), TenantID: DemoTenantID, ScopeID: "route", ID: "job"}
	claim := func() *jobs.Lease {
		t.Helper()
		lease, err := store.Claim(ctx, key)
		if err != nil || lease == nil {
			t.Fatalf("claim: %+v, %v", lease, err)
		}
		return lease
	}
	first := claim()
	if other, err := store.Claim(ctx, key); err != nil || other != nil {
		t.Fatalf("claimed busy lease: %+v, %v", other, err)
	}
	f.exec("UPDATE background_job_leases SET leased_until = '-infinity' WHERE job_key = 'job'")
	current := claim()
	if err := store.Release(ctx, first); !errors.Is(err, jobs.ErrLeaseLost) {
		t.Fatalf("stale release: %v", err)
	}
	if failure, err := store.Fail(ctx, current, "timeout"); err != nil || failure.Attempt != 1 || failure.NextAttemptAt == nil {
		t.Fatalf("retry: %+v, %v", failure, err)
	}
	f.exec("UPDATE background_job_leases SET available_at = '-infinity' WHERE job_key = 'job'")
	retry := claim()
	if retry.Attempts != 1 {
		t.Fatalf("lost attempt count: %+v", retry)
	}
	err := platformdb.NewTxManager(login).ReadWrite(ctx, func(tx *sql.Tx) error {
		if err := jobs.TouchDeliveryScopeTx(ctx, tx, queue, key.TenantID, key.ScopeID); err != nil {
			return err
		}
		if err := jobs.RecordDeliveryOutcomeTx(ctx, tx, queue, key.TenantID, key.ScopeID, false); err != nil {
			return err
		}
		return store.Complete(ctx, tx, retry)
	})
	if err != nil {
		t.Fatal(err)
	}
	f.assert(`SELECT count(*) = 2 AND NOT EXISTS (SELECT FROM background_job_leases WHERE job_key = 'job')
        FROM job_delivery_scopes WHERE queue_kind = $1 AND tenant_id = $2 AND route_key IN ('', 'route')`, queue, key.TenantID)
}

func checkTemplateAuditConstraints(t *testing.T, f upgradeFixture) {
	t.Helper()
	f.exec(`INSERT INTO audit_events (id, tenant_id, scope_kind, scope_id, actor_kind, actor_id,
		origin_kind, origin_id, caused_by_automation_project_id, caused_by_automation_run_id,
		request_id, event_type, resource_type, resource_id, resource_revision, details, private_changes)
		VALUES ('probe','tenant','sample','item','member','actor','timer','source','project','run',
			'request','sample.created','item','item',1,'{}','[]')`)
	for _, change := range []string{
		"actor_kind='Automation'", "actor_kind=''", "actor_id=''",
		"origin_kind='Automation'", "origin_kind=''", "origin_id=''",
		"origin_kind=NULL", "origin_id=NULL",
		"caused_by_automation_project_id=''", "caused_by_automation_run_id=''",
		"caused_by_automation_project_id=NULL", "caused_by_automation_run_id=NULL",
		"resource_revision=-1", "private_changes='{}'", "scope_kind=''", "scope_id=''",
	} {
		_, err := f.db.ExecContext(t.Context(), "UPDATE audit_events SET "+change+" WHERE id='probe'")
		var pgErr *pgconn.PgError
		if !errors.As(err, &pgErr) || pgErr.Code != "23514" {
			t.Fatalf("expected CHECK violation for %s, got %v", change, err)
		}
	}
	f.exec("DELETE FROM audit_events WHERE id='probe'")
}

// Compare catalog definitions, including column defaults, collations, identity,
// unique indexes, partial predicates and CHECK expressions.
func compareTemplateCatalog(t *testing.T, shared, local upgradeFixture) {
	t.Helper()
	local.assert(`SELECT count(*)=11 AND bool_and(relname NOT IN ('event_projection_counts','space_event_outbox'))
		FROM pg_class WHERE relnamespace=current_schema()::regnamespace AND relkind='r'
		AND relname NOT IN ('schema_migrations','sample_items')`)
	local.exec(`INSERT INTO event_projection_quarantine (consumer, stream, partition, offset_id, reason)
		VALUES ('sample', 'input', 0, 1, 'sample_error')`)
	local.assert(`SELECT count(*)=1 AND bool_and(conrelid='event_relay_queue'::regclass AND confrelid='event_relay_streams'::regclass)
        FROM pg_constraint WHERE connamespace=current_schema()::regnamespace AND contype='f'`)
	const columns = `SELECT attname || ' ' || format_type(atttypid,atttypmod) || ' ' || attnotnull::text || ' ' ||
            attidentity::text || ' ' || attcollation::regcollation::text || ' ' || coalesce(pg_get_expr(adbin,adrelid),'')
        FROM pg_attribute LEFT JOIN pg_attrdef ON adrelid=attrelid AND adnum=attnum
        WHERE attrelid=$1::regclass AND attnum>0 AND NOT attisdropped`
	const indexes = `SELECT CASE WHEN indisprimary THEN 'pk ' WHEN indisunique THEN 'unique ' ELSE '' END ||
        split_part(pg_get_indexdef(indexrelid),' USING ',2) FROM pg_index WHERE indrelid=$1::regclass AND indisvalid`
	const checks = `SELECT pg_get_constraintdef(oid) FROM pg_constraint
		WHERE conrelid=$1::regclass AND contype='c'`
	// Drop only the shared checks tied to removed columns or relaxed enums.
	// Keep all local definitions, including the replacements, in the comparison.
	const sharedChecks = checks + ` AND (conrelid, conname) NOT IN (
		('audit_events'::regclass, 'audit_events_actor_identity'),
		('audit_events'::regclass, 'audit_events_automation_causation_scope'),
		('audit_events'::regclass, 'audit_events_check'),
		('audit_events'::regclass, 'audit_events_cross_space_sync_record_canonical'),
		('event_outbox'::regclass, 'event_outbox_customer_payload_check'),
		('idempotency_keys'::regclass, 'idempotency_keys_actor_identity'),
		('idempotency_keys'::regclass, 'idempotency_keys_record_scope'),
		('event_relay_streams'::regclass, 'event_relay_streams_scope_kind_check'),
		('event_projection_quarantine'::regclass, 'event_projection_quarantine_reason_check'),
		('job_delivery_scopes'::regclass, 'job_delivery_scopes_queue_kind_check'))`
	read := func(f upgradeFixture, query, table string) []string {
		t.Helper()
		rows, err := f.db.QueryContext(t.Context(), query, table)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var values []string
		for rows.Next() {
			var v string
			if err := rows.Scan(&v); err != nil {
				t.Fatal(err)
			}
			values = append(values, v)
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		return values
	}
	shared.exec("CREATE TABLE check_name_probe (id integer CONSTRAINT audit_events_check CHECK (id > 0))")
	if len(read(shared, sharedChecks, "check_name_probe")) != 1 {
		t.Fatal("audit_events_check on another table was excluded from the comparison")
	}
	shared.exec("DROP TABLE check_name_probe")
	for _, table := range []string{"audit_events", "event_outbox", "event_projection_inbox",
		"event_projection_partition_offsets", "event_projection_quarantine", "event_relay_streams",
		"event_relay_queue", "background_job_leases", "job_delivery_scopes", "idempotency_keys", "runtime_active_grants"} {
		want := read(shared, columns, table)
		keys := read(shared, indexes, table)
		rules := read(shared, sharedChecks, table)
		switch table {
		case "event_relay_streams":
			rules = append(rules, "CHECK ((scope_kind <> ''::text))")
		case "event_projection_quarantine":
			rules = append(rules, "CHECK ((reason ~ '^[a-z][a-z0-9_]{0,79}$'::text))")
		case "job_delivery_scopes":
			rules = append(rules, "CHECK ((queue_kind <> ''::text))")
		case "audit_events", "event_outbox", "idempotency_keys":
			rules = append(rules, "CHECK ((scope_kind <> ''::text))", "CHECK ((scope_id <> ''::text))")
			want = slices.DeleteFunc(want, func(v string) bool {
				col, _, _ := strings.Cut(v, " ")
				return strings.HasPrefix(col, "actor_") || strings.HasPrefix(col, "cross_space_") ||
					slices.Contains([]string{"project_id", "customer_visible", "customer_payload", "member_id", "installation_id", "record_id"}, col)
			})
			want = append(want, "scope_kind text true  \"default\" ", "scope_id text true  \"default\" ")
			switch table {
			case "audit_events":
				rules = append(rules,
					`CHECK (((actor_kind COLLATE "C") ~ '^[a-z][a-z0-9_]{0,79}$'::text))`,
					`CHECK (((origin_kind COLLATE "C") ~ '^[a-z][a-z0-9_]{0,79}$'::text))`,
					"CHECK ((actor_id <> ''::text))", "CHECK ((origin_id <> ''::text))",
					"CHECK (((origin_kind IS NULL) = (origin_id IS NULL)))",
					"CHECK ((caused_by_automation_project_id <> ''::text))",
					"CHECK ((caused_by_automation_run_id <> ''::text))")
				want = append(want, "actor_kind text true  \"default\" ", "actor_id text false  \"default\" ",
					"origin_kind text false  \"default\" ", "origin_id text false  \"default\" ")
				keys = slices.DeleteFunc(keys, func(v string) bool {
					return !strings.HasPrefix(v, "pk ") && !strings.HasPrefix(v, "unique btree (tenant_id, project_id, id)") &&
						!strings.Contains(v, "caused_by_automation_project_id") && !strings.HasSuffix(v, "resource_type, resource_id, occurred_at)")
				})
			case "event_outbox":
				keys = slices.DeleteFunc(keys, func(v string) bool { return strings.Contains(v, "customer_visible") })
			case "idempotency_keys":
				rules = append(rules, "CHECK ((actor_kind <> ''::text))", "CHECK ((actor_id <> ''::text))")
				want = append(want, "actor_kind text true  \"default\" ", "actor_id text true  \"default\" ",
					"expires_at timestamp with time zone false  - ")
				keys = []string{"pk btree (tenant_id, scope_kind, scope_id, actor_kind, actor_id, operation, key)",
					"btree (expires_at) WHERE (expires_at IS NOT NULL)"}
			}
			for i, key := range keys {
				keys[i] = strings.Replace(key, "tenant_id, project_id, ", "tenant_id, scope_kind, scope_id, ", 1)
			}
		}
		compare := func(kind string, want, got []string) {
			t.Helper()
			slices.Sort(want)
			slices.Sort(got)
			if len(want) == 0 || !slices.Equal(want, got) {
				t.Errorf("%s %s\nwant %q\n got %q", table, kind, want, got)
			}
		}
		compare("columns", want, read(local, columns, table))
		compare("indexes", keys, read(local, indexes, table))
		compare("checks", rules, read(local, checks, table))
	}
}

func TestTemplateProvisionOnPostgres(t *testing.T) {
	shared := openUpgradeFixtureWithRoles(t, []string{sampleRole})
	f, history := openTemplateDatabase(t, shared)
	reject := func() {
		t.Helper()
		if err := f.provision(provisionPath, sampleRole, nil); err == nil || !strings.Contains(err.Error(), "effective migration owner") {
			t.Fatalf("expected migration owner guard, got %v", err)
		}
		f.assert("SELECT NOT EXISTS (SELECT FROM runtime_active_grants)")
	}
	f.exec("ALTER TABLE event_outbox OWNER TO " + sampleRole)
	reject()
	f.exec("CREATE TABLE event_outbox_v2 (id text PRIMARY KEY)")
	reject()
	f.exec("ALTER TABLE event_outbox OWNER TO CURRENT_USER; ALTER TABLE event_outbox_v2 OWNER TO " + sampleRole)
	reject()
	f.exec("DROP TABLE event_outbox_v2; CREATE VIEW event_outbox_v2 AS SELECT event_id FROM event_outbox")
	reject()
	f.exec("DROP VIEW event_outbox_v2; ALTER TABLE event_outbox RENAME TO missing")
	reject()
	// Exercise the v2 name and policy only. Its actual DDL belongs to B4.
	f.exec("ALTER TABLE missing RENAME TO event_outbox_v2; ALTER TABLE event_outbox_v2 OWNER TO " + sampleRole)
	reject()
	f.exec("ALTER TABLE event_outbox_v2 OWNER TO CURRENT_USER")
	f.exec(`CREATE OR REPLACE VIEW runtime_table_write_policy (relation_name, update_column) AS
        VALUES ('audit_events'::name,NULL::name),('event_outbox_v2'::name,NULL::name)`)
	f.exec(templateGrants(t, 1, "event_outbox_v2"))
	f.activate(sampleRole)
	checkTemplateStatus(t, f.readStatus(sampleRole), history, "event_outbox_v2")
	f.assert(`SELECT has_table_privilege($1::name,'event_outbox_v2','INSERT')
        AND NOT has_any_column_privilege($1::name,'event_outbox_v2','UPDATE')
        AND NOT has_table_privilege($1::name,'event_outbox_v2','DELETE')`, sampleRole)

	f.exec(`ALTER TABLE event_outbox_v2 RENAME TO event_outbox;
		CREATE TABLE event_outbox_v2 (id text PRIMARY KEY);
		CREATE OR REPLACE VIEW runtime_table_write_policy (relation_name, update_column) AS
		VALUES ('audit_events'::name,NULL::name),('event_outbox'::name,NULL::name),('event_outbox_v2'::name,NULL::name)`)
	f.exec(templateGrants(t, 2, "event_outbox", "event_outbox_v2"))
	f.activate(sampleRole)
	checkTemplateStatus(t, f.readStatus(sampleRole), history, "event_outbox", "event_outbox_v2")
	f.assert(`SELECT count(*)=2 AND bool_and(append_only AND privileges_match AND update_column IS NULL
		AND has_table_privilege(role_name::name,object_oid,'INSERT')
		AND NOT has_any_column_privilege(role_name::name,object_oid,'UPDATE')
		AND NOT has_table_privilege(role_name::name,object_oid,'DELETE'))
		FROM runtime_object_privileges WHERE role_name=$1 AND object_name IN ('event_outbox','event_outbox_v2')`, sampleRole)
}
