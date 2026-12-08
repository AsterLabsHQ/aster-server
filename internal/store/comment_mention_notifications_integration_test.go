package store_test

import (
	"net/http"
	"strings"
	"testing"

	"ones.local/backend/internal/store"
	"ones.local/backend/internal/testworld/notificationfixture"
	"ones.local/backend/internal/testworld/workitemfixture"
)

func TestCommentMentionNotificationUsesCurrentArchiveAndProjectScope(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo, notifications := store.NewTestNotificationStore(t, db)
	owner := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	recipient := store.Principal{TenantID: owner.TenantID, MemberID: "zhou"}
	project, err := createProjectInOwnSpace(repo, ctx, owner, store.CreateProjectInput{
		Name: "评论提及通知", TemplateID: "software",
	})
	must(t, err)
	_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(owner), project.ID, recipient.MemberID, "viewer")
	must(t, err)
	item, err := createRecordForTest(repo, ctx, owner, project.ID, store.CreateRecordInput{TypeID: "requirement", Title: "提及测试需求"}, "")
	must(t, err)
	const body = "需仔细检查的测试评论正文"
	input := workitemfixture.CreateRecordCommentInput{
		Body: body, MentionMemberIDs: []string{recipient.MemberID},
	}
	_, err = db.ExecContext(ctx, `ALTER TABLE member_comment_mention_notifications
		ADD CONSTRAINT reject_comment_mention_detail_for_test CHECK (kind <> 'comment_mention') NOT VALID`)
	must(t, err)
	if _, err := workItemServiceForTest(repo).CreateRecordComment(ctx, workItemActorForTest(owner), project.ID, item.ID, input, "comment-transaction"); err == nil {
		t.Fatal("comment committed after mention inbox detail insert failed")
	}
	var alerts, mentions, audits int
	must(t, db.QueryRowContext(ctx, `SELECT
		(SELECT count(*) FROM member_notifications WHERE (tenant_id,recipient_member_id,kind)=($1,$4,'comment_mention')),
		(SELECT count(*) FROM record_comment_mentions WHERE (tenant_id,project_id,record_id)=($1,$2,$3::uuid)),
		(SELECT count(*) FROM audit_events WHERE (tenant_id,project_id,resource_id,event_type)=($1,$2,$3::text,'work_item.comment_mentioned'))`,
		owner.TenantID, project.ID, item.ID, recipient.MemberID).Scan(&alerts, &mentions, &audits))
	comments, err := workItemServiceForTest(repo).RecordComments(ctx, workItemActorForTest(owner), project.ID, item.ID, workitemfixture.RecordPageQuery{})
	must(t, err)
	if alerts != 0 || mentions != 0 || audits != 0 || len(comments.Items) != 0 {
		t.Fatalf("failed mention delivery retained comment data: alerts=%d mentions=%d audits=%d comments=%+v", alerts, mentions, audits, comments)
	}
	_, err = db.ExecContext(ctx, `ALTER TABLE member_comment_mention_notifications DROP CONSTRAINT reject_comment_mention_detail_for_test`)
	must(t, err)
	comment, err := workItemServiceForTest(repo).CreateRecordComment(ctx, workItemActorForTest(owner), project.ID, item.ID, input, "comment-transaction")
	must(t, err)
	notice := func() notificationfixture.MemberNotification {
		t.Helper()
		page, err := notifications.MemberNotifications(ctx, openPlatformSubject(recipient), notificationfixture.MemberNotificationQuery{})
		must(t, err)
		if len(page.Items) != 1 || page.Items[0].Kind != "comment_mention" || page.Items[0].EventType != "work_item.comment_mentioned" ||
			page.Items[0].RecordID != item.ID || page.Items[0].Content == nil || page.Items[0].Content.Link == nil ||
			strings.Contains(page.Items[0].Content.Title, body) || len(page.Items[0].Content.Paragraphs) != 0 {
			t.Fatalf("unexpected comment mention notifications: %+v", page)
		}
		return page.Items[0]
	}
	before := notice()
	if link := before.Content.Link; link.CommentID != comment.ID || link.WorkItemID != item.ID || link.ProjectID != project.ID ||
		link.Archived || link.RecycleBin {
		t.Fatalf("mention link lost its readable comment target: %+v", link)
	}
	item, err = setWorkItemArchived(repo, ctx, owner, project.ID, item.ID, lifecycleFixtureRevision(t, repo, owner, project.ID, item.ID), true)
	must(t, err)
	archived := notice()
	if link := archived.Content.Link; archived.ID != before.ID || !link.Archived || link.RecycleBin || link.CommentID != "" {
		t.Fatalf("mention notification did not follow the target into archive navigation: %+v", archived)
	}
	marked, err := notifications.MarkMemberNotificationRead(ctx, openPlatformSubject(recipient), before.ID)
	must(t, err)
	if marked.ReadAt == nil || marked.Content == nil || marked.Content.Link == nil || !marked.Content.Link.Archived ||
		marked.Content.Link.CommentID != "" {
		t.Fatalf("mark read did not preserve the authorized archived projection: %+v", marked)
	}
	must(t, definitionServiceForTest(repo).RemoveProjectMember(ctx, definitionActorForTest(owner), project.ID, recipient.MemberID))
	hidden, err := notifications.MemberNotifications(ctx, openPlatformSubject(recipient), notificationfixture.MemberNotificationQuery{})
	must(t, err)
	if len(hidden.Items) != 0 || hidden.UnreadCount != 0 {
		t.Fatalf("former project member still sees protected mention notification: %+v", hidden)
	}
	_, err = notifications.MarkMemberNotificationRead(ctx, openPlatformSubject(recipient), before.ID)
	requireDomainError(t, err, http.StatusNotFound, "member_notification_not_found")
}
