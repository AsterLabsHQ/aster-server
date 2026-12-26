package server_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/notificationfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/workitemfixture"
)

func TestCommentMentionNotificationUsesCurrentArchiveAndProjectScope(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	world := projectfixture.New(db)
	notifications := world.Notifications
	owner := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	recipient := testworld.Actor{TenantID: owner.TenantID, MemberID: "zhou"}
	project, err := createAPITestProjectInOwnSpace(t, world, owner, configmodel.CreateProjectInput{
		Name: "评论提及通知", TemplateID: "software",
	})
	must(t, err)
	_, err = world.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, owner), project.ID, recipient.MemberID, "viewer")
	must(t, err)
	item, err := createAPITestRecord(t, world.WorkItems, ctx, owner, project.ID, workitemmodel.CreateWorkItemInput{TypeID: "requirement", Title: "提及测试需求"}, "")
	must(t, err)
	const body = "需仔细检查的测试评论正文"
	input := workitemfixture.CreateRecordCommentInput{
		Body: body, MentionMemberIDs: []string{recipient.MemberID},
	}
	_, err = db.ExecContext(ctx, `ALTER TABLE member_comment_mention_notifications
		ADD CONSTRAINT reject_comment_mention_detail_for_test CHECK (kind <> 'comment_mention') NOT VALID`)
	must(t, err)
	if _, err := world.WorkItems.CreateRecordComment(ctx, workItemActorForAPITest(t, owner), project.ID, item.ID, input, "comment-transaction"); err == nil {
		t.Fatal("comment committed after mention inbox detail insert failed")
	}
	var alerts, mentions, audits int
	must(t, db.QueryRowContext(ctx, `SELECT
		(SELECT count(*) FROM member_notifications WHERE (tenant_id,recipient_member_id,kind)=($1,$4,'comment_mention')),
		(SELECT count(*) FROM record_comment_mentions WHERE (tenant_id,project_id,record_id)=($1,$2,$3::uuid)),
		(SELECT count(*) FROM audit_events WHERE (tenant_id,project_id,resource_id,event_type)=($1,$2,$3::text,'work_item.comment_mentioned'))`,
		owner.TenantID, project.ID, item.ID, recipient.MemberID).Scan(&alerts, &mentions, &audits))
	comments, err := world.WorkItems.RecordComments(ctx, workItemActorForAPITest(t, owner), project.ID, item.ID, workitemfixture.RecordPageQuery{})
	must(t, err)
	if alerts != 0 || mentions != 0 || audits != 0 || len(comments.Items) != 0 {
		t.Fatalf("failed mention delivery retained comment data: alerts=%d mentions=%d audits=%d comments=%+v", alerts, mentions, audits, comments)
	}
	_, err = db.ExecContext(ctx, `ALTER TABLE member_comment_mention_notifications DROP CONSTRAINT reject_comment_mention_detail_for_test`)
	must(t, err)
	comment, err := world.WorkItems.CreateRecordComment(ctx, workItemActorForAPITest(t, owner), project.ID, item.ID, input, "comment-transaction")
	must(t, err)
	notice := func() notificationfixture.MemberNotification {
		t.Helper()
		page, err := notifications.MemberNotifications(ctx, identityTestSubject(t, recipient), notificationfixture.MemberNotificationQuery{})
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
	item, err = world.WorkItems.SetRecordArchived(ctx, workItemActorForAPITest(t, owner), project.ID, item.ID, lifecycleFixtureRevision(t, world, owner, project.ID, item.ID), true)
	must(t, err)
	archived := notice()
	if link := archived.Content.Link; archived.ID != before.ID || !link.Archived || link.RecycleBin || link.CommentID != "" {
		t.Fatalf("mention notification did not follow the target into archive navigation: %+v", archived)
	}
	marked, err := notifications.MarkMemberNotificationRead(ctx, identityTestSubject(t, recipient), before.ID, before.MergeCount)
	must(t, err)
	if marked.ReadAt == nil || marked.Content == nil || marked.Content.Link == nil || !marked.Content.Link.Archived ||
		marked.Content.Link.CommentID != "" {
		t.Fatalf("mark read did not preserve the authorized archived projection: %+v", marked)
	}
	must(t, world.Definition.RemoveProjectMember(ctx, definitionActorForAPITest(t, owner), project.ID, recipient.MemberID))
	hidden, err := notifications.MemberNotifications(ctx, identityTestSubject(t, recipient), notificationfixture.MemberNotificationQuery{})
	must(t, err)
	if len(hidden.Items) != 0 || hidden.UnreadCount != 0 {
		t.Fatalf("former project member still sees protected mention notification: %+v", hidden)
	}
	_, err = notifications.MarkMemberNotificationRead(ctx, identityTestSubject(t, recipient), before.ID, before.MergeCount)
	requireDomainError(t, err, http.StatusNotFound, "member_notification_not_found")
}

