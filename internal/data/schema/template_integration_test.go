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
	"github.com/jackc/pgx/v5/stdlib"

	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	"github.com/AsterLabsHQ/aster-server/internal/data/jobs"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema/migrate"
)

const sampleRole = "aster_sample_runtime"

// Keep cluster-wide logins under the upgrade fixture's lock. A separate
// database from template0 rules out accidental reads from the shared schema.
func openTemplateDatabase(t *testing.T, shared upgradeFixture) upgradeFixture {
	t.Helper()
	cfg, err := pgx.ParseConfig(os.Getenv("ONES_TEST_DATABASE_URL"))
	if err != nil {
		t.Fatal(err)
	}
	name := shared.namespace
	shared.exec("CREATE DATABASE " + name + " TEMPLATE template0")
	t.Cleanup(func() {
		if _, err := shared.db.ExecContext(context.Background(), "DROP DATABASE "+name); err != nil {
			t.Error(err)
		}
	})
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
		if _, err := tx.ExecContext(ctx, templateGrants(t, "event_outbox")); err != nil {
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
	return f
}

// Request full DML on the two logs to exercise the policy projection even
// when the manifest itself would allow updates.
func templateGrants(t *testing.T, outbox string) string {
	t.Helper()
	grants := []runtimeGrant{
		{Object: "audit_events", Permissions: "siud"},
		{Object: "background_job_leases", Permissions: "siud"},
		{Object: outbox, Permissions: "siud"},
		{Object: "event_relay_queue", Permissions: "siu"},
		{Object: "event_relay_streams", Permissions: "siu"},
		{Object: "idempotency_keys", Permissions: "si"},
		{Object: "job_delivery_scopes", Permissions: "siu"},
		{Object: "runtime_schema_status", Permissions: "s"},
		{Object: "sample_items", Permissions: "i"},
	}
	data, err := json.Marshal(grants)
	if err != nil {
		t.Fatal(err)
	}
	return fmt.Sprintf(`CREATE OR REPLACE VIEW runtime_service_grants_desired AS
        SELECT '%s'::text AS role_name, object AS object_name, 'sample'::text AS owner_service,
            permissions, ''::text AS task, '%s'::text AS role_grants_checksum, NULL::text AS lock_column,
            1::bigint AS grants_version, 0::bigint AS min_compatible_grants_version
        FROM jsonb_to_recordset($grants$%s$grants$) AS g(object text, permissions text)`,
		sampleRole, grantChecksum(grants), data)
}

func TestInfrastructureTemplateOnPostgres(t *testing.T) {
	shared := openUpgradeFixtureWithRoles(t, []string{"aster_runtime", sampleRole})
	if err := shared.migrateV1(); err != nil {
		t.Fatal(err)
	}
	if err := SeedDemo(t.Context(), shared.db); err != nil {
		t.Fatal(err)
	}
	local := openTemplateDatabase(t, shared)
	compareTemplateCatalog(t, shared, local)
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
			if !f.readStatus(side.role).PrivilegesReady {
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

// Compare catalog definitions, including column defaults, collations, identity,
// unique indexes and partial predicates. Normalize only the ADR scope changes.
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
	for _, table := range []string{"audit_events", "event_outbox", "event_projection_inbox",
		"event_projection_partition_offsets", "event_projection_quarantine", "event_relay_streams",
		"event_relay_queue", "background_job_leases", "job_delivery_scopes", "idempotency_keys", "runtime_active_grants"} {
		want := read(shared, columns, table)
		keys := read(shared, indexes, table)
		switch table {
		case "audit_events", "event_outbox", "idempotency_keys":
			want = slices.DeleteFunc(want, func(v string) bool {
				col, _, _ := strings.Cut(v, " ")
				return strings.HasPrefix(col, "actor_") || strings.HasPrefix(col, "cross_space_") ||
					slices.Contains([]string{"project_id", "customer_visible", "customer_payload", "member_id", "installation_id", "record_id"}, col)
			})
			want = append(want, "scope_kind text true  \"default\" ", "scope_id text true  \"default\" ")
			switch table {
			case "audit_events":
				want = append(want, "actor_kind text true  \"default\" ", "actor_id text false  \"default\" ",
					"origin_kind text false  \"default\" ", "origin_id text false  \"default\" ")
				keys = slices.DeleteFunc(keys, func(v string) bool {
					return !strings.HasPrefix(v, "pk ") && !strings.HasPrefix(v, "unique btree (tenant_id, project_id, id)") &&
						!strings.Contains(v, "caused_by_automation_project_id") && !strings.HasSuffix(v, "resource_type, resource_id, occurred_at)")
				})
			case "event_outbox":
				keys = slices.DeleteFunc(keys, func(v string) bool { return strings.Contains(v, "customer_visible") })
			case "idempotency_keys":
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
	}
}

func TestTemplateProvisionOnPostgres(t *testing.T) {
	shared := openUpgradeFixtureWithRoles(t, []string{sampleRole})
	f := openTemplateDatabase(t, shared)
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
	f.exec("DROP TABLE event_outbox_v2")
	f.exec("ALTER TABLE event_outbox OWNER TO CURRENT_USER; ALTER TABLE event_outbox RENAME TO missing")
	reject()
	// Exercise the v2 name and policy only. Its actual DDL belongs to B4.
	f.exec("ALTER TABLE missing RENAME TO event_outbox_v2; ALTER TABLE event_outbox_v2 OWNER TO " + sampleRole)
	reject()
	f.exec("ALTER TABLE event_outbox_v2 OWNER TO CURRENT_USER")
	f.exec(`CREATE OR REPLACE VIEW runtime_table_write_policy (relation_name, update_column) AS
        VALUES ('audit_events'::name,NULL::name),('event_outbox_v2'::name,NULL::name)`)
	f.exec(templateGrants(t, "event_outbox_v2"))
	f.activate(sampleRole)
	if !f.readStatus(sampleRole).PrivilegesReady {
		t.Fatal("v2-only ACL not ready")
	}
	f.assert(`SELECT has_table_privilege($1::name,'event_outbox_v2','INSERT')
        AND NOT has_any_column_privilege($1::name,'event_outbox_v2','UPDATE')`, sampleRole)
}
