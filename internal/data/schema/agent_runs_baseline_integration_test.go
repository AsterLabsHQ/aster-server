package schema_test

import (
	"database/sql"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
)

func agentRunDB(t *testing.T) *sql.DB {
	t.Helper()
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
	return db
}

func TestAgentRunSourceAndActivityConstraintsOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := agentRunDB(t)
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

func TestAgentAttemptConstraintsOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := agentRunDB(t)
	exec := func(code, query string) {
		t.Helper()
		result, err := db.ExecContext(ctx, query)
		if code != "" {
			var pg *pgconn.PgError
			if !errors.As(err, &pg) || pg.Code != code {
				t.Fatalf("%s: expected SQLSTATE %s, got %v", query, code, err)
			}
			return
		}
		if err != nil {
			t.Fatal(err)
		}
		if n, err := result.RowsAffected(); err != nil || n != 1 {
			t.Fatalf("expected one row, got %d: %v", n, err)
		}
	}
	exec("", `INSERT INTO agent_runs (tenant_id,project_id,id,record_id,agent_id,triggered_by,
		config_version,runtime_id,config_digest,trigger_kind,source_key,source_event_id,mode,status,max_seconds,attempt)
		SELECT r.tenant_id,r.project_id,gen_random_uuid(),r.id,c.agent_id,'producer',c.version,c.runtime_id,c.digest,
		       'assignment',repeat('b',64),'assigned','execute','claimed',3600,1
		FROM records r JOIN agent_configs c ON c.tenant_id=r.tenant_id
		WHERE c.tenant_id='demo' AND c.agent_id='helper' ORDER BY r.id LIMIT 1`)
	exec("23514", `UPDATE agent_runs SET lost_claims=-1`)
	const claim = `INSERT INTO agent_attempts (tenant_id,project_id,run_id,attempt,runtime_id,instance_id,
		key_epoch,claim_key,lease_token)
		SELECT tenant_id,project_id,id,attempt,runtime_id,gen_random_uuid(),1,gen_random_uuid(),gen_random_uuid()
		FROM agent_runs`
	exec("", claim)
	exec("23503", `UPDATE agent_attempts SET runtime_id=gen_random_uuid()`)
	exec("23514", `UPDATE agent_attempts SET attempt=0`)
	exec("23514", `UPDATE agent_attempts SET heartbeat_seq=-1`)
	exec("23514", `UPDATE agent_attempts SET result_code='completed'`)
	exec("23503", `UPDATE agent_attempts SET result_code='completed',result_seq=999`)
	const usage = `INSERT INTO agent_usage (tenant_id,project_id,run_id,attempt,sample_no,input_tokens,output_tokens,cost_micros,currency)
		SELECT tenant_id,project_id,run_id,attempt,1,10,20,0,'USD' FROM agent_attempts`
	exec("", usage)
	exec("23505", usage)
	exec("23503", `UPDATE agent_usage SET attempt=99`)
	exec("23514", `UPDATE agent_usage SET sample_no=0`)
	exec("23514", `UPDATE agent_usage SET currency=NULL`)
	exec("23514", `UPDATE agent_usage SET output_tokens=-1`)
	exec("", `INSERT INTO agent_run_activities (tenant_id,project_id,run_id,seq,kind,payload)
		SELECT tenant_id,project_id,id,1,'question','{}' FROM agent_runs`)
	exec("", `INSERT INTO agent_questions (tenant_id,project_id,run_id,question_seq)
		SELECT tenant_id,project_id,id,1 FROM agent_runs`)
	exec("23514", `UPDATE agent_questions SET answer_seq=1,answered_by='producer'`)
	exec("23503", `UPDATE agent_questions SET answer_seq=2,answered_by='producer'`)
	exec("23514", `UPDATE agent_questions SET answered_by='producer'`)
	exec("", `INSERT INTO agent_run_activities (tenant_id,project_id,run_id,seq,kind,payload)
		SELECT tenant_id,project_id,id,2,'question','{}' FROM agent_runs`)
	exec("23505", `INSERT INTO agent_questions (tenant_id,project_id,run_id,question_seq)
		SELECT tenant_id,project_id,id,2 FROM agent_runs`)
	exec("23514", `UPDATE agent_attempts SET token_expires_at=now()`)
	const grant = `UPDATE agent_attempts SET token_epoch=1,token_expires_at=now()+interval '1 minute',
		token_digest=repeat('z',32)::bytea`
	exec("23514", grant)
	exec("", grant+`,started_at=now()`)
	exec("23514", `UPDATE agent_attempts SET released_at=now()`)
	exec("", `UPDATE agent_runs SET attempt=2`)
	exec("23505", claim)
	exec("", `UPDATE agent_attempts SET released_at=now(),token_digest=NULL,token_expires_at=NULL`)
	exec("", claim)
	exec("23505", `UPDATE agent_attempts SET claim_key=(SELECT claim_key FROM agent_attempts WHERE attempt=1)
		WHERE attempt=2`)
}