func TestCommentReplyNotificationsUseOneReceiptAndLiveAccess(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	world := projectfixture.New(db)
	owner := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	peer := testworld.Actor{TenantID: owner.TenantID, MemberID: "zhou"}
	departing := testworld.Actor{TenantID: owner.TenantID, MemberID: "chen"}
	author := testworld.Actor{TenantID: owner.TenantID, MemberID: "lin"}
	observer := testworld.Actor{TenantID: owner.TenantID, MemberID: "fang"}
	project, err := createAPITestProjectInOwnSpace(t, world, owner, configmodel.CreateProjectInput{
		Name: "评论回复通知", TemplateID: "software",
	})
	must(t, err)
	for _, actor := range []testworld.Actor{peer, departing, author, observer} {
		_, err := world.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, owner), project.ID, actor.MemberID, "editor")
		must(t, err)
	}
	item, err := createAPITestRecord(t, world.WorkItems, ctx, owner, project.ID, workitemmodel.CreateWorkItemInput{
		TypeID: "requirement", Title: "评论通知测试",
	}, "")
	must(t, err)
	post := func(actor testworld.Actor, parent, key string, mentions ...string) workitemfixture.RecordComment {
		t.Helper()
		comment, err := world.WorkItems.CreateRecordComment(ctx, workItemActorForAPITest(t, actor), project.ID, item.ID,
			workitemfixture.CreateRecordCommentInput{Body: "讨论内容" + key, ParentCommentID: parent, MentionMemberIDs: mentions}, key)
		must(t, err)
		return comment
	}
	root := post(owner, "", "root")
	post(peer, root.ID, "first")
	post(peer, root.ID, "second")
	post(departing, root.ID, "third")
	post(observer, "", "other-thread")
	for _, actor := range []testworld.Actor{owner, peer, author, observer} {
		must(t, world.WorkItems.SetRecordFollower(ctx, workItemActorForAPITest(t, actor), project.ID, item.ID, "", true))
	}
	_, err = world.Notifications.UpdateMemberNotificationPreferences(ctx, identityTestSubject(t, peer), notificationfixture.UpdatePreferencesInput{
		MutedKinds: []string{"followed_work_item"}, MutedProjectIDs: []string{project.ID},
	})
	must(t, err)
	// A failed receipt must roll back the reply and release its idempotency key.
	_, err = db.ExecContext(ctx, `ALTER TABLE member_follower_notifications
		ADD CONSTRAINT reject_comment_reply_detail_for_test CHECK (kind <> 'comment_reply') NOT VALID`)
	must(t, err)
	_, err = world.WorkItems.CreateRecordComment(ctx, workItemActorForAPITest(t, author), project.ID, item.ID,
		workitemfixture.CreateRecordCommentInput{Body: "讨论内容reply", ParentCommentID: root.ID, MentionMemberIDs: []string{owner.MemberID}}, "reply")
	if err == nil {
		t.Fatal("reply committed after receipt insert failed")
	}
	_, err = db.ExecContext(ctx, `ALTER TABLE member_follower_notifications DROP CONSTRAINT reject_comment_reply_detail_for_test`)
	must(t, err)
	var retained bool
	must(t, db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM record_comments
		WHERE (tenant_id,project_id,record_id,author_member_id)=($1,$2,$3,$4))`,
		owner.TenantID, project.ID, item.ID, author.MemberID).Scan(&retained))
	if retained {
		t.Fatal("failed receipt left the reply in storage")
	}
	reply := post(author, root.ID, "reply", owner.MemberID)
	if retry := post(author, root.ID, "reply", owner.MemberID); retry.ID != reply.ID {
		t.Fatal("replaying a reply created another comment")
	}
	notice := func(actor testworld.Actor, commentID, kind string) notificationfixture.MemberNotification {
		t.Helper()
		page, err := world.Notifications.MemberNotifications(ctx, identityTestSubject(t, actor), notificationfixture.MemberNotificationQuery{ProjectID: project.ID})
		must(t, err)
		var found notificationfixture.MemberNotification
		for _, n := range page.Items {
			if n.Content == nil || n.Content.Link == nil || n.Content.Link.CommentID != commentID {
				continue
			}
			if found.ID != "" || kind == "" || n.Kind != kind || n.RecordID != item.ID || n.MergeCount != 1 ||
				n.TriggerActor == nil || n.TriggerActor.ID != author.MemberID || n.Actionable || strings.Contains(n.Content.Title, reply.Body) {
				t.Fatalf("unexpected notice for %s, want one %q for comment %s: %+v", actor.MemberID, kind, commentID, page)
			}
			if kind == "comment_reply" && n.EventType != "work_item.comment_created" {
				t.Fatalf("wrong reply source: %+v", n)
			}
			found = n
		}
		if kind != "" && found.ID == "" {
			t.Fatalf("missing %s notice for %s: %+v", kind, actor.MemberID, page)
		}
		return found
	}
	notice(owner, reply.ID, "comment_mention")
	notice(author, reply.ID, "")
	notice(observer, reply.ID, "followed_work_item")
	earlier := notice(peer, reply.ID, "comment_reply")
	revoked := notice(departing, reply.ID, "comment_reply")
	marked, err := world.Notifications.MarkMemberNotificationRead(ctx, identityTestSubject(t, peer), earlier.ID, earlier.MergeCount)
	must(t, err)
	if marked.ReadAt == nil || marked.Kind != "comment_reply" {
		t.Fatalf("failed to acknowledge a reply: %+v", marked)
	}

	// Later mentions must not redeliver the same reply.
	edited, err := world.WorkItems.UpdateRecordComment(ctx, workItemActorForAPITest(t, author), project.ID, item.ID, reply.ID,
		workitemfixture.UpdateRecordCommentInput{Body: reply.Body, Revision: reply.Revision, MentionMemberIDs: []string{}})
	must(t, err)
	_, err = world.WorkItems.UpdateRecordComment(ctx, workItemActorForAPITest(t, author), project.ID, item.ID, reply.ID,
		workitemfixture.UpdateRecordCommentInput{Body: reply.Body, Revision: edited.Revision,
			MentionMemberIDs: []string{owner.MemberID, peer.MemberID, observer.MemberID}})
	must(t, err)
	notice(owner, reply.ID, "comment_mention")
	notice(peer, reply.ID, "comment_reply")
	notice(observer, reply.ID, "followed_work_item")

	must(t, world.Definition.RemoveProjectMember(ctx, definitionActorForAPITest(t, owner), project.ID, departing.MemberID))
	notice(departing, reply.ID, "")
	_, err = world.Notifications.MarkMemberNotificationRead(ctx, identityTestSubject(t, departing), revoked.ID, revoked.MergeCount)
	requireDomainError(t, err, http.StatusNotFound, "member_notification_not_found")
	next := post(author, root.ID, "next")
	notice(owner, next.ID, "comment_reply")
	notice(peer, next.ID, "comment_reply")
	count, err := world.Notifications.CountUnreadMemberNotifications(ctx, identityTestSubject(t, departing), project.ID, "comment_reply")
	must(t, err)
	if count != 0 {
		t.Fatalf("revoked member still has %d visible reply notices", count)
	}
	var stored bool
	must(t, db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM member_follower_notifications
		WHERE (tenant_id,project_id,record_id,comment_id,recipient_member_id)=($1,$2,$3,$4,$5))`,
		owner.TenantID, project.ID, item.ID, next.ID, departing.MemberID).Scan(&stored))
	if stored {
		t.Fatal("sent a new reply notice to a former project member")
	}
	must(t, world.WorkItems.DeleteRecordComment(ctx, workItemActorForAPITest(t, author), project.ID, item.ID, next.ID, next.Revision))
	notice(peer, next.ID, "")

	muteReplies := func(actor testworld.Actor, revision int64, kinds ...string) {
		t.Helper()
		_, err := world.Notifications.UpdateMemberNotificationPreferences(ctx, identityTestSubject(t, actor), notificationfixture.UpdatePreferencesInput{
			ExpectedRevision: revision, MutedKinds: kinds, MutedProjectIDs: []string{},
		})
		must(t, err)
	}
	muteReplies(owner, 0, "comment_reply")
	muteReplies(peer, 1, "comment_reply", "followed_work_item")
	quiet := post(author, root.ID, "quiet")
	notice(owner, quiet.ID, "followed_work_item")
	notice(peer, quiet.ID, "")
}
