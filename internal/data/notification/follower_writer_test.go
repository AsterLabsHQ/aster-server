package notification

import (
	"slices"
	"testing"
	"time"

	platformid "github.com/AsterLabsHQ/aster-server/internal/biz/id"
	notificationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/notification/model"
	platformschema "github.com/AsterLabsHQ/aster-server/internal/data/schema"
	notificationtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/notification"
)

func TestCommentRecipientRecheckAfterEditAndDeletion(t *testing.T) {
	db := openNotificationTestDB(t)
	ctx := t.Context()
	mustNotification(t, platformschema.SeedDemo(ctx, db))
	const tenant, project, record = platformschema.DemoTenantID, platformschema.DemoProjectID, "019b76da-a800-7e34-a779-9aa59db4f3b1"
	tx, err := db.BeginTx(ctx, nil)
	mustNotification(t, err)
	defer tx.Rollback()
	root, err := platformid.NewString()
	mustNotification(t, err)
	reply, err := platformid.NewString()
	mustNotification(t, err)
	_, err = tx.ExecContext(ctx, `WITH root AS (
		INSERT INTO record_comments (tenant_id,project_id,record_id,id,author_member_id,body)
		VALUES ($1,$2,$3,$4,'lin','讨论') RETURNING id
	) INSERT INTO record_comments (tenant_id,project_id,record_id,id,author_member_id,body,parent_comment_id)
		SELECT $1,$2,$3,$5,'producer','回复',id FROM root`, tenant, project, record, root, reply)
	mustNotification(t, err)
	_, err = tx.ExecContext(ctx, `INSERT INTO record_followers (tenant_id,project_id,record_id,member_id)
		VALUES ($1,$2,$3,'zhou') ON CONFLICT DO NOTHING`, tenant, project, record)
	mustNotification(t, err)
	input := notificationtx.FollowerWrite{
		Event: notificationmodel.NotificationEvent{ID: "created", Type: "work_item.comment_created", TenantID: tenant,
			ProjectID: project, ActorMemberID: "producer", OccurredAt: time.Date(2026, 6, 2, 12, 0, 0, 0, time.UTC)},
		RecordID: record, CommentID: reply,
	}
	check := func(wantFollowers, wantReplies []string) {
		t.Helper()
		followers, replies, err := loadFollowerNotificationRecipients(ctx, tx, input, []string{"lin", "zhou"})
		mustNotification(t, err)
		if !slices.Equal(followers, wantFollowers) || !slices.Equal(replies, wantReplies) {
			t.Fatalf("followers %v, replies %v, want %v and %v", followers, replies, wantFollowers, wantReplies)
		}
	}
	check([]string{"zhou"}, []string{"lin"})
	_, err = tx.ExecContext(ctx, `INSERT INTO record_comment_mentions
		(tenant_id,project_id,record_id,comment_id,member_id,first_mentioned_revision)
		VALUES ($1,$2,$3,$4,'lin',1)`, tenant, project, record, reply)
	mustNotification(t, err)
	mention := input.Event
	mention.Type = "work_item.comment_mentioned"
	mention.ID, err = platformid.NewString()
	mustNotification(t, err)
	_, err = tx.ExecContext(ctx, `INSERT INTO audit_events
		(tenant_id,project_id,id,request_id,event_type,resource_type,resource_id,actor_member_id,details)
		VALUES ($1,$2,$3,'mention',$4,'work_item',$5,'producer','{}')`, tenant, project, mention.ID, mention.Type, record)
	mustNotification(t, err)
	mustNotification(t, AppendCommentMentionNotificationsTx(ctx, tx, notificationmodel.CommentMentionWrite{
		Event: mention, RecordID: record, CommentID: reply, CommentRevision: 1, MemberIDs: []string{"lin"},
	}))
	_, err = tx.ExecContext(ctx, `UPDATE record_comment_mentions SET removed_at=statement_timestamp()
		WHERE (tenant_id,project_id,record_id,comment_id)=($1,$2,$3,$4)`, tenant, project, record, reply)
	mustNotification(t, err)
	check([]string{"zhou"}, nil)
	_, err = tx.ExecContext(ctx, `UPDATE record_comments SET deleted_at=statement_timestamp()
		WHERE (tenant_id,project_id,record_id,id)=($1,$2,$3,$4)`, tenant, project, record, reply)
	mustNotification(t, err)
	check(nil, nil)
}
