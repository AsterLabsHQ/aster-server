package notification

import (
	"context"
	"database/sql"
	"encoding/json"
	"strings"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	platformid "github.com/AsterLabsHQ/aster-server/internal/biz/id"
	notificationbiz "github.com/AsterLabsHQ/aster-server/internal/biz/notification"
	notificationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/notification/model"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	platformschema "github.com/AsterLabsHQ/aster-server/internal/data/schema"
)

func TestAgentInboxLifecycleOnPostgres(t *testing.T) {
	db := openNotificationTestDB(t)
	ctx := t.Context()
	mustNotification(t, platformschema.SeedDemo(ctx, db))
	const tenant, project, record = platformschema.DemoTenantID, platformschema.DemoProjectID, "019b76da-a800-7e34-a779-9aa59db4f3b1"
	recipient, err := authz.NewMemberSubject(tenant, "zhou")
	mustNotification(t, err)
	bystander, err := authz.NewMemberSubject(tenant, "producer")
	mustNotification(t, err)
	service := NewService(platformdb.NewTxManager(db), ChannelConfig{}, ChannelCollaborators{Inbox: InboxCollaborators{
		Authorize: func(_ context.Context, tx *sql.Tx, subject authz.Subject, permission string) (authz.Context[sql.Tx], error) {
			return authz.NewTenantContext(tx, subject, subject.TenantID(), permission)
		},
	}})
	execNotification(t, db, `INSERT INTO tenant_members (tenant_id,id,kind,name) VALUES ('demo','helper','agent','Helper')`)
	execNotification(t, db, `INSERT INTO agent_runtimes (tenant_id,id,name,key_digest,expires_at)
		VALUES ('demo',gen_random_uuid(),'runtime',repeat('x',32)::bytea,now()+interval '1 day')`)
	execNotification(t, db, `INSERT INTO agent_configs (tenant_id,agent_id,runtime_id,profile,model,instructions,skills,mcp,digest,author_id)
		SELECT tenant_id,'helper',id,'profile','model','secret','[]','{}',repeat('y',32)::bytea,'producer'
		FROM agent_runtimes WHERE tenant_id='demo'`)
	execNotification(t, db, `INSERT INTO agents (tenant_id,agent_id) VALUES ('demo','helper')`)
	send := func(status string, commit bool) string {
		t.Helper()
		id, err := platformid.NewString()
		mustNotification(t, err)
		tx, err := db.BeginTx(ctx, nil)
		mustNotification(t, err)
		defer tx.Rollback()
		_, err = tx.ExecContext(ctx, `INSERT INTO agent_runs (tenant_id,project_id,id,record_id,agent_id,triggered_by,
			config_version,runtime_id,config_digest,trigger_kind,source_key,source_event_id,
			mode,status,max_seconds,ended_at,last_seq)
			SELECT c.tenant_id,$1,$2,$3,c.agent_id,'zhou',c.version,c.runtime_id,c.digest,
				'assignment',repeat(md5($2::uuid::text),2),'event','execute',$4,3600,
				CASE WHEN $4 IN ('failed','completed','cancelled') THEN clock_timestamp() END,2
			FROM agent_configs c WHERE c.tenant_id='demo' AND c.agent_id='helper'`, project, id, record, status)
		mustNotification(t, err)
		_, err = tx.ExecContext(ctx, `INSERT INTO agent_run_activities (tenant_id, project_id, run_id, seq, kind, payload)
			VALUES ('demo',$1,$2,1,'question','{"text":"secret"}'),('demo',$1,$2,2,'state',jsonb_build_object('status',$3::text))`, project, id, status)
		mustNotification(t, err)
		seq := int64(2)
		if status == "waiting_input" {
			seq = 1
		}
		for range 2 {
			mustNotification(t, Writer().NotifyAgentRun(ctx, tx, tenant, project, id, seq, status))
		}
		if commit {
			mustNotification(t, tx.Commit())
		}
		return id
	}
	check := func(subject authz.Subject, kind string, count int) []notificationbiz.MemberNotification {
		t.Helper()
		page, err := service.MemberNotifications(ctx, subject, notificationbiz.MemberNotificationQuery{Kind: kind, ProjectID: project})
		mustNotification(t, err)
		unread, err := service.CountUnreadMemberNotifications(ctx, subject, project, kind)
		mustNotification(t, err)
		if len(page.Items) != count || page.UnreadCount != int64(count) || unread != int64(count) {
			t.Fatalf("unexpected inbox %+v, count %d want %d", page, unread, count)
		}
		return page.Items
	}

	send("completed", false)
	send("cancelled", true)
	send("suspended", true)
	check(recipient, "", 0)
	for _, tc := range []struct {
		status, kind string
		seq          int64
	}{
		{"waiting_input", notificationmodel.AgentQuestionKind, 1},
		{"completed", notificationmodel.AgentCompletedKind, 2},
		{"failed", notificationmodel.AgentFailedKind, 2},
	} {
		run := send(tc.status, true)
		item := check(recipient, tc.kind, 1)[0]
		if item.RunID != run || item.ActivitySeq != tc.seq || item.RecordID != record || item.Content == nil || item.Content.Title == "" ||
			item.Content.WorkItem == nil || item.Content.WorkItem.Title == "" || item.TriggerActor != nil || item.Actionable {
			t.Fatalf("wrong notification: %+v", item)
		}
		encoded, err := json.Marshal(item)
		mustNotification(t, err)
		if strings.Contains(string(encoded), "secret") {
			t.Fatal("private activity leaked")
		}
	}
	check(bystander, "", 0)
	items := check(recipient, "", 3)
	ack, err := service.MarkMemberNotificationRead(ctx, recipient, items[0].ID, 1)
	mustNotification(t, err)
	if ack.ReadAt == nil || ack.RunID != items[0].RunID {
		t.Fatal("missing acknowledgement")
	}

	// Narrowing the audience while the recipient is still an editor hides
	// old items and prevents deliveries.
	execNotification(t, db, `UPDATE entity_types SET visibility='participants'
		WHERE tenant_id='demo' AND project_id=$1 AND id='shot'`, project)
	check(recipient, "", 0)
	if _, err = service.MarkMemberNotificationRead(ctx, recipient, items[1].ID, 1); !errs.HasCode(err, "member_notification_not_found") {
		t.Fatalf("revoked ack: %v", err)
	}
	send("failed", true)
	var headers int
	mustNotification(t, db.QueryRowContext(ctx, `SELECT count(*) FROM member_notifications WHERE tenant_id='demo'`).Scan(&headers))
	if headers != 3 {
		t.Fatalf("expected three headers, got %d", headers)
	}
}
