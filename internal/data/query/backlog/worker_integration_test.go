package backlog_test

import (
	"os"
	"strings"
	"testing"
	"time"

	"github.com/AsterLabsHQ/aster-server/internal/data/automation"
	"github.com/AsterLabsHQ/aster-server/internal/data/query/backlog"
	"github.com/AsterLabsHQ/aster-server/internal/data/query/backlog/queues"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/pkg/telemetry"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
)

func TestMain(m *testing.M) { os.Exit(pgfixture.Run(m)) }

func TestEmptySelectionDoesNotOpenTransaction(t *testing.T) {
	samples, err := backlog.Observe(t.Context(), nil, nil, nil)
	if err != nil || len(samples) != 0 {
		t.Fatalf("no queues selected: samples=%v, err=%v", samples, err)
	}
}

func TestWorkerBacklogHandoffOnPostgres(t *testing.T) {
	ctx := t.Context()
	trace := new(pgfixture.QueryTrace)
	db := pgfixture.OpenWithTracer(t, ctx, trace)
	if _, err := queues.Observe(ctx, db, []string{"record_import"}, nil, queues.Project); err == nil {
		t.Fatal("project reader accepted a workitem queue")
	}
	for _, tc := range []struct {
		queue, source string
		excluded      []string
	}{
		{"workflow_upgrade", "project_workflow_upgrade_jobs", []string{"work_item_type_reuses", "record_node_intents", "automation_rules", "file_uploads", "job_delivery_scopes"}},
		{"webhook_delivery", "event_webhook_deliveries", []string{"notification_channel_deliveries", "background_job_leases", "automation_rules"}},
		{"file_verify", "file_uploads", []string{"automation_rules", "job_delivery_scopes"}},
		{"file_reconcile", "background_job_leases", []string{"file_uploads", "automation_rules", "job_delivery_scopes"}},
		{"automation_event", "event_relay_queue", []string{"automation_collection_batches", "automation_deadline_occurrences", "file_uploads"}},
		{"automation_deadline", "automation_rules", []string{"automation_collection_batches", "event_relay_queue", "automation_dwell_occurrences"}},
	} {
		t.Run(tc.queue, func(t *testing.T) {
			var samples []telemetry.WorkerBacklogSample
			statements, err := trace.Capture(func() error {
				var err error
				samples, err = backlog.Observe(ctx, db, []string{tc.queue}, nil)
				return err
			})
			if err != nil {
				t.Fatal(err)
			}
			var found bool
			for _, statement := range statements {
				found = found || strings.Contains(statement.SQL, tc.source)
				for _, table := range tc.excluded {
					if strings.Contains(statement.SQL, table) {
						t.Fatalf("query still requires access to %s after handoff", table)
					}
				}
			}
			if !found || len(samples) == 0 {
				t.Fatalf("missing %s probe or samples", tc.source)
			}
			for _, sample := range samples {
				if sample.Queue != tc.queue {
					t.Fatalf("observed unselected queue %s", sample.Queue)
				}
			}
		})
	}
}

