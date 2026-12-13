package schema_test

import (
	"errors"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
)

func TestAgentRunSourceAndActivityConstraintsOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	for _, query := range []string{
		`INSERT INTO tenant_members (tenant_id,id,kind,name) VALUES ('demo','helper','agent','Helper')`,
		`INSERT INTO agent_runtimes (tenant_id,id,name,key_digest,expires_at)
		 VALUES ('demo',gen_random_uuid(),'runtime',repeat('x',32)::bytea,now()+interval '1 day')`,
		`INSERT INTO agent_configs (tenant_id,agent_id,runtime_id,profile,model,instructions,skills,mcp,digest,author_id)
		 SELECT tenant_id,'helper',id,'profile','model','instructions','[]','{}',repeat('y',32)::bytea,'producer'
		 FROM agent_runtimes WHERE tenant_id='demo'`,
		`INSERT INTO agents (tenant_id,agent_id) VALUES ('demo','helper')`,
	} {
		if _, err := db.ExecContext(ctx, query); err != nil {
			t.Fatal(err)
		}
	}
	// A declined mention retains coordinates even when its source text is unavailable.
	const mention = `INSERT INTO agent_runs (tenant_id,project_id,id,record_id,agent_id,triggered_by,
		config_version,runtime_id,config_digest,trigger_kind,source_key,source_event_id,comment_id,comment_revision,
		mode,status,reason,max_seconds,ended_at,last_seq)
		SELECT r.tenant_id,r.project_id,gen_random_uuid(),r.id,c.agent_id,'producer',c.version,c.runtime_id,c.digest,
		       'mention',repeat('a',64),'mention-event','019b76da-a801-7a87-858d-5ed207400123',1,
		       'consult','failed','trigger_denied',3600,clock_timestamp(),1
		FROM records r JOIN agent_configs c ON c.tenant_id=r.tenant_id
		WHERE c.tenant_id='demo' AND c.agent_id='helper' ORDER BY r.id LIMIT 1`
	const activity = `INSERT INTO agent_run_activities (tenant_id,project_id,run_id,seq,payload)
		SELECT $1,project_id,id,$2,'{"status":"failed","reason":"trigger_denied"}'
		FROM agent_runs WHERE tenant_id='demo'`
	if _, err := db.ExecContext(ctx, mention); err != nil {
		t.Fatal(err)
	}
	if result, err := db.ExecContext(ctx, activity, "demo", 1); err != nil {
		t.Fatal(err)
	} else if n, err := result.RowsAffected(); err != nil || n != 1 {
		t.Fatalf("inserted %d activities, want 1: %v", n, err)
	}
	reject := func(code, query string, args ...any) {
		t.Helper()
		_, err := db.ExecContext(ctx, query, args...)
		var pg *pgconn.PgError
		if !errors.As(err, &pg) || pg.Code != code {
			t.Fatalf("%s: expected SQLSTATE %s, got %v", query, code, err)
		}
	}
	reject("23505", mention)
	reject("23505", activity, "demo", 1)
	reject("23503", activity, "other", 2)
	reject("23514", activity, "demo", 0)
	reject("23503", `UPDATE agent_runs SET runtime_id=gen_random_uuid()`)
	reject("23514", `UPDATE agent_runs SET mode='execute'`)
	reject("23514", `UPDATE agent_runs SET instruction='comment body'`)
	reject("23514", `UPDATE agent_runs SET comment_revision=NULL`)
	reject("23514", `UPDATE agent_runs SET source_event_id=NULL`)
	reject("23514", `UPDATE agent_runs SET ended_at=NULL`)
	reject("23514", `UPDATE agent_runs SET status='queued',ended_at=NULL`)
}
