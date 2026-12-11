package api_test

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"

	"ones.local/backend/internal/platform/schema"
	"ones.local/backend/internal/testworld/pgfixture"
)

func TestEventStreamMigrationPreservesLegacyWatermarksOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	name := "ones_event_stream_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	identifier := pgx.Identifier{name}.Sanitize()
	_, err := db.ExecContext(ctx, "CREATE SCHEMA "+identifier)
	must(t, err)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		_, err := db.ExecContext(ctx, "DROP SCHEMA "+identifier+" CASCADE")
		must(t, err)
	})
	config := pgfixture.ConnectionConfig(t, db)
	config.RuntimeParams["search_path"] = identifier
	legacy := stdlib.OpenDB(*config)
	t.Cleanup(func() { must(t, legacy.Close()) })
	var currentSchema string
	must(t, legacy.QueryRowContext(ctx, `SELECT current_schema()`).Scan(&currentSchema))
	if currentSchema != name {
		t.Fatalf("legacy connection schema = %q, want isolated %q", currentSchema, name)
	}

	const baselineName = "0001_baseline.sql"
	const baselineChecksum = "b7ce4df4de718536bc6bfe8dcc02f514df39e5d2246abb4f5ff813000476933a"
	baseline, err := os.ReadFile("../platform/schema/migrations/" + baselineName)
	must(t, err)
	if actual := fmt.Sprintf("%x", sha256.Sum256(baseline)); actual != baselineChecksum {
		t.Fatalf("fixture needs the original deployed baseline, got SHA-256 %s", actual)
	}
	importedAt := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	tx, err := legacy.BeginTx(ctx, nil)
	must(t, err)
	defer tx.Rollback()
	_, err = tx.ExecContext(ctx, `CREATE TABLE schema_migrations (
		name text PRIMARY KEY, checksum text NOT NULL, applied_at timestamptz NOT NULL DEFAULT now()
	)`)
	must(t, err)
	_, err = tx.ExecContext(ctx, string(baseline))
	must(t, err)
	_, err = tx.ExecContext(ctx, `INSERT INTO schema_migrations (name,checksum,applied_at) VALUES ($1,$2,$3)`,
		baselineName, baselineChecksum, importedAt)
	must(t, err)
	_, err = tx.ExecContext(ctx, `
		INSERT INTO tenants (id,name) VALUES ('legacy','Legacy tenant');
		INSERT INTO tenant_members (tenant_id,id,kind,name) VALUES ('legacy','actor','agent','Legacy actor');
		INSERT INTO spaces (tenant_id,id,name) VALUES ('legacy','space','Legacy space');
		INSERT INTO projects (tenant_id,id,space_id,name) VALUES
			('legacy','a','space','Project A'), ('legacy','b','space','Project B');
		INSERT INTO applications (tenant_id,id,name,visibility,scopes)
			VALUES ('legacy','app','Legacy application','private',ARRAY['events:read','work_items:write']);
		INSERT INTO application_installations (tenant_id,id,application_id,authorized_scopes,secret_digest)
			VALUES ('legacy','install','app',ARRAY['events:read','work_items:write'],decode(repeat('00',32),'hex'));
		INSERT INTO application_project_grants (tenant_id,installation_id,project_id,role)
			VALUES ('legacy','install','a','editor');
		INSERT INTO audit_events (id,tenant_id,project_id,actor_member_id,request_id,event_type,resource_type,resource_id,details)
			SELECT event_id,'legacy',project_id,'actor','legacy-request','work_item.created','work_item',event_id,'{}'
			FROM (VALUES ('a1','a'),('a3','a'),('a4','a'),('b1','b'),('b2','b'),('b3','b')) AS events(event_id,project_id);
		INSERT INTO event_outbox (position,event_id,tenant_id,project_id,event_type,schema_version,payload)
			OVERRIDING SYSTEM VALUE VALUES
			(44,'a1','legacy','a','work_item.created',1,'{}'), (900,'a3','legacy','a','work_item.created',1,'{}'),
			(1200,'a4','legacy','a','work_item.created',1,'{}'), (260,'b1','legacy','b','work_item.created',1,'{}'),
			(950,'b2','legacy','b','work_item.created',1,'{}'), (1250,'b3','legacy','b','work_item.created',1,'{}');
		INSERT INTO space_audit_events (id,tenant_id,space_id,actor_member_id,request_id,event_type,details,occurred_at)
			VALUES ('space1','legacy','space','actor','legacy-request','space.updated','{}',now());
		INSERT INTO space_event_outbox (position,event_id,tenant_id,space_id,event_type,schema_version,payload,occurred_at)
			OVERRIDING SYSTEM VALUE VALUES (44,'space1','legacy','space','space.updated',1,'{}',now());
		INSERT INTO event_relay_streams (tenant_id,scope_kind,scope_id,last_sequence)
			VALUES ('legacy','project','a',4), ('legacy','project','b',3), ('legacy','space','space',1);
		INSERT INTO event_relay_queue (tenant_id,scope_kind,scope_id,stream_sequence,event_id,event_type,schema_version,occurred_at)
			SELECT 'legacy',scope_kind,scope_id,sequence,event_id,event_type,1,now()
			FROM (VALUES ('project','a',1,'a1','work_item.created'),
				('project','a',2,'pruned-a2','work_item.created'), ('project','a',3,'a3','work_item.created'),
				('project','a',4,'a4','work_item.created'), ('project','b',1,'b1','work_item.created'),
				('project','b',2,'b2','work_item.created'), ('project','b',3,'b3','work_item.created'),
				('space','space',1,'space1','space.updated')) AS events(scope_kind,scope_id,sequence,event_id,event_type);
		INSERT INTO event_subscriptions (tenant_id,id,project_id,installation_id,authorization_id,event_types,
			endpoint_url,signing_seed,cursor_key,start_position,state,activated_at)
			SELECT 'legacy','sub','a','install',authorization_id,ARRAY['work_item.created'],
				'https://example.invalid',decode(repeat('01',32),'hex'),decode(repeat('02',32),'hex'),250,'active',now()
			FROM application_project_grants WHERE (tenant_id,installation_id,project_id)=('legacy','install','a');
		INSERT INTO event_webhook_dispatch_progress (tenant_id,subscription_id,position,scanned_at)
			VALUES ('legacy','sub',900,now());
		INSERT INTO automation_rules (tenant_id,project_id,id,current_revision) VALUES ('legacy','a','rule',1);
		INSERT INTO automation_rule_revisions (tenant_id,project_id,rule_id,revision,name,installation_id,
			authorization_id,enabled,trigger,conditions,action,start_position,created_by_member_id)
			SELECT 'legacy','a','rule',1,'Legacy rule','install',authorization_id,true,
				'{"eventType":"work_item.created"}','[]','{}',900,'actor'
			FROM application_project_grants WHERE (tenant_id,installation_id,project_id)=('legacy','install','a');
		INSERT INTO automation_rule_progress (tenant_id,project_id,rule_id,rule_revision,last_position)
			VALUES ('legacy','a','rule',1,1200);`)
	must(t, err)
	must(t, tx.Commit())

	if err := schema.CheckRuntimeSchema(ctx, legacy); !errors.Is(err, schema.RuntimeSchemaBehind) {
		t.Fatalf("pre-migration runtime schema check = %v, want behind", err)
	}
	checkMigrated := func() {
		t.Helper()
		var installed, baselineFound int
		must(t, legacy.QueryRowContext(ctx, `SELECT count(*),count(*) FILTER (WHERE name=$1 AND checksum=$2 AND applied_at=$3)
			FROM schema_migrations`, baselineName, baselineChecksum, importedAt).Scan(&installed, &baselineFound))
		if installed != 2 || baselineFound != 1 {
			t.Fatalf("migration ledger rows = %d, original baseline row matches = %d", installed, baselineFound)
		}
		must(t, schema.CheckRuntimeSchema(ctx, legacy))

		for _, want := range []struct {
			eventID  string
			sequence int64
			raw      sql.NullInt64
		}{
			{"a1", 1, sql.NullInt64{Int64: 44, Valid: true}}, {"pruned-a2", 2, sql.NullInt64{}},
			{"a3", 3, sql.NullInt64{Int64: 900, Valid: true}}, {"a4", 4, sql.NullInt64{Int64: 1200, Valid: true}},
			{"b1", 1, sql.NullInt64{Int64: 260, Valid: true}}, {"space1", 1, sql.NullInt64{Int64: 44, Valid: true}},
		} {
			var sequence int64
			var raw sql.NullInt64
			must(t, legacy.QueryRowContext(ctx, `SELECT stream_sequence,outbox_position FROM event_relay_queue WHERE event_id=$1`,
				want.eventID).Scan(&sequence, &raw))
			if sequence != want.sequence || raw != want.raw {
				t.Fatalf("migrated relay event %s = (%d,%+v), want (%d,%+v)", want.eventID, sequence, raw, want.sequence, want.raw)
			}
		}
		var startRaw, startSequence, webhookSequence, ruleStart, ruleProgress int64
		must(t, legacy.QueryRowContext(ctx, `SELECT s.start_position,s.start_sequence,p.position,r.start_position,a.last_position
			FROM event_subscriptions s JOIN event_webhook_dispatch_progress p ON (s.tenant_id,s.id)=(p.tenant_id,p.subscription_id)
			JOIN automation_rule_revisions r ON (s.tenant_id,s.project_id)=(r.tenant_id,r.project_id)
			JOIN automation_rule_progress a ON (r.tenant_id,r.project_id,r.rule_id,r.revision)
				=(a.tenant_id,a.project_id,a.rule_id,a.rule_revision)
			WHERE (s.tenant_id,s.id,r.rule_id)=('legacy','sub','rule')`).
			Scan(&startRaw, &startSequence, &webhookSequence, &ruleStart, &ruleProgress))
		if startRaw != 250 || startSequence != 2 || webhookSequence != 3 || ruleStart != 3 || ruleProgress != 4 {
			t.Fatalf("migrated watermarks = start (%d,%d), webhook %d, automation (%d,%d), want (250,2), 3, (3,4)",
				startRaw, startSequence, webhookSequence, ruleStart, ruleProgress)
		}
	}
	must(t, schema.Migrate(ctx, legacy))
	checkMigrated()
	must(t, schema.Migrate(ctx, legacy))
	checkMigrated()
}
