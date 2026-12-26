package server_test

import (
	"encoding/json"
	"slices"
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

func TestCommentMentionSuppressesSameEventFollowerNotification(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	world := projectfixture.New(db)
	notifications := world.Notifications
	author := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	mentioned := testworld.Actor{TenantID: author.TenantID, MemberID: "lin"}
	observer := testworld.Actor{TenantID: author.TenantID, MemberID: "chen"}
	space, err := world.Definition.CreateSpace(ctx, definitionActorForAPITest(t, author), "评论和关注通知")
	must(t, err)
	definition := configmodel.ProjectDefinition{
		Revision: 1, Types: []configmodel.ProjectWorkItemType{{ID: "delivery", Key: "delivery", Name: "交付事项"}},
	}
	release := publishAPITestTemplate(t, world, author, space.ID, definition)
	project, err := createAPITestProjectFromTemplate(t, ctx, world, author, configmodel.CreateProjectInput{
		Name: "评论通知", SpaceID: space.ID,
	}, release)
	must(t, err)
	record, err := createAPITestRecord(t, world.WorkItems, ctx, author, project.ID, workitemmodel.CreateWorkItemInput{
		TypeID: "delivery", Title: "交付笔记",
	}, "")
	must(t, err)
	for _, follower := range []testworld.Actor{mentioned, observer} {
		_, err := world.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, author), project.ID, follower.MemberID, "viewer")
		must(t, err)
		must(t, world.WorkItems.SetRecordFollower(ctx, workItemActorForAPITest(t, follower), project.ID, record.ID, "", true))
	}
	inbox := func(actor testworld.Actor) notificationfixture.MemberNotificationPage {
		t.Helper()
		page, err := notifications.MemberNotifications(ctx, identityTestSubject(t, actor), notificationfixture.MemberNotificationQuery{})
		must(t, err)
		return page
	}

	input := workitemfixture.CreateRecordCommentInput{Body: "请查看修订", MentionMemberIDs: []string{mentioned.MemberID}}
	_, err = db.ExecContext(ctx, `ALTER TABLE member_notifications ADD CONSTRAINT reject_mention_notice
		CHECK (kind <> 'comment_mention') NOT VALID`)
	must(t, err)
	if _, err := world.WorkItems.CreateRecordComment(ctx, workItemActorForAPITest(t, author), project.ID, record.ID, input, "comment-mention-test"); err == nil {
		t.Fatal("a mention notification write error did not roll back the comment")
	}
	_, err = db.ExecContext(ctx, `ALTER TABLE member_notifications DROP CONSTRAINT reject_mention_notice`)
	must(t, err)
	comments, err := world.WorkItems.RecordComments(ctx, workItemActorForAPITest(t, author), project.ID, record.ID, workitemfixture.RecordPageQuery{})
	must(t, err)
	if len(comments.Items) != 0 || len(inbox(mentioned).Items) != 0 || len(inbox(observer).Items) != 0 {
		t.Fatal("failed comment committed its body or a recipient notification")
	}

	comment, err := world.WorkItems.CreateRecordComment(ctx, workItemActorForAPITest(t, author), project.ID, record.ID, input, "comment-mention-test")
	must(t, err)
	retry, err := world.WorkItems.CreateRecordComment(ctx, workItemActorForAPITest(t, author), project.ID, record.ID, input, "comment-mention-test")
	must(t, err)
	if retry.ID != comment.ID {
		t.Fatalf("idempotent retry created a second comment: %s, %s", comment.ID, retry.ID)
	}
	for _, recipient := range []struct {
		actor testworld.Actor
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
	mentionHistory := func(actor testworld.Actor) map[string]json.RawMessage {
		t.Helper()
		history, err := world.WorkItems.RecordHistory(ctx, workItemActorForAPITest(t, actor), project.ID, record.ID, workitemmodel.RecordPageQuery{})
		must(t, err)
		index := slices.IndexFunc(history.Items, func(item workitemmodel.RecordHistoryEntry) bool {
			return item.Type == "work_item.comment_mentioned"
		})
		if index < 0 {
			t.Fatalf("missing comment_mentioned history for %s: %+v", actor.MemberID, history)
		}
		var data map[string]json.RawMessage
		must(t, json.Unmarshal(history.Items[index].Data, &data))
		return data
	}
	wantCommentID := `"` + comment.ID + `"`
	wantMentionIDs := `["` + mentioned.MemberID + `"]`
	for _, reader := range []testworld.Actor{observer, mentioned, author} {
		data := mentionHistory(reader)
		if string(data["commentId"]) != wantCommentID || string(data["commentRevision"]) != "1" ||
			string(data["mentionMemberIds"]) != wantMentionIDs || len(data) != 3 {
			t.Fatalf("live comment mention history mismatch for %s: %+v", reader.MemberID, data)
		}
	}
	must(t, world.WorkItems.DeleteRecordComment(ctx, workItemActorForAPITest(t, author), project.ID, record.ID, comment.ID, comment.Revision))
	if page := inbox(mentioned); len(page.Items) != 0 || page.UnreadCount != 0 {
		t.Fatalf("mention notification remained visible after the comment was deleted: %+v", page)
	}
	for _, reader := range []testworld.Actor{observer, author} {
		data := mentionHistory(reader)
		if string(data["commentId"]) != wantCommentID || string(data["commentRevision"]) != "1" ||
			data["mentionMemberIds"] != nil || len(data) != 2 {
			t.Fatalf("deleted comment mention history leaked recipients for %s: %+v", reader.MemberID, data)
		}
	}
}
