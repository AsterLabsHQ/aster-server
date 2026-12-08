package store_test

import (
	"bytes"
	"slices"
	"testing"

	"ones.local/backend/internal/store"
	"ones.local/backend/internal/testworld/notificationfixture"
	"ones.local/backend/internal/testworld/workitemfixture"
)

func TestCommentMentionSuppressesSameEventFollowerNotification(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo, notifications := store.NewTestNotificationStore(t, db)
	author := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	mentioned := store.Principal{TenantID: author.TenantID, MemberID: "lin"}
	observer := store.Principal{TenantID: author.TenantID, MemberID: "chen"}
	space, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(author), "评论和关注通知")
	must(t, err)
	definition := store.ProjectDefinition{
		Revision: 1, Types: []store.ProjectWorkItemType{{ID: "delivery", Key: "delivery", Name: "交付事项"}},
	}
	release := publishDefinitionFixture(t, repo, author, space.ID, definition)
	project, err := createProjectFromDefinition(ctx, repo, author, store.CreateProjectInput{
		Name: "评论通知", SpaceID: space.ID,
	}, release.Revision)
	must(t, err)
	record, err := createRecordForTest(repo, ctx, author, project.ID, store.CreateRecordInput{
		TypeID: "delivery", Title: "交付笔记",
	}, "")
	must(t, err)
	for _, follower := range []store.Principal{mentioned, observer} {
		_, err := definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(author), project.ID, follower.MemberID, "viewer")
		must(t, err)
		must(t, workItemServiceForTest(repo).SetRecordFollower(ctx, workItemActorForTest(follower), project.ID, record.ID, "", true))
	}
	inbox := func(actor store.Principal) notificationfixture.MemberNotificationPage {
		t.Helper()
		page, err := notifications.MemberNotifications(ctx, openPlatformSubject(actor), notificationfixture.MemberNotificationQuery{})
		must(t, err)
		return page
	}

	input := workitemfixture.CreateRecordCommentInput{Body: "请查看修订", MentionMemberIDs: []string{mentioned.MemberID}}
	_, err = db.ExecContext(ctx, `ALTER TABLE member_notifications ADD CONSTRAINT reject_mention_notice
		CHECK (kind <> 'comment_mention') NOT VALID`)
	must(t, err)
	if _, err := workItemServiceForTest(repo).CreateRecordComment(ctx, workItemActorForTest(author), project.ID, record.ID, input, "comment-mention-test"); err == nil {
		t.Fatal("a mention notification write error did not roll back the comment")
	}
	_, err = db.ExecContext(ctx, `ALTER TABLE member_notifications DROP CONSTRAINT reject_mention_notice`)
	must(t, err)
	comments, err := workItemServiceForTest(repo).RecordComments(ctx, workItemActorForTest(author), project.ID, record.ID, workitemfixture.RecordPageQuery{})
	must(t, err)
	if len(comments.Items) != 0 || len(inbox(mentioned).Items) != 0 || len(inbox(observer).Items) != 0 {
		t.Fatal("failed comment committed its body or a recipient notification")
	}

	comment, err := workItemServiceForTest(repo).CreateRecordComment(ctx, workItemActorForTest(author), project.ID, record.ID, input, "comment-mention-test")
	must(t, err)
	retry, err := workItemServiceForTest(repo).CreateRecordComment(ctx, workItemActorForTest(author), project.ID, record.ID, input, "comment-mention-test")
	must(t, err)
	if retry.ID != comment.ID {
		t.Fatalf("idempotent retry created a second comment: %s, %s", comment.ID, retry.ID)
	}
	for _, recipient := range []struct {
		actor store.Principal
		kind  string
	}{{mentioned, "comment_mention"}, {observer, "followed_work_item"}} {
		page := inbox(recipient.actor)
		if len(page.Items) != 1 || page.UnreadCount != 1 || page.Items[0].Kind != recipient.kind ||
			page.Items[0].Content == nil || page.Items[0].Content.Link == nil || page.Items[0].Content.Link.CommentID != comment.ID {
			t.Fatalf("recipient %s must see exactly one %s notification about the comment: %+v", recipient.actor.MemberID, recipient.kind, page)
		}
	}

	var auditCount, publicCount int
	must(t, db.QueryRowContext(ctx, `SELECT
		count(*) FILTER (WHERE audit.details->>'commentId'=$4 AND (audit.details->'mentionMemberIds') ? $5),
		count(*) FILTER (WHERE outbox.customer_visible AND outbox.customer_payload->'data'='{}'::jsonb)
		FROM audit_events audit JOIN event_outbox outbox ON outbox.event_id=audit.id
		WHERE (audit.tenant_id,audit.project_id,audit.resource_id)=($1,$2,$3) AND audit.event_type='work_item.comment_mentioned'`,
		author.TenantID, project.ID, record.ID, comment.ID, mentioned.MemberID).Scan(&auditCount, &publicCount))
	if auditCount != 1 || publicCount != 1 {
		t.Fatalf("mention must emit one private audit and one redacted customer event: %d, %d", auditCount, publicCount)
	}
	history, err := readWorkItemRecordHistory(repo, ctx, observer, project.ID, record.ID, store.RecordPageQuery{})
	must(t, err)
	if !slices.ContainsFunc(history.Items, func(item store.RecordHistoryEntry) bool {
		return item.Type == "work_item.comment_mentioned" && bytes.Equal(item.Data, []byte("{}"))
	}) {
		t.Fatalf("record history did not redact the mention event: %+v", history)
	}
	must(t, workItemServiceForTest(repo).DeleteRecordComment(ctx, workItemActorForTest(author), project.ID, record.ID, comment.ID, comment.Revision))
	if page := inbox(mentioned); len(page.Items) != 0 || page.UnreadCount != 0 {
		t.Fatalf("mention notification remained visible after the comment was deleted: %+v", page)
	}
}