func TestWorkerBacklogOnPostgres(t *testing.T) {
	ctx := t.Context()
	trace := new(pgfixture.QueryTrace)
	db := pgfixture.OpenWithTracer(t, ctx, trace)
	allQueues := []string{
		"file_open", "file_seal", "file_verify", "file_expire", "file_gc", "file_reconcile",
		"automation_event", "automation_deadline", "automation_recurring_deadline", "automation_dwell",
		"automation_collection", "automation_metric_digest", "workflow_upgrade", "record_node_intent", "cross_space_sync",
		"cross_project_node_start", "work_item_type_reuse", "record_import", "record_export", "record_batch", "webhook_delivery", "notification_channel_delivery",
	}
	var start time.Time
	if err := db.QueryRowContext(ctx, "SELECT statement_timestamp()").Scan(&start); err != nil {
		t.Fatal(err)
	}
	exec := func(statement string, args ...any) {
		t.Helper()
		if _, err := db.ExecContext(ctx, statement, args...); err != nil {
			t.Fatal(err)
		}
	}
	type key struct {
		slot         int
		queue, state string
	}
	var samples map[key]telemetry.WorkerBacklogSample
	var elapsed float64
	const elapsedSQL = "SELECT extract(epoch FROM statement_timestamp()-$1::timestamptz)::double precision"
	readQueues := func(names []string, tenants ...string) {
		t.Helper()
		began := time.Now()
		snapshot, err := backlog.Observe(ctx, db, names, tenants)
		t.Logf("worker backlog snapshot (%d configured slots): %s", len(tenants), time.Since(began))
		if err != nil {
			t.Fatal(err)
		}
		if err := db.QueryRowContext(ctx, elapsedSQL, start).Scan(&elapsed); err != nil {
			t.Fatal(err)
		}
		samples = map[key]telemetry.WorkerBacklogSample{}
		for _, s := range snapshot {
			k := key{s.TenantSlot, s.Queue, s.State}
			if _, dup := samples[k]; dup || len(tenants) == 0 && s.TenantSlot != 0 {
				t.Fatalf("unexpected worker series: %+v", k)
			}
			samples[k] = s
		}
	}
	read := func(tenants ...string) { t.Helper(); readQueues(allQueues, tenants...) }
	readAutomation := func(names []string, wantReads int, excluded ...string) {
		t.Helper()
		statements, err := trace.Capture(func() error {
			readQueues(names, "worker-b", "demo")
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		var probes, reads int
		for _, stmt := range statements {
			for _, table := range excluded {
				if strings.Contains(stmt.SQL, table) {
					t.Fatalf("unexpected query on %s for %v", table, names)
				}
			}
			query := strings.ToUpper(strings.TrimSpace(stmt.SQL))
			if strings.HasPrefix(query, "SELECT DISTINCT QUEUE") {
				probes++
			}
			// Count the database clock, probe and aggregate queries. Exclude
			// transaction control and the test's separate elapsed-time bound.
			if !strings.HasPrefix(query, "BEGIN") && query != "ROLLBACK" && query != "COMMIT" && stmt.SQL != elapsedSQL {
				reads++
			}
		}
		if probes != 1 || reads != wantReads {
			t.Fatalf("%v: probes=%d, reads=%d, want 1 probe and %d reads", names, probes, reads, wantReads)
		}
	}
	check := func(slot int, queue, state string, count int64, age float64) {
		t.Helper()
		k := key{slot, queue, state}
		s, ok := samples[k]
		// Bound the observed age by two PostgreSQL readings. No host clock or sleeps.
		if !ok || s.Count != count || s.OldestDueAgeSeconds < age || s.OldestDueAgeSeconds > age+elapsed+0.001 ||
			age == 0 && s.OldestDueAgeSeconds != 0 {
			t.Fatalf("worker series %+v: got %+v, want count=%d age=%g", k, s, count, age)
		}
	}
	read()
	for _, q := range allQueues {
		check(0, q, "queued", 0, 0)
	}

	scheduled := []string{"automation_deadline", "automation_recurring_deadline", "automation_dwell", "automation_metric_digest", "automation_collection"}
	readAutomation(scheduled, 3, "automation_deadline_occurrences", "automation_dwell_occurrences", "automation_deadline_series")
	for _, name := range scheduled {
		check(0, name, "queued", 0, 0)
	}

	exec(`INSERT INTO tenants(id,name,slug) SELECT id,id,id FROM unnest(ARRAY['worker-b','worker-c','worker-idle']) AS t(id)`)
	exec(`INSERT INTO spaces(tenant_id,id,name) SELECT id,'s','Worker' FROM tenants WHERE id IN ('worker-b','worker-c')`)
	exec(`INSERT INTO projects(tenant_id,id,name,space_id) SELECT tenant_id,$1,'Worker','s' FROM spaces WHERE tenant_id IN ('worker-b','worker-c')`, schema.DemoProjectID)
	exec(`INSERT INTO users(id,name) VALUES
		('019b76da-a801-7a87-858d-5ed207400101','B'),
		('019b76da-a801-7a87-858d-5ed207400102','C')`)
	exec(`INSERT INTO tenant_members(tenant_id,id,user_id) VALUES
		('worker-b','producer','019b76da-a801-7a87-858d-5ed207400101'),
		('worker-c','producer','019b76da-a801-7a87-858d-5ed207400102')`)
	exec(`INSERT INTO job_delivery_scopes(queue_kind,tenant_id,route_key,blocked_until)
        VALUES ('webhook_delivery','worker-b','endpoint',statement_timestamp()+interval '1 day')`)

	// The verify lease moved the polling hint into the future. Sealing is in
	// backoff, expired uploads switch queues, and GC observes the deletion grace.
	exec(`INSERT INTO file_quotas(tenant_id,project_id) VALUES ('demo',$1) ON CONFLICT DO NOTHING`, schema.DemoProjectID)
	exec(`INSERT INTO file_uploads(tenant_id,project_id,id,member_id,idempotency_key,original_name,object_key,mpu_id,
		size_bytes,sha256,sealed_parts,state,charge,created_at,expires_at,stage_due_at,job_ready_at,delete_after,released_at)
		SELECT 'demo',$1,('019b76da-a800-7afb-8cc7-'||lpad(n::text,12,'0'))::uuid,'producer','key-'||n,'test','object-'||n,
			CASE WHEN state='sealing' THEN 'mpu' END,1,repeat('x',32)::bytea,
			CASE WHEN state IN ('sealing','verifying') THEN '[]'::jsonb END,state,
			CASE WHEN state='discarded' THEN 'released' ELSE 'reserved' END,
			$2::timestamptz-interval '2 hours',$2::timestamptz+expiry*interval '1 second',
			$2::timestamptz+stage*interval '1 second',$2::timestamptz+ready*interval '1 second',
			$2::timestamptz+grace*interval '1 second',CASE WHEN state='discarded' THEN $2::timestamptz END
		FROM (VALUES
			(1,'opening',-90,-90,3600,NULL),
			(2,'sealing',-80,600,3600,NULL),
			(3,'verifying',-70,600,3600,NULL),
			(4,'opening',-900,600,-60,NULL),
			(5,'discarding',-900,-900,-700,-50),
			(6,'discarding',-900,-900,-700,600),
			(7,'discarding',-900,NULL,-700,-600),
			(8,'discarded',-900,NULL,-700,-600)
		) f(n,state,stage,ready,expiry,grace)`, schema.DemoProjectID, start)
	exec(`INSERT INTO background_job_leases(queue_kind,tenant_id,scope_id,job_key,attempts,available_at,lease_token,leased_until)
		SELECT q.queue,tenant_id,project_id,id::text||q.suffix,q.attempts,$1::timestamptz+q.delay*interval '1 second',
			CASE WHEN q.attempts=0 THEN gen_random_uuid() END,CASE WHEN q.attempts=0 THEN job_ready_at END
		FROM file_uploads JOIN (VALUES
			('object-2','file_seal','',1,600),
			('object-3','file_verify','',0,-5),
			('object-8','file_reconcile','',1,-40),
			('object-8','file_reconcile','.'||repeat('a',64),1,600)
		) q(object_key,queue,suffix,attempts,delay) USING (object_key)`, start)
	// Finished and expired exports are not due.
	exec(`INSERT INTO record_exports(tenant_id,project_id,id,member_id,request,format,status,created_at,finished_at,expires_at,cleanup_at)
		SELECT 'demo',$1,('019b76da-a800-7afb-8cc7-'||lpad(n::text,12,'0'))::uuid,'producer','{}','csv',status,
			$2::timestamptz-age*interval '1 second',CASE WHEN status='canceled' THEN $2::timestamptz END,
			$2::timestamptz+left_*interval '1 second',$2::timestamptz+left_*interval '1 second'
		FROM (VALUES (1,'queued',30,3600),(2,'running',20,3600),(3,'canceled',900,3600),(4,'queued',900,-60)) f(n,status,age,left_)`,
		schema.DemoProjectID, start)
	exec(`INSERT INTO record_batches(tenant_id,project_id,id,member_id,action,changes,item_ids,item_revisions,status,created_at,queued_at,finished_at,expires_at)
		SELECT 'demo',$1,('019b76da-a800-7afb-8cc7-'||lpad(n::text,12,'0'))::uuid,'producer','archive','{}',ARRAY[gen_random_uuid()],ARRAY['r'],status,
			$2::timestamptz-interval '1 hour',$2::timestamptz-age*interval '1 second',CASE WHEN status='canceled' THEN $2::timestamptz END,
			$2::timestamptz+left_*interval '1 second'
		FROM (VALUES (1,'queued',45,3600),(2,'running',20,3600),(3,'canceled',900,3600),(4,'queued',900,-60)) f(n,status,age,left_)`,
		schema.DemoProjectID, start)
	read("worker-b", "demo")
	check(2, "record_export", "queued", 2, 30)
	check(2, "record_batch", "queued", 2, 45)
	check(1, "record_batch", "queued", 0, 0)
	check(1, "record_export", "queued", 0, 0)
	check(2, "file_open", "queued", 1, 90)
	check(2, "file_seal", "queued", 1, 0)
	check(2, "file_seal", "retry_pending", 1, 0)
	check(2, "file_verify", "queued", 1, 70)
	check(2, "file_verify", "running", 1, 0)
	check(2, "file_expire", "queued", 1, 60)
	check(2, "file_gc", "queued", 1, 50)
	check(2, "file_reconcile", "queued", 2, 40)
	check(1, "file_reconcile", "queued", 0, 0)
	check(0, "file_reconcile", "retry_pending", 2, 0)

	// Only the exact generation's retry can move a due time. Initial claims keep the original wait.
	exec(`INSERT INTO record_node_intents(tenant_id,project_id,id,actor_member_id,operation,idempotency_key,
        request_digest,project_config_revision,member_fence,item_count,accepted_at,expires_at,next_attempt_at)
        SELECT 'demo',$1,id::uuid,'actor','node_action',id,repeat('x',32)::bytea,1,repeat('y',32)::bytea,1,
            $2::timestamptz-interval '2 hours',$2::timestamptz+interval '2 days',$2::timestamptz-delay
        FROM (VALUES ('019b76da-a800-7afb-8cc7-19e3a0ae7721',interval '5 minutes'),
            ('019b76da-a800-7afb-8cc7-19e3a0ae7722',interval '20 minutes'),
            ('019b76da-a800-7afb-8cc7-19e3a0ae7723',interval '1 hour')) AS f(id,delay)`, schema.DemoProjectID, start)
	exec(`INSERT INTO background_job_leases(queue_kind,tenant_id,scope_id,job_key,attempts,available_at,lease_token,leased_until,blocked_at)
        SELECT 'record_node_intent',tenant_id,project_id,id::text,CASE WHEN id::text LIKE '%1' THEN 0 ELSE 1 END,
            CASE WHEN id::text LIKE '%2' THEN statement_timestamp()+interval '1 day' ELSE statement_timestamp() END,
            CASE WHEN id::text LIKE '%1' THEN gen_random_uuid() END,
            CASE WHEN id::text LIKE '%1' THEN statement_timestamp()+interval '1 day' END,
            CASE WHEN id::text LIKE '%3' THEN statement_timestamp() END FROM record_node_intents WHERE tenant_id='demo'`)

	exec(`INSERT INTO applications(id,tenant_id,name,visibility,scopes) VALUES ('worker-app','demo','Worker','shared',ARRAY['events:read','work_items:read','work_items:write'])`)
	exec(`INSERT INTO application_installations(tenant_id,id,application_id,authorized_scopes,secret_digest)
		SELECT id,'worker-install-'||id,'worker-app',ARRAY['events:read','work_items:read','work_items:write'],repeat('x',32)::bytea FROM tenants
		WHERE id IN ('worker-b','worker-c','demo')`)
	// Same project, rule and stream numbers across tenants. No worker has claimed any head.
	exec(`WITH heads AS (
		INSERT INTO automation_rules(tenant_id,project_id,id,current_revision)
		SELECT tenant_id,id,'head',1 FROM projects WHERE id=$1 RETURNING tenant_id,project_id,id
	) INSERT INTO automation_rule_revisions(tenant_id,project_id,rule_id,revision,name,installation_id,authorization_id,
		enabled,trigger,conditions,action,start_position,created_by_member_id)
		SELECT tenant_id,project_id,id,1,'Worker','worker-install-'||tenant_id,1,true,
			'{"eventType":"work_item.created"}','[]','{}',0,'producer' FROM heads`, schema.DemoProjectID)
	exec(`INSERT INTO automation_rule_progress(tenant_id,project_id,rule_id,rule_revision,last_position)
		SELECT tenant_id,project_id,id,1,1 FROM automation_rules WHERE id='head'`)
	exec(`INSERT INTO event_relay_streams(tenant_id,scope_kind,scope_id,last_sequence)
		SELECT tenant_id,'project',project_id,3 FROM automation_rules WHERE id='head'`)
	exec(`INSERT INTO event_relay_queue(tenant_id,scope_kind,scope_id,stream_sequence,event_id,event_type,schema_version,occurred_at)
		SELECT tenant,'project',$1,seq,tenant||'-event-'||seq,'work_item.created',1,
			$2::timestamptz - CASE seq WHEN 1 THEN interval '1 day' WHEN 2 THEN delay ELSE interval '5 seconds' END
		FROM (VALUES ('demo',interval '10 seconds'),('worker-b',interval '30 seconds'),('worker-c',interval '20 seconds')) AS f(tenant,delay)
		CROSS JOIN generate_series(1,3) seq`, schema.DemoProjectID, start)
	exec(`INSERT INTO event_subscriptions(tenant_id,id,project_id,installation_id,authorization_id,event_types,cursor_key,start_sequence,state,activated_at)
        VALUES ('demo','worker-sub',$1,'worker-install-demo',1,ARRAY['test'],repeat('x',32)::bytea,0,'active',statement_timestamp())`, schema.DemoProjectID)
	exec(`INSERT INTO event_webhook_deliveries(tenant_id,subscription_id,id,event_id,event_type,outbox_position,payload,occurred_at,
        status,attempt_count,cycle_attempts,last_due_at,last_attempt_at,deadline_at,next_attempt_at,lease_token,lease_expires_at,finished_at)
        SELECT 'demo','worker-sub',state,state,'test',n,'{}',$1::timestamptz-interval '2 days',state,1,1,
            $1::timestamptz-delay,$1::timestamptz,$1::timestamptz+interval '1 day',
            CASE WHEN state='retrying' THEN $1::timestamptz+interval '1 day' END,
            CASE WHEN state='leased' THEN 'test-lease' END,
            CASE WHEN state='leased' THEN $1::timestamptz+interval '1 hour' END,
            CASE WHEN state='delivered' THEN $1::timestamptz END
        FROM (VALUES ('leased',1,interval '45 seconds'),('retrying',2,interval '1 hour'),('delivered',3,interval '1 day')) f(state,n,delay)`, start)

	// Each rule has two pending events. Only the first unprocessed event
	// contributes to the count and age, even if its lease is retrying.
	read("worker-b", "demo", "worker-idle")
	check(0, "automation_event", "queued", 3, 30)
	check(1, "automation_event", "queued", 1, 30)
	check(2, "automation_event", "queued", 1, 10)
	check(3, "automation_event", "queued", 0, 0)
	check(-1, "automation_event", "queued", 1, 20)
	check(1, "webhook_delivery", "circuit_open", 1, 0)
	check(2, "webhook_delivery", "queued", 2, 45)
	check(2, "webhook_delivery", "running", 1, 0)
	check(2, "webhook_delivery", "retry_pending", 1, 0)
	check(2, "record_node_intent", "queued", 3, 300)
	check(2, "record_node_intent", "running", 1, 0)
	check(2, "record_node_intent", "dead_letter", 1, 0)
	check(2, "record_node_intent", "retry_pending", 1, 0)

	exec(`UPDATE background_job_leases SET available_at=$1::timestamptz-interval '15 seconds'
        WHERE queue_kind='record_node_intent' AND job_key LIKE '%2'`, start)
	exec(`UPDATE record_node_intents SET state='applied',next_attempt_at=NULL,finished_at=statement_timestamp() WHERE id::text LIKE '%1'`)
	exec(`UPDATE event_webhook_deliveries SET status='delivered',lease_token=NULL,lease_expires_at=NULL,finished_at=statement_timestamp()
        WHERE status='leased'`)
	read()
	check(0, "record_node_intent", "queued", 2, 15)
	check(0, "webhook_delivery", "queued", 1, 0)
	check(0, "webhook_delivery", "running", 0, 0)

	exec(`INSERT INTO background_job_leases(queue_kind,tenant_id,scope_id,job_key,attempts,available_at)
		VALUES ('automation_event','worker-b',$1,jsonb_build_object('ruleId','head','revision',1,'sequence',2)::text,1,
			$2::timestamptz+interval '1 day')`, schema.DemoProjectID, start)
	read("worker-b", "demo")
	check(1, "automation_event", "queued", 1, 30)
	check(1, "automation_event", "retry_pending", 1, 0)
	check(2, "automation_event", "queued", 1, 10)
	check(0, "automation_event", "queued", 3, 30)
	// Replay the pre-upgrade lease adjustment against the same stream and
	// lease rows as the new observer, first in backoff and then blocked.
	checkLegacyAge := func() {
		t.Helper()
		var count int64
		var age float64
		err := db.QueryRowContext(ctx, `WITH scheduled(queue,tenant_id,scope_id,job_key,due_at) AS (`+automation.EventBacklogSQL+`),
			legacy AS (
				SELECT CASE WHEN s.due_at IS NOT NULL AND l.blocked_at IS NULL
					THEN greatest(s.due_at,CASE WHEN l.attempts>0 THEN l.available_at END) END AS due_at
				FROM scheduled s LEFT JOIN background_job_leases l
					ON (l.queue_kind,l.tenant_id,l.scope_id,l.job_key)=(s.queue,s.tenant_id,s.scope_id,s.job_key)
				WHERE s.tenant_id='worker-b')
			SELECT count(*),coalesce(extract(epoch FROM statement_timestamp()-
				min(due_at) FILTER (WHERE due_at<=statement_timestamp())),0)::double precision FROM legacy`).Scan(&count, &age)
		if err != nil || count != 1 || age != 0 {
			t.Fatalf("legacy head: count=%d age=%g err=%v", count, age, err)
		}
	}
	checkLegacyAge()
	exec(`UPDATE background_job_leases SET blocked_at=statement_timestamp()
		WHERE queue_kind='automation_event' AND tenant_id='worker-b'`)
	read("worker-b", "demo")
	checkLegacyAge()
	check(1, "automation_event", "queued", 1, 30)
	check(1, "automation_event", "retry_pending", 0, 0)
	check(1, "automation_event", "dead_letter", 1, 0)
	exec(`UPDATE automation_rule_progress SET last_position=2 WHERE tenant_id='worker-b'`)
	// A running batch still needs settlement after its rule is disabled.
	exec(`WITH rule AS (
		INSERT INTO automation_rules(tenant_id,project_id,id,current_revision) VALUES ('demo',$1,'batch',1)
	) INSERT INTO automation_rule_revisions(tenant_id,project_id,rule_id,revision,name,installation_id,authorization_id,
		enabled,trigger,conditions,action,start_position,created_by_member_id,collection_generation)
		VALUES ('demo',$1,'batch',1,'Batch','worker-install-demo',1,false,
			'{"eventType":"automation.collection_scheduled","collection":{}}','[]','{}',0,'producer',1)`, schema.DemoProjectID)
	exec(`INSERT INTO automation_collection_batches(tenant_id,project_id,rule_id,generation,rule_revision,occurrence_date,scheduled_for,enrollment_cutoff)
		VALUES ('demo',$1,'batch',1,1,current_date,$2::timestamptz-interval '1 minute',1)`, schema.DemoProjectID, start)
	readAutomation(scheduled, 4, "automation_deadline_occurrences", "automation_dwell_occurrences", "automation_deadline_series")
	check(2, "automation_collection", "queued", 1, 60)
	// Plan each scheduled query independently. Without a project grant these
	// rules have no candidates, while the running collection still needs work.
	due := start.UTC().Truncate(time.Minute).Add(-2 * time.Minute)
	exec(`WITH heads AS (
		INSERT INTO automation_rules(tenant_id,project_id,id,current_revision)
		SELECT 'demo',$1,id,1 FROM unnest(ARRAY['deadline','recurring','dwell','digest']) q(id)
		RETURNING tenant_id,project_id,id
	) INSERT INTO automation_rule_revisions(tenant_id,project_id,rule_id,revision,name,installation_id,authorization_id,
		enabled,trigger,conditions,action,start_position,created_by_member_id,created_at,
		recurrence_generation,recurrence_started_at,recurrence_active_since,schedule_generation,schedule_active_since)
		SELECT tenant_id,project_id,id,1,id,'worker-install-demo',1,true,replace(trigger,'HH:MM',$2::text)::jsonb,'[]',
			CASE WHEN id='digest' THEN '{"kind":"send_metric_digest"}' ELSE '{}' END::jsonb,0,'producer',$3,
			CASE WHEN id='recurring' THEN 1 END,CASE WHEN id='recurring' THEN $3::timestamptz END,CASE WHEN id='recurring' THEN $3::timestamptz END,
			CASE WHEN id='digest' THEN 1 END,CASE WHEN id='digest' THEN $3::timestamptz END
		FROM heads JOIN (VALUES
			('deadline','{"eventType":"work_item.date_reached","typeId":"shot","deadline":{"source":"planned_due_date","offsetDays":0,"timeZone":"UTC","localTime":"HH:MM"}}'),
			('recurring','{"eventType":"work_item.date_reached","typeId":"shot","deadline":{"source":"planned_due_date","offsetDays":0,"timeZone":"UTC","localTime":"HH:MM","recurrence":{"everyDays":1}}}'),
			('dwell','{"eventType":"work_item.dwell_elapsed","typeId":"shot","statusId":"todo","dwell":{"source":"status","durationMinutes":1}}'),
			('digest','{"eventType":"automation.recurring_scheduled","schedule":{"frequency":"day","every":1,"startDate":"2000-01-01","timeZone":"UTC","localTime":"HH:MM"}}')
		) rules(id,trigger) USING (id)`, schema.DemoProjectID, due.Format("15:04"), due.Add(-time.Hour))
	read("worker-b", "demo")
	check(1, "automation_event", "queued", 1, 5)
	check(2, "automation_collection", "queued", 1, 60)
	for _, queue := range []string{"automation_deadline", "automation_recurring_deadline", "automation_dwell", "automation_metric_digest"} {
		check(0, queue, "queued", 0, 0)
	}

	// Grant the schedules access to one public record with a due deadline
	// and a due status dwell. The digest is recordless, on the same clock.
	exec(`INSERT INTO application_project_grants(tenant_id,installation_id,project_id,role,authorization_id)
		OVERRIDING SYSTEM VALUE VALUES ('demo','worker-install-demo',$1,'editor',1)`, schema.DemoProjectID)
	exec(`UPDATE records SET planned_due_date=($1::timestamptz AT TIME ZONE 'UTC')::date,
		status_entered_at=$1::timestamptz-interval '1 minute' WHERE tenant_id='demo' AND type_id='shot' AND status='todo'`, due)
	readAutomation(scheduled, 7)
	// All six queues have work. One clock, one event query, one shared
	// probe and five schedule queries cover every tenant in the snapshot.
	readAutomation(append(scheduled, "automation_event"), 8)
	check(0, "automation_event", "queued", 3, 20)
	check(2, "automation_collection", "queued", 1, 60)
	for _, name := range scheduled[:4] {
		check(2, name, "queued", 1, start.Sub(due).Seconds())
	}
	readAutomation([]string{"automation_deadline", "automation_dwell"}, 4,
		"automation_collection_batches", "automation_deadline_series", "event_relay_queue")
	check(2, "automation_deadline", "queued", 1, start.Sub(due).Seconds())
	check(2, "automation_dwell", "queued", 1, start.Sub(due).Seconds())
}
